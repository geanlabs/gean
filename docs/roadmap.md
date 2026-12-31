# Roadmap

Where gean stands, what comes next and why, and what is known to be wrong. As of the end of 2026. The work itself is in
the [issues](https://github.com/geanlabs/gean/issues). Change this page when something big is done or decided.

## Where gean stands

gean follows the beacon chain from Fulu through Gloas and Heze to Izar, and runs validators in all of them. In
test networks it finalizes together with the other clients. It passes the official tests of the consensus specs, except
those that [the test registry](../testing/spectest/spec_test.go) lists with a reason. It also runs lean Ethereum.

**gean is not ready for mainnet, nor for keys that hold real money.** What is missing is proof, not only code:

- It has followed a public network for hours at a time, not for weeks.
- That was with a stand-in for the execution client, which checks nothing.
- It has never run validators on a public network.
- Nobody from outside has audited it.

## What comes next

In this order, unless something changes outside:

1. **Prove it on Hoodi.** Follow the network next to a real execution client, for a day, then for a month, then with
   validators. It takes a server with about 32 GB of memory and 500 GB of fast disk. This finds what no test does, so
   it comes before new features.
2. **Catch up with Izar.** gean has Izar as of consensus-specs `v1.7.3`, and the other forks as of `v1.7.5`. Much of
   Izar changed between the two: see below.
3. **Join a post-quantum devnet.** The other clients test Izar there. It needs 2.
4. **What people expect of a client**: keys kept by another program (remote signing), an API to manage keys, less disk
   use, old states, distributed validators, and a slasher, which finds validators that cheat.
5. **Mainnet.** An audit, then a node without validators, then validators.

Dates that others set: mainnet goes to Gloas in epoch 505600, on 2027-01-26. Izar has no date.

### What changed in Izar

From `v1.7.3` to `v1.7.5`:

- Deposits come from a new contract and wait in a queue of their own. Those of the old contract are paid back. This is
  EIP-8394, and it may still change.
- The payload timeliness committee has 64 members instead of 32, and the core 5120 instead of 7168.
- A block has at most 576 signatures of attesters, of which 96 from the orbit.
- How fast validators may join, leave and merge has new limits.
- Attester slashings stay disabled.
- Validators that never registered new keys can withdraw after 2048 epochs instead of 16384.
- Gossip rules for votes and bids. gean has these already.

The official tests of the new version pass only once all of it is in, and those of the old one fail from the first part
on. So collect the parts on a branch of their own, `izar-v1.7.5`, whose first commit moves `IZAR_SPECS_*` in
`pins.env`. Each part is a pull request into that branch, which may have red tests of other parts, but not of its own. The
branch goes to `main` when it is all green.

## Decisions, and why

- **Two chains in one program.** Lean Ethereum and the beacon chain share only `internal/core`. Both are tested on
  each change, so nobody has to choose one.
- **A fork is a package.** Where the rules differ, they are written out per fork, not hidden behind switches. Old forks
  can be deleted whole.
- **gean starts at Fulu.** Earlier forks are over on every network, and a node starts from a checkpoint.
- **One goroutine owns the chain.** It leaves out a whole kind of bug, and the price is that slow work has to move
  elsewhere.
- **No compatibility with older versions of gean.** Flags, formats and the database change when it helps. That ends with
  the first release that people rely on. The one exception today: keystores are read with the old and the new
  checksum of ERC-8519, since clients are still changing over.
- **Only `main`.** Releases are tags on it.
- **The official tests are the judge.** Where gean departs from the spec on purpose, [spec deviations](spec_deviations.md)
  says so.
- **Other clients' networks every night.** Passing tests alone has not been enough to find bugs between clients.
- **MIT license.** So nothing is copied from clients under the GPL.

## Known problems

- **A node that the others don't find.** The `kurtosis` workflow sometimes fails with "gean has 5 peers, want 6" or
  the like, though the chain is healthy. The nodes that are missing were never dialed by anyone, from the start. The cause
  is not known. Run it again, and note the date in the issue. The test should not be loosened.
- **Memory.** A node takes about 5 GB on Hoodi, and importing blocks of mainnet peaks at about 9 GB. Most of it is states.
- **The first block of an epoch** takes about 0.2 seconds on mainnet if its state was prepared in time, and about a second
  if not. Computing rewards is the largest part that could still get faster.
- **Keystores.** The tool that makes keys for test networks is pinned to a version with the old checksum, in
  `testing/kurtosis/ethereum-package.patch`, as other clients read only that. A third format is on its way.
- **The built-in networks get old.** `internal/network/hoodi` and `mainnet` have copies of the files from
  [eth-clients](https://github.com/eth-clients). Copy them again when a network schedules a fork. A node without the
  new date stops following the chain at the fork.
- **Lean Ethereum** follows `pq-devnet-5`, its last version, whose spec is archived. No network of it is known to run.
