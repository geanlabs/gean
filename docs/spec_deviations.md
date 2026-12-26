# Spec deviations

Where gean knowingly departs from the consensus-specs commit `pins.env` pins, and why. A
divergence that isn't listed here is a bug.

Each entry names the spec section with a link at the pinned commit, says what gean does instead,
why, and what would remove the entry.

## Votes that fork choice does not count

[`on_attestation`](https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/fork-choice.md#on_attestation) and
[`validate_on_attestation`](https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-validate_on_attestation)

- **A target that is no chain's checkpoint.** The spec takes any known block as the target of an
  epoch it precedes, and advances its state to that epoch before it checks a signature. gean refuses
  the vote if the block is older than the epoch before the target's and every known chain has moved
  past it by the target epoch. Otherwise anyone could have it advance the state of every block since
  finality, once per epoch, with votes nobody signed.
- **A block or target that finality has pruned.** The spec keeps every block. gean drops those off
  the finalized chain, and those before the finalized block, so it does not see a vote that names
  one, and the voter's previous vote stands. Such a vote conflicts with finality or is older than it.

These would go if the spec bounded the work and the blocks itself.

## Fork choice voters at the start of Izar

[`get_checkpoint_state`](https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-get_checkpoint_state)

The spec weighs votes in Izar by a state of Izar, and has none if too few validators have finalized a
key for the upgrade to draw proposers from. gean then keeps the voters from before Izar and tries
again each epoch, as fork choice would stop otherwise. Fast confirmation confirms nothing by the
balances of such a state. This would go if the spec said what to do.
