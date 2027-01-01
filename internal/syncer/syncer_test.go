package syncer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/chain"
	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/core/p2p/host"
	"github.com/geanlabs/gean/internal/core/p2p/memnet"
	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/p2p"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
)

// simulation is a network of nodes at one slot.
type simulation struct {
	t       *testing.T
	config  *types.Config
	genesis anchor
	// blocks is nil unless the chain is one of Izar.
	blocks  *testchain.Chain
	network *memnet.Network
	clock   *clock.Fake
	count   int
}

func newSimulation(t *testing.T, blocks *testchain.Chain, slot types.Slot) *simulation {
	s := newSimulationOn(t, blocks.Config, anchor{&versioned.Block{Izar: blocks.Genesis.Signed}, &versioned.State{Izar: blocks.Genesis.State}}, slot)
	s.blocks = blocks
	return s
}

// anchor is a block to start from, with its post state.
type anchor struct {
	block *versioned.Block
	state *versioned.State
}

// newSimulationOn is newSimulation for a genesis of any fork.
func newSimulationOn(t *testing.T, config *types.Config, genesis anchor, slot types.Slot) *simulation {
	network := memnet.New()
	t.Cleanup(func() { _ = network.Close() })
	start := genesis.state.GenesisTime()*1000 + uint64(slot)*config.SlotDurationMs
	return &simulation{t: t, config: config, genesis: genesis, network: network, clock: clock.NewFake(clock.FromUnixMilli(start))}
}

type node struct {
	*simulation
	chain   *chain.Chain
	host    *host.Host
	syncer  *Syncer
	stop    func()
	running sync.WaitGroup
}

type options struct {
	backend storage.Backend
	// anchor is the block to start from, unless the backend has a chain.
	anchor *testchain.Block
	// from is the same for a block of any fork.
	from *anchor
	// groups is how many custody groups it has, or 0 for all.
	groups uint64
	// serve, when set, answers peers in place of the chain.
	serve func(*chain.Chain) p2p.Node
}

// newNode starts a node that keeps all columns, and samples the first four.
func (s *simulation) newNode(o options) *node {
	t, config := s.t, s.config
	t.Helper()
	if o.backend == nil {
		o.backend = storage.NewInMemoryBackend()
	}
	if o.groups == 0 {
		o.groups = config.NumberOfCustodyGroups
	}
	from := s.genesis
	if o.anchor != nil {
		from = anchor{&versioned.Block{Izar: o.anchor.Signed}, &versioned.State{Izar: o.anchor.State}}
	}
	if o.from != nil {
		from = *o.from
	}
	st := store.New(config, o.backend)
	i, err := importer.Open(config, st, testchain.AnySignature)
	if errors.Is(err, store.ErrEmpty) {
		i, err = importer.New(config, st, from.block, from.state, testchain.AnySignature)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(i.OnTick(clock.UnixMilli(s.clock)), i.Replay()); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	s.count++
	path := filepath.Join(t.TempDir(), "node.key")
	if err := os.WriteFile(path, []byte(strings.Repeat(fmt.Sprintf("%02x", s.count), 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := host.New(ctx, host.Config{NodeKeyPath: path, Network: s.network, SeenTTL: time.Minute, Scoring: p2p.Scoring(config)})
	if err != nil {
		t.Fatal(err)
	}
	n := &node{simulation: s, host: h}
	genesis := s.genesis.state
	if n.chain, err = chain.New(ctx, chain.Options{
		Config: config, Importer: i, Store: st, Engine: testchain.NewEngine(config), Clock: s.clock,
		GenesisRoot: genesis.GenesisValidatorsRoot(), GenesisTimeMs: genesis.GenesisTime() * 1000,
		Sampled: []types.ColumnIndex{0, 1, 2, 3}, Custody: chain.Custody{MetaData: p2p.MetaData{CustodyGroupCount: o.groups}},
		Wanted: func(from peer.ID, missing validate.Missing) { n.syncer.Want(from, missing) },
	}); err != nil {
		t.Fatal(err)
	}
	var serve p2p.Node = n.chain
	if o.serve != nil {
		serve = o.serve(n.chain)
	}
	n.syncer = New(ctx, n.chain, p2p.New(ctx, config, h, genesis.GenesisValidatorsRoot(), time.Time{}, serve))
	n.syncer.poll = 5 * time.Millisecond

	n.running.Go(n.chain.Run)
	n.stop = func() {
		cancel()
		n.running.Wait()
		h.Close()
	}
	t.Cleanup(n.stop)
	return n
}

// sync starts the node's syncer.
func (n *node) sync() { n.running.Go(n.syncer.Run) }

func (n *node) connect(others ...*node) {
	n.t.Helper()
	for _, other := range others {
		if err := n.host.ConnectPeer(n.t.Context(), peer.AddrInfo{ID: other.host.PeerID(), Addrs: other.host.Addrs()}); err != nil {
			n.t.Fatal(err)
		}
	}
}

func (n *node) importAll(blocks ...*testchain.Block) {
	n.t.Helper()
	for _, b := range blocks {
		if err := errors.Join(n.chain.ImportBlock(n.t.Context(), &versioned.Block{Izar: b.Signed}), n.chain.AddColumns(n.t.Context(), b.Columns),
			n.chain.ImportPayload(n.t.Context(), &versioned.Envelope{Izar: b.Envelope})); err != nil {
			n.t.Fatal(err)
		}
	}
}

func (n *node) eventually(what string, ok func() bool) {
	n.t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			n.t.Fatalf("%s: not after 20 seconds; status %+v", what, n.chain.Status())
		}
	}
}

func (n *node) waitForHead(b *testchain.Block) {
	n.t.Helper()
	n.eventually(fmt.Sprintf("head at slot %d", b.Signed.Message.Slot), func() bool { return n.chain.Status().HeadRoot == b.Root })
}

// slots returns the slots of what a chain has in a range.
func (n *node) slots(objects p2p.Objects) (slots []types.Slot) {
	n.t.Helper()
	for object, err := range objects {
		if err != nil {
			n.t.Fatal(err)
		}
		slots = append(slots, object.Slot)
	}
	return slots
}

// longChain returns a chain of 70 blocks that finalizes. Some have blobs, one payload is left out, and
// after slot 40 come 20 empty slots.
func longChain(c *testchain.Chain) []*testchain.Block {
	blocks := c.Extend(c.Genesis, 10)
	last := func() *testchain.Block { return blocks[len(blocks)-1] }
	blocks = append(blocks, c.Build(last(), 11, testchain.Options{Empty: true, Blobs: 1}))
	blocks = append(blocks, c.Build(last(), 12, testchain.Options{Blobs: 2}))
	blocks = append(blocks, c.Extend(last(), 28)...)
	blocks = append(blocks, c.Build(last(), 61, testchain.Options{Blobs: 1}))
	return append(blocks, c.Extend(last(), 29)...)
}

// same checks that two nodes have the same chain on disk from a slot on, columns included.
func (n *node) same(other *node, from types.Slot) {
	n.t.Helper()
	n.sameIn(other, from, 1000)
}

// sameIn is same for count slots.
func (n *node) sameIn(other *node, from types.Slot, count uint64) {
	n.t.Helper()
	sampled := []types.ColumnIndex{0, 1, 2, 3}
	for what, get := range map[string]func(*chain.Chain) p2p.Objects{
		"blocks":   func(c *chain.Chain) p2p.Objects { return c.BlocksByRange(from, count) },
		"payloads": func(c *chain.Chain) p2p.Objects { return c.EnvelopesByRange(from, count) },
		"columns":  func(c *chain.Chain) p2p.Objects { return c.ColumnsByRange(from, count, sampled) },
	} {
		if got, want := n.slots(get(n.chain)), n.slots(get(other.chain)); !slices.Equal(got, want) || from == 0 && len(want) == 0 {
			n.t.Errorf("%s of slots %v, want %v", what, got, want)
		}
	}
}

func TestSyncFromGenesis(t *testing.T) {
	blocks := testchain.New(t)
	chain := longChain(blocks)
	s := newSimulation(t, blocks, 91)
	server, client := s.newNode(options{}), s.newNode(options{})
	server.importAll(chain...)
	client.connect(server)
	client.sync()
	client.waitForHead(chain[len(chain)-1])
	client.eventually("the last payload", func() bool { return len(client.slots(client.chain.EnvelopesByRange(90, 1))) == 1 })
	client.same(server, 0)
}

// The head is on a fork that the peers left behind long ago.
func TestSyncFromFork(t *testing.T) {
	blocks := testchain.New(t)
	common := blocks.Extend(blocks.Genesis, 5)
	minority := []*testchain.Block{blocks.Build(common[4], 6, testchain.Options{Graffiti: 1})}
	for slot := types.Slot(7); slot <= 45; slot++ {
		minority = append(minority, blocks.Build(minority[len(minority)-1], slot, testchain.Options{Graffiti: 1, NoVotes: true}))
	}
	majority := blocks.Extend(common[4], 60)
	s := newSimulation(t, blocks, 66)
	server, client := s.newNode(options{}), s.newNode(options{})
	server.importAll(append(common, majority...)...)
	client.importAll(append(common, minority...)...)
	client.connect(server)
	client.sync()
	client.waitForHead(majority[len(majority)-1])
}

// A node that starts from a finalized block gets the rest of the chain, both ways, and goes on from
// where it was when it is killed on the way.
func TestSyncFromCheckpoint(t *testing.T) {
	blocks := testchain.New(t)
	chain := longChain(blocks)
	s := newSimulation(t, blocks, 91)
	server := s.newNode(options{})
	server.importAll(chain...)

	backend := storage.NewInMemoryBackend()
	for _, head := range []types.Slot{40, 70, 80} {
		client := s.newNode(options{backend: backend, anchor: chain[31]})
		client.connect(server)
		client.sync()
		client.eventually(fmt.Sprintf("past slot %d", head), func() bool { return client.chain.Status().HeadSlot >= head })
		client.stop()
	}
	client := s.newNode(options{backend: backend})
	client.connect(server)
	client.sync()
	client.waitForHead(chain[len(chain)-1])
	client.eventually("the first block", func() bool { return client.chain.Status().EarliestAvailableSlot == 0 })
	client.eventually("the last payload", func() bool { return len(client.slots(client.chain.EnvelopesByRange(90, 1))) == 1 })
	client.same(server, 0)
}

// A node that comes to keep more columns fetches those of the blocks that it has, and until then says which lack them.
func TestKeepMoreColumns(t *testing.T) {
	blocks := testchain.New(t)
	chain := longChain(blocks)
	s := newSimulation(t, blocks, 42)
	server, client := s.newNode(options{}), s.newNode(options{groups: 4})
	server.importAll(chain[:40]...)
	client.connect(server)
	client.sync()
	client.waitForHead(chain[39])

	more := []types.ColumnIndex{0, 1, 2, 3, 4, 5, 6, 7}
	if ok, err := client.chain.KeepMore(t.Context(), 8, more); !ok || err != nil {
		t.Fatalf("keeps more: %t, %v", ok, err)
	}
	if got := client.chain.Status().EarliestAvailableSlot; got != 40 {
		t.Errorf("all is available from slot %d, want the head's, 40", got)
	}
	s.clock.Advance(time.Duration(49*blocks.Config.SlotDurationMs) * time.Millisecond)
	server.importAll(chain[40:]...)
	client.waitForHead(chain[len(chain)-1])
	client.eventually("the lacking columns", func() bool { return client.chain.Status().EarliestAvailableSlot == 0 })
	for _, column := range more {
		of := []types.ColumnIndex{column}
		if got, want := client.slots(client.chain.ColumnsByRange(0, 1000, of)), server.slots(server.chain.ColumnsByRange(0, 1000, of)); !slices.Equal(got, want) || len(want) < 2 {
			t.Errorf("column %d of slots %v, want %v", column, got, want)
		}
	}
}

// A message near the head that builds on what is missing has that looked up.
func TestLookUp(t *testing.T) {
	blocks := testchain.New(t)
	chain := blocks.Extend(blocks.Genesis, 8)
	chain = append(chain, blocks.Build(chain[7], 9, testchain.Options{Blobs: 1}))
	s := newSimulation(t, blocks, 10)
	server, client := s.newNode(options{}), s.newNode(options{})
	server.importAll(chain...)
	client.connect(server)
	client.eventually("server known", func() bool { return len(client.syncer.network.Peers()) == 1 })
	client.syncer.Want(server.host.PeerID(), validate.Missing{Block: chain[8].Root})
	client.waitForHead(chain[8])
	client.syncer.Want("", validate.Missing{Block: chain[8].Root, Payload: true})
	client.eventually("the payload waits for columns", func() bool {
		waiting, err := client.chain.WaitingFor(t.Context())
		return err == nil && len(waiting) == 1
	})
	client.syncer.Want("", validate.Missing{Block: types.Root{1}}) // Nobody has it.
	client.eventually("the payload", func() bool {
		client.syncer.fetchWaitedFor()
		return len(client.slots(client.chain.EnvelopesByRange(9, 1))) == 1
	})
}

// A block that nobody has is not the fault of the peers that are asked for it, but of the one that built on it.
func TestLookUpOfUnknownBlock(t *testing.T) {
	blocks := testchain.New(t)
	s := newSimulation(t, blocks, 1)
	client, sender, other := s.newNode(options{}), s.newNode(options{}), s.newNode(options{})
	client.connect(sender, other)
	client.eventually("peers known", func() bool { return len(client.syncer.network.Peers()) == 2 })
	err := client.syncer.lookUp(sender.host.PeerID(), validate.Missing{Block: types.Root{1}})
	client.syncer.mu.Lock()
	defer client.syncer.mu.Unlock()
	if _, ok := client.syncer.cooling[sender.host.PeerID()]; !ok || len(client.syncer.cooling) != 1 || !errors.Is(err, errLacks) {
		t.Errorf("peers left alone: %v, %v, want only the sender %s", client.syncer.cooling, err, sender.host.PeerID())
	}
}

// liar claims a head that it does not serve as it should.
type liar struct {
	*chain.Chain
	head   *testchain.Block
	answer p2p.Objects
}

func (l liar) Status() p2p.Status {
	status := l.Chain.Status()
	status.HeadRoot, status.HeadSlot = l.head.Root, l.head.Signed.Message.Slot
	return status
}

func (l liar) BlocksByRange(start types.Slot, _ uint64) p2p.Objects {
	if start > 1 {
		return func(func(p2p.Object, error) bool) {}
	}
	return l.answer
}

func TestSyncDespiteLiars(t *testing.T) {
	blocks := testchain.New(t)
	good := blocks.Extend(blocks.Genesis, 40)
	head := good[39]
	invalid := *good[0].Signed
	invalid.Message.StateRoot[0]++
	encoded, err := blocks.Config.SSZ().MarshalSSZ(&invalid)
	if err != nil {
		t.Fatal(err)
	}
	s := newSimulation(t, blocks, 41)
	client := s.newNode(options{})
	var liars []*node
	for _, answer := range []p2p.Objects{
		func(func(p2p.Object, error) bool) {},
		func(yield func(p2p.Object, error) bool) { yield(p2p.Object{Slot: 1, SSZ: encoded}, nil) },
		func(yield func(p2p.Object, error) bool) { yield(p2p.Object{Slot: 1, SSZ: []byte("junk")}, nil) },
	} {
		liars = append(liars, s.newNode(options{serve: func(c *chain.Chain) p2p.Node { return liar{c, head, answer} }}))
	}
	client.connect(liars...)
	client.sync()
	client.eventually("no peer is trusted", func() bool {
		client.syncer.mu.Lock()
		defer client.syncer.mu.Unlock()
		return len(client.syncer.cooling) == len(liars)
	})
	if status := client.chain.Status(); status.HeadSlot != 0 {
		t.Fatalf("status %+v", status)
	}
	server := s.newNode(options{})
	server.importAll(good...)
	client.connect(server)
	client.waitForHead(head)
}

// forger changes each payload in a way that only its hash shows.
type forger struct{ *chain.Chain }

func (f forger) EnvelopesByRoot(roots []types.Root) p2p.Objects {
	return func(yield func(p2p.Object, error) bool) {
		for object, err := range f.Chain.EnvelopesByRoot(roots) {
			var envelope izar.SignedExecutionPayloadEnvelope
			if err == nil {
				err = f.Config.SSZ().UnmarshalSSZ(&envelope, object.SSZ)
			}
			if err == nil {
				envelope.Message.Payload.ReceiptsRoot[0]++
				object.SSZ, err = f.Config.SSZ().MarshalSSZ(&envelope)
			}
			if !yield(object, err) {
				return
			}
		}
	}
}

func TestBackfillRefusesForgedPayloads(t *testing.T) {
	blocks := testchain.New(t)
	good := blocks.Extend(blocks.Genesis, 32)
	s := newSimulation(t, blocks, 33)
	bad, client := s.newNode(options{serve: func(c *chain.Chain) p2p.Node { return forger{c} }}), s.newNode(options{anchor: good[31]})
	bad.importAll(good...)
	client.connect(bad)
	client.sync()
	client.eventually("the forger is not trusted", func() bool {
		client.syncer.mu.Lock()
		defer client.syncer.mu.Unlock()
		return len(client.syncer.cooling) == 1
	})
	if oldest := client.chain.Status().EarliestAvailableSlot; oldest != 32 {
		t.Fatalf("stored the chain from slot %d on", oldest)
	}
	server := s.newNode(options{})
	server.importAll(good...)
	client.connect(server)
	client.eventually("the first block", func() bool { return client.chain.Status().EarliestAvailableSlot == 0 })
	// Nothing here needs the payload of the block it started from, the head.
	if payloads := client.slots(client.chain.EnvelopesByRange(0, 100)); len(payloads) != 31 {
		t.Errorf("payloads of slots %v, want 1 to 31", payloads)
	}
}

// The slot at which the epoch of the checkpoint starts is empty, so its block is of the epoch before, of
// which another block is the checkpoint.
func TestSyncFromCheckpointBeforeEmptySlot(t *testing.T) {
	blocks := testchain.New(t)
	good := blocks.Extend(blocks.Genesis, 15)
	good = append(good, blocks.Build(good[14], 17, testchain.Options{}))
	good = append(good, blocks.Extend(good[15], 30)...)
	s := newSimulation(t, blocks, 48)
	server := s.newNode(options{})
	server.importAll(good...)

	backend := storage.NewInMemoryBackend()
	for range 2 { // The second time from the store.
		client := s.newNode(options{backend: backend, anchor: good[14]})
		if status := client.chain.Status(); status.FinalizedEpoch != 2 || status.FinalizedRoot != good[14].Root {
			t.Fatalf("finalized epoch %d, block %x, want 2, %x", status.FinalizedEpoch, status.FinalizedRoot, good[14].Root)
		}
		if server.chain.Conflicts(client.chain.Status().FinalizedEpoch, client.chain.Status().FinalizedRoot) {
			t.Fatal("the server takes the client to be on another chain")
		}
		client.stop()
	}
	client := s.newNode(options{backend: backend})
	client.connect(server)
	client.sync()
	client.waitForHead(good[len(good)-1])
}
