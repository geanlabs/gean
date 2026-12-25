package validate

import (
	"errors"
	"fmt"
	"slices"

	"github.com/geanlabs/gean/internal/forkchoice"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// Attestation checks a message of a beacon_attestation topic.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/p2p-interface.md#modified-beacon_attestation_subnet_id
func (c *Checker) Attestation(attestation *izar.SingleAttestation, subnet, nowMs uint64) (*Pending, error) {
	data := &attestation.Data
	target := data.Target
	key := epochVote{target.Epoch, attestation.AttesterIndex}
	if c.attestations[key] {
		return nil, ErrSeen
	}
	if data.Index > 1 {
		return nil, reject("attestation index %d", data.Index)
	}
	if _, err := c.block(data.BeaconBlockRoot); err != nil {
		return nil, err
	}
	epoch := transition.ComputeEpochAtSlot(c.config, data.Slot)
	switch {
	case !c.hasStarted(data.Slot, nowMs):
		return nil, fmt.Errorf("attestation of future slot %d", data.Slot)
	case !c.within(transition.ComputeStartSlotAtEpoch(c.config, epoch), 2*c.config.SlotsPerEpoch, nowMs):
		return nil, fmt.Errorf("attestation of epoch %d is old", epoch)
	case target.Epoch != epoch:
		return nil, reject("attestation of slot %d has target epoch %d", data.Slot, target.Epoch)
	}
	s, err := c.committeeState(epoch)
	if err != nil {
		return nil, err
	}
	committees, err := c.slotCommittees(s, data.Slot)
	if err != nil {
		return nil, err
	}
	index, perSlot := uint64(attestation.CommitteeIndex), uint64(len(committees))
	if index >= perSlot {
		return nil, reject("committee %d of %d", index, perSlot)
	}
	// This is the spec's compute_subnet_for_attestation.
	want := (perSlot*(uint64(data.Slot)%c.config.SlotsPerEpoch) + index) % c.config.AttestationSubnetCountIzar
	if subnet != want {
		return nil, reject("attestation of subnet %d on subnet %d", want, subnet)
	}
	if !slices.Contains(committees[index], attestation.AttesterIndex) {
		return nil, reject("validator %d is not in committee %d of slot %d", attestation.AttesterIndex, index, data.Slot)
	}
	root, err := c.chain.ForkChoice().CheckpointRoot(data.BeaconBlockRoot, epoch)
	if err != nil {
		return nil, err
	}
	if root != target.Root {
		return nil, reject("attestation target is not on the chain of its block")
	}
	if !c.onFinalized(data.BeaconBlockRoot) {
		return nil, errors.New("attested block does not descend from the finalized block")
	}
	if err := c.checkAttestedPayload(data); err != nil {
		return nil, err
	}
	return &Pending{
		Verify: func() error {
			return transition.VerifyAttestationSignatures(c.config, s, &izar.IndexedAttestation{
				AttestingIndices: []types.ValidatorIndex{attestation.AttesterIndex}, Data: *data,
				Signature: []izar.XMSSSignature{attestation.Signature},
			}, c.verify)
		},
		Accept: func() error { return mark(c.attestations, key) },
	}, nil
}

// slotCommittees returns the committees of a slot. The attestations of one come together, so it keeps
// the last answer.
func (c *Checker) slotCommittees(s *izar.BeaconState, slot types.Slot) ([][]types.ValidatorIndex, error) {
	if last := &c.committees; last.state != s || last.slot != slot {
		members, err := transition.GetBeaconCommittees(c.config, s, slot)
		if err != nil {
			return nil, err
		}
		*last = slotCommittees{s, slot, members}
	}
	return c.committees.members, nil
}

// committeeState returns a state of the head's chain that has the committees of epoch. They are settled
// when the epoch before it starts, so the head's own state mostly does.
func (c *Checker) committeeState(epoch types.Epoch) (*izar.BeaconState, error) {
	head := c.chain.ForkChoice().Head().Root
	s, err := versioned.IzarState(c.chain.State(head))
	if err != nil {
		return nil, err
	}
	switch at := transition.ComputeEpochAtSlot(c.config, s.Slot); {
	case epoch+1 < at:
		return nil, fmt.Errorf("attestation of epoch %d is older than the head's previous epoch", epoch)
	case epoch <= at+1:
		return s, nil
	}
	return versioned.IzarState(c.chain.EpochState(head, epoch))
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/p2p-interface.md#new-verify_attestation_payload_status
func (c *Checker) checkAttestedPayload(data *izar.AttestationData) error {
	store, root := c.chain.ForkChoice(), data.BeaconBlockRoot
	if data.Index == 0 {
		return nil
	}
	slot, _ := store.Slot(root)
	switch {
	case slot == data.Slot:
		return reject("attestation of a block's own slot votes on its payload")
	case store.PayloadInvalid(root):
		return reject("attested payload is invalid")
	case !store.PayloadVerified(root):
		return &Missing{Block: root, Payload: true}
	case store.Optimistic(forkchoice.Node{Root: root, Status: forkchoice.Full}):
		return errors.New("attested payload is optimistic")
	}
	return nil
}

// PayloadAttestationMessage checks a message of the payload_attestation_message topic.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/p2p-interface.md#modified-payload_attestation_message
func (c *Checker) PayloadAttestationMessage(message *izar.PayloadAttestationMessage, nowMs uint64) (*Pending, error) {
	data := &message.Data
	key := slotVote{data.Slot, message.ValidatorIndex}
	if c.payloadAttestations[key] {
		return nil, ErrSeen
	}
	if !c.within(data.Slot, 1, nowMs) {
		return nil, fmt.Errorf("payload attestation of slot %d is not of the current one", data.Slot)
	}
	// The block is of the slot, so its state has the committee that the head's would have.
	s, err := c.block(data.BeaconBlockRoot)
	if err != nil {
		return nil, err
	}
	if slot, _ := c.chain.ForkChoice().Slot(data.BeaconBlockRoot); slot != data.Slot {
		return nil, fmt.Errorf("payload attestation of slot %d for a block of slot %d", data.Slot, slot)
	}
	if len(transition.PTCSeats(c.config, s, message.ValidatorIndex)) == 0 {
		return nil, reject("validator %d is not in the payload timeliness committee", message.ValidatorIndex)
	}
	return &Pending{
		Verify: func() error { return transition.VerifyPayloadAttestationMessage(c.config, s, message, c.verify) },
		Accept: func() error { return mark(c.payloadAttestations, key) },
	}, nil
}
