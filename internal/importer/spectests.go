//go:build spectests

package importer

import (
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// SetInvalid records a block as one that failed the state transition, as some reference tests ask.
func (i *Importer) SetInvalid(root types.Root, slot types.Slot, judged bool) {
	i.invalid[root] = refused{slot, judged}
}

// SetFinalized overrides the finalized checkpoint of fork choice and of the states near the head, as
// some reference tests ask. It may be one that a state could not have, which would fail the processing
// of its next epoch, so that comes first.
func (i *Importer) SetFinalized(checkpoint izar.Checkpoint) error {
	head, _ := i.forkChoice.Slot(i.forkChoice.Head().Root)
	for root, slot := range i.states.bySlot() {
		if slot+2 < head {
			continue
		}
		s := i.states.get(root)
		next, err := i.EpochState(root, transition.ComputeEpochAtSlot(i.config, s.Slot())+1)
		if err != nil {
			return err
		}
		i.states.remove(root)
		i.states.put(root, s)
		for _, s := range []*versioned.State{s, next} {
			switch {
			case s.Fulu != nil:
				s.Fulu.FinalizedCheckpoint = checkpoint
			case s.Gloas != nil:
				s.Gloas.FinalizedCheckpoint = checkpoint
			case s.Heze != nil:
				s.Heze.FinalizedCheckpoint = checkpoint
			default:
				s.Izar.FinalizedCheckpoint = checkpoint
			}
		}
	}
	i.forkChoice.SetFinalized(checkpoint)
	return nil
}
