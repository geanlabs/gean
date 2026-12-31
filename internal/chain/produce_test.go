package chain

import (
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
)

// produce makes the block of a slot. The clock has to pass the time that the payload is given.
func (n *testNode) produce(slot types.Slot) (*Produced, error) {
	n.t.Helper()
	return n.produceWith(slot, BidTerms{Boost: 100})
}

func (n *testNode) produceWith(slot types.Slot, terms BidTerms) (*Produced, error) {
	n.t.Helper()
	return n.produceFrom(slot, Reveal{Izar: n.blocks.Reveal(slot)}, terms)
}

func (n *testNode) produceFrom(slot types.Slot, reveal Reveal, terms BidTerms) (*Produced, error) {
	n.t.Helper()
	type result struct {
		produced *Produced
		err      error
	}
	done := make(chan result, 1)
	go func() {
		p, err := n.Produce(n.t.Context(), slot, reveal, [32]byte{'g'}, terms)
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
	columns, err := da.Sidecars(p.Block.Slot(), p.Root, p.Blobs.Blobs, p.Blobs.Proofs)
	if err != nil {
		n.t.Fatal(err)
	}
	if p.Block.Fulu != nil {
		return errors.Join(n.AddColumns(n.t.Context(), columns), n.ImportBlock(n.t.Context(), p.Block))
	}
	return errors.Join(n.ImportBlock(n.t.Context(), p.Block),
		n.AddColumns(n.t.Context(), columns),
		n.ImportPayload(n.t.Context(), p.Envelope))
}

func (n *testNode) nextSlot() {
	n.clock.Advance(n.untilSlotAfter(n.nowMs()))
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
		if head := n.Status().HeadRoot; head != p.Root {
			t.Fatalf("slot %d: head %x, want the new block %x", slot, head, p.Root)
		}
		if parent != nil && p.Envelope.Message().Payload.ParentHash != parent.Envelope.Message().Payload.BlockHash {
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
	if a := p.Block.Izar.Message.Body.Attestations; len(a) != 1 || len(a[0].Signature) != len(votes) {
		t.Errorf("%d attestations, want one of %d votes", len(a), len(votes))
	}
	if err := n.publish(p); err != nil {
		t.Error(err)
	}
}

// Votes of a branch with other committees come from gossip too, but no block on the head can have them.
func TestVotesOfAnotherBranchWait(t *testing.T) {
	blocks := testchain.New(t)
	perEpoch := types.Slot(blocks.Config.SlotsPerEpoch)
	last := 4 * perEpoch
	n := newNode(t, blocks, last)
	extend := func(parent *testchain.Block, from, to types.Slot, graffiti byte) *testchain.Block {
		for slot := from; slot <= to; slot++ {
			parent = blocks.Build(parent, slot, testchain.Options{Empty: true, NoVotes: true, Graffiti: graffiti})
			if err := n.ImportBlock(t.Context(), &versioned.Block{Izar: parent.Signed}); err != nil {
				t.Fatal(err)
			}
		}
		return parent
	}
	trunk := extend(blocks.Genesis, 1, perEpoch, 0)
	// The second branch leaves out a slot, so that it has other randomness from there on.
	tips := []*testchain.Block{extend(trunk, perEpoch+1, last, 1), extend(trunk, perEpoch+2, last, 2)}
	for _, tip := range tips {
		for _, vote := range blocks.SingleVotes(tip, last) {
			if err := n.gossip(vote); err != nil && !errors.Is(err, validate.ErrSeen) {
				t.Fatal(err)
			}
		}
	}
	head := n.Status().HeadRoot
	_, operations, err := n.Pool(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(operations.Attestations) != 1 {
		t.Errorf("votes for %d blocks, want those for the head only", len(operations.Attestations))
	}
	for data := range operations.Attestations {
		if data.BeaconBlockRoot != head {
			t.Errorf("votes for %x, want those for the head %x", data.BeaconBlockRoot, head)
		}
	}
	if count := len(n.pool.Operations(func(*izar.AttestationData) bool { return true }).Attestations); count != 2 {
		t.Errorf("votes for %d blocks are kept, want both branches'", count)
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
	if count := len(p.Block.Izar.Message.Body.Attestations); count != 0 {
		t.Errorf("%d attestations, want none", count)
	}
}

func TestProduceWithBid(t *testing.T) {
	blocks := testchain.New(t)
	badSignature := func(_ xmss.PublicKey, _ xmss.Message, signature xmss.Signature) error {
		if signature[0] == 1 {
			return errors.New("bad signature")
		}
		return nil
	}
	engine := &testEngine{Engine: testchain.NewEngine(blocks.Config), invalid: map[types.Hash32]bool{}}
	n := newNodeWith(t, blocks, 34, engine, badSignature)
	chain := blocks.Extend(blocks.Genesis, 33)
	n.importAll(chain...)
	parent := chain[32]
	const gwei = 1_000_000_000
	bid := func(value types.Gwei) *izar.SignedExecutionPayloadBid {
		mix := parent.State.RandaoMixes[uint64(parent.State.Slot)/blocks.Config.SlotsPerEpoch]
		return &izar.SignedExecutionPayloadBid{Message: izar.ExecutionPayloadBid{
			ParentBlockHash: parent.Envelope.Message.Payload.BlockHash, ParentBlockRoot: parent.Root, BlockHash: types.Hash32{0xb1},
			PrevRandao: mix, GasLimit: 60_000_000, Slot: 34, Value: value,
		}}
	}
	start := n.clock.Now()
	produce := func(terms BidTerms) (*Produced, error) {
		// Each takes some of the slot, and more of it on a busy machine.
		n.clock.Set(start)
		return n.produceWith(34, terms)
	}
	forged, other := bid(5), bid(5)
	forged.Signature[0] = 1
	other.Message.ParentBlockRoot = types.Root{1}
	for _, tt := range []struct {
		name  string
		bid   *izar.SignedExecutionPayloadBid
		own   int64
		down  bool
		terms BidTerms
		taken bool
	}{
		{"pays more", bid(5), 5*gwei - 1, false, BidTerms{Boost: 100}, true},
		{"pays as much", bid(5), 5 * gwei, false, BidTerms{Boost: 100}, false},
		{"boosted", bid(5), 9 * gwei, false, BidTerms{Boost: 200}, true},
		{"any builder", bid(5), 1 << 62, false, BidTerms{Boost: 1<<64 - 1}, true},
		{"no builder", bid(5), 0, false, BidTerms{}, false},
		{"under the minimum", bid(5), 0, false, BidTerms{Min: 6, Boost: 100}, false},
		{"at the minimum", bid(5), 0, false, BidTerms{Min: 5, Boost: 100}, true},
		{"no payload of its own", bid(5), 0, true, BidTerms{}, true},
		{"on another parent", other, 0, false, BidTerms{Boost: 100}, false},
		{"invalid in the block", forged, 0, false, BidTerms{Boost: 100}, false},
		{"more than the builder has", bid(1 << 60), 0, false, BidTerms{Boost: 100}, false},
	} {
		if err := n.Do(t.Context(), func(*validate.Checker) {
			clear(n.proposals.bids)
			n.Receive("", tt.bid)
		}); err != nil {
			t.Fatal(err)
		}
		engine.SetValue(tt.own)
		engine.set(func() { engine.down = tt.down })
		n.proposals.last = nil
		p, err := produce(tt.terms)
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		value := big.NewInt(tt.own)
		if tt.taken {
			value = big.NewInt(int64(tt.bid.Message.Value) * gwei) //nolint:gosec // The values taken are small.
		}
		builders := p.Block.Izar.Message.Body.SignedExecutionPayloadBid.Message.BuilderIndex == 0
		if builders != tt.taken || (p.Envelope == nil) != tt.taken || (n.Made(p.Root) == nil) != tt.taken || p.Value.Cmp(value) != 0 {
			t.Errorf("%s: a builder's block %t of value %d, want %t of %d", tt.name, builders, p.Value, tt.taken, value)
		}
	}

	good := bid(5)
	if err := n.Do(t.Context(), func(*validate.Checker) { n.Receive("", good) }); err != nil {
		t.Fatal(err)
	}
	own := &execution.BuiltPayload{Value: new(big.Int), OverrideBuilder: true}
	if preferBid(&versioned.Bid{Izar: good}, BidTerms{Boost: 100}, own) {
		t.Error("took a bid against the advice of the execution client")
	}
	if own.OverrideBuilder = false; !preferBid(&versioned.Bid{Izar: good}, BidTerms{Boost: 100}, own) {
		t.Error("did not take the bid without that advice")
	}

	engine.set(func() { engine.down, engine.corrupt = false, true })
	n.proposals.last = nil
	if made, err := produce(BidTerms{}); err != nil || made.Envelope != nil {
		t.Errorf("made %+v, %v, want a block with the bid as the node's own payload is invalid", made, err)
	}

	engine.set(func() { engine.corrupt = false })
	made, err := produce(BidTerms{Boost: 100})
	if err != nil || made.Envelope != nil {
		t.Fatalf("made %+v, %v, want a block with the bid", made, err)
	}
	if err := n.ImportBlock(t.Context(), made.Block); err != nil {
		t.Errorf("import: %v", err)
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
	if err := n.ImportBlock(t.Context(), &versioned.Block{Izar: chain[1].Signed}); err != nil {
		t.Fatal(err)
	}
	n.nextSlot()
	p, err := n.produce(3)
	if err != nil {
		t.Fatal(err)
	}
	if p.Block.Header().ParentRoot != chain[1].Root || p.Envelope.Message().Payload.ParentHash != chain[0].Envelope.Message.Payload.BlockHash {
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
	if got := p.Envelope.Message().Payload; got.FeeRecipient != preference.FeeRecipient || got.GasLimit != preference.GasLimit {
		t.Errorf("fee recipient %x and gas limit %d, want %x and %d", got.FeeRecipient, got.GasLimit, preference.FeeRecipient, preference.GasLimit)
	}
}
