package chain

import (
	"context"
	"errors"
	"fmt"

	"github.com/geanlabs/gean/internal/forkchoice"
	"github.com/geanlabs/gean/internal/p2p/validate"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// ErrNoDuty is of a slot or epoch that there is nothing to sign for.
var ErrNoDuty = errors.New("no duty")

// DutyState returns the head, and a state of its chain that has the proposers and committees of an epoch,
// which may be the last, the current or the next one.
func (c *Chain) DutyState(ctx context.Context, epoch types.Epoch) (types.Root, *izar.BeaconState, error) {
	head := c.Summary()
	at := transition.ComputeEpochAtSlot(c.Config, head.HeadSlot)
	if current := transition.ComputeEpochAtSlot(c.Config, c.CurrentSlot()); epoch+1 < at || epoch > current+1 {
		return types.Root{}, nil, fmt.Errorf("%w: epoch %d at epoch %d", ErrNoDuty, epoch, current)
	}
	slot := head.HeadSlot
	if epoch > at+1 {
		slot = transition.ComputeStartSlotAtEpoch(c.Config, epoch-1)
	}
	s, err := versioned.IzarState(c.stateAt(ctx, head.Head, slot))
	return head.Head, s, err
}

// AttestationData returns what the attesters of a slot sign.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/validator.md#attestation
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
		if headSlot < slot && head.Status == forkchoice.Full {
			data.Index = 1
		}
		data.Target.Root, refusal = store.CheckpointRoot(head.Root, epoch)
	}); err != nil || refusal != nil {
		return nil, errors.Join(err, refusal)
	}
	// The start of an epoch may change what is justified.
	s, err := versioned.IzarState(c.stateAt(ctx, data.BeaconBlockRoot, max(headSlot, transition.ComputeStartSlotAtEpoch(c.Config, epoch))))
	if err != nil {
		return nil, err
	}
	data.Source = s.CurrentJustifiedCheckpoint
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
		var s *izar.BeaconState
		if s, refusal = versioned.IzarState(c.Importer.State(root)); refusal != nil {
			return
		}
		data = &izar.PayloadAttestationData{
			BeaconBlockRoot: root, Slot: slot, PayloadPresent: c.timely[root],
			BlobDataAvailable: len(s.LatestExecutionPayloadBid.BlobKZGCommitments) == 0 || len(c.lacks(slot, root)) == 0,
		}
	}); err != nil || refusal != nil {
		return nil, errors.Join(err, refusal)
	}
	return data, nil
}
