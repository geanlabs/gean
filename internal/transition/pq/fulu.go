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
