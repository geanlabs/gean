package chain

import (
	"context"
	"errors"
	"fmt"

	"github.com/geanlabs/gean/internal/forkchoice"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/transition/heze"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	hezetypes "github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// ErrNoDuty is of a slot or epoch that there is nothing to sign for.
var ErrNoDuty = errors.New("no duty")

// DutyState returns the head, and a state of its chain that has the proposers and committees of an epoch,
// which may be the last, the current or the next one.
func (c *Chain) DutyState(ctx context.Context, epoch types.Epoch) (types.Root, *versioned.State, error) {
	head := c.Summary()
	at := transition.ComputeEpochAtSlot(c.Config, head.HeadSlot)
	if current := transition.ComputeEpochAtSlot(c.Config, c.CurrentSlot()); epoch+1 < at || epoch > current+1 {
		return types.Root{}, nil, fmt.Errorf("%w: epoch %d at epoch %d", ErrNoDuty, epoch, current)
	}
	// A state of Izar no longer has the proposers and committees from before it.
	if c.Config.ForkAt(at) == types.Izar && c.Config.ForkAt(epoch) != types.Izar {
		return types.Root{}, nil, fmt.Errorf("%w: epoch %d is from before Izar", ErrNoDuty, epoch)
	}
	slot := head.HeadSlot
	if epoch > at+1 {
		slot = transition.ComputeStartSlotAtEpoch(c.Config, epoch-1)
	}
	// Izar draws its proposers and committees anew, so no state from before it has them.
	if start := transition.ComputeStartSlotAtEpoch(c.Config, epoch); c.Config.ForkAt(epoch) == types.Izar && c.Config.ForkAt(at) != types.Izar {
		slot = max(slot, min(start, transition.ComputeStartSlotAtEpoch(c.Config, c.Config.ForkEpoch(types.Izar))))
	}
	// The payload timeliness committees start with Gloas. Before it does, blocks could still change them.
	if gloas := transition.ComputeStartSlotAtEpoch(c.Config, c.Config.ForkEpoch(types.Gloas)); c.Config.ForkAt(at) == types.Fulu &&
		c.Config.ForkAt(epoch) != types.Fulu && c.CurrentSlot() >= gloas {
		slot = max(slot, gloas)
	}
	s, err := c.stateAt(ctx, head.Head, slot)
	return head.Head, s, err
}

// AttestationData returns what the attesters of a slot sign.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/validator.md#attestation
func (c *Chain) AttestationData(ctx context.Context, slot types.Slot) (*izar.AttestationData, error) {
	epoch := transition.ComputeEpochAtSlot(c.Config, slot)
	data := &izar.AttestationData{Slot: slot, Target: izar.Checkpoint{Epoch: epoch}}
	var headSlot types.Slot
	var refusal error
	if err := c.Do(ctx, func(*validate.Checker) {
		c.advance()
		c.updateHead()
		store := c.Importer.ForkChoice()
		head := store.Head()
		headSlot, _ = store.Slot(head.Root)
		if current := store.CurrentSlot(); slot < headSlot || slot > current+1 {
			refusal = fmt.Errorf("%w: slot %d at slot %d with a head of slot %d", ErrNoDuty, slot, current, headSlot)
			return
		}
		if store.Optimistic(head) {
			refusal = ErrOptimistic
			return
		}
		data.BeaconBlockRoot = head.Root
		if headSlot < slot && head.Status == forkchoice.Full && c.forkOf(slot) != types.Fulu {
			data.Index = 1
		}
		data.Target.Root, refusal = store.CheckpointRoot(head.Root, epoch)
	}); err != nil || refusal != nil {
		return nil, errors.Join(err, refusal)
	}
	// The start of an epoch may change what is justified.
	s, err := c.stateAt(ctx, data.BeaconBlockRoot, max(headSlot, transition.ComputeStartSlotAtEpoch(c.Config, epoch)))
	if err != nil {
		return nil, err
	}
	data.Source, _ = s.Checkpoints()
	return data, nil
}

// PayloadAttestationData returns what the payload timeliness committee of a slot signs, or nil if the
// slot has no block.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/validator.md#constructing-the-payloadattestationmessage
func (c *Chain) PayloadAttestationData(ctx context.Context, slot types.Slot) (*izar.PayloadAttestationData, error) {
	if current := c.CurrentSlot(); slot != current {
		return nil, fmt.Errorf("%w: slot %d at slot %d", ErrNoDuty, slot, current)
	}
	if c.forkOf(slot) == types.Fulu {
		return nil, fmt.Errorf("%w: slot %d is of Fulu, in which nobody votes on payloads", ErrNoDuty, slot)
	}
	var data *izar.PayloadAttestationData
	var refusal error
	if err := c.Do(ctx, func(*validate.Checker) {
		store := c.Importer.ForkChoice()
		root := store.Head().Root
		if at, _ := store.Slot(root); at != slot {
			return
		}
		if store.Optimistic(forkchoice.Node{Root: root, Status: forkchoice.Empty}) {
			refusal = ErrOptimistic
			return
		}
		var s *versioned.State
		if s, refusal = c.Importer.State(root); refusal != nil {
			return
		}
		data = &izar.PayloadAttestationData{
			BeaconBlockRoot: root, Slot: slot, PayloadPresent: c.timely[root],
			BlobDataAvailable: len(s.LatestBid().BlobKZGCommitments) == 0 || len(c.lacks(slot, root)) == 0,
		}
	}); err != nil || refusal != nil {
		return nil, errors.Join(err, refusal)
	}
	return data, nil
}

// Aggregate returns the aggregate of the votes that a committee of a slot sent for the data with a root, or nil if
// there are none, or they are of a chain with other committees than the head's. It is of a slot from before Izar.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/electra/validator.md#construct-aggregate
func (c *Chain) Aggregate(ctx context.Context, slot types.Slot, root types.Root, index types.CommitteeIndex) (*hezetypes.Attestation, error) {
	var data *izar.AttestationData
	var votes []*hezetypes.SingleAttestation
	var poolErr error
	if err := c.Do(ctx, func(*validate.Checker) {
		data, votes, poolErr = c.blsPool.VotesFor(slot, root)
		if data != nil && !c.fits(c.Importer.ForkChoice().Head().Root)(data) {
			data = nil
		}
	}); err != nil {
		return nil, err
	}
	if poolErr != nil || data == nil {
		return nil, poolErr
	}
	_, s, err := c.DutyState(ctx, data.Target.Epoch)
	if err != nil {
		return nil, err
	}
	committees, err := c.Importer.Rules().Committees(s, slot)
	if err != nil {
		return nil, err
	}
	return heze.Aggregate(c.Config, data, committees, index, votes)
}

// SyncState returns a state of the head's chain that has the sync committee which signs in an epoch, or nil if it is an
// epoch of Izar, which has none.
func (c *Chain) SyncState(ctx context.Context, epoch types.Epoch) (*hezetypes.BeaconState, error) {
	if c.Config.ForkAt(epoch) == types.Izar {
		return nil, nil
	}
	current := transition.ComputeEpochAtSlot(c.Config, c.CurrentSlot())
	_, s, err := c.DutyState(ctx, current)
	if err != nil {
		return nil, err
	}
	// The state may be of the epoch before, and the committee of a period stays the same.
	period := types.Epoch(c.Config.EpochsPerSyncCommitteePeriod)
	old := s.AsHeze()
	if old == nil {
		return nil, fmt.Errorf("%w: epoch %d is from before Izar", ErrNoDuty, epoch)
	}
	if have := transition.ComputeEpochAtSlot(c.Config, old.Slot) / period; epoch/period != have && epoch/period != have+1 {
		return nil, fmt.Errorf("%w: epoch %d at epoch %d", ErrNoDuty, epoch, current)
	}
	return old, nil
}

// Contribution returns the aggregate of the messages for a block that a part of the sync committee sent in a slot, or
// nil if there are none.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/altair/validator.md#construct-sync-committee-contribution
func (c *Chain) Contribution(ctx context.Context, slot types.Slot, part uint64, block types.Root) (*hezetypes.SyncCommitteeContribution, error) {
	var messages []*hezetypes.SyncCommitteeMessage
	if err := c.Do(ctx, func(*validate.Checker) { messages = c.blsPool.SyncMessages(slot) }); err != nil {
		return nil, err
	}
	if len(messages) == 0 || part >= heze.SyncCommitteeSubnetCount {
		return nil, nil
	}
	s, err := c.SyncState(ctx, transition.ComputeEpochAtSlot(c.Config, slot+1))
	if err != nil || s == nil {
		return nil, err
	}
	return heze.Contribute(c.Config, s, slot, block, part, messages)
}
