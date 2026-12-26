package validate

import (
	"errors"
	"fmt"
	"slices"

	"github.com/geanlabs/gean/internal/forkchoice"
	"github.com/geanlabs/gean/internal/transition/heze"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	hezetypes "github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// Attestation checks a message of a beacon_attestation topic.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/p2p-interface.md#modified-beacon_attestation_subnet_id
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/p2p-interface.md#modified-beacon_attestation_subnet_id
func (c *Checker) Attestation(attestation *versioned.SingleAttestation, subnet, nowMs uint64) (*Pending, error) {
	data, index, attester := attestation.Data(), attestation.Committee(), attestation.Attester()
	key := epochVote{data.Target.Epoch, attester}
	if c.attestations[key] {
		return nil, ErrSeen
	}
	s, committees, err := c.committeesOf(data, attestation.Izar != nil, nowMs)
	if err != nil {
		return nil, err
	}
	perSlot := uint64(len(committees))
	if uint64(index) >= perSlot {
		return nil, reject("committee %d of %d", index, perSlot)
	}
	subnets := uint64(AttestationSubnetCount)
	if attestation.Izar != nil {
		subnets = c.config.AttestationSubnetCountIzar
	}
	if want := SubnetOf(c.config, perSlot, data.Slot, index, subnets); subnet != want {
		return nil, reject("attestation of subnet %d on subnet %d", want, subnet)
	}
	if !slices.Contains(committees[index], attester) {
		return nil, reject("validator %d is not in committee %d of slot %d", attester, index, data.Slot)
	}
	if err := c.checkVotedBlock(data); err != nil {
		return nil, err
	}
	return &Pending{
		Verify: func() error {
			if attestation.BLS != nil {
				return heze.VerifyIndexedAttestation(c.config, s.AsHeze(), &hezetypes.IndexedAttestation{
					AttestingIndices: []types.ValidatorIndex{attester}, Data: *data, Signature: attestation.BLS.Signature,
				}, c.verify.BLS)
			}
			return transition.VerifyAttestationSignatures(c.config, s.Izar, &izar.IndexedAttestation{
				AttestingIndices: []types.ValidatorIndex{attester}, Data: *data,
				Signature: []izar.XMSSSignature{attestation.Izar.Signature},
			}, c.verify.XMSS)
		},
		Accept: func() error { return mark(c.attestations, key) },
	}, nil
}

// AttestationSubnetCount is how many subnets attestations had before Izar.
const AttestationSubnetCount = 64

// SubnetOf returns the subnet of a committee, given how many a slot has.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/validator.md#broadcast-attestation
func SubnetOf(c *types.Config, perSlot uint64, slot types.Slot, index types.CommitteeIndex, subnets uint64) uint64 {
	return (perSlot*(uint64(slot)%c.SlotsPerEpoch) + uint64(index)) % subnets
}

// Subnets returns the subnets that a validator of this node sends a message to, which is a vote or a sync committee's
// message from before Izar.
func (c *Checker) Subnets(message any, nowMs uint64) ([]uint64, error) {
	switch m := message.(type) {
	case *hezetypes.SingleAttestation:
		_, committees, err := c.committeesOf(&m.Data, false, nowMs)
		if err != nil {
			return nil, err
		}
		return []uint64{SubnetOf(c.config, uint64(len(committees)), m.Data.Slot, m.CommitteeIndex, AttestationSubnetCount)}, nil
	case *hezetypes.SyncCommitteeMessage:
		return c.syncSubnets(m, nowMs)
	}
	return nil, fmt.Errorf("%T has no subnets to find", message)
}

// committeesOf makes the checks of a vote that need no committee. It returns the committees of the vote's slot, and a
// state that has them and the keys of their members.
func (c *Checker) committeesOf(data *izar.AttestationData, ofIzar bool, nowMs uint64) (*versioned.State, [][]types.ValidatorIndex, error) {
	if data.Index > 1 {
		return nil, nil, reject("attestation index %d", data.Index)
	}
	epoch := transition.ComputeEpochAtSlot(c.config, data.Slot)
	if data.Index != 0 && c.config.ForkAt(epoch) < types.Gloas {
		return nil, nil, reject("attestation index %d in Fulu", data.Index)
	}
	if err := c.checkBlock(data.BeaconBlockRoot); err != nil {
		return nil, nil, err
	}
	switch {
	case !c.hasStarted(data.Slot, nowMs):
		return nil, nil, fmt.Errorf("attestation of future slot %d", data.Slot)
	case !c.within(transition.ComputeStartSlotAtEpoch(c.config, epoch), 2*c.config.SlotsPerEpoch, nowMs):
		return nil, nil, fmt.Errorf("attestation of epoch %d is old", epoch)
	case data.Target.Epoch != epoch:
		return nil, nil, reject("attestation of slot %d has target epoch %d", data.Slot, data.Target.Epoch)
	case ofIzar && c.config.ForkAt(epoch) != types.Izar:
		// The topics of Izar are joined before it starts.
		return nil, nil, fmt.Errorf("attestation of slot %d is from before Izar", data.Slot)
	case !ofIzar && c.config.ForkAt(epoch) == types.Izar:
		return nil, nil, reject("attestation of slot %d is of another fork", data.Slot)
	}
	s, err := c.committeeState(epoch)
	if err != nil {
		return nil, nil, err
	}
	committees, err := c.slotCommittees(s, data.Slot)
	return s, committees, err
}

// checkVotedBlock checks what a vote is for.
func (c *Checker) checkVotedBlock(data *izar.AttestationData) error {
	root, err := c.chain.ForkChoice().CheckpointRoot(data.BeaconBlockRoot, data.Target.Epoch)
	if err != nil {
		return err
	}
	if root != data.Target.Root {
		return reject("attestation target is not on the chain of its block")
	}
	if !c.onFinalized(data.BeaconBlockRoot) {
		return errors.New("attested block does not descend from the finalized block")
	}
	return c.checkAttestedPayload(data)
}

// slotCommittees returns the committees of a slot. The attestations of one come together, so it keeps
// the last answer.
func (c *Checker) slotCommittees(s *versioned.State, slot types.Slot) ([][]types.ValidatorIndex, error) {
	if last := &c.committees; last.state != s || last.slot != slot {
		members, err := c.rules.Committees(s, slot)
		if err != nil {
			return nil, err
		}
		*last = slotCommittees{s, slot, members}
	}
	return c.committees.members, nil
}

// committeeState returns a state of the head's chain that has the committees of epoch. They are settled
// when the epoch before it starts, so the head's own state mostly does. It has to be of the epoch's fork, or of one after
// it with the same keys.
func (c *Checker) committeeState(epoch types.Epoch) (*versioned.State, error) {
	head := c.chain.ForkChoice().Head().Root
	s, err := c.chain.State(head)
	if err != nil {
		return nil, err
	}
	fork, at := c.config.ForkAt(epoch), transition.ComputeEpochAtSlot(c.config, s.Slot())
	switch {
	case epoch+1 < at:
		return nil, fmt.Errorf("attestation of epoch %d is older than the head's previous epoch", epoch)
	case s.Izar != nil && fork != types.Izar:
		return nil, fmt.Errorf("attestation of epoch %d is from before Izar", epoch)
	case epoch <= at || epoch == at+1 && s.Fork() == fork:
		return s, nil
	}
	return c.chain.EpochState(head, epoch)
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
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/p2p-interface.md#new-payload_attestation_message
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/p2p-interface.md#modified-payload_attestation_message
func (c *Checker) PayloadAttestationMessage(message *versioned.PayloadAttestationMessage, nowMs uint64) (*Pending, error) {
	data, validator := message.Data(), message.Validator()
	key := slotVote{data.Slot, validator}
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
	if committee, _ := c.rules.PTC(s, data.Slot); !slices.Contains(committee, validator) {
		return nil, reject("validator %d is not in the payload timeliness committee", validator)
	}
	return &Pending{
		Verify: func() error { return c.rules.VerifyPayloadVote(s, message, c.verify) },
		Accept: func() error { return mark(c.payloadAttestations, key) },
	}, nil
}
