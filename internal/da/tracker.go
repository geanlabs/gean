package da

import (
	"slices"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// Tracker holds the verified columns of recent blocks, and tells when a block has those the node
// samples. It is not safe for concurrent use.
type Tracker struct {
	sampled []types.ColumnIndex
	blocks  map[types.Root]*blockColumns
}

type blockColumns struct {
	slot    types.Slot
	columns [NumberOfColumns]*izar.DataColumnSidecar
	held    int
}

// NewTracker returns a tracker for a node that samples these columns.
func NewTracker(sampled []types.ColumnIndex) *Tracker {
	return &Tracker{sampled: sampled, blocks: map[types.Root]*blockColumns{}}
}

// Add takes a verified column, and reports whether it is new.
func (t *Tracker) Add(sidecar *izar.DataColumnSidecar) bool {
	b := t.blocks[sidecar.BeaconBlockRoot]
	if b == nil {
		b = &blockColumns{slot: sidecar.Slot}
		t.blocks[sidecar.BeaconBlockRoot] = b
	}
	if b.columns[sidecar.Index] != nil {
		return false
	}
	b.columns[sidecar.Index] = sidecar
	b.held++
	return true
}

// Missing returns the sampled columns that a block with blobs still lacks. Its data is available
// once there are none.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/fork-choice.md#modified-is_data_available
func (t *Tracker) Missing(block types.Root) []types.ColumnIndex {
	b := t.blocks[block]
	if b == nil {
		return slices.Clone(t.sampled)
	}
	var missing []types.ColumnIndex
	for _, column := range t.sampled {
		if b.columns[column] == nil {
			missing = append(missing, column)
		}
	}
	return missing
}

// Held returns the block's columns in ascending order of index.
func (t *Tracker) Held(block types.Root) []*izar.DataColumnSidecar {
	b := t.blocks[block]
	if b == nil {
		return nil
	}
	held := make([]*izar.DataColumnSidecar, 0, b.held)
	for _, sidecar := range b.columns {
		if sidecar != nil {
			held = append(held, sidecar)
		}
	}
	return held
}

// Recoverable reports whether the block has enough columns to recover the ones it lacks.
func (t *Tracker) Recoverable(block types.Root) bool {
	b := t.blocks[block]
	return b != nil && b.held >= NumberOfColumns/2 && b.held < NumberOfColumns
}

// Prune drops the blocks that keep returns false for.
func (t *Tracker) Prune(keep func(block types.Root, slot types.Slot) bool) {
	for root, b := range t.blocks {
		if !keep(root, b.slot) {
			delete(t.blocks, root)
		}
	}
}
