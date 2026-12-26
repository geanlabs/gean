package importer

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/forkchoice"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/transition/rules"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

var errSignature = errors.New("bad signature")

// newImporter returns an importer at the start of epoch 9 that holds a block of slot 0 and, on it,
// one of slot 1. It takes no signature.
func newImporter(t *testing.T) (i *Importer, first, tip types.Root) {
	t.Helper()
	data, err := os.ReadFile("../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// Every fork from genesis, as a devnet sets them.
	c, err := types.ParseConfig([]byte(strings.ReplaceAll(string(data), "_FORK_EPOCH: 18446744073709551615", "_FORK_EPOCH: 0")))
	if err != nil {
		t.Fatal(err)
	}
	at := func(slot types.Slot) *versioned.State {
		return &versioned.State{Izar: &izar.BeaconState{
			Slot: slot, Validators: make([]izar.Validator, 2), RandaoMixes: make([][32]byte, c.EpochsPerHistoricalVector),
			AttestingSets:     []izar.AttestingSet{{Epoch: 0, Core: []types.ValidatorIndex{0, 1}}},
			ProposerLookahead: make([]types.ValidatorIndex, 16),
		}}
	}
	first, tip = types.Root{1}, types.Root{2}
	i = &Importer{
		config:           c,
		verify:           newVerifier(func(xmss.PublicKey, xmss.Message, xmss.Signature) error { return errSignature }),
		states:           map[types.Root]*versioned.State{first: at(0), tip: at(1)},
		checkpointStates: map[izar.Checkpoint]*versioned.State{},
		invalid:          map[types.Root]refused{},
		rules:            rules.New(c),
		store:            store.New(c, storage.NewInMemoryBackend()),
		finalized:        first,
	}
	if i.forkChoice, err = forkchoice.New(c, 0, 0, first, forkchoice.Block{}, forkchoice.PostState{}, i.votersAt); err != nil {
		t.Fatal(err)
	}
	if err := i.OnTick(9 * c.SlotsPerEpoch * c.SlotDurationMs); err != nil {
		t.Fatal(err)
	}
	block := &forkchoice.Block{Slot: 1, ParentRoot: first, ParentHash: types.Hash32{1}}
	if err := i.forkChoice.AddBlock(tip, block, &forkchoice.PostState{}); err != nil {
		t.Fatal(err)
	}
	return i, first, tip
}

// An attestation nobody signed must not have the state of an old block advanced.
func TestUnsignedAttestationAdvancesNoState(t *testing.T) {
	i, first, tip := newImporter(t)
	vote := func(root types.Root, signatures int) *izar.Attestation {
		return &izar.Attestation{
			Data: izar.AttestationData{
				Slot: 64, BeaconBlockRoot: root, Target: izar.Checkpoint{Epoch: 8, Root: root},
			},
			AggregationBits: []byte{0b111}, CommitteeBits: []byte{1}, Signature: make([]izar.XMSSSignature, signatures),
		}
	}
	before := len(i.checkpointStates)
	for name, attestation := range map[string]*izar.Attestation{
		"no signature":                        vote(tip, 0),
		"block its chain has long moved past": vote(first, 2),
	} {
		if err := i.OnAttestation(&versioned.Attestation{Izar: attestation}); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if n := len(i.checkpointStates) - before; n != 0 {
			t.Errorf("%s: advanced %d states", name, n)
		}
	}
}

// A block its proposer did not sign must be refused before any slot is run up to it. The states here
// lack what that would need, so it would fail otherwise.
func TestBlockSignatureComesFirst(t *testing.T) {
	i, _, tip := newImporter(t)
	signed := &izar.SignedBeaconBlock{Message: izar.BeaconBlock{Slot: 72, ParentRoot: tip}}
	signed.Message.Body.SignedExecutionPayloadBid.Message.ParentBlockHash = types.Hash32{1}
	if err := i.OnBlock(&versioned.Block{Izar: signed}); !errors.Is(err, errSignature) {
		t.Errorf("err = %v, want %v", err, errSignature)
	}
	// The parent's state knows the proposers of its own epoch and the next.
	signed.Message.Slot, signed.Message.ProposerIndex = 9, 1
	if err := i.OnBlock(&versioned.Block{Izar: signed}); err == nil || errors.Is(err, errSignature) {
		t.Errorf("err = %v, want the wrong proposer refused", err)
	}
}

// Only a block that its proposer signed can be known to be invalid: anyone can send its root with
// another signature.
func TestInvalidBlockIsRemembered(t *testing.T) {
	i, _, tip := newImporter(t)
	signed := &izar.SignedBeaconBlock{Message: izar.BeaconBlock{Slot: 9, ParentRoot: tip}}
	signed.Message.Body.SignedExecutionPayloadBid.Message.ParentBlockHash = types.Hash32{1}
	root, err := i.config.SSZ().HashTreeRoot(&signed.Message)
	if err != nil {
		t.Fatal(err)
	}
	if err := i.OnBlock(&versioned.Block{Izar: signed}); !errors.Is(err, errSignature) || i.Invalid(root) {
		t.Fatalf("err = %v, invalid %t, want only its signature refused", err, i.Invalid(root))
	}
	i.verify = nil
	// The state here lacks what the transition needs, so it fails.
	if err := i.OnBlock(&versioned.Block{Izar: signed}); err == nil || !i.Invalid(root) {
		t.Fatalf("err = %v, invalid %t, want an invalid block", err, i.Invalid(root))
	}
	child := &izar.SignedBeaconBlock{Message: izar.BeaconBlock{Slot: 10, ParentRoot: root}}
	for name, block := range map[string]*izar.SignedBeaconBlock{"again": signed, "child": child} {
		if err := i.OnBlock(&versioned.Block{Izar: block}); !errors.Is(err, ErrInvalidBlock) {
			t.Errorf("%s: err = %v, want %v", name, err, ErrInvalidBlock)
		}
	}
}

// Before Izar, fork choice needs every validator's balance, but counts the votes of the active ones that are not slashed.
func TestVotersBeforeIzar(t *testing.T) {
	i, _, _ := newImporter(t)
	checkpoint := izar.Checkpoint{Epoch: 3}
	i.checkpointStates[checkpoint] = &versioned.State{Heze: &heze.BeaconState{
		Slot: types.Slot(3 * i.config.SlotsPerEpoch),
		Validators: []heze.Validator{
			{ActivationEpoch: 3, ExitEpoch: 4, EffectiveBalance: 5}, {ActivationEpoch: 4, ExitEpoch: 9, EffectiveBalance: 6},
			{ExitEpoch: 3, EffectiveBalance: 7}, {ExitEpoch: 9, Slashed: true, EffectiveBalance: 8},
		},
	}}
	got, err := i.votersAt(checkpoint)
	want := []forkchoice.Voter{
		{Index: 0, Balance: 5, Active: true, Counts: true}, {Index: 1, Balance: 6}, {Index: 2, Balance: 7}, {Index: 3, Balance: 8, Active: true},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("voters %v, %v, want %v", got, err, want)
	}
}

// However many blocks change a validator, few lists are held: the newest ones, the head's and the justified block's.
func TestValidatorListsAreFew(t *testing.T) {
	i, first, head := newImporter(t)
	if got := i.forkChoice.Head().Root; got != head {
		t.Fatalf("head %x, want %x", got, head)
	}
	add := func(slot types.Slot, validators []heze.Validator) types.Root {
		root := types.Root{3, byte(slot)}
		i.states[root] = &versioned.State{Fulu: &fulu.BeaconState{Slot: slot, Validators: validators}}
		return root
	}
	var want []types.Root
	for slot := types.Slot(10); slot < 30; slot++ {
		root := add(slot, make([]heze.Validator, 2))
		if slot >= 30-(maxValidatorLists-2) {
			want = append(want, root)
		}
	}
	// Those that share a list which is held anyway take nothing.
	shared := i.states[want[0]].Fulu.Validators
	for slot := types.Slot(2); slot < 10; slot++ {
		want = append(want, add(slot, shared))
	}
	want = append(want, head, first)
	if err := i.prune(); err != nil {
		t.Fatal(err)
	}
	if len(i.states) != len(want) {
		t.Errorf("%d states are held, want %d", len(i.states), len(want))
	}
	for _, root := range want {
		if i.states[root] == nil {
			t.Errorf("state %x is gone", root[:2])
		}
	}
}
