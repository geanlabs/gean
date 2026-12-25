package chain

import (
	"errors"
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/testing/testchain"
)

// produce makes the block of a slot. The clock has to pass the time that the payload is given.
func (n *testNode) produce(slot types.Slot) (*Produced, error) {
	n.t.Helper()
	type result struct {
		produced *Produced
		err      error
	}
	done := make(chan result, 1)
	go func() {
		p, err := n.Produce(n.t.Context(), slot, n.blocks.Reveal(slot), [32]byte{'g'})
		done <- result{p, err}
	}()
	for {
		select {
		case r := <-done:
			return r.produced, r.err
		case <-time.After(time.Millisecond):
			n.clock.Advance(10 * time.Millisecond)
		}
	}
}

// publish imports a produced block with its payload and columns.
func (n *testNode) publish(p *Produced) error {
	n.t.Helper()
	columns, err := da.Sidecars(p.Block.Slot, p.Envelope.BeaconBlockRoot, p.Blobs.Blobs, p.Blobs.Proofs)
	if err != nil {
		n.t.Fatal(err)
	}
	return errors.Join(n.ImportBlock(n.t.Context(), &izar.SignedBeaconBlock{Message: *p.Block}),
		n.AddColumns(n.t.Context(), columns),
		n.ImportPayload(n.t.Context(), &izar.SignedExecutionPayloadEnvelope{Message: *p.Envelope}))
}

func (n *testNode) nextSlot() {
	n.clock.Advance(n.untilNextSlot())
}

func TestProducedBlocksAreImported(t *testing.T) {
	blocks := testchain.New(t)
	n := newNode(t, blocks, 1)
	n.engine.SetBlobs(2)
	var parent *Produced
	// This passes the start of an epoch.
	for slot := types.Slot(1); slot <= 10; slot++ {
		p, err := n.produce(slot)
		if err != nil {
			t.Fatalf("slot %d: %v", slot, err)
		}
		if err := n.publish(p); err != nil {
			t.Fatalf("slot %d: %v", slot, err)
		}
		if head := n.Status().HeadRoot; head != p.Envelope.BeaconBlockRoot {
			t.Fatalf("slot %d: head %x, want the new block %x", slot, head, p.Envelope.BeaconBlockRoot)
		}
		if parent != nil && p.Envelope.Payload.ParentHash != parent.Envelope.Payload.BlockHash {
			t.Errorf("slot %d: the payload is not on the one before", slot)
		}
		parent = p
		if slot < 10 {
			n.nextSlot()
		}
	}
	if _, err := n.produce(10); !errors.Is(err, ErrCannotPropose) {
		t.Errorf("a second block of the slot: %v", err)
	}
	if _, err := n.produce(12); !errors.Is(err, ErrCannotPropose) {
		t.Errorf("a block of the slot after next: %v", err)
	}
}

func TestProduceTakesVotes(t *testing.T) {
	blocks := testchain.New(t)
	n := newNode(t, blocks, 3)
	chain := blocks.Extend(blocks.Genesis, 3)
	n.importAll(chain...)
	votes := blocks.SingleVotes(chain[2], 3)
	for _, vote := range votes {
		if err := n.gossip(vote); err != nil {
			t.Fatal(err)
		}
	}
	n.nextSlot()
	p, err := n.produce(4)
	if err != nil {
		t.Fatal(err)
	}
	if a := p.Block.Body.Attestations; len(a) != 1 || len(a[0].Signature) != len(votes) {
		t.Errorf("%d attestations, want one of %d votes", len(a), len(votes))
	}
	if err := n.publish(p); err != nil {
		t.Error(err)
	}
}

// A vote may not count in the block's state though it did when it came, as its attester may have another key there.
func TestProduceWithoutBadVotes(t *testing.T) {
	blocks := testchain.New(t)
	n := newNodeWith(t, blocks, 1, testchain.NewEngine(blocks.Config), func(_ xmss.PublicKey, _ xmss.Message, signature xmss.Signature) error {
		if signature[0] == 1 {
			return errors.New("bad signature")
		}
		return nil
	})
	first := blocks.Build(blocks.Genesis, 1, testchain.Options{})
	n.importAll(first)
	vote := blocks.SingleVotes(first, 1)[0]
	vote.Signature[0] = 1
	if err := n.Do(t.Context(), func(*validate.Checker) { n.pool.AddAttestation(vote) }); err != nil {
		t.Fatal(err)
	}
	n.nextSlot()
	p, err := n.produce(2)
	if err != nil {
		t.Fatal(err)
	}
	if count := len(p.Block.Body.Attestations); count != 0 {
		t.Errorf("%d attestations, want none", count)
	}
}

func TestProduceNeedsTheExecutionClient(t *testing.T) {
	n := newNode(t, testchain.New(t), 1)
	n.engine.set(func() { n.engine.down = true })
	if _, err := n.produce(1); err == nil {
		t.Error("a block without an execution client")
	}
}

// Without its parent's payload, a block builds on the one before.
func TestProduceOnEmptyParent(t *testing.T) {
	blocks := testchain.New(t)
	n := newNode(t, blocks, 2)
	chain := blocks.Extend(blocks.Genesis, 2)
	n.importAll(chain[0])
	if err := n.ImportBlock(t.Context(), chain[1].Signed); err != nil {
		t.Fatal(err)
	}
	n.nextSlot()
	p, err := n.produce(3)
	if err != nil {
		t.Fatal(err)
	}
	if p.Block.ParentRoot != chain[1].Root || p.Envelope.Payload.ParentHash != chain[0].Envelope.Message.Payload.BlockHash {
		t.Error("the block is not on the last block and the last payload")
	}
	if err := n.publish(p); err != nil {
		t.Error(err)
	}
}

func TestPayloadIsStartedAhead(t *testing.T) {
	blocks := testchain.New(t)
	n := newNode(t, blocks, 1)
	first := blocks.Build(blocks.Genesis, 1, testchain.Options{})
	n.importAll(first)
	preference := PayloadPreference{FeeRecipient: types.ExecutionAddress{7}, GasLimit: 36_000_000}
	preferences := map[types.ValidatorIndex]PayloadPreference{}
	for i := range first.State.Validators {
		preferences[types.ValidatorIndex(i)] = preference //nolint:gosec // It is an index.
	}
	n.Prefer(preferences)
	n.eventually("payload of slot 2", func() bool {
		if n.CurrentSlot() == 1 {
			n.clock.Advance(10 * time.Millisecond)
		}
		return len(n.engine.Builds()) > 0
	})
	if n.CurrentSlot() == 1 {
		n.nextSlot()
	}
	p, err := n.produce(2)
	if err != nil {
		t.Fatal(err)
	}
	if builds := n.engine.Builds(); len(builds) != 1 {
		t.Errorf("%d payloads were started, want 1", len(builds))
	}
	if got := p.Envelope.Payload; got.FeeRecipient != preference.FeeRecipient || got.GasLimit != preference.GasLimit {
		t.Errorf("fee recipient %x and gas limit %d, want %x and %d", got.FeeRecipient, got.GasLimit, preference.FeeRecipient, preference.GasLimit)
	}
}
