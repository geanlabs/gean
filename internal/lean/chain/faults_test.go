package chain

import (
	"errors"
	"testing"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/lean/store"
	"github.com/geanlabs/gean/internal/lean/types"
)

// Blocks that anyone could have made do not have states made for them, nor push out those in memory.
func TestJunkBlocks(t *testing.T) {
	c := newChain(t, 40)
	head := c.Status().Head
	b := build(t, c, at(t, c, 10).Root, 41, nil)
	c.states = nil
	_, err := c.State(head.Root)
	must(t, err)
	before := len(c.states)
	if err := c.AddBlock(b); !errors.Is(err, ErrBlockProof) {
		t.Errorf("block without a proof: %v", err)
	}
	b.Block.Body.Attestations = make([]types.AggregatedAttestation, types.MaxAttestationsData+1)
	if err := c.AddBlock(b); !errors.Is(err, ErrBlockContent) {
		t.Errorf("block with too many votes: %v", err)
	}
	b = &types.SignedBlock{Block: types.Block{Slot: 41, ProposerIndex: 1 << 40, ParentRoot: head.Root}}
	if err := c.VerifyBlock(b); !errors.Is(err, ErrBlockContent) {
		t.Errorf("block of an unknown proposer: %v", err)
	}
	old := &types.SignedBlock{Block: types.Block{Slot: 40, ParentRoot: head.Root}}
	if err := c.AddBlock(old); !errors.Is(err, ErrBlockContent) {
		t.Errorf("block at its parent's slot: %v", err)
	}
	if len(c.states) != before {
		t.Errorf("%d states in memory, not %d", len(c.states), before)
	}
}

func TestStatesInMemory(t *testing.T) {
	c := newChain(t, 40)
	// All of them come out right when they are made again, the last of many too.
	for slot := types.Slot(1); slot <= 40; slot++ {
		c.states = nil
		root := at(t, c, slot).Root
		state, err := c.State(root)
		must(t, err)
		got, err := state.HashTreeRoot()
		must(t, err)
		b, err := c.store.Block(root)
		must(t, err)
		if got != b.StateRoot {
			t.Errorf("state of slot %d has root %x, not %x", slot, got, b.StateRoot)
		}
	}
	var s states
	for i := range byte(maxStates) {
		s.add(types.Root{i}, new(types.State))
	}
	s.get(types.Root{0})
	s.add(types.Root{99}, new(types.State))
	if s.get(types.Root{0}) == nil || s.get(types.Root{1}) != nil {
		t.Error("the state used last went before one used earlier")
	}
}

// A network whose nodes all start from a state that is not of genesis goes on justifying.
func TestNetworkFromState(t *testing.T) {
	network := newNetwork()
	c := open(t, network, storage.NewInMemoryBackend())
	extend(t, c, 50)
	finalized := c.Status().Finalized
	state, err := c.State(finalized.Root)
	must(t, err)
	if state.LatestJustified.Slot >= finalized.Slot {
		t.Fatal("its justified block is not from before it")
	}
	db := storage.NewInMemoryBackend()
	c, err = Open(network, store.New(db), state)
	must(t, err)
	for slot := finalized.Slot + 1; slot <= finalized.Slot+10; slot++ {
		must(t, c.Tick(uint64(slot)*types.IntervalsPerSlot))
		p, err := c.Propose(slot, 3)
		must(t, err)
		must(t, c.AddOwnBlock(&types.SignedBlock{Block: p.Block}))
		data, err := c.Vote(slot)
		must(t, err)
		proof := types.SingleMessageAggregate{Participants: types.BitlistOf(0, 1, 2, 3)}
		must(t, c.Tick(uint64(slot)*types.IntervalsPerSlot+2))
		must(t, c.AddOwnProof(&types.SignedAggregatedAttestation{Data: *data, Proof: proof}))
	}
	if got := c.Status(); got.Finalized.Slot < finalized.Slot+7 {
		t.Errorf("%+v, from %d on", got, finalized.Slot)
	}
	if _, err := c.Range(finalized.Slot-1, finalized.Slot+5); !errors.Is(err, ErrPruned) {
		t.Errorf("blocks from before the start: %v", err)
	}
	if got := open(t, network, db).Status(); got.Finalized != c.Status().Finalized {
		t.Errorf("opened again: %+v", got)
	}

	for name, change := range map[string]func(*types.State){
		"another state root":        func(s *types.State) { s.LatestBlockHeader.StateRoot = types.Root{1} },
		"another justified block":   func(s *types.State) { s.LatestJustified.Root = types.Root{1} },
		"a justified slot too high": func(s *types.State) { s.HistoricalBlockHashes = nil },
	} {
		bad := state.Copy()
		change(bad)
		if _, err := Open(network, store.New(storage.NewInMemoryBackend()), bad); err == nil {
			t.Errorf("started from a state with %s", name)
		}
	}
	// Empty slots after the block do not matter.
	root, err := state.HashTreeRoot()
	must(t, err)
	later := state.Copy()
	later.Slot, later.LatestBlockHeader.StateRoot = later.Slot+3, root
	other, err := Open(network, store.New(storage.NewInMemoryBackend()), later)
	must(t, err)
	if got := other.Status().Head; got != finalized {
		t.Errorf("started at %+v, not %+v", got, finalized)
	}
}

// failing is a database that a write to fails when fail is set, if it changes the finalized chain.
type failing struct {
	storage.Backend
	fail *bool
}

type failingBatch struct {
	storage.WriteBatch
	fail      *bool
	finalizes bool
}

var errDisk = errors.New("disk is full")

func (f failing) BeginWrite() (storage.WriteBatch, error) {
	batch, err := f.Backend.BeginWrite()
	return &failingBatch{WriteBatch: batch, fail: f.fail}, err
}

func (b *failingBatch) PutBatch(table storage.Table, kvs []storage.KV) error {
	b.finalizes = b.finalizes || table == "lean_finalized"
	return b.WriteBatch.PutBatch(table, kvs)
}

func (b *failingBatch) Commit() error {
	if *b.fail && b.finalizes {
		return errDisk
	}
	return b.WriteBatch.Commit()
}

// The chain is as it should be on disk after a write that failed is made up for.
func TestFailedWrite(t *testing.T) {
	network, fail := newNetwork(), false
	db := failing{storage.NewInMemoryBackend(), &fail}
	c := open(t, network, db)
	extend(t, c, 30)
	side := build(t, c, at(t, c, 29).Root, 31, nil)
	must(t, c.Tick(31*types.IntervalsPerSlot))
	must(t, c.AddOwnBlock(side))
	extend(t, c, 31+settleSlots)
	fail = true
	failed := 0
	for slot := c.Status().Head.Slot + 1; slot < 40+settleSlots; slot++ {
		vote, err := c.Vote(slot - 1)
		must(t, err)
		must(t, c.Tick(uint64(slot)*types.IntervalsPerSlot))
		err = c.AddOwnBlock(build(t, c, c.Status().Head.Root, slot, []types.AttestationData{*vote}, 0, 1, 2, 3))
		if errors.Is(err, errDisk) {
			failed++
		} else {
			must(t, err)
		}
		c.safe = c.head
	}
	if failed == 0 {
		t.Fatal("no write failed")
	}
	fail = false
	extend(t, c, 45+settleSlots)
	if ok, err := c.Has(rootOf(t, side)); ok || err != nil {
		t.Errorf("the branch that finality left behind is still there: %v", err)
	}
	last := c.Status().Head.Slot
	c = open(t, network, db)
	for _, b := range c.Tree() {
		if _, err := c.State(b.Root); err != nil {
			t.Error(err)
		}
	}
	blocks, err := c.Range(0, last+1)
	must(t, err)
	if len(blocks) != int(last)+1 {
		t.Errorf("%d blocks up to slot %d", len(blocks), last)
	}
	if blocks, err = c.Range(3, 6); err != nil || len(blocks) != 3 || blocks[0].Slot != 3 {
		t.Errorf("slots 3 to 5: %+v, %v", blocks, err)
	}
}

// Many proofs of one vote do not push out the others, or each other.
func TestManyProofs(t *testing.T) {
	var p votePool
	other := vote{types.Root{1}, &types.AttestationData{Slot: 1}}
	p.add(other, types.SingleMessageAggregate{Participants: types.BitlistOf(500)}, 64)
	many := vote{types.Root{2}, &types.AttestationData{Slot: 1}}
	p.add(many, types.SingleMessageAggregate{Participants: types.BitlistOf(400, 401)}, 64)
	for i := range types.ValidatorIndex(200) {
		p.add(many, types.SingleMessageAggregate{Participants: types.BitlistOf(i)}, 64)
	}
	if len(p.votes) != 2 || len(p.votes[1].Proofs) != 32 || p.votes[1].Proofs[0].Participants.Count() != 2 {
		t.Errorf("%d votes, %d proofs of the last", len(p.votes), len(p.votes[len(p.votes)-1].Proofs))
	}
}
