package pq

import (
	dynssz "github.com/pk910/dynamic-ssz"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/pq"
)

// historicalRoots is the SSZ type of block_roots and state_roots, to hash one on its own.
type historicalRoots = dynssz.TypeWrapper[struct {
	Data []types.Root `ssz-size:"8192" dynssz-size:"SLOTS_PER_HISTORICAL_ROOT"`
}, []types.Root]

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/capella/beacon-chain.md#historical-summaries-updates
func ProcessHistoricalSummariesUpdate(c *types.Config, s *pq.BeaconState) error {
	nextEpoch := uint64(getCurrentEpoch(c, s)) + 1
	if nextEpoch%(c.SlotsPerHistoricalRoot/c.SlotsPerEpoch) != 0 {
		return nil
	}
	blockRoot, err := c.SSZ().HashTreeRoot(&historicalRoots{Data: s.BlockRoots})
	if err != nil {
		return err
	}
	stateRoot, err := c.SSZ().HashTreeRoot(&historicalRoots{Data: s.StateRoots})
	if err != nil {
		return err
	}
	s.HistoricalSummaries = append(s.HistoricalSummaries,
		pq.HistoricalSummary{BlockSummaryRoot: blockRoot, StateSummaryRoot: stateRoot})
	return nil
}
