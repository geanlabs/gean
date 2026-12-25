package validate

import (
	"errors"
	"os"
	"testing"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// newChecker returns a checker of a chain that is one block, of slot 0, whose payload timeliness
// committee has validators 0 and 1. It takes any signature.
func newChecker(t *testing.T) (*Checker, types.Root) {
	t.Helper()
	data, err := os.ReadFile("../../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := types.ParseConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	window := make([][]types.ValidatorIndex, 3*c.SlotsPerEpoch)
	for slot := range window {
		window[slot] = make([]types.ValidatorIndex, c.PTCSizeIzar)
		window[slot][1] = 1
	}
	anchor := &izar.BeaconState{
		Validators: make([]izar.Validator, 3), RandaoMixes: make([][32]byte, c.EpochsPerHistoricalVector),
		AttestingSets: []izar.AttestingSet{{Core: []types.ValidatorIndex{0, 1}}}, PTCWindow: window,
	}
	block := &izar.SignedBeaconBlock{}
	if block.Message.StateRoot, err = c.SSZ().HashTreeRoot(anchor); err != nil {
		t.Fatal(err)
	}
	root, err := c.SSZ().HashTreeRoot(&block.Message)
	if err != nil {
		t.Fatal(err)
	}
	anySignature := func(xmss.PublicKey, xmss.Message, xmss.Signature) error { return nil }
	chain, err := importer.New(c, store.New(c, storage.NewInMemoryBackend()), &versioned.Block{Izar: block}, &versioned.State{Izar: anchor}, anySignature)
	if err != nil {
		t.Fatal(err)
	}
	return New(c, chain, anySignature), root
}

// Two votes of a validator may both be with a worker at once. Only the first to come back counts, and
// one that fails there leaves the other its place.
func TestAcceptOnce(t *testing.T) {
	c, root := newChecker(t)
	message := &izar.PayloadAttestationMessage{ValidatorIndex: 1, Data: izar.PayloadAttestationData{BeaconBlockRoot: root}}
	first, err := c.PayloadAttestationMessage(message, 0)
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.PayloadAttestationMessage(message, 0)
	if err != nil {
		t.Fatalf("a vote that was not accepted yet kept another out: %v", err)
	}
	if err := errors.Join(first.Verify(), second.Verify(), second.Accept()); err != nil {
		t.Fatal(err)
	}
	if err := first.Accept(); !errors.Is(err, ErrSeen) || Rejected(err) {
		t.Errorf("second vote accepted: err = %v, want %v, and not the sender's fault", err, ErrSeen)
	}
	if _, err := c.PayloadAttestationMessage(message, 0); !errors.Is(err, ErrSeen) {
		t.Errorf("third vote: err = %v, want %v", err, ErrSeen)
	}
}

func TestPruneKeepsWhatStillCounts(t *testing.T) {
	c, _ := newChecker(t)
	slot := types.Slot(40)
	if err := c.chain.OnTick(uint64(slot) * c.config.SlotDurationMs); err != nil {
		t.Fatal(err)
	}
	last := c.chain.RecentState(c.chain.ForkChoice().Finalized().Root).LatestBid().ParentBlockHash
	c.payloads[last] = knownPayload{}
	for _, s := range []types.Slot{slot, slot - 1, slot - 20} {
		c.payloadAttestations[slotVote{slot: s}] = true
		c.preferences[preferencesKey{slot: s}] = &izar.ProposerPreferences{}
		c.attestations[epochVote{epoch: types.Epoch(uint64(s) / c.config.SlotsPerEpoch)}] = true
	}
	c.Prune()
	if len(c.payloadAttestations) != 2 || len(c.preferences) != 2 || len(c.attestations) != 2 || len(c.payloads) != 1 {
		t.Errorf("%d payload votes, %d preferences, %d attestations and %d payloads left, want 2, 2, 2 and 1",
			len(c.payloadAttestations), len(c.preferences), len(c.attestations), len(c.payloads))
	}
}
