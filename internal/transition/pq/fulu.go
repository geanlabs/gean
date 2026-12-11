package pq

import (
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/pq"
)

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/fulu/beacon-chain.md#modified-get_beacon_proposer_index
func getBeaconProposerIndex(c *types.Config, s *pq.BeaconState) types.ValidatorIndex {
	return s.ProposerLookahead[uint64(s.Slot)%c.SlotsPerEpoch]
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/fulu/beacon-chain.md#new-process_proposer_lookahead
func ProcessProposerLookahead(c *types.Config, s *pq.BeaconState) error {
	// Shift out the first epoch's proposers; copy returns where the last epoch starts.
	lastEpochStart := copy(s.ProposerLookahead, s.ProposerLookahead[c.SlotsPerEpoch:])
	proposers, err := getBeaconProposerIndices(c, s,
		getCurrentEpoch(c, s)+types.Epoch(c.MinSeedLookahead)+1)
	if err != nil {
		return err
	}
	copy(s.ProposerLookahead[lastEpochStart:], proposers)
	return nil
}

// fillLookaheadWindow shifts out a window's first epoch of per-slot entries and computes the
// entries of the epoch MIN_SEED_LOOKAHEAD + 1 ahead, as the PTC and aggregation committee
// windows do.
func fillLookaheadWindow[T any](c *types.Config, s *pq.BeaconState, window []T,
	compute func(*types.Config, *pq.BeaconState, types.Slot) (T, error)) error {
	lastEpoch := window[copy(window, window[c.SlotsPerEpoch:]):]
	startSlot := computeStartSlotAtEpoch(c, getCurrentEpoch(c, s)+types.Epoch(c.MinSeedLookahead)+1)
	for i := range c.SlotsPerEpoch {
		var err error
		if lastEpoch[i], err = compute(c, s, startSlot+types.Slot(i)); err != nil {
			return err
		}
	}
	return nil
}
