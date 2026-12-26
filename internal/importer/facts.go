package importer

import (
	"cmp"
	"slices"

	"github.com/geanlabs/gean/internal/forkchoice"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// forkChoiceBlock returns what fork choice reads of a block.
func forkChoiceBlock(signed *versioned.Block) *forkchoice.Block {
	b := signed.Header()
	own, parent := signed.ExecutionHashes()
	return &forkchoice.Block{
		Slot: b.Slot, Proposer: b.ProposerIndex, ParentRoot: b.ParentRoot, ParentHash: parent, BlockHash: own,
		HasPayload: signed.Fulu != nil, HasAttesterSlashings: len(signed.AttesterSlashings()) > 0,
	}
}

// settled returns what fork choice reads of the post state of a block of slot, but for the unrealized checkpoints.
func (i *Importer) settled(s *versioned.State, slot types.Slot) (*forkchoice.PostState, error) {
	committees, err := i.rules.Committees(s, slot)
	if err != nil {
		return nil, err
	}
	size := i.config.PTCSize
	switch {
	case s.Fulu != nil:
		size = 0
	case s.Izar != nil:
		size = i.config.PTCSizeIzar
	}
	justified, finalized := s.Checkpoints()
	return &forkchoice.PostState{
		Justified: justified, Finalized: finalized, Committee: slices.Concat(committees...), PTCSize: size,
	}, nil
}

// postState returns what fork choice reads of the post state of a block of slot.
func (i *Importer) postState(s *versioned.State, slot types.Slot) (*forkchoice.PostState, error) {
	post, err := i.settled(s, slot)
	if err != nil {
		return nil, err
	}
	post.UnrealizedJustified, post.UnrealizedFinalized, err = i.rules.Unrealized(s)
	return post, err
}

// votersAt returns the voters of fork choice if the checkpoint is justified.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#new-get_fork_choice_indices
func (i *Importer) votersAt(justified izar.Checkpoint) ([]forkchoice.Voter, error) {
	at, err := i.checkpointState(justified)
	if err != nil {
		return nil, err
	}
	epoch := transition.ComputeEpochAtSlot(i.config, at.Slot())
	if view := at.AsHeze(); view != nil {
		voters := make([]forkchoice.Voter, len(view.Validators))
		for n := range view.Validators {
			v := &view.Validators[n]
			active := v.ActivationEpoch <= epoch && epoch < v.ExitEpoch
			voters[n] = forkchoice.Voter{
				Index: types.ValidatorIndex(n), Balance: v.EffectiveBalance, Active: active, Counts: active && !v.Slashed,
			}
		}
		return voters, nil
	}
	s := at.Izar
	set, err := transition.GetAttestingSet(s, epoch)
	if err != nil {
		return nil, err
	}
	voters := make([]forkchoice.Voter, 0, len(set.Core))
	for _, index := range set.Core {
		v := &s.Validators[index]
		voters = append(voters, forkchoice.Voter{Index: index, Balance: v.EffectiveBalance, Active: true, Counts: !v.Slashed})
	}
	slices.SortFunc(voters, func(a, b forkchoice.Voter) int { return cmp.Compare(a.Index, b.Index) })
	return voters, nil
}

// attestersOf returns every attester of a slot, by the state of a block that is no later.
func (i *Importer) attestersOf(block types.Root, slot types.Slot) ([]types.ValidatorIndex, error) {
	s, err := i.EpochState(block, transition.ComputeEpochAtSlot(i.config, slot))
	if err != nil {
		return nil, err
	}
	committees, err := i.rules.Committees(s, slot)
	return slices.Concat(committees...), err
}
