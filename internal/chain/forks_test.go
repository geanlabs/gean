package chain

import (
	"encoding/binary"
	"slices"
	"testing"

	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/transition/heze"
	"github.com/geanlabs/gean/internal/types"
	hezetypes "github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
)

// blsNode is a node whose validators do all of their duties, from Gloas on.
type blsNode struct {
	*testNode
	keys   *testchain.BLS
	engine *testchain.Engine
}

func newBLSNode(t *testing.T, hezeEpoch, izarEpoch types.Epoch) *blsNode {
	t.Helper()
	keys := testchain.NewBLS(t, hezeEpoch, izarEpoch)
	engine := testchain.NewEngine(keys.Config)
	return &blsNode{newNodeOn(t, keys.Config, keys.Genesis, keys.State, 1, engine, testchain.AnySignature), keys, engine}
}

func (n *blsNode) epoch(slot types.Slot) types.Epoch {
	return types.Epoch(uint64(slot) / n.Config.SlotsPerEpoch)
}

func (n *blsNode) propose(slot types.Slot) *Produced {
	n.t.Helper()
	epoch := n.epoch(slot)
	_, s, err := n.DutyState(n.t.Context(), epoch)
	if err != nil {
		n.t.Fatal(err)
	}
	var reveal Reveal
	if n.Config.ForkAt(epoch) == types.Izar {
		reveal.Izar = n.keys.Reveal(slot)
	} else {
		proposer, ok := n.Importer.Rules().ProposerAt(s, slot)
		if !ok {
			n.t.Fatalf("no proposer for slot %d", slot)
		}
		reveal.BLS = n.keys.Sign(proposer, epochRoot(epoch), [4]byte{2}, epoch)
	}
	p, err := n.produceFrom(slot, reveal, BidTerms{Boost: 100})
	if err != nil {
		n.t.Fatalf("slot %d: %v", slot, err)
	}
	proposer := p.Block.Header().ProposerIndex
	sign := func(root types.Root, domain [4]byte) types.BLSSignature {
		return n.keys.Sign(proposer, root, domain, epoch)
	}
	hash := func(object any) types.Root {
		root, err := n.Config.SSZ().HashTreeRoot(object)
		if err != nil {
			n.t.Fatal(err)
		}
		return root
	}
	switch {
	case p.Block.Gloas != nil:
		p.Block.Gloas.Signature = sign(p.Root, [4]byte{0})
		p.Envelope.Gloas.Signature = sign(hash(&p.Envelope.Gloas.Message), [4]byte{0x0b})
	case p.Block.Heze != nil:
		p.Block.Heze.Signature = sign(p.Root, [4]byte{0})
		p.Envelope.Heze.Signature = sign(hash(&p.Envelope.Heze.Message), [4]byte{0x0b})
	}
	if err := n.publish(p); err != nil {
		n.t.Fatalf("slot %d: %v", slot, err)
	}
	return p
}

// epochRoot is the root of an epoch as a number.
func epochRoot(epoch types.Epoch) (root types.Root) {
	binary.LittleEndian.PutUint64(root[:], uint64(epoch))
	return root
}

// attest sends the votes of everyone who has one in a slot.
func (n *blsNode) attest(slot types.Slot) {
	n.t.Helper()
	epoch := n.epoch(slot)
	data, err := n.AttestationData(n.t.Context(), slot)
	if err != nil {
		n.t.Fatal(err)
	}
	payload, err := n.PayloadAttestationData(n.t.Context(), slot)
	if err != nil || payload == nil {
		n.t.Fatalf("slot %d: payload vote %v, %v", slot, payload, err)
	}
	_, s, err := n.DutyState(n.t.Context(), epoch)
	if err != nil {
		n.t.Fatal(err)
	}
	committees, err := n.Importer.Rules().Committees(s, slot)
	if err != nil {
		n.t.Fatal(err)
	}
	var messages []any
	if s.Izar != nil {
		for i, committee := range committees {
			for _, attester := range committee {
				messages = append(messages, &izar.SingleAttestation{
					CommitteeIndex: types.CommitteeIndex(i), AttesterIndex: attester, Data: *data, //nolint:gosec // It is an index.
				})
			}
		}
	} else {
		messages = n.blsMessages(s.AsHeze(), data, payload, committees)
	}
	if err := n.Do(n.t.Context(), func(*validate.Checker) {
		for _, message := range messages {
			n.Receive("", message)
		}
	}); err != nil {
		n.t.Fatal(err)
	}
}

// blsMessages returns what the validators send in a slot. The votes of half a committee, and the messages of one part of
// the sync committee, come only as an aggregate.
func (n *blsNode) blsMessages(s *hezetypes.BeaconState, data *izar.AttestationData, payload *izar.PayloadAttestationData,
	committees [][]types.ValidatorIndex) (messages []any) {
	n.t.Helper()
	slot, block, epoch := data.Slot, data.BeaconBlockRoot, n.epoch(data.Slot)
	for i, committee := range committees {
		index := types.CommitteeIndex(i) //nolint:gosec // It is an index.
		var votes []*hezetypes.SingleAttestation
		for _, attester := range committee {
			votes = append(votes, &hezetypes.SingleAttestation{
				CommitteeIndex: index, AttesterIndex: attester, Data: *data, Signature: n.keys.Sign(attester, data, [4]byte{1}, epoch),
			})
		}
		half := len(votes) / 2
		aggregate, err := heze.Aggregate(n.Config, data, committees, index, votes[:half])
		if err != nil {
			n.t.Fatal(err)
		}
		messages = append(messages, &hezetypes.SignedAggregateAndProof{Message: hezetypes.AggregateAndProof{Aggregate: *aggregate}})
		for _, vote := range votes[half:] {
			messages = append(messages, vote)
		}
	}
	members, _ := heze.PTC(n.Config, s, slot)
	for _, member := range members {
		messages = append(messages, &hezetypes.PayloadAttestationMessage{
			ValidatorIndex: member, Data: *payload, Signature: n.keys.Sign(member, payload, [4]byte{0x0c}, epoch),
		})
	}
	for part := range uint64(heze.SyncCommitteeSubnetCount) {
		var signed []*hezetypes.SyncCommitteeMessage
		for _, key := range heze.SyncSubcommittee(n.Config, s, slot, part) {
			member := types.ValidatorIndex(slices.IndexFunc(s.Validators, func(v hezetypes.Validator) bool { return v.Pubkey == key })) //nolint:gosec // It is an index.
			signed = append(signed, &hezetypes.SyncCommitteeMessage{
				Slot: slot, BeaconBlockRoot: block, ValidatorIndex: member, Signature: n.keys.Sign(member, block, [4]byte{7}, epoch),
			})
		}
		if part > 0 {
			for _, message := range signed {
				messages = append(messages, message)
			}
			continue
		}
		contribution, err := heze.Contribute(n.Config, s, slot, block, part, signed)
		if err != nil {
			n.t.Fatal(err)
		}
		messages = append(messages, &hezetypes.SignedContributionAndProof{Message: hezetypes.ContributionAndProof{Contribution: *contribution}})
	}
	return messages
}

// The validators of one node take a chain from Gloas to Izar.
func TestProduceAcrossForks(t *testing.T) {
	n := newBLSNode(t, 1, 5)
	perEpoch := types.Slot(n.Config.SlotsPerEpoch)
	voters := testchain.Validators / int(perEpoch)
	for slot := types.Slot(1); slot <= 6*perEpoch; slot++ {
		if slot == perEpoch {
			n.engine.SetRequests(izar.ExecutionRequests{ValidatorPQRegistrations: n.keys.Registrations()})
		}
		p := n.propose(slot)
		if want := n.Config.ForkAt(n.epoch(slot)); p.Block.Fork() != want || p.Envelope.Fork() != want {
			t.Fatalf("slot %d: block of %s with an envelope of %s, want %s", slot, p.Block.Fork(), p.Envelope.Fork(), want)
		}
		if head := n.Status().HeadRoot; head != p.Root {
			t.Fatalf("slot %d: head %x, want the new block %x", slot, head, p.Root)
		}
		if slot > 1 {
			checkOperations(t, slot, p.Block, voters)
		}
		n.attest(slot)
		n.nextSlot()
		// As Izar starts, the state that was justified two epochs before had no keys yet, so that much takes some slots.
		if slot >= 5*perEpoch+2 {
			confirmed := types.Root{}
			if err := n.Do(t.Context(), func(*validate.Checker) { confirmed = n.Importer.FastConfirmation().Confirmed }); err != nil || confirmed != p.Root {
				t.Errorf("slot %d: confirmed %x, %v, want the last block %x", slot+1, confirmed, err, p.Root)
			}
		}
	}
	if got := n.Summary().Finalized.Epoch; got < 4 {
		t.Errorf("epoch %d is finalized", got)
	}
}

// checkOperations checks that a block has all that the validators did in the slot before.
func checkOperations(t *testing.T, slot types.Slot, block *versioned.Block, voters int) {
	t.Helper()
	var body *hezetypes.BeaconBlockBody
	switch {
	case block.Gloas != nil:
		body = &block.Gloas.Message.Heze().Body
	case block.Heze != nil:
		body = &block.Heze.Message.Body
	default:
		return
	}
	if a := body.Attestations; len(a) != 1 || a[0].Data.Slot != slot-1 || transition.BitlistCount(a[0].AggregationBits) != voters {
		t.Errorf("slot %d: %d attestations, want one of %d voters", slot, len(a), voters)
	}
	if len(body.PayloadAttestations) != 1 {
		t.Errorf("slot %d: %d payload attestations, want one", slot, len(body.PayloadAttestations))
	}
	for _, b := range body.SyncAggregate.SyncCommitteeBits {
		if b != 0xff {
			t.Errorf("slot %d: sync committee bits %x", slot, body.SyncAggregate.SyncCommitteeBits)
			break
		}
	}
}
