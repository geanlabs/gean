# Code tour

How gean works, and where to look. [AGENTS.md](../AGENTS.md) lists every package; this explains how they fit.

## The words

- **Execution client**: the program next to gean, such as Geth, that runs transactions. gean decides which blocks
  count, and asks it over the **Engine API** whether what is in them is valid.
- **Slot and epoch**: time goes in slots, of 12 seconds on mainnet. A slot has one block at most. 32 slots are an epoch.
- **Validator**: someone with a deposit who proposes blocks and votes. A vote is an **attestation**. Those who
  vote in the same slot are split into **committees**.
- **State**: all that the rules know after a block: the validators, their balances, the votes that count. It takes
  hundreds of megabytes on mainnet, so gean keeps only a few in memory.
- **State transition**: the rules that turn one state and a block into the next state.
- **Fork choice**: which block is the head, the one to build on, if there are several branches.
- **Finality**: when enough validators have voted, the blocks up to some point can't change any more. gean drops the
  other branches then.
- **Fork**: a planned change of the rules, at an epoch that is set in advance. gean runs Fulu, Gloas, Heze and
  Izar, in this order. Don't confuse it with a branch of the chain.
- **Payload envelope**: from Gloas on, a block and its transactions (its payload) come apart. A block may turn out
  without one.
- **Data columns**: the blobs of a block, cut into 128 columns. A node keeps and checks a few of them.

## The programs

`gean beacon` is the node: it follows the chain. `gean validator` has the keys: it asks a node what to do over the
**Beacon API**, signs, and sends the result back. They share no memory, so either can be restarted, or used with
that of another client. `gean lean` is another chain, in [`internal/lean`](../internal/lean), and shares only
[`internal/core`](../internal/core) with the rest. You can ignore it unless you work on it.

## The way of a block

1. **[`p2p`](../internal/p2p)** gets bytes from a peer, on a gossip topic, and decodes them.
2. **[`p2p/validate`](../internal/p2p/validate)** does the quick checks. It accepts the message, which passes it on to
   other peers, ignores it, or rejects it, which counts against the peer. Mistakes in this choice hurt: rejecting
   what is honest cuts gean off.
3. **[`chain`](../internal/chain)** takes it (`Receive`). If something that it needs is missing, such as the parent,
   the message is parked and **[`syncer`](../internal/syncer)** asks peers for that.
4. **[`importer`](../internal/importer)** checks the block against its parent's state (`CheckBlock`, `Transition`), with
   the rules in **[`transition`](../internal/transition)**. `transition/rules` picks those of the block's fork.
5. **[`execution`](../internal/execution)** asks the execution client about the payload, while
   **[`da`](../internal/da)** waits for the data columns.
6. The importer writes the block to **[`store`](../internal/store)** and adds it to
   **[`forkchoice`](../internal/forkchoice)** (`AddBlock`).
7. `chain` picks the head again (`updateHead`), tells the execution client, and sends events to those who listen on
   the **[`api`](../internal/api)**.

Votes go the same way, up to 3. They are counted in fork choice, and kept in **[`pool`](../internal/pool)** for the
next block that this node builds.

## The one goroutine

One goroutine, `Chain.Run`, owns the chain: the importer, fork choice, the pools and the gossip checks. There are no
locks around them. Everyone else hands it functions to run, with `Chain.Do`. This is the most important rule in gean:

- Never touch what it owns from elsewhere. Go through `Do`.
- Never do slow work in it, as everything waits. Checking signatures and running the transition happen in other
  goroutines, which hand their results back.

[The rules on concurrency](../.agents/rules/concurrency.md) have the rest.

## How forks are kept apart

Each fork that changes something has its own package: `types/gloas`, `transition/gloas`. Most of the rules before
Izar are in `transition/heze`, which runs states of Fulu and Gloas too, as these differ little. Izar has other
signatures and other validator sets, so it has its own rules. `types/versioned` holds a block or state of any fork.

Izar is the experimental part. It exists only on test networks, and its spec still changes.

## Making a block

The validator client asks for one over the API. `Chain.Produce` finds the parent, has the execution client build a
payload, packs operations from the pool, and returns the block without its signature. The work is started before
the slot does, in `buildAhead` and `prepareEpoch`, as time is short. The validator client signs it and sends it
back, and it is imported like any other.

**[`signer`](../internal/signer)** is the only package that signs with the keys of validators, apart from
lean, which has its own in `internal/lean/keys`. It writes down what a key signs before it does, since
a validator who signs two different things for one slot loses money. Be most careful here.

## Where bugs hurt most

| Package | Why |
|---|---|
| `transition` | A wrong state splits gean from all other clients |
| `forkchoice` | A wrong head makes validators vote for the wrong branch |
| `signer` | A wrong signature costs the validator's deposit, or gives its key away |
| `p2p/validate` | Anyone on the internet can send anything here |

Have changes to these reviewed by a second person, against the spec. Comments link to its sections.

## A way to learn it

1. Run the node on [Hoodi](beacon.md) and read its log.
2. Read `internal/node/node.go` from `Run` on. It is where everything is put together.
3. Read `internal/chain/import.go`, and follow a block along the steps above.
4. Read `TestProducedBlocksAreImported` in `internal/chain/produce_test.go`. It makes blocks and imports them, and
   `testing/testchain` makes valid chains for tests of your own.
5. Change something in a rule, run the tests of its package, and see which fail.
