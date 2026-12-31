package pool

import (
	"testing"

	"github.com/geanlabs/gean/internal/state"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/testing/testchain"
)

// at returns the state in which a block of slot on parent and its payload finds its operations.
func at(t *testing.T, c *testchain.Chain, parent *testchain.Block, slot types.Slot) *izar.BeaconState {
	t.Helper()
	s := state.Copy(parent.State)
	if err := transition.ProcessSlots(c.Config, state.NewHasher(c.Config), s, slot); err != nil {
		t.Fatal(err)
	}
	block := &izar.BeaconBlock{Slot: slot}
	block.Body.SignedExecutionPayloadBid.Message.ParentBlockHash = s.LatestExecutionPayloadBid.BlockHash
	if err := transition.ProcessParentExecutionPayload(c.Config, s, block); err != nil {
		t.Fatal(err)
	}
	return s
}

// pack has a block take the pool's operations, checks that it may, and returns them. It changes s.
func pack(t *testing.T, c *types.Config, s *izar.BeaconState, p *Pool) *izar.BeaconBlockBody {
	t.Helper()
	body := &izar.BeaconBlockBody{}
	packed, err := transition.Pack(c, s, body, p.Operations(anyData))
	if err != nil {
		t.Fatal(err)
	}
	if got := packed.Selected.Core + packed.Selected.Orbit; got != uint64(signatures(body)) || got > packed.Limit ||
		packed.Selected.Core > packed.Eligible.Core || packed.Selected.Orbit > packed.Eligible.Orbit {
		t.Errorf("%+v for a body with %d votes", packed, signatures(body))
	}
	if err := transition.CheckSignatureCounts(c, body); err != nil {
		t.Error(err)
	}
	for i := range body.ProposerSlashings {
		if _, err := transition.ProcessProposerSlashing(c, s, &body.ProposerSlashings[i], testchain.AnySignature); err != nil {
			t.Error(err)
		}
	}
	for i := range body.AttesterSlashings {
		if _, err := transition.ProcessAttesterSlashing(c, s, &body.AttesterSlashings[i], testchain.AnySignature); err != nil {
			t.Error(err)
		}
	}
	for i := range body.Attestations {
		if _, err := transition.ProcessAttestation(c, s, &body.Attestations[i], s.LatestBlockHeader.Slot, testchain.AnySignature); err != nil {
			t.Error(err)
		}
	}
	return body
}

func signatures(body *izar.BeaconBlockBody) (count int) {
	for i := range body.Attestations {
		count += len(body.Attestations[i].Signature)
	}
	return count
}

func anyData(*izar.AttestationData) bool { return true }

func TestPackAttestations(t *testing.T) {
	c := testchain.New(t)
	blocks := c.Extend(c.Genesis, 3)
	parent := blocks[2]
	p := New(c.Config)
	add := func(votes []*izar.SingleAttestation, change func(*izar.SingleAttestation)) (count int) {
		for _, vote := range votes {
			if change != nil {
				change(vote)
			}
			// Each signature says whose it is.
			vote.Signature[0] = byte(vote.AttesterIndex) + 1
			p.AddAttestation(vote)
		}
		return len(votes)
	}
	// The chain has the votes of slot 2. Those of slot 3 are new, and so are the late ones of slot 4 after
	// it, which come first.
	add(c.SingleVotes(blocks[1], 2), nil)
	newest := add(c.SingleVotes(parent, 4), func(vote *izar.SingleAttestation) { vote.Data.Index = 1 })
	older := add(c.SingleVotes(parent, 3), nil)
	// These cannot be in the block.
	add(c.SingleVotes(parent, 5), nil)
	add(c.SingleVotes(parent, 3), func(vote *izar.SingleAttestation) { vote.Data.Source.Root = types.Root{1} })
	add(c.SingleVotes(parent, 3), func(vote *izar.SingleAttestation) { vote.Data.Index = 1 })

	s := at(t, c, parent, 5)
	body := pack(t, c.Config, s, p)
	if len(body.Attestations) != 2 || body.Attestations[0].Data.Slot != 4 || body.Attestations[1].Data.Slot != 3 {
		t.Fatalf("%d attestations, want those of slot 4 and then of slot 3", len(body.Attestations))
	}
	if got := signatures(body); got != newest+older {
		t.Errorf("%d votes, want %d", got, newest+older)
	}
	for i := range body.Attestations {
		attesters, err := transition.GetAttestingIndices(c.Config, s, &body.Attestations[i])
		if err != nil {
			t.Fatal(err)
		}
		for j, attester := range attesters {
			if got := body.Attestations[i].Signature[j][0]; got != byte(attester)+1 {
				t.Errorf("signature %d is of attester %d, want %d", j, got-1, attester)
			}
		}
	}
	if again := pack(t, c.Config, s, p); len(again.Attestations) != 0 {
		t.Errorf("%d attestations that bring nothing", len(again.Attestations))
	}

	c.Config.MaxAttestationSignaturesPerBlock = uint64(newest) + 1
	if body := pack(t, c.Config, at(t, c, parent, 5), p); signatures(body) != newest+1 {
		t.Errorf("%d votes, want the limit of %d", signatures(body), newest+1)
	}
	// Votes past the limit are not looked at, not even to count them.
	packed, err := transition.Pack(c.Config, at(t, c, parent, 5), &izar.BeaconBlockBody{}, p.Operations(anyData))
	if eligible := packed.Eligible.Core + packed.Eligible.Orbit; err != nil || !packed.Cut || eligible != packed.Limit {
		t.Errorf("%+v, %v, want as many eligible votes as fit and the rest cut", packed, err)
	}
	c.Config.MaxAttestationsIzar = 1
	if body := pack(t, c.Config, at(t, c, parent, 5), p); len(body.Attestations) != 1 || signatures(body) != newest {
		t.Errorf("%d attestations, want only that of slot 4", len(body.Attestations))
	}
}

func TestPackOrbitLimit(t *testing.T) {
	c := testchain.New(t)
	parent := c.Extend(c.Genesis, 1)[0]
	// All but validator 0 are the orbit.
	set := &parent.State.AttestingSets[1]
	for i := range parent.State.AttestingSets {
		if parent.State.AttestingSets[i].Epoch == 0 {
			set = &parent.State.AttestingSets[i]
		}
	}
	set.Core, set.Orbit = set.Core[:1:1], set.Core[1:]
	set.OrbitCandidateCount = uint64(len(set.Orbit))
	c.Config.MaxOrbitAttestationSignaturesPerBlock = 2
	p := New(c.Config)
	votes := c.SingleVotes(parent, 1)
	core := 0
	for _, vote := range votes {
		if vote.AttesterIndex == 0 {
			core = 1
		}
		p.AddAttestation(vote)
	}
	if len(votes) <= core+2 {
		t.Fatalf("only %d votes", len(votes))
	}
	if body := pack(t, c.Config, at(t, c, parent, 2), p); signatures(body) != core+2 {
		t.Errorf("%d votes, want %d", signatures(body), core+2)
	}
}

func TestPackSlashings(t *testing.T) {
	c := testchain.New(t)
	parent := c.Extend(c.Genesis, 1)[0]
	p := New(c.Config)
	header := func(proposer types.ValidatorIndex, state byte) izar.SignedBeaconBlockHeader {
		return izar.SignedBeaconBlockHeader{Message: izar.BeaconBlockHeader{ProposerIndex: proposer, StateRoot: types.Root{state}}}
	}
	double := &izar.ProposerSlashing{SignedHeader1: header(3, 1), SignedHeader2: header(3, 2)}
	p.AddProposerSlashing(double)
	p.AddProposerSlashing(double)

	vote := func(root byte, attesters ...types.ValidatorIndex) izar.IndexedAttestation {
		a := izar.IndexedAttestation{AttestingIndices: attesters, Data: izar.AttestationData{BeaconBlockRoot: types.Root{root}}}
		for _, attester := range attesters {
			a.Signature = append(a.Signature, izar.XMSSSignature{byte(attester)})
		}
		return a
	}
	p.AddAttesterSlashing(&izar.AttesterSlashing{Attestation1: vote(1, 2, 3, 4, 6), Attestation2: vote(2, 1, 2, 3, 4)})
	p.AddAttesterSlashing(&izar.AttesterSlashing{Attestation1: vote(1, 2, 4), Attestation2: vote(2, 2, 4)})
	p.AddAttesterSlashing(&izar.AttesterSlashing{Attestation1: vote(1, 5, 7, 8), Attestation2: vote(2, 5, 7, 8)})
	c.Config.MaxAttesterSlashingSignaturesPerBlock = 8

	s := at(t, c, parent, 2)
	body := pack(t, c.Config, s, p)
	if len(body.ProposerSlashings) != 1 || len(body.AttesterSlashings) != 2 {
		t.Fatalf("%d proposer and %d attester slashings, want 1 and 2", len(body.ProposerSlashings), len(body.AttesterSlashings))
	}
	for i, want := range [][]types.ValidatorIndex{{2, 4}, {5, 7}} {
		slashing := &body.AttesterSlashings[i]
		for _, a := range []*izar.IndexedAttestation{&slashing.Attestation1, &slashing.Attestation2} {
			if len(a.AttestingIndices) != 2 || a.AttestingIndices[0] != want[0] || a.AttestingIndices[1] != want[1] ||
				a.Signature[0][0] != byte(want[0]) || a.Signature[1][0] != byte(want[1]) {
				t.Errorf("slashing %d has attesters %d, want %d with their signatures", i, a.AttestingIndices, want)
			}
		}
	}
	p.Prune(0, s)
	if len(p.proposer) != 0 || len(p.attester) != 1 {
		t.Errorf("%d and %d slashings left, want 0 and the one that did not fit", len(p.proposer), len(p.attester))
	}
}

func TestPruneAttestations(t *testing.T) {
	c := testchain.New(t)
	p := New(c.Config)
	for epoch := range types.Epoch(4) {
		p.AddAttestation(&izar.SingleAttestation{Data: izar.AttestationData{Target: izar.Checkpoint{Epoch: epoch}}})
	}
	p.Prune(3, c.Genesis.State)
	if len(p.attestations) != 2 {
		t.Errorf("votes of %d epochs left, want those of 2 and 3", len(p.attestations))
	}
}
