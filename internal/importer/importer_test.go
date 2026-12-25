package importer

import (
	"errors"
	"os"
	"testing"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/forkchoice"
	"github.com/geanlabs/gean/internal/state"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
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
	c, err := types.ParseConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	at := func(slot types.Slot) *izar.BeaconState {
		return &izar.BeaconState{
			Slot: slot, Validators: make([]izar.Validator, 2), RandaoMixes: make([][32]byte, c.EpochsPerHistoricalVector),
			AttestingSets:     []izar.AttestingSet{{Epoch: 0, Core: []types.ValidatorIndex{0, 1}}},
			ProposerLookahead: make([]types.ValidatorIndex, 16),
		}
	}
	first, tip = types.Root{1}, types.Root{2}
	i = &Importer{
		config:           c,
		verify:           func(xmss.PublicKey, xmss.Message, xmss.Signature) error { return errSignature },
		states:           map[types.Root]*izar.BeaconState{first: at(0), tip: at(1)},
		checkpointStates: map[izar.Checkpoint]*izar.BeaconState{},
		invalid:          map[types.Root]types.Slot{},
		hasher:           state.NewHasher(c),
		store:            store.New(c, storage.NewInMemoryBackend()),
		finalized:        first,
	}
	if i.forkChoice, err = forkchoice.New(c, first, &izar.BeaconBlock{}, at(0), i.checkpointState); err != nil {
		t.Fatal(err)
	}
	if err := i.OnTick(9 * c.SlotsPerEpoch * c.SlotDurationMs); err != nil {
		t.Fatal(err)
	}
	block := &izar.BeaconBlock{Slot: 1, ParentRoot: first}
	block.Body.SignedExecutionPayloadBid.Message.ParentBlockHash = types.Hash32{1}
	if err := i.forkChoice.AddBlock(tip, block, at(1)); err != nil {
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
	for name, attestation := range map[string]*izar.Attestation{
		"no signature":                        vote(tip, 0),
		"block its chain has long moved past": vote(first, 2),
	} {
		if err := i.OnAttestation(attestation); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if n := len(i.checkpointStates); n != 0 {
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
	if err := i.OnBlock(signed); !errors.Is(err, errSignature) {
		t.Errorf("err = %v, want %v", err, errSignature)
	}
	// The parent's state knows the proposers of its own epoch and the next.
	signed.Message.Slot, signed.Message.ProposerIndex = 9, 1
	if err := i.OnBlock(signed); err == nil || errors.Is(err, errSignature) {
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
	if err := i.OnBlock(signed); !errors.Is(err, errSignature) || i.Invalid(root) {
		t.Fatalf("err = %v, invalid %t, want only its signature refused", err, i.Invalid(root))
	}
	i.verify = func(xmss.PublicKey, xmss.Message, xmss.Signature) error { return nil }
	// The state here lacks what the transition needs, so it fails.
	if err := i.OnBlock(signed); err == nil || !i.Invalid(root) {
		t.Fatalf("err = %v, invalid %t, want an invalid block", err, i.Invalid(root))
	}
	child := &izar.SignedBeaconBlock{Message: izar.BeaconBlock{Slot: 10, ParentRoot: root}}
	for name, block := range map[string]*izar.SignedBeaconBlock{"again": signed, "child": child} {
		if err := i.OnBlock(block); !errors.Is(err, ErrInvalidBlock) {
			t.Errorf("%s: err = %v, want %v", name, err, ErrInvalidBlock)
		}
	}
}
