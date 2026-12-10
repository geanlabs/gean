# Spec deviations

Where gean knowingly departs from the consensus-specs commit `pins.env` pins, and why. A
divergence that isn't listed here is a bug.

Each entry names the spec section with a link at the pinned commit, says what gean does instead,
why, and what would remove the entry.

## Proving rejects signatures at another leaf

[`stark_prove_aggregates`](https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/_features/pq/beacon-chain.md#new-stark_prove_aggregates)
proves whatever signatures it is given, and a signature at another leaf than its statement's
makes a proof that fails to verify. gean's `stark` backends return an error instead, before
proving. A leanVM proof binds public keys and messages but not leaves, so proving is the only
place a leaf can be checked, and the reference backend checks it too so both behave alike. This
entry changes only the node's own proofs.

This entry goes once the spec checks the leaf when proving, or a leanVM proof binds it.

## A leanVM proof is checked against a set of claims, without leaves

[`stark_verify_aggregates`](https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/_features/pq/beacon-chain.md#new-stark_verify_aggregates)
accepts a proof only if, for each statement in order and each of its public keys, it holds a
signature that `xmss_verify` accepts at the statement's leaf. A leanVM proof proves a set of
claims, each a public key and a message, so `stark.LeanVM.Verify` accepts a proof:

- for a statement at another leaf than the one signed;
- for the same statements in another order;
- for statements with a claim repeated.

`stark.Reference` rejects all three, as the spec's stand-in does. Every client that verifies with
leanVM, Prysm among them, accepts the same proofs, so rejecting more would split gean from them.

This entry goes once a leanVM proof binds the leaf and the spec defines verifying over a set of
claims, or the spec specifies these checks for every backend.
