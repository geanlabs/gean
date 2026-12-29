package chain

import (
	"errors"
	"slices"
	"testing"

	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/transition/heze"
	"github.com/geanlabs/gean/internal/transition/rules"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	hezetypes "github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
)

// blsNode is a node whose validators do all of their duties.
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
		reveal.BLS = n.keys.RevealOf(proposer, epoch)
	}
	p, err := n.produceFrom(slot, reveal, BidTerms{Boost: 100})
	if err != nil {
		n.t.Fatalf("slot %d: %v", slot, err)
	}
	n.keys.SignBlock(p.Block, p.Envelope)
	if err := n.publish(p); err != nil {
		n.t.Fatalf("slot %d: %v", slot, err)
	}
	if uint64(slot)%n.Config.SlotsPerEpoch == 0 {
		n.checkPrepared(slot, p.Block)
	}
	return p
}

// checkPrepared checks that the first block of an epoch was made on a prepared state, and is valid on its parent's too.
func (n *blsNode) checkPrepared(slot types.Slot, block *versioned.Block) {
	n.t.Helper()
	parent := block.Header().ParentRoot
	var before *versioned.State
	if err := n.Do(n.t.Context(), func(*validate.Checker) {
		before = n.Importer.RecentState(parent)
		if n.Importer.Prepared(parent, slot) == nil {
			n.t.Errorf("slot %d: the epoch was not prepared", slot)
		}
	}); err != nil {
		n.t.Fatal(err)
	}
	if _, err := rules.New(n.Config).Apply(before, block, rules.Trusting); err != nil {
		n.t.Errorf("slot %d: on the parent's state: %v", slot, err)
	}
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
	if n.Config.ForkAt(epoch) == types.Fulu {
		if !errors.Is(err, ErrNoDuty) || data.Index != 0 {
			n.t.Errorf("slot %d: a payload vote %v, %v, and index %d", slot, payload, err, data.Index)
		}
	} else if err != nil || payload == nil {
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
		signed := &hezetypes.SignedAggregateAndProof{Message: hezetypes.AggregateAndProof{Aggregate: *aggregate}}
		if n.Config.ForkAt(epoch) == types.Fulu {
			messages = append(messages, fulu.NewSignedAggregateAndProof(signed))
		} else {
			messages = append(messages, signed)
		}
		for _, vote := range votes[half:] {
			messages = append(messages, vote)
		}
	}
	var members []types.ValidatorIndex
	if n.Config.ForkAt(epoch) != types.Fulu {
		members, _ = heze.PTC(n.Config, s, slot)
	}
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

// confirmedIn returns the block that is confirmed in a slot, once the chain has done what is due at the slot's start.
func (n *blsNode) confirmedIn(slot types.Slot) (confirmed types.Root, err error) {
	for ran := false; !ran && err == nil; {
		err = n.Do(n.t.Context(), func(*validate.Checker) {
			ran, confirmed = n.Importer.FastConfirmation().RanIn(slot), n.Importer.FastConfirmation().Confirmed
		})
	}
	return confirmed, err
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
			checkOperations(t, slot, p.Block, voters, 1)
		}
		n.attest(slot)
		n.nextSlot()
		// As Izar starts, the state that was justified two epochs before had no keys yet, so that much takes some slots.
		if slot >= 5*perEpoch+2 {
			if confirmed, err := n.confirmedIn(slot + 1); err != nil || confirmed != p.Root {
				t.Errorf("slot %d: confirmed %x, %v, want the last block %x", slot+1, confirmed, err, p.Root)
			}
		}
	}
	if got := n.Summary().Finalized.Epoch; got < 4 {
		t.Errorf("epoch %d is finalized", got)
	}
}

// checkOperations checks that a block has all that the validators did in the slot before.
func checkOperations(t *testing.T, slot types.Slot, block *versioned.Block, voters, payloadVotes int) {
	t.Helper()
	var body *hezetypes.BeaconBlockBody
	switch {
	case block.Fulu != nil:
		body = &block.Fulu.Message.Heze().Body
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
	if len(body.PayloadAttestations) != payloadVotes {
		t.Errorf("slot %d: %d payload attestations, want %d", slot, len(body.PayloadAttestations), payloadVotes)
	}
	for _, b := range body.SyncAggregate.SyncCommitteeBits {
		if b != 0xff {
			t.Errorf("slot %d: sync committee bits %x", slot, body.SyncAggregate.SyncCommitteeBits)
			break
		}
	}
}

// The validators of one node take a chain from Fulu to Gloas, with blobs and withdrawals.
func TestProduceFromFulu(t *testing.T) {
	const gloasEpoch = 2
	f := testchain.NewFulu(t, gloasEpoch)
	engine := testchain.NewEngine(f.Config)
	engine.SetBlobs(1)
	n := &blsNode{newNodeOn(t, f.Config, f.Genesis, f.State, 1, engine, testchain.AnySignature), f.BLS, engine}
	recipient := types.ExecutionAddress{7}
	for i := range testchain.Validators {
		n.Prefer(map[types.ValidatorIndex]PayloadPreference{types.ValidatorIndex(i): {FeeRecipient: recipient}}) //nolint:gosec // It is an index.
	}
	perEpoch := types.Slot(n.Config.SlotsPerEpoch)
	voters := testchain.Validators / int(perEpoch)
	var parentHash types.Hash32
	for slot := types.Slot(1); slot <= 5*perEpoch; slot++ {
		inFulu := slot < gloasEpoch*perEpoch
		// Until the slot has a block, its votes are for the one before, and say in Gloas that its payload is there.
		if data, err := n.AttestationData(t.Context(), slot); err != nil || (data.Index == 0) != (inFulu || slot == 1) {
			t.Errorf("slot %d: a vote %+v without a block, %v", slot, data, err)
		}
		p := n.propose(slot)
		if (p.Block.Fulu != nil) != inFulu || (p.Envelope == nil) != inFulu {
			t.Fatalf("slot %d: block of %s, envelope %v", slot, p.Block.Fork(), p.Envelope)
		}
		if head := n.Status().HeadRoot; head != p.Root {
			t.Fatalf("slot %d: head %x, want the new block %x", slot, head, p.Root)
		}
		var payload *izar.ExecutionPayload
		if inFulu {
			payload = &p.Block.Fulu.Message.NewPayloadRequest(nil).ExecutionPayload
			if got := p.Block.Fulu.Message.Body.BlobKZGCommitments; len(got) != 1 {
				t.Errorf("slot %d: %d commitments", slot, len(got))
			}
		} else {
			payload = &p.Envelope.Message().Payload
		}
		if slot > 1 && payload.ParentHash != parentHash || payload.FeeRecipient != recipient {
			t.Errorf("slot %d: payload on %x for %x, want on %x", slot, payload.ParentHash, payload.FeeRecipient, parentHash)
		}
		parentHash = payload.BlockHash
		// What validators earn is withdrawn, also in the first payload of Gloas.
		if len(payload.Withdrawals) == 0 && (slot == gloasEpoch*perEpoch || slot == gloasEpoch*perEpoch-1) {
			t.Errorf("slot %d: no withdrawals", slot)
		}
		if slot > 1 {
			payloadVotes := 1
			if slot <= gloasEpoch*perEpoch {
				payloadVotes = 0
			}
			checkOperations(t, slot, p.Block, voters, payloadVotes)
		}
		n.attest(slot)
		n.nextSlot()
	}
	if got := n.Summary().Finalized.Epoch; got < 3 {
		t.Errorf("epoch %d is finalized", got)
	}
}
