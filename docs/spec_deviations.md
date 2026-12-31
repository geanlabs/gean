# Spec deviations

Where gean knowingly departs from the consensus-specs commits `pins.env` pins, and why. One is for
the forks up to Heze, and an older one for Izar. A divergence that isn't listed here is a bug.

Each entry names the spec section with a link at the pinned commit, says what gean does instead,
why, and what would remove the entry.

## Votes that fork choice does not count

[`on_attestation`](https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/fork-choice.md#on_attestation) and
[`validate_on_attestation`](https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-validate_on_attestation)

- **A target that is no chain's checkpoint.** The spec takes any known block as the target of an
  epoch it precedes, and advances its state to that epoch before it checks a signature. gean refuses
  the vote, also from gossip, if the block is older than the epoch before the target's, or of another
  fork, and every known chain has moved past it by the target epoch. Otherwise anyone could have it
  advance the state of every block since finality, once per epoch, with votes nobody signed.
- **A block or target that finality has pruned.** The spec keeps every block. gean drops those off
  the finalized chain, and those before the finalized block, so it does not see a vote that names
  one, and the voter's previous vote stands. Such a vote conflicts with finality or is older than it.

These would go if the spec bounded the work and the blocks itself.

## Blocks on a branch that finality ruled out

[`beacon_block`](https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/p2p-interface.md#beacon_block)
and [`data_column_sidecar_{subnet_id}`](https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/fulu/p2p-interface.md#new-data_column_sidecar_subnet_id)

The spec keeps every block, and rejects a block or column whose parent is not on the finalized
chain. gean drops such branches, so the parent is unknown to it, and it ignores the message. It is not
passed on either way, but the peer that sent it is not blamed.

## Bids on a payload from before finality

[`execution_payload_bid`](https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/p2p-interface.md#new-execution_payload_bid)

The spec keeps every payload. gean ignores a bid on one that is older than the finalized block, which
can only fit the head if no block since then has a payload. Its proposers then build their own.

## Gossip rules of Izar

[`beacon_attestation_{subnet_id}`](https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/p2p-interface.md#modified-beacon_attestation_subnet_id)
and [`execution_payload_bid`](https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/p2p-interface.md#modified-execution_payload_bid)

The commit pinned for Izar takes the committees of votes from the head's chain, takes a bid on any
payload that gossip brought, and has no rule against data columns from before finality. The commit
pinned for the other forks takes the committees from the chain of the block that a vote is for, wants
the payload verified, and ignores such columns. gean does this in every fork, as later commits do for
Izar too. This goes when Izar's pin moves to one of these.

## Fork choice voters at the start of Izar

[`get_checkpoint_state`](https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-get_checkpoint_state)

The spec weighs votes in Izar by a state of Izar, and has none if too few validators have finalized a
key for the upgrade to draw proposers from. gean then keeps the voters from before Izar and tries
again each epoch, as fork choice would stop otherwise. Fast confirmation confirms nothing by the
balances of such a state. This would go if the spec said what to do.
