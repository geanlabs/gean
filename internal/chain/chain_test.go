package chain

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/p2p"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/store"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
)

// testEngine judges every payload valid, unless told otherwise.
type testEngine struct {
	*testchain.Engine
	mu      sync.Mutex
	down    bool
	invalid map[types.Hash32]bool
	head    execution.ForkchoiceState
	// heads has every head payload that it was told, in order.
	heads []types.Hash32
	// columns are what it has of public transactions.
	columns []*izar.DataColumnSidecar
	// blobs is how many blobs of zeros it has of them.
	blobs int
	// corrupt has it build payloads that are not those of their hash.
	corrupt bool
}

func (e *testEngine) set(f func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	f()
}

func (e *testEngine) status(hash types.Hash32) (execution.PayloadStatus, error) {
	if e.down {
		return execution.PayloadStatus{}, errors.New("connection refused")
	}
	if e.invalid[hash] {
		return execution.PayloadStatus{Validity: execution.Invalid}, nil
	}
	return execution.PayloadStatus{Validity: execution.Valid}, nil
}

func (e *testEngine) NewPayload(_ context.Context, request *izar.NewPayloadRequest) (execution.PayloadStatus, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.status(request.ExecutionPayload.BlockHash)
}

func (e *testEngine) ForkchoiceUpdated(ctx context.Context, state execution.ForkchoiceState, attributes *execution.PayloadAttributes, custody *[16]byte) (
	execution.PayloadStatus, *execution.PayloadID, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.down {
		e.head, e.heads = state, append(e.heads, state.Head)
	}
	status, err := e.status(state.Head)
	if err != nil {
		return status, nil, err
	}
	_, id, err := e.Engine.ForkchoiceUpdated(ctx, state, attributes, custody)
	return status, id, err
}

func (e *testEngine) GetPayload(ctx context.Context, id execution.PayloadID, slot types.Slot) (*execution.BuiltPayload, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	built, err := e.Engine.GetPayload(ctx, id, slot)
	if err == nil && e.corrupt {
		built.Payload.GasUsed++
	}
	return built, err
}

func (e *testEngine) GetColumns(_ context.Context, blobs []types.VersionedHash, columns []types.ColumnIndex) ([]*izar.DataColumnSidecar, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var had []*izar.DataColumnSidecar
	for _, column := range e.columns {
		if len(column.Column) == len(blobs) && slices.Contains(columns, column.Index) {
			had = append(had, &izar.DataColumnSidecar{Index: column.Index, Column: column.Column, KZGProofs: column.KZGProofs})
		}
	}
	return had, nil
}

func (e *testEngine) GetBlobs(_ context.Context, hashes []types.VersionedHash) (blobs [][]byte, proofs []types.KZGProof, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(hashes) != e.blobs {
		return nil, nil, nil
	}
	for range hashes {
		blobs = append(blobs, make([]byte, 131072))
	}
	return blobs, slices.Repeat([]types.KZGProof{{0xc0}}, len(hashes)*da.NumberOfColumns), nil
}

type testNode struct {
	*Chain
	t      *testing.T
	blocks *testchain.Chain
	engine *testEngine
	clock  *clock.Fake
	wanted chan validate.Missing
}

// newNode runs a chain that starts from a genesis block, at a slot. It samples columns 0 to 3.
func newNode(t *testing.T, blocks *testchain.Chain, slot types.Slot) *testNode {
	t.Helper()
	engine := &testEngine{Engine: testchain.NewEngine(blocks.Config), invalid: map[types.Hash32]bool{}}
	n := newNodeWith(t, blocks, slot, engine, testchain.AnySignature)
	n.engine = engine
	return n
}

func newNodeWith(t *testing.T, blocks *testchain.Chain, slot types.Slot, engine Engine, verify transition.SignatureVerifier,
	change ...func(*Options)) *testNode {
	t.Helper()
	genesis := blocks.Genesis
	n := newNodeOn(t, blocks.Config, &versioned.Block{Izar: genesis.Signed}, &versioned.State{Izar: genesis.State}, slot, engine, verify, change...)
	n.blocks = blocks
	return n
}

// newNodeOn is newNodeWith for a genesis of any fork.
func newNodeOn(t *testing.T, config *types.Config, genesis *versioned.Block, state *versioned.State, slot types.Slot, engine Engine,
	verify transition.SignatureVerifier, change ...func(*Options)) *testNode {
	t.Helper()
	genesisMs := state.GenesisTime() * 1000
	n := &testNode{
		t:      t,
		clock:  clock.NewFake(clock.FromUnixMilli(genesisMs + uint64(slot)*config.SlotDurationMs)),
		wanted: make(chan validate.Missing, 100),
	}
	st := store.New(config, storage.NewInMemoryBackend())
	i, err := importer.New(config, st, genesis, state, verify)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	options := Options{
		Config: config, Importer: i, Store: st, Engine: engine, Clock: n.clock,
		GenesisRoot: state.GenesisValidatorsRoot(), GenesisTimeMs: genesisMs, Sampled: []types.ColumnIndex{0, 1, 2, 3},
		Wanted: func(_ peer.ID, missing validate.Missing) { n.wanted <- missing },
		Submit: func(_ context.Context, column any) error { return n.gossip(column) },
	}
	for _, f := range change {
		f(&options)
	}
	n.Chain, err = New(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); n.Run() }()
	t.Cleanup(func() { cancel(); <-done })
	return n
}

// gossip hands the chain a message as the network does. It returns why the message was refused.
func (n *testNode) gossip(message any) error {
	n.t.Helper()
	var check func(*validate.Checker) (*validate.Pending, error)
	now := clock.UnixMilli(n.clock)
	switch m := message.(type) {
	case *fulu.SignedBeaconBlock:
		check = func(c *validate.Checker) (*validate.Pending, error) {
			return c.BeaconBlock(&versioned.Block{Fulu: m}, now)
		}
	case *fulu.DataColumnSidecar:
		check = func(c *validate.Checker) (*validate.Pending, error) {
			return c.FuluDataColumnSidecar(m, uint64(m.Index)%n.Config.DataColumnSidecarSubnetCount, now)
		}
	case *izar.SignedBeaconBlock:
		check = func(c *validate.Checker) (*validate.Pending, error) {
			return c.BeaconBlock(&versioned.Block{Izar: m}, now)
		}
	case *izar.SignedExecutionPayloadEnvelope:
		check = func(c *validate.Checker) (*validate.Pending, error) {
			return c.ExecutionPayloadEnvelope(&versioned.Envelope{Izar: m})
		}
	case *izar.DataColumnSidecar:
		check = func(c *validate.Checker) (*validate.Pending, error) {
			return c.DataColumnSidecar(m, uint64(m.Index)%n.Config.DataColumnSidecarSubnetCount, now)
		}
	case *izar.SingleAttestation:
		check = func(c *validate.Checker) (*validate.Pending, error) {
			return c.Attestation(&versioned.SingleAttestation{Izar: m}, 0, now)
		}
	default:
		n.t.Fatalf("%T", message)
	}
	var pending *validate.Pending
	var refusal error
	if err := n.Do(n.t.Context(), func(c *validate.Checker) {
		again := func() (*validate.Pending, error) { return check(c) }
		pending, refusal = again()
		var missing *validate.Missing
		if errors.As(refusal, &missing) {
			n.Missing("", message, missing, again)
		}
	}); err != nil || refusal != nil {
		return errors.Join(err, refusal)
	}
	if err := pending.Verify(); err != nil {
		return err
	}
	return errors.Join(n.Do(n.t.Context(), func(*validate.Checker) {
		if refusal = pending.Accept(); refusal == nil {
			n.Receive("", message)
		}
	}), refusal)
}

func (n *testNode) eventually(what string, ok func() bool) {
	n.t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			n.t.Fatalf("%s: not after 10 seconds", what)
		}
	}
}

func (n *testNode) waitForHead(b *testchain.Block) {
	n.t.Helper()
	n.eventually(fmt.Sprintf("head at slot %d", b.Signed.Message.Slot), func() bool { return n.Status().HeadRoot == b.Root })
}

// importAll imports blocks with their payloads and columns, in order.
func (n *testNode) importAll(blocks ...*testchain.Block) {
	n.t.Helper()
	for _, b := range blocks {
		if err := errors.Join(n.ImportBlock(n.t.Context(), &versioned.Block{Izar: b.Signed}), n.AddColumns(n.t.Context(), b.Columns),
			n.ImportPayload(n.t.Context(), &versioned.Envelope{Izar: b.Envelope})); err != nil {
			n.t.Fatal(err)
		}
	}
}

// Whatever order gossip comes in, all of it ends up in the chain.
func TestGossipOutOfOrder(t *testing.T) {
	blocks := testchain.New(t)
	chain := blocks.Extend(blocks.Genesis, 3)
	n := newNode(t, blocks, 3)
	var missing *validate.Missing
	for _, b := range slices.Backward(chain) {
		for _, message := range []any{b.Envelope, b.Signed} {
			if err := n.gossip(message); err != nil && !errors.As(err, &missing) {
				t.Fatal(err)
			}
		}
	}
	n.waitForHead(chain[2])
	n.eventually("last payload is known to the execution client", func() bool {
		n.engine.mu.Lock()
		defer n.engine.mu.Unlock()
		return n.engine.head.Head == chain[2].Envelope.Message.Payload.BlockHash
	})
	if first := <-n.wanted; first != (validate.Missing{Block: chain[2].Root}) {
		t.Errorf("asked for %v first, want the block of the envelope that came first", first)
	}
}

func TestPayloadWaitsForColumns(t *testing.T) {
	blocks := testchain.New(t)
	b := blocks.Build(blocks.Genesis, 1, testchain.Options{Blobs: 1})
	for name, columns := range map[string][]*izar.DataColumnSidecar{
		"the sampled ones": b.Columns[:4], "half, without the sampled ones": b.Columns[64:],
	} {
		t.Run(name, func(t *testing.T) {
			n := newNode(t, blocks, 1)
			if err := n.gossip(b.Signed); err != nil {
				t.Fatal(err)
			}
			n.waitForHead(b)
			if err := n.gossip(b.Envelope); err != nil {
				t.Fatal(err)
			}
			for _, column := range columns {
				if waiting, err := n.WaitingFor(t.Context()); err != nil || len(waiting[b.Root].Columns) == 0 {
					t.Fatalf("waits for columns %v, %v before the last came", waiting, err)
				}
				if err := n.gossip(column); err != nil {
					t.Fatal(err)
				}
			}
			n.eventually("payload imported", func() bool { return len(collect(t, n.EnvelopesByRange(0, 10))) == 1 })
			for _, index := range []types.ColumnIndex{0, 3} {
				if ssz, err := n.Store.EncodedColumn(1, b.Root, index); err != nil || ssz == nil {
					t.Errorf("column %d is not stored: %v", index, err)
				}
			}
		})
	}
}

// A payload needs no column from peers if the execution client has the blobs, be it when the block comes or only later.
func TestColumnsOfTheExecutionClient(t *testing.T) {
	blocks := testchain.New(t)
	b := blocks.Build(blocks.Genesis, 1, testchain.Options{Blobs: 2})
	for name, late := range map[string]bool{"with the block": false, "with the payload": true} {
		t.Run(name, func(t *testing.T) {
			n := newNode(t, blocks, 1)
			has := func() { n.engine.set(func() { n.engine.columns = b.Columns }) }
			if !late {
				has()
			}
			if err := n.gossip(b.Signed); err != nil {
				t.Fatal(err)
			}
			n.waitForHead(b)
			if late {
				has()
			} else {
				n.eventually("columns stored", func() bool {
					ssz, err := n.Store.EncodedColumn(1, b.Root, 3)
					return err == nil && ssz != nil
				})
			}
			if err := n.ImportPayload(t.Context(), &versioned.Envelope{Izar: b.Envelope}); err != nil {
				t.Fatal(err)
			}
			if ssz, err := n.Store.EncodedColumn(1, b.Root, 4); err != nil || ssz != nil {
				t.Errorf("took a column that the node does not sample, %v", err)
			}
		})
	}
}

func TestExecutionClient(t *testing.T) {
	blocks := testchain.New(t)
	chain := blocks.Extend(blocks.Genesis, 2)
	n := newNode(t, blocks, 3)
	n.importAll(chain[0])

	// A payload waits while the execution client is away.
	n.engine.set(func() { n.engine.down = true })
	if err := n.ImportBlock(t.Context(), &versioned.Block{Izar: chain[1].Signed}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := n.ImportPayload(ctx, &versioned.Envelope{Izar: chain[1].Envelope}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("imported a payload that nobody judged: %v", err)
	}
	n.engine.set(func() { n.engine.down = false })
	n.clock.Advance(time.Duration(n.Config.SlotDurationMs) * time.Millisecond)
	if err := n.ImportPayload(t.Context(), &versioned.Envelope{Izar: chain[1].Envelope}); err != nil {
		t.Fatal(err)
	}

	// The chain goes on without an invalid payload.
	bad := blocks.Build(chain[1], 3, testchain.Options{})
	n.engine.set(func() { n.engine.invalid[bad.Envelope.Message.Payload.BlockHash] = true })
	if err := n.ImportBlock(t.Context(), &versioned.Block{Izar: bad.Signed}); err != nil {
		t.Fatal(err)
	}
	if err := n.ImportPayload(t.Context(), &versioned.Envelope{Izar: bad.Envelope}); err == nil {
		t.Fatal("imported an invalid payload")
	}
	forged := *bad.Envelope
	forged.Message.Payload.StateRoot[0]++
	n.engine.set(func() { clear(n.engine.invalid) })
	if err := n.ImportPayload(t.Context(), &versioned.Envelope{Izar: &forged}); err == nil {
		t.Fatal("imported a payload that its hash is not of")
	}
	n.importAll(blocks.Build(bad, 4, testchain.Options{Empty: true}))
}

func collect(t *testing.T, objects p2p.Objects) (slots []types.Slot) {
	t.Helper()
	for object, err := range objects {
		if err != nil {
			t.Fatal(err)
		}
		slots = append(slots, object.Slot)
	}
	return slots
}

func TestServing(t *testing.T) {
	blocks := testchain.New(t)
	n := newNode(t, blocks, 60)
	chain := blocks.Extend(blocks.Genesis, 30)
	fork := blocks.Build(chain[28], 30, testchain.Options{Graffiti: 1})
	// The payload of slot 30 is left out, and slot 31 has no block.
	withBlob := blocks.Build(chain[29], 32, testchain.Options{Empty: true, Blobs: 1})
	next := blocks.Build(withBlob, 33, testchain.Options{})
	n.importAll(append(chain, fork, withBlob, next)...)
	n.waitForHead(next)
	if status := n.Status(); status.FinalizedEpoch < 1 || status.HeadSlot != 33 || status.EarliestAvailableSlot != 0 {
		t.Fatalf("status %+v", status)
	}

	columns := []types.ColumnIndex{0, 2, 127}
	for name, tt := range map[string]struct {
		objects p2p.Objects
		want    []types.Slot
	}{
		"blocks, finalized":        {n.BlocksByRange(0, 3), []types.Slot{0, 1, 2}},
		"blocks, recent":           {n.BlocksByRange(29, 4), []types.Slot{29, 30, 32}},
		"blocks, past the head":    {n.BlocksByRange(33, 100), []types.Slot{33}},
		"blocks, up to no end":     {n.BlocksByRange(32, 1<<64-1), []types.Slot{32, 33}},
		"payloads, finalized":      {n.EnvelopesByRange(0, 3), []types.Slot{1, 2}},
		"payloads, one left out":   {n.EnvelopesByRange(29, 4), []types.Slot{29, 32}},
		"payloads, of the head":    {n.EnvelopesByRange(33, 1), []types.Slot{33}},
		"payloads, next block out": {n.EnvelopesByRange(29, 2), []types.Slot{29}},
		"columns":                  {n.ColumnsByRange(29, 10, columns), []types.Slot{32, 32, 32}},
		"blocks by root":           {n.BlocksByRoot([]types.Root{fork.Root, {1}, next.Root}), []types.Slot{30, 33}},
		"payloads by root":         {n.EnvelopesByRoot([]types.Root{fork.Root, {1}}), []types.Slot{30}},
		"columns by root": {n.ColumnsByRoot([]izar.DataColumnsByRootIdentifier{
			{BlockRoot: types.Root{1}, Columns: columns}, {BlockRoot: withBlob.Root, Columns: columns},
		}), []types.Slot{32, 32, 32}},
		"blocks by head":              {n.BlocksByHead(withBlob.Root, 3), []types.Slot{32, 30, 29}},
		"blocks by head, to genesis":  {n.BlocksByHead(chain[1].Root, 10), []types.Slot{2, 1, 0}},
		"blocks by head, not of ours": {n.BlocksByHead(types.Root{1}, 10), nil},
	} {
		if got := collect(t, tt.objects); !slices.Equal(got, tt.want) {
			t.Errorf("%s: slots %v, want %v", name, got, tt.want)
		}
	}

	finalized := n.Status()
	for name, tt := range map[string]struct {
		epoch types.Epoch
		root  types.Root
		want  bool
	}{
		"genesis":                {0, types.Root{}, false},
		"ours":                   {finalized.FinalizedEpoch, finalized.FinalizedRoot, false},
		"another":                {finalized.FinalizedEpoch, types.Root{1}, true},
		"later than ours":        {finalized.FinalizedEpoch + 1, types.Root{1}, false},
		"earlier, of our chain":  {1, chain[7].Root, false},
		"earlier, unknown block": {1, types.Root{1}, true},
	} {
		if finalized.FinalizedEpoch < 2 {
			t.Fatalf("finalized epoch %d is too early to tell", finalized.FinalizedEpoch)
		}
		if got := n.Conflicts(tt.epoch, tt.root); got != tt.want {
			t.Errorf("%s: conflicts is %t", name, got)
		}
	}
}

// Votes count from the slot after theirs.
func TestVotesMoveTheHead(t *testing.T) {
	blocks := testchain.New(t)
	n := newNode(t, blocks, 2)
	first := blocks.Build(blocks.Genesis, 1, testchain.Options{})
	forks := []*testchain.Block{
		blocks.Build(first, 2, testchain.Options{Graffiti: 1}), blocks.Build(first, 2, testchain.Options{Graffiti: 2}),
	}
	n.importAll(first, forks[0], forks[1])
	loser := forks[0]
	if n.Status().HeadRoot == loser.Root {
		loser = forks[1]
	}
	for _, vote := range blocks.SingleVotes(loser, 2) {
		if err := n.gossip(vote); err != nil {
			t.Fatal(err)
		}
	}
	if n.Status().HeadRoot == loser.Root {
		t.Error("votes counted in their own slot")
	}
	n.clock.Advance(time.Duration(n.Config.SlotDurationMs) * time.Millisecond)
	n.waitForHead(loser)
}

// A vote that the node only sees in a block shows that its validator is live, as does the block of its proposer.
func TestLiveFromBlocks(t *testing.T) {
	blocks := testchain.New(t)
	n := newNode(t, blocks, 2)
	first := blocks.Build(blocks.Genesis, 1, testchain.Options{})
	second := blocks.Build(first, 2, testchain.Options{})
	n.importAll(first, second)
	want := []types.ValidatorIndex{first.Signed.Message.ProposerIndex, second.Signed.Message.ProposerIndex}
	for _, vote := range blocks.SingleVotes(first, 1) {
		want = append(want, vote.AttesterIndex)
	}
	if live, err := n.Live(t.Context(), 0, want); err != nil || slices.Contains(live, false) {
		t.Errorf("validators %d live: %t, %v", want, live, err)
	}
}

// Gossip lets a block in a little before its slot, for clocks that differ. Fork choice does not.
func TestEarlyBlockWaitsForItsSlot(t *testing.T) {
	blocks := testchain.New(t)
	n := newNode(t, blocks, 0)
	b := blocks.Build(blocks.Genesis, 1, testchain.Options{})
	const early = 300 * time.Millisecond
	n.clock.Advance(time.Duration(n.Config.SlotDurationMs)*time.Millisecond - early)
	if err := n.gossip(b.Signed); err != nil {
		t.Fatal(err)
	}
	if err := n.Do(t.Context(), func(*validate.Checker) {}); err != nil || n.Status().HeadRoot == b.Root {
		t.Fatalf("imported before its slot: %v", err)
	}
	// The timer may not be set yet.
	n.eventually("imported", func() bool {
		n.clock.Advance(early)
		return n.Status().HeadRoot == b.Root
	})
}
