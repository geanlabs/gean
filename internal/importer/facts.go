package importer

import (
	"cmp"
	"slices"

	"github.com/geanlabs/gean/internal/forkchoice"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// forkChoiceBlock returns what fork choice reads of a block.
func forkChoiceBlock(b *izar.BeaconBlock) *forkchoice.Block {
	bid := &b.Body.SignedExecutionPayloadBid.Message
	return &forkchoice.Block{
		Slot: b.Slot, Proposer: b.ProposerIndex, ParentRoot: b.ParentRoot, ParentHash: bid.ParentBlockHash, BlockHash: bid.BlockHash,
		HasAttesterSlashings: len(b.Body.AttesterSlashings) > 0,
	}
}

// settled returns what fork choice reads of the post state of a block of slot, but for the unrealized checkpoints.
func settled(c *types.Config, s *izar.BeaconState, slot types.Slot) (*forkchoice.PostState, error) {
	committees, err := transition.GetBeaconCommittees(c, s, slot)
	if err != nil {
		return nil, err
	}
	return &forkchoice.PostState{
		Justified: s.CurrentJustifiedCheckpoint, Finalized: s.FinalizedCheckpoint,
		Committee: slices.Concat(committees...), PTCSize: c.PTCSizeIzar,
	}, nil
}

// postState returns what fork choice reads of the post state of a block of slot.
func postState(c *types.Config, s *izar.BeaconState, slot types.Slot) (*forkchoice.PostState, error) {
	post, err := settled(c, s, slot)
	if err != nil {
		return nil, err
	}
	// The justification fields are all this changes, and none is shared through a slice.
	pulledUp := *s
	if err := transition.ProcessJustificationAndFinalization(c, &pulledUp); err != nil {
		return nil, err
	}
	post.UnrealizedJustified, post.UnrealizedFinalized = pulledUp.CurrentJustifiedCheckpoint, pulledUp.FinalizedCheckpoint
	return post, nil
}

// votersAt returns the validators whose votes fork choice counts if the checkpoint is justified: the core.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#new-get_fork_choice_indices
func (i *Importer) votersAt(justified izar.Checkpoint) ([]forkchoice.Voter, error) {
	s, err := i.checkpointState(justified)
	if err != nil {
		return nil, err
	}
	set, err := transition.GetAttestingSet(s, transition.ComputeEpochAtSlot(i.config, s.Slot))
	if err != nil {
		return nil, err
	}
	voters := make([]forkchoice.Voter, 0, len(set.Core))
	for _, index := range set.Core {
		v := &s.Validators[index]
		voters = append(voters, forkchoice.Voter{Index: index, Balance: v.EffectiveBalance, Counts: !v.Slashed})
	}
	slices.SortFunc(voters, func(a, b forkchoice.Voter) int { return cmp.Compare(a.Index, b.Index) })
	return voters, nil
}
