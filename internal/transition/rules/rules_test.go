package rules

import (
	"os"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// testRules has Heze start at epoch 1 and Izar at epoch 2.
func testRules(t *testing.T) *Rules {
	t.Helper()
	data, err := os.ReadFile("../../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	config := strings.NewReplacer(
		"HEZE_FORK_EPOCH: 18446744073709551615", "HEZE_FORK_EPOCH: 1", "IZAR_FORK_EPOCH: 18446744073709551615", "IZAR_FORK_EPOCH: 2",
		"_FORK_EPOCH: 18446744073709551615", "_FORK_EPOCH: 0").Replace(string(data))
	c, err := types.ParseConfig([]byte(config))
	if err != nil {
		t.Fatal(err)
	}
	return New(c)
}

// A network may leave out Gloas. The state of Heze still comes after one of Fulu.
func TestAdvanceWithoutGloas(t *testing.T) {
	data, err := os.ReadFile("../../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	const never = "_FORK_EPOCH: 18446744073709551615"
	config := strings.NewReplacer("\nGLOAS"+never, "\nGLOAS"+never, "\nHEZE"+never, "\nHEZE_FORK_EPOCH: 1", "\nIZAR"+never, "\nIZAR"+never,
		never, "_FORK_EPOCH: 0").Replace(string(data))
	c, err := types.ParseConfig([]byte(config))
	if err != nil {
		t.Fatal(err)
	}
	s := &fulu.BeaconState{
		Fork:        izar.Fork{CurrentVersion: c.ForkVersion(types.Fulu)},
		BlockRoots:  make([]types.Root, c.SlotsPerHistoricalRoot),
		StateRoots:  make([]types.Root, c.SlotsPerHistoricalRoot),
		RandaoMixes: make([][32]byte, c.EpochsPerHistoricalVector),
		Slashings:   make([]types.Gwei, c.EpochsPerSlashingsVector),

		ProposerLookahead: make([]types.ValidatorIndex, 2*c.SlotsPerEpoch),
	}
	for range 64 {
		s.Validators = append(s.Validators, heze.Validator{
			EffectiveBalance: c.MaxEffectiveBalanceElectra, ExitEpoch: types.FarFutureEpoch, WithdrawableEpoch: types.FarFutureEpoch,
		})
		s.Balances = append(s.Balances, c.MaxEffectiveBalanceElectra)
	}
	s.InactivityScores = make([]uint64, len(s.Validators))
	s.PreviousEpochParticipation = make([]types.ParticipationFlags, len(s.Validators))
	s.CurrentEpochParticipation = make([]types.ParticipationFlags, len(s.Validators))
	post, err := New(c).Advance(&versioned.State{Fulu: s}, types.Slot(c.SlotsPerEpoch)+1)
	if err != nil {
		t.Fatal(err)
	}
	if post.Heze == nil {
		t.Fatalf("epoch 1 has a state of %s", post.Fork())
	}
	want := izar.Fork{PreviousVersion: c.ForkVersion(types.Fulu), CurrentVersion: c.ForkVersion(types.Heze), Epoch: 1}
	if post.Heze.Fork != want {
		t.Errorf("fork %v, want %v", post.Heze.Fork, want)
	}
}

func TestApplyRefuses(t *testing.T) {
	r := testRules(t)
	gloasState := &versioned.State{Gloas: &gloas.BeaconState{Slot: 4}}
	deposit := &gloas.SignedBeaconBlock{Message: gloas.BeaconBlock{Slot: 4, Body: gloas.BeaconBlockBody{Deposits: make([]gloas.Deposit, 1)}}}
	for _, tt := range []struct {
		name  string
		state *versioned.State
		block *versioned.Block
		want  string
	}{
		{"a deposit in Gloas", gloasState, &versioned.Block{Gloas: deposit}, "deposits"},
		{"a block of Heze in Gloas", gloasState, &versioned.Block{Heze: &heze.SignedBeaconBlock{Message: heze.BeaconBlock{Slot: 4}}}, "on a state of gloas"},
		{"a block of Izar in Heze", &versioned.State{Heze: &heze.BeaconState{Slot: 12}},
			&versioned.Block{Izar: &izar.SignedBeaconBlock{Message: izar.BeaconBlock{Slot: 12}}}, "on a state of heze"},
		{"a block of Heze in Izar", &versioned.State{Izar: &izar.BeaconState{Slot: 16}},
			&versioned.Block{Heze: &heze.SignedBeaconBlock{Message: heze.BeaconBlock{Slot: 16}}}, "on a state of izar"},
	} {
		if _, err := r.Apply(tt.state, tt.block, Verifiers{}); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want an error with %q", tt.name, err, tt.want)
		}
		if err := r.VerifyProposer(tt.state, tt.block, Verifiers{}); tt.want != "deposits" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
			t.Errorf("%s: proposer: %v, want an error with %q", tt.name, err, tt.want)
		}
	}
}

// A message has to be of the fork of the state that it is checked against.
func TestMessagesOfAnotherFork(t *testing.T) {
	r := testRules(t)
	bls, xmss := &versioned.State{Heze: &heze.BeaconState{Slot: 12}}, &versioned.State{Izar: &izar.BeaconState{Slot: 16}}
	for name, check := range map[string]func(s *versioned.State, izarMessage bool) error{
		"attestation": func(s *versioned.State, izarMessage bool) error {
			a := &versioned.Attestation{BLS: &heze.Attestation{}}
			if izarMessage {
				a = &versioned.Attestation{Izar: &izar.Attestation{}}
			}
			_, err := r.CheckAttestation(s, a, nil)
			return err
		},
		"attester slashing": func(s *versioned.State, izarMessage bool) error {
			a := &versioned.AttesterSlashing{BLS: &heze.AttesterSlashing{}}
			if izarMessage {
				a = &versioned.AttesterSlashing{Izar: &izar.AttesterSlashing{}}
			}
			_, err := r.CheckAttesterSlashing(s, a, Verifiers{})
			return err
		},
		"envelope": func(s *versioned.State, izarMessage bool) error {
			e := &versioned.Envelope{Heze: &heze.SignedExecutionPayloadEnvelope{}}
			if izarMessage {
				e = &versioned.Envelope{Izar: &izar.SignedExecutionPayloadEnvelope{}}
			}
			return r.CheckEnvelope(s, e, nil)
		},
		"payload vote": func(s *versioned.State, izarMessage bool) error {
			m := &versioned.PayloadAttestationMessage{BLS: &heze.PayloadAttestationMessage{}}
			if izarMessage {
				m = &versioned.PayloadAttestationMessage{Izar: &izar.PayloadAttestationMessage{}}
			}
			return r.VerifyPayloadVote(s, m, Verifiers{})
		},
	} {
		if err := check(bls, true); err != errOtherFork {
			t.Errorf("%s of Izar in Heze: %v", name, err)
		}
		if err := check(xmss, false); err != errOtherFork {
			t.Errorf("%s of Heze in Izar: %v", name, err)
		}
	}
}

func TestAttestationWithoutAttester(t *testing.T) {
	r := testRules(t)
	s := &versioned.State{Heze: &heze.BeaconState{Slot: 12, RandaoMixes: make([][32]byte, r.config.EpochsPerHistoricalVector)}}
	nobody := &versioned.Attestation{BLS: &heze.Attestation{AggregationBits: []byte{1}, CommitteeBits: []byte{0}}}
	if _, err := r.CheckAttestation(s, nobody, nil); err == nil {
		t.Error("took an attestation of nobody")
	}
}

func TestProposerOnAnotherState(t *testing.T) {
	r := testRules(t)
	parent := &versioned.State{Heze: &heze.BeaconState{Slot: 9, Validators: make([]heze.Validator, 2), ProposerLookahead: make([]types.ValidatorIndex, 16)}}
	signed := Verifiers{
		BLS:  func([]types.BLSPubkey, types.Root, types.BLSSignature) error { return nil },
		XMSS: func(xmss.PublicKey, xmss.Message, xmss.Signature) error { return nil },
	}
	inHeze := &versioned.Block{Heze: &heze.SignedBeaconBlock{Message: heze.BeaconBlock{Slot: 10}}}
	if err := r.VerifyProposer(parent, inHeze, signed); err != nil {
		t.Error(err)
	}
	inHeze.Heze.Message.ProposerIndex = 1
	if err := r.VerifyProposer(parent, inHeze, signed); err == nil {
		t.Error("took a block of another proposer")
	}
	inIzar := &versioned.Block{Izar: &izar.SignedBeaconBlock{Message: izar.BeaconBlock{Slot: 16, ProposerIndex: 1}}}
	if err := r.VerifyProposer(parent, inIzar, signed); err == nil || !strings.Contains(err.Error(), "no key") {
		t.Errorf("block of a validator without a key: %v", err)
	}
	parent.Heze.ValidatorPQRegistrations = []heze.ValidatorPQRegistration{{ValidatorIndex: 1, TargetIndex: 1}}
	if err := r.VerifyProposer(parent, inIzar, signed); err != nil {
		t.Error(err)
	}
	if err := r.VerifyProposer(&versioned.State{Izar: &izar.BeaconState{Slot: 16}}, inHeze, signed); err == nil {
		t.Error("took a block of Heze on a state of Izar")
	}
}

// States of one epoch can have other committees.
func TestCommitteesOfEachState(t *testing.T) {
	r := testRules(t)
	for _, count := range []int{8, 16, 8} {
		s := &versioned.State{Heze: &heze.BeaconState{Slot: 12, RandaoMixes: make([][32]byte, r.config.EpochsPerHistoricalVector)}}
		for range count {
			s.Heze.Validators = append(s.Heze.Validators, heze.Validator{ExitEpoch: types.FarFutureEpoch})
		}
		members := 0
		for slot := range types.Slot(r.config.SlotsPerEpoch) {
			committees, err := r.Committees(s, 8+slot)
			if err != nil {
				t.Fatal(err)
			}
			for _, committee := range committees {
				members += len(committee)
			}
		}
		if members != count {
			t.Errorf("%d members in the committees of an epoch with %d validators", members, count)
		}
	}
}

// A node that starts in Izar cannot verify the signatures from before, but it still checks what they are of.
func TestBackfillFromBeforeIzar(t *testing.T) {
	r := testRules(t)
	s := &versioned.State{Izar: &izar.BeaconState{}}
	envelope := &heze.SignedExecutionPayloadEnvelope{}
	requestsRoot, err := r.config.SSZ().HashTreeRoot(&envelope.Message.ExecutionRequests)
	if err != nil {
		t.Fatal(err)
	}
	block := &heze.SignedBeaconBlock{}
	bid := &block.Message.Body.SignedExecutionPayloadBid.Message
	bid.ExecutionRequestsRoot = requestsRoot
	check := func(b *versioned.Block) error {
		return r.CheckBackfilledEnvelope(s, b, &versioned.Envelope{Heze: envelope}, Verifiers{})
	}
	if err := check(&versioned.Block{Heze: block}); err != nil {
		t.Errorf("payload from before Izar: %v", err)
	}
	if err := check(&versioned.Block{Izar: &izar.SignedBeaconBlock{}}); err == nil {
		t.Error("took a payload of Heze for a block of Izar")
	}
	bid.BlockHash[0] = 1
	if err := check(&versioned.Block{Heze: block}); err == nil {
		t.Error("took a payload with another hash than the bid's")
	}
}
