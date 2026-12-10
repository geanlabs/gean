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
place a leaf can be checked, and the reference backend checks it too so both behave alike. Only
the node's own proofs are affected; what it accepts from peers is unchanged.

This entry goes once the spec checks the leaf when proving, or a leanVM proof binds it.
