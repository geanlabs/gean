package chain

import (
	"context"
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
)

func newFuluNode(t *testing.T, slot types.Slot) (*testchain.Fulu, *testNode) {
	t.Helper()
	f := testchain.NewFulu(t, types.FarFutureEpoch)
	engine := &testEngine{Engine: testchain.NewEngine(f.Config), invalid: map[types.Hash32]bool{}}
	n := newNodeOn(t, f.Config, f.Genesis, f.State, slot, engine, testchain.AnySignature)
	n.engine = engine
	return f, n
}

func (n *testNode) sends(messages ...any) {
	n.t.Helper()
	for _, m := range messages {
		if err := n.gossip(m); err != nil {
			n.t.Fatalf("%T: %v", m, err)
		}
	}
}

func (n *testNode) stored(b *testchain.FuluBlock, column types.ColumnIndex) bool {
	n.t.Helper()
	encoded, err := n.Store.EncodedColumn(b.Signed.Message.Slot, b.Root, column)
	if err != nil {
		n.t.Fatal(err)
	}
	return encoded != nil
}

func (n *testNode) waiting() int {
	n.t.Helper()
	waiting, err := n.WaitingFor(n.t.Context())
	if err != nil {
		n.t.Fatal(err)
	}
	return len(waiting)
}

// A block of Fulu is imported with the last of its columns, whichever of them come before it, and they are stored.
func TestFuluWaitsForColumns(t *testing.T) {
	f, n := newFuluNode(t, 1)
	b := f.Build(f.First(), 1, 2, 0)
	n.sends(b.Columns[0], b.Columns[1])
	if n.stored(b, 0) {
		t.Error("a column is stored before its block is imported")
	}
	n.sends(b.Signed)
	n.eventually("the block waits", func() bool { return n.waiting() == 1 })
	n.sends(b.Columns[2])
	if has, err := n.Has(t.Context(), b.Root); err != nil || has {
		t.Errorf("imported without a column: %t, %v", has, err)
	}
	n.sends(b.Columns[3])
	n.eventually("the head", func() bool { return n.Status().HeadRoot == b.Root })
	for column := range types.ColumnIndex(4) {
		if !n.stored(b, column) {
			t.Errorf("column %d is not stored", column)
		}
	}
	if n.waiting() != 0 {
		t.Error("an imported block waits")
	}
	if at := n.Status(); at.HeadSlot != 1 {
		t.Errorf("head at slot %d", at.HeadSlot)
	}
}

// The columns that the execution client has the blobs of are taken from it, and gossiped.
func TestFuluTakesBlobs(t *testing.T) {
	f, n := newFuluNode(t, 1)
	n.engine.set(func() { n.engine.blobs = 2 })
	b := f.Build(f.First(), 1, 2, 0)
	n.sends(b.Signed)
	n.eventually("the head", func() bool { return n.Status().HeadRoot == b.Root })
}

// Half of the columns are enough to compute the ones that a block waits for.
func TestFuluRecoversColumns(t *testing.T) {
	f, n := newFuluNode(t, 1)
	b := f.Build(f.First(), 1, 1, 0)
	n.sends(b.Signed)
	for _, column := range b.Columns[64:] {
		n.sends(column)
	}
	n.eventually("the head", func() bool { return n.Status().HeadRoot == b.Root })
}

// A block with an invalid payload is refused, and so is what builds on it, but not for the peer that sent that.
func TestFuluInvalidPayload(t *testing.T) {
	f, n := newFuluNode(t, 2)
	b := f.Build(f.First(), 1, 0, 0)
	child, good := f.Build(b, 2, 0, 0), f.Build(f.First(), 2, 0, 1)
	n.engine.set(func() { n.engine.invalid[b.Signed.Message.Body.ExecutionPayload.BlockHash] = true })
	if err := n.ImportBlock(t.Context(), &versioned.Block{Fulu: b.Signed}); err == nil {
		t.Error("took a block with an invalid payload")
	}
	if invalid, err := n.Invalid(t.Context(), b.Root); err != nil || !invalid {
		t.Errorf("the block is invalid: %t, %v", invalid, err)
	}
	if err := n.gossip(child.Signed); err == nil || validate.Rejected(err) {
		t.Errorf("its child: %v", err)
	}
	n.sends(good.Signed)
	n.eventually("another head", func() bool { return n.Status().HeadRoot == good.Root })
}

// A payload that does not have its hash is not even sent to the execution client.
func TestFuluPayloadWithAnotherHash(t *testing.T) {
	f, n := newFuluNode(t, 1)
	b := f.Build(f.First(), 1, 0, 0)
	b.Signed.Message.Body.ExecutionPayload.BlockHash[0] ^= 1
	if err := n.ImportBlock(t.Context(), &versioned.Block{Fulu: b.Signed}); err == nil {
		t.Error("took a payload with another hash")
	}
}

// A block waits while the execution client is away, and is imported once that is back.
func TestFuluEngineAway(t *testing.T) {
	f, n := newFuluNode(t, 1)
	n.engine.set(func() { n.engine.down = true })
	b := f.Build(f.First(), 1, 0, 0)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if err := n.ImportBlock(ctx, &versioned.Block{Fulu: b.Signed}); err == nil {
		t.Fatal("imported a payload that nobody judged")
	}
	n.engine.set(func() { n.engine.down = false })
	n.clock.Advance(time.Duration(n.Config.SlotDurationMs) * time.Millisecond) //nolint:gosec // A slot is short.
	n.eventually("the head", func() bool { return n.Status().HeadRoot == b.Root })
}

// A block that fails its own checks does not wait for columns that never come.
func TestFuluBadBlockDoesNotWait(t *testing.T) {
	f, n := newFuluNode(t, 1)
	b := f.Build(f.First(), 1, 1, 0)
	b.Signed.Message.StateRoot[0] ^= 1
	b.Signed.Signature = f.Sign(b.Signed.Message.ProposerIndex, &b.Signed.Message, [4]byte{0}, 0)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := n.ImportBlock(ctx, &versioned.Block{Fulu: b.Signed}); err == nil || ctx.Err() != nil {
		t.Errorf("a block with another state root: %v", err)
	}
	if n.waiting() != 0 {
		t.Error("it waits still")
	}
}

// Until there is a payload, the execution client's own genesis block is the head that it is told.
func TestFuluGenesisHead(t *testing.T) {
	f, n := newFuluNode(t, 1)
	head, ok := n.Importer.ForkChoice().ExecutionHash(n.Importer.ForkChoice().Head())
	if want := f.State.LatestBlockHash(); !ok || head != want || head == (types.Hash32{}) {
		t.Errorf("head payload %x, %t, want %x", head, ok, want)
	}
}

// A chain goes from Fulu to Gloas, whose first block builds on a payload that came in a block.
func TestFuluToGloas(t *testing.T) {
	f := testchain.NewFulu(t, 1)
	engine := testchain.NewEngine(f.Config)
	n := &blsNode{newNodeOn(t, f.Config, f.Genesis, f.State, 1, engine, testchain.AnySignature), f.BLS, engine}
	last := f.First()
	for slot := types.Slot(1); slot < 8; slot++ {
		last = f.Build(last, slot, 0, 0)
		n.sends(last.Signed)
		n.eventually("the head", func() bool { return n.Status().HeadRoot == last.Root })
		n.nextSlot()
	}
	for slot := types.Slot(8); slot < 26; slot++ {
		p := n.propose(slot)
		if n.Status().HeadRoot != p.Root {
			t.Fatalf("slot %d: head %x, want %x", slot, n.Status().HeadRoot, p.Root)
		}
		if _, on := p.Block.ExecutionHashes(); slot == 8 && on != last.Signed.Message.Body.ExecutionPayload.BlockHash {
			t.Errorf("the first block of Gloas builds on payload %x", on)
		}
		n.attest(slot)
		n.nextSlot()
	}
	n.eventually("an epoch is justified", func() bool { return n.Summary().Justified.Epoch > 0 })
}
