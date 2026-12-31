package importer_test

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/store"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
)

// history is a backend that remembers its writes in order.
type history struct {
	*storage.InMemoryBackend
	// beforeState is called before each write of a part of a state, which fails if it does.
	beforeState func() error
	mu          sync.Mutex
	writes      []*write
}

// write is all that one batch did.
type write struct {
	storage.WriteBatch
	history *history
	steps   []func(storage.WriteBatch) error
	ofState bool
}

func (h *history) BeginWrite() (storage.WriteBatch, error) {
	b, err := h.InMemoryBackend.BeginWrite()
	return &write{WriteBatch: b, history: h}, err
}

func (w *write) do(step func(storage.WriteBatch) error) error {
	w.steps = append(w.steps, step)
	return step(w.WriteBatch)
}

func (w *write) PutBatch(table storage.Table, entries []storage.KV) error {
	w.ofState = w.ofState || table == "states"
	return w.do(func(b storage.WriteBatch) error { return b.PutBatch(table, entries) })
}

func (w *write) DeleteBatch(table storage.Table, keys [][]byte) error {
	return w.do(func(b storage.WriteBatch) error { return b.DeleteBatch(table, keys) })
}

func (w *write) DeleteRange(table storage.Table, start, end []byte) error {
	return w.do(func(b storage.WriteBatch) error { return b.DeleteRange(table, start, end) })
}

func (w *write) Commit() error {
	if w.ofState && w.history.beforeState != nil {
		if err := w.history.beforeState(); err != nil {
			return err
		}
	}
	w.history.mu.Lock()
	defer w.history.mu.Unlock()
	w.history.writes = append(w.history.writes, w)
	return w.WriteBatch.Commit()
}

// after returns a backend with the first count writes only.
func (h *history) after(t *testing.T, count int) storage.Backend {
	t.Helper()
	backend := storage.NewInMemoryBackend()
	for _, w := range h.writes[:count] {
		b, err := backend.BeginWrite()
		check(t, err)
		for _, step := range w.steps {
			check(t, step(b))
		}
		check(t, b.Commit())
	}
	return backend
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newChain(t *testing.T, c *testchain.Chain, backend storage.Backend) *importer.Importer {
	t.Helper()
	i, err := importer.New(c.Config, store.New(c.Config, backend), &versioned.Block{Izar: c.Genesis.Signed},
		&versioned.State{Izar: c.Genesis.State}, testchain.AnySignature)
	check(t, err)
	return i
}

// reopen starts from what a backend has, at a slot.
func reopen(t *testing.T, c *testchain.Chain, backend storage.Backend, slot types.Slot) *importer.Importer {
	t.Helper()
	i, err := importer.Open(c.Config, store.New(c.Config, backend), testchain.AnySignature)
	check(t, err)
	check(t, i.OnTick(i.ForkChoice().SlotStartMs(slot)))
	check(t, i.Replay())
	return i
}

// add imports a block and its payload.
func add(i *importer.Importer, b *testchain.Block) error {
	if err := i.OnBlock(&versioned.Block{Izar: b.Signed}); err != nil {
		return err
	}
	envelope := &versioned.Envelope{Izar: b.Envelope}
	if _, err := i.CheckExecutionPayloadEnvelope(envelope); err != nil {
		return err
	}
	return i.OnPayloadStatus(envelope, execution.PayloadStatus{Validity: execution.Valid})
}

// follow imports blocks, each in its own slot.
func follow(t *testing.T, i *importer.Importer, blocks ...*testchain.Block) {
	t.Helper()
	for _, b := range blocks {
		check(t, i.OnTick(i.ForkChoice().SlotStartMs(b.Signed.Message.Slot)))
		check(t, add(i, b))
	}
}

// wantHead checks the head, and that its state can be had.
func wantHead(t *testing.T, i *importer.Importer, c *testchain.Chain, want *testchain.Block) {
	t.Helper()
	if head := i.ForkChoice().Head(); head.Root != want.Root {
		slot, _ := i.ForkChoice().Slot(head.Root)
		t.Fatalf("head %x of slot %d, want %x of slot %d", head.Root, slot, want.Root, want.Signed.Message.Slot)
	}
	s, err := i.State(want.Root)
	check(t, err)
	root, err := c.Config.SSZ().HashTreeRoot(s.Value())
	check(t, err)
	if root != want.Signed.Message.StateRoot {
		t.Fatalf("state root %x of the head, want %x", root, want.Signed.Message.StateRoot)
	}
}

// A node may lose its last writes with the power. Whichever was the last that it kept, it gets back to the chain, also
// if its disk is so slow that a state is saved over many blocks.
func TestCrashAfterAnyWrite(t *testing.T) {
	c := testchain.New(t)
	// The first slots of two epochs are empty, so that a block is finalized whose state was not saved when it came.
	blocks := c.Extend(c.Genesis, 15)
	for _, slot := range []types.Slot{17, 25} {
		blocks = append(blocks, c.Build(blocks[len(blocks)-1], slot, testchain.Options{}))
		blocks = append(blocks, c.Extend(blocks[len(blocks)-1], 6)...)
	}
	blocks = append(blocks, c.Extend(blocks[len(blocks)-1], 9)...)
	now := blocks[len(blocks)-1].Signed.Message.Slot + 1
	// Finality leaves both behind. If it comes with a block before the slot of the last, that is still stored for a moment.
	early := c.Build(blocks[9], 12, testchain.Options{Graffiti: 1, NoVotes: true})
	last := c.Build(blocks[9], now, testchain.Options{Graffiti: 1, NoVotes: true})
	for name, order := range map[string][]*testchain.Block{
		"early": slices.Concat(blocks[:12], []*testchain.Block{early}, blocks[12:]),
		"last":  slices.Concat(blocks[:12], []*testchain.Block{last}, blocks[12:]),
	} {
		for _, every := range []int{0, 3} {
			t.Run(fmt.Sprintf("%s/%d", name, every), func(t *testing.T) {
				t.Parallel()
				crashAfterAnyWrite(t, c, blocks, order, now, every)
			})
		}
	}
}

// crashAfterAnyWrite imports blocks in an order that has others too, and then all that is missing after each write. The
// disk takes a part of a state every few blocks, or at once if that is 0.
func crashAfterAnyWrite(t *testing.T, c *testchain.Chain, blocks, order []*testchain.Block, now types.Slot, every int) {
	kept := &history{InMemoryBackend: storage.NewInMemoryBackend()}
	i := newChain(t, c, kept)
	first := len(kept.writes)
	parts := make(chan struct{}, len(order))
	if every > 0 {
		kept.beforeState = func() error {
			<-parts
			return nil
		}
	}
	check(t, i.OnTick(i.ForkChoice().SlotStartMs(now)))
	for n, b := range order {
		check(t, add(i, b))
		if every > 0 && n%every == 0 {
			parts <- struct{}{}
		} else if every == 0 {
			i.Wait()
		}
	}
	close(parts)
	// The finalized state is saved, and then the store starts from it.
	for range 2 {
		i.Wait()
		check(t, i.OnTick(i.ForkChoice().SlotStartMs(now)))
	}
	tip := blocks[len(blocks)-1]
	wantHead(t, i, c, tip)
	finalized := i.ForkChoice().Finalized()
	if finalized.Epoch < 2 {
		t.Fatalf("finalized epoch %d", finalized.Epoch)
	}

	for count := range first {
		if _, err := importer.Open(c.Config, store.New(c.Config, kept.after(t, count)), testchain.AnySignature); !errors.Is(err, store.ErrEmpty) {
			t.Errorf("after %d writes of the first block: %v, want %v", count, err, store.ErrEmpty)
		}
	}
	if slot, _, err := store.New(c.Config, kept).Finalized(); err != nil || slot == 0 {
		t.Fatalf("the store starts from slot %d, %v", slot, err)
	}
	for count := first; count <= len(kept.writes); count++ {
		backend := kept.after(t, count)
		i := reopen(t, c, backend, now)
		if count == len(kept.writes) {
			wantHead(t, i, c, tip)
		}
		// Peers are not asked for what finality has settled.
		start := transition.ComputeStartSlotAtEpoch(c.Config, i.ForkChoice().Finalized().Epoch)
		for _, b := range blocks {
			if b.Signed.Message.Slot <= start {
				continue
			}
			if err := add(i, b); err != nil {
				t.Fatalf("after %d of %d writes: slot %d: %v", count, len(kept.writes), b.Signed.Message.Slot, err)
			}
		}
		wantHead(t, i, c, tip)
		if got := i.ForkChoice().Finalized(); got != finalized {
			t.Fatalf("after %d of %d writes: finalized %v, want %v", count, len(kept.writes), got, finalized)
		}
	}
}

// While the disk takes no state, the chain goes on, and what finality left behind is deleted. The store starts from the
// finalized block only once it has its state.
func TestStatesFail(t *testing.T) {
	c := testchain.New(t)
	var broken atomic.Bool
	kept := &history{InMemoryBackend: storage.NewInMemoryBackend(), beforeState: func() error {
		if broken.Load() {
			return errors.New("the disk is full")
		}
		return nil
	}}
	i := newChain(t, c, kept)
	st := store.New(c.Config, kept)
	broken.Store(true)
	blocks := c.Extend(c.Genesis, 40)
	fork := c.Build(blocks[1], 4, testchain.Options{Graffiti: 1, NoVotes: true})
	follow(t, i, blocks[:4]...)
	check(t, add(i, fork))
	follow(t, i, blocks[4:]...)
	wantHead(t, i, c, blocks[39])
	finalized := i.ForkChoice().Finalized().Root
	if slot, _, err := st.Finalized(); err != nil || slot != 0 || finalized == c.Genesis.Root {
		t.Fatalf("the store starts from slot %d, %v, without a state of a later block; finalized %x", slot, err, finalized)
	}
	if block, err := st.Block(fork.Root); err != nil || block != nil {
		t.Errorf("a block that finality left behind is stored: %v", err)
	}
	again := reopen(t, c, kept, 40)
	wantHead(t, again, c, blocks[39])

	// Neither is still saving a state when the disk takes them again.
	i.Wait()
	again.Wait()
	broken.Store(false)
	for range 2 {
		check(t, i.OnTick(i.ForkChoice().SlotStartMs(40)))
		i.Wait()
	}
	if _, root, err := st.Finalized(); err != nil || root != finalized {
		t.Errorf("the store starts from %x, %v, want %x", root, err, finalized)
	}
	// That of a later epoch was lost, and is saved again.
	tip := blocks[39]
	if has, err := st.HasState(40, tip.Root); err != nil || has {
		t.Fatalf("the state of slot 40 is stored: %v", err)
	}
	i = reopen(t, c, kept, 40)
	wantHead(t, i, c, tip)
	i.Wait()
	if has, err := st.HasState(40, tip.Root); err != nil || !has {
		t.Errorf("the state of slot 40 is not saved again: %v", err)
	}
}

// If each state takes longer to save than an epoch to import, as while a node with a slow disk catches up, the store still
// comes to start from later blocks, and deletes the states before them.
func TestStatesLag(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := testchain.New(t)
		kept := &history{InMemoryBackend: storage.NewInMemoryBackend()}
		i := newChain(t, c, kept)
		kept.beforeState = func() error {
			time.Sleep(50 * time.Millisecond)
			return nil
		}
		st := store.New(c.Config, kept)
		for _, b := range c.Extend(c.Genesis, 120) {
			follow(t, i, b)
			time.Sleep(5 * time.Millisecond)
		}
		// Saving a state takes 100 ms and importing an epoch 40, so the store is some epochs behind, but not ever more.
		slot, _, err := st.Finalized()
		check(t, err)
		if final, _ := i.ForkChoice().Slot(i.ForkChoice().Finalized().Root); final < 96 || slot+48 < final {
			t.Errorf("the store starts from slot %d, though slot %d is final", slot, final)
		}
		i.Wait()
		stored := 0
		for entry, err := range st.Chain(0) {
			check(t, err)
			if has, err := st.HasState(entry.Slot, entry.Root); err != nil {
				t.Fatal(err)
			} else if has {
				stored++
			}
		}
		if stored > 9 {
			t.Errorf("%d states are stored", stored)
		}
	})
}

// Without votes nothing is finalized, so a node holds all blocks, but not all their states. It also starts again from
// there, and finalizes once the votes are back.
func TestLongWithoutFinality(t *testing.T) {
	const epochs = 25
	c := testchain.New(t)
	perEpoch := int(c.Config.SlotsPerEpoch) //nolint:gosec // It is small.
	backend := storage.NewInMemoryBackend()
	i := newChain(t, c, backend)
	tip := c.Genesis
	for range epochs * perEpoch {
		tip = c.Build(tip, tip.Signed.Message.Slot+1, testchain.Options{NoVotes: true})
		follow(t, i, tip)
		if held := i.States(); held > 3*perEpoch+1 {
			t.Fatalf("%d states are held at slot %d", held, tip.Signed.Message.Slot)
		}
	}
	wantHead(t, i, c, tip)
	if epoch := i.ForkChoice().Finalized().Epoch; epoch != 0 {
		t.Fatalf("finalized epoch %d without votes", epoch)
	}

	i.Wait()
	// The states of an epoch are rebuilt from its first, which would take ever longer from the finalized one.
	first := 0
	for entry, err := range store.New(c.Config, backend).Chain(1) {
		check(t, err)
		if int(entry.Slot)%perEpoch != 0 { //nolint:gosec // It is small.
			continue
		}
		s, err := store.New(c.Config, backend).State(entry.Slot, entry.Root)
		check(t, err)
		if s != nil {
			first++
		}
	}
	if first != epochs {
		t.Errorf("the first states of %d epochs are stored, want %d", first, epochs)
	}

	i = reopen(t, c, backend, tip.Signed.Message.Slot)
	wantHead(t, i, c, tip)
	if held := i.States(); held > 3*perEpoch+1 {
		t.Errorf("%d states are held after a restart", held)
	}
	blocks := c.Extend(tip, 5*perEpoch)
	follow(t, i, blocks...)
	wantHead(t, i, c, blocks[len(blocks)-1])
	if epoch := i.ForkChoice().Finalized().Epoch; epoch < epochs {
		t.Errorf("finalized epoch %d after the votes came back, want at least %d", epoch, epochs)
	}
}

// A branch from far back, whose states are long gone, takes over once it has the votes.
func TestDeepReorg(t *testing.T) {
	c := testchain.New(t)
	backend := storage.NewInMemoryBackend()
	i := newChain(t, c, backend)
	trunk := c.Extend(c.Genesis, 4)
	follow(t, i, trunk...)
	var long []*testchain.Block
	tip := trunk[3]
	for range 92 {
		tip = c.Build(tip, tip.Signed.Message.Slot+1, testchain.Options{NoVotes: true, Graffiti: 1})
		long = append(long, tip)
	}
	follow(t, i, long...)
	wantHead(t, i, c, tip)

	late := []*testchain.Block{c.Build(trunk[3], 70, testchain.Options{NoVotes: true})}
	late = append(late, c.Extend(late[0], 26)...)
	for _, b := range late {
		check(t, add(i, b))
	}
	wantHead(t, i, c, late[len(late)-1])
	wantHead(t, reopen(t, c, backend, 96), c, late[len(late)-1])

	more := c.Extend(late[len(late)-1], 24)
	follow(t, i, more...)
	wantHead(t, i, c, more[23])
	if i.ForkChoice().Finalized().Epoch == 0 {
		t.Fatal("nothing is finalized")
	}
	st := store.New(c.Config, backend)
	for _, b := range long {
		if block, err := st.Block(b.Root); err != nil || block != nil {
			t.Fatalf("block of slot %d is still stored (%v), though finality left it behind", b.Signed.Message.Slot, err)
		}
	}
}

// States hold a list together with their parent's, and none changes by what comes after it.
func TestStatesShareLists(t *testing.T) {
	c := testchain.New(t)
	i := newChain(t, c, storage.NewInMemoryBackend())
	blocks := c.Extend(c.Genesis, 2*int(c.Config.SlotsPerEpoch)) //nolint:gosec // It is small.
	follow(t, i, blocks...)
	shared := 0
	for n, b := range blocks[1:] {
		s, parent := i.RecentState(b.Root).Izar, i.RecentState(blocks[n].Root).Izar
		if &s.Validators[0] == &parent.Validators[0] {
			shared++
		} else if slices.Equal(s.Validators, parent.Validators) {
			t.Errorf("the state of slot %d has its parent's validators once more", s.Slot)
		}
		root, err := c.Config.SSZ().HashTreeRoot(s)
		check(t, err)
		if root != b.Signed.Message.StateRoot {
			t.Errorf("the state of slot %d changed after its block", s.Slot)
		}
	}
	if shared == 0 {
		t.Error("no state shares its validators")
	}
}
