package p2p

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/p2p/exchange"
	"github.com/geanlabs/gean/internal/core/p2p/host"
	"github.com/geanlabs/gean/internal/core/p2p/memnet"
	"github.com/geanlabs/gean/internal/core/p2p/reqresp"
	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

var genesisRoot = types.Root{7}

// testConfig returns a config with Izar from genesis on.
func testConfig(t testing.TB) *types.Config { return configWith(t, nil) }

// configWith returns a config with all forks from genesis on, but for those with another epoch in later.
func configWith(t testing.TB, later map[string]string) *types.Config {
	t.Helper()
	data, err := os.ReadFile("../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// The config leaves them unscheduled.
	for _, fork := range []string{"ALTAIR", "BELLATRIX", "CAPELLA", "DENEB", "ELECTRA", "FULU", "GLOAS", "HEZE", "IZAR"} {
		key := []byte("\n" + fork + "_FORK_EPOCH: ")
		start := bytes.Index(data, key)
		if start < 0 {
			t.Fatalf("config has no %s_FORK_EPOCH", fork)
		}
		start += len(key)
		end := start + bytes.IndexAny(data[start:], " \n")
		data = slices.Concat(data[:start], []byte(cmp.Or(later[fork], "0")), data[end:])
	}
	// The blob limit changes at epoch 1, and the fork digest with it.
	data = bytes.Replace(data, []byte("BLOB_SCHEDULE: []"), []byte("BLOB_SCHEDULE: [{EPOCH: 1, MAX_BLOBS_PER_BLOCK: 12}]"), 1)
	c, err := types.ParseConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// testNode serves a chain of blocks, each with an envelope and two columns.
type testNode struct {
	t         testing.TB
	config    *types.Config
	blocks    []*versioned.Block
	roots     []types.Root
	envelopes []*versioned.Envelope
	columns   []*izar.DataColumnSidecar

	mu        sync.Mutex
	status    Status
	metaData  MetaData
	conflicts bool

	// override, when set, is the answer to every request for objects.
	override Objects
}

// newTestNode returns a node with blocks of slots 1 to 4 and 6.
func newTestNode(t testing.TB, c *types.Config) *testNode { return newTestNodeOf(t, c, 1, 2, 3, 4, 6) }

func newTestNodeOf(t testing.TB, c *types.Config, slots ...types.Slot) *testNode {
	n := &testNode{
		t: t, config: c, status: Status{HeadSlot: 6, HeadRoot: types.Root{1}},
		metaData: MetaData{SeqNumber: 3, Attnets: [8]byte{1}, CustodyGroupCount: 4},
	}
	var parent types.Root
	for _, slot := range slots {
		fork := c.ForkAt(types.Epoch(uint64(slot) / c.SlotsPerEpoch))
		block, err := versioned.NewBlock(fork)
		if err != nil {
			t.Fatal(err)
		}
		envelope, err := versioned.NewEnvelope(fork)
		if err != nil && fork != types.Fulu {
			t.Fatal(err)
		}
		switch fork {
		case types.Fulu:
			block.Fulu.Message.Slot, block.Fulu.Message.ParentRoot = slot, parent
			block.Fulu.Message.Body.BlobKZGCommitments = []types.KZGCommitment{{0xc0}}
		case types.Gloas:
			block.Gloas.Message.Slot, block.Gloas.Message.ParentRoot = slot, parent
		case types.Heze:
			block.Heze.Message.Slot, block.Heze.Message.ParentRoot = slot, parent
		default:
			block.Izar.Message.Slot, block.Izar.Message.ParentRoot = slot, parent
		}
		root, err := c.SSZ().HashTreeRoot(block.Message())
		if err != nil {
			t.Fatal(err)
		}
		switch fork {
		case types.Fulu:
		case types.Gloas:
			envelope.Gloas.Message.Payload.SlotNumber, envelope.Gloas.Message.BeaconBlockRoot = uint64(slot), root
		default:
			envelope.Message().Payload.SlotNumber, envelope.Message().BeaconBlockRoot = uint64(slot), root
		}
		n.blocks, n.roots, n.envelopes = append(n.blocks, block), append(n.roots, root), append(n.envelopes, envelope)
		for _, index := range []types.ColumnIndex{5, 9} {
			column := &izar.DataColumnSidecar{Index: index, Slot: slot, BeaconBlockRoot: root}
			if fork == types.Fulu {
				column.Column, column.KZGProofs = []izar.Cell{{1}}, []types.KZGProof{{2}}
			}
			n.columns = append(n.columns, column)
		}
		parent = root
	}
	return n
}

// wire returns a column as peers get it.
func (n *testNode) wire(block *versioned.Block, column *izar.DataColumnSidecar) any {
	if block.Fulu == nil {
		return column
	}
	toFulu, err := da.ToFulu(n.config, block.Fulu)
	if err != nil {
		n.t.Error(err)
	}
	return toFulu(column)
}

// container returns the pointer to encode of an object of any fork.
func container(object any) any {
	if v, ok := object.(interface{ Value() any }); ok {
		return v.Value()
	}
	return object
}

func (n *testNode) object(slot types.Slot, value any) Object {
	encoded, err := n.config.SSZ().MarshalSSZ(container(value))
	if err != nil {
		n.t.Error(err)
	}
	return Object{slot, encoded}
}

// answer yields the objects that keep allows.
func (n *testNode) answer(keep func(block int, column types.ColumnIndex) bool, of string) Objects {
	return func(yield func(Object, error) bool) {
		if n.override != nil {
			n.override(yield)
			return
		}
		for i, block := range n.blocks {
			var objects []Object
			slot := block.Slot()
			switch of {
			case "blocks":
				if keep(i, 0) {
					objects = append(objects, n.object(slot, block))
				}
			case "envelopes":
				if keep(i, 0) {
					objects = append(objects, n.object(slot, n.envelopes[i]))
				}
			case "columns":
				for _, column := range n.columns[2*i : 2*i+2] {
					if keep(i, column.Index) {
						objects = append(objects, n.object(slot, n.wire(block, column)))
					}
				}
			}
			for _, object := range objects {
				if !yield(object, nil) {
					return
				}
			}
		}
	}
}

func (n *testNode) inSlots(start types.Slot, count uint64) func(int, types.ColumnIndex) bool {
	return func(i int, _ types.ColumnIndex) bool {
		slot := n.blocks[i].Slot()
		return slot >= start && uint64(slot-start) < count
	}
}

func (n *testNode) Status() Status {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.status
}

func (n *testNode) MetaData() MetaData {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.metaData
}

func (n *testNode) Conflicts(types.Epoch, types.Root) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.conflicts
}

func (n *testNode) set(change func(*testNode)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	change(n)
}

func (n *testNode) BlocksByRange(start types.Slot, count uint64) Objects {
	if start == 0 {
		return one(nil, ErrUnavailable)
	}
	return n.answer(n.inSlots(start, count), "blocks")
}

func (n *testNode) BlocksByHead(root types.Root, count uint64) Objects {
	return func(yield func(Object, error) bool) {
		for i := slices.Index(n.roots, root); i >= 0 && count > 0; i, count = i-1, count-1 {
			if !yield(n.object(n.blocks[i].Slot(), n.blocks[i]), nil) {
				return
			}
		}
	}
}

func (n *testNode) BlocksByRoot(roots []types.Root) Objects {
	return n.answer(func(i int, _ types.ColumnIndex) bool { return slices.Contains(roots, n.roots[i]) }, "blocks")
}

func (n *testNode) EnvelopesByRange(start types.Slot, count uint64) Objects {
	return n.answer(n.inSlots(start, count), "envelopes")
}

func (n *testNode) EnvelopesByRoot(roots []types.Root) Objects {
	return n.answer(func(i int, _ types.ColumnIndex) bool { return slices.Contains(roots, n.roots[i]) }, "envelopes")
}

func (n *testNode) ColumnsByRange(start types.Slot, count uint64, columns []types.ColumnIndex) Objects {
	in := n.inSlots(start, count)
	return n.answer(func(i int, column types.ColumnIndex) bool { return in(i, column) && slices.Contains(columns, column) }, "columns")
}

func (n *testNode) ColumnsByRoot(ids []izar.DataColumnsByRootIdentifier) Objects {
	return n.answer(func(i int, column types.ColumnIndex) bool {
		return slices.ContainsFunc(ids, func(id izar.DataColumnsByRootIdentifier) bool {
			return id.BlockRoot == n.roots[i] && slices.Contains(id.Columns, column)
		})
	}, "columns")
}

// newHosts returns two hosts in memory that are not connected yet.
func newHosts(t testing.TB, config *types.Config) [2]*host.Host {
	t.Helper()
	net := memnet.New()
	t.Cleanup(func() { _ = net.Close() })
	return newHostsOn(t, config, net)
}

// newHostsOn returns two hosts on a network, or on this machine's if it is nil.
func newHostsOn(t testing.TB, config *types.Config, net host.Network) (hosts [2]*host.Host) {
	t.Helper()
	for i, key := range []string{"01", "02"} {
		path := filepath.Join(t.TempDir(), "node.key")
		if err := os.WriteFile(path, []byte(strings.Repeat(key, 32)), 0o600); err != nil {
			t.Fatal(err)
		}
		h, err := host.New(t.Context(), host.Config{NodeKeyPath: path, Network: net, SeenTTL: time.Minute, Scoring: Scoring(config)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(h.Close)
		hosts[i] = h
	}
	return hosts
}

// connect returns a service that is connected to the peer it returns, which serves node.
func connect(t testing.TB, node *testNode) (*Service, *host.Host) {
	t.Helper()
	hosts := newHosts(t, node.config)
	client := New(t.Context(), node.config, hosts[0], genesisRoot, time.Time{}, newTestNode(t, node.config))
	New(t.Context(), node.config, hosts[1], genesisRoot, time.Time{}, node)
	if err := hosts[0].ConnectPeer(t.Context(), peer.AddrInfo{ID: hosts[1].PeerID(), Addrs: hosts[1].Addrs()}); err != nil {
		t.Fatal(err)
	}
	return client, hosts[1]
}

func TestHandshake(t *testing.T) {
	node := newTestNode(t, testConfig(t))
	client, h := connect(t, node)
	ctx, id := t.Context(), h.PeerID()

	if status, err := client.Status(ctx, id); err != nil || status != node.Status() {
		t.Errorf("status %+v, %v, want %+v", status, err, node.Status())
	}
	if metaData, err := client.MetaData(ctx, id); err != nil || metaData != node.MetaData() {
		t.Errorf("metadata %+v, %v, want %+v", metaData, err, node.MetaData())
	}
	if seqNumber, err := client.Ping(ctx, id); err != nil || seqNumber != 3 {
		t.Errorf("ping: %d, %v, want 3", seqNumber, err)
	}

	gone := make(chan struct{}, 1)
	h.SetPeerHandler(func(ctx context.Context, _ peer.ID, _ bool) {
		<-ctx.Done()
		select {
		case gone <- struct{}{}:
		default:
		}
	})
	_ = client.Goodbye(ctx, id, GoodbyeFault) // The peer may be gone before its answer is here.
	select {
	case <-gone:
	case <-time.After(10 * time.Second):
		t.Error("the peer did not disconnect after a goodbye")
	}
}

// sameObjects checks that a request got the objects of want. Decoding makes the nil lists of want empty.
func sameObjects[T any](t *testing.T, c *types.Config, name string, got []*T, err error, want ...*T) {
	t.Helper()
	if err != nil || len(got) != len(want) {
		t.Errorf("%s: %d objects, %v, want %d", name, len(got), err, len(want))
		return
	}
	for i := range got {
		a, errA := c.SSZ().MarshalSSZ(container(got[i]))
		b, errB := c.SSZ().MarshalSSZ(container(want[i]))
		if errA != nil || errB != nil || !bytes.Equal(a, b) {
			t.Errorf("%s: object %d is another one", name, i)
		}
	}
}

func TestRequests(t *testing.T) {
	c := testConfig(t)
	node := newTestNode(t, c)
	client, h := connect(t, node)
	ctx, id := t.Context(), h.PeerID()
	unknown := types.Root{0xff}

	blocks, err := client.BlocksByRange(ctx, id, 2, 5)
	sameObjects(t, c, "blocks by range", blocks, err, node.blocks[1:]...)
	blocks, err = client.BlocksByRange(ctx, id, 5, 1)
	sameObjects(t, c, "an empty slot", blocks, err)
	blocks, err = client.BlocksByRoot(ctx, id, []types.Root{node.roots[0], unknown, node.roots[4]})
	sameObjects(t, c, "blocks by root", blocks, err, node.blocks[0], node.blocks[4])
	blocks, err = client.BlocksByHead(ctx, id, node.roots[4], 3)
	sameObjects(t, c, "blocks by head", blocks, err, node.blocks[4], node.blocks[3], node.blocks[2])

	envelopes, err := client.EnvelopesByRange(ctx, id, 1, 2)
	sameObjects(t, c, "envelopes by range", envelopes, err, node.envelopes[:2]...)
	envelopes, err = client.EnvelopesByRoot(ctx, id, []types.Root{unknown, node.roots[2]})
	sameObjects(t, c, "envelopes by root", envelopes, err, node.envelopes[2])

	columns, err := client.ColumnsByRange(ctx, id, 1, 2, []types.ColumnIndex{5, 9, 100})
	sameObjects(t, c, "columns by range", columns, err, node.columns[:4]...)
	columns, err = client.ColumnsByRoot(ctx, id, []izar.DataColumnsByRootIdentifier{
		{BlockRoot: node.roots[0], Columns: []types.ColumnIndex{9}}, {BlockRoot: node.roots[1], Columns: []types.ColumnIndex{5, 6}},
	})
	sameObjects(t, c, "columns by root", columns, err, node.columns[1:3]...)

	var refused *exchange.ResponseError
	if _, err := client.BlocksByRange(ctx, id, 0, 5); !errors.As(err, &refused) || refused.Code != reqresp.RespResourceUnavailable {
		t.Errorf("slots the peer does not have: %v, want resource unavailable", err)
	}
}

// An answer may go over forks, each of which has its own containers.
func TestRequestsAcrossForks(t *testing.T) {
	c := configWith(t, map[string]string{"GLOAS": "1", "HEZE": "2", "IZAR": "3"})
	node := newTestNodeOf(t, c, 6, 7, 10, 17, 25)
	client, h := connect(t, node)
	ctx, id := t.Context(), h.PeerID()
	blocks, err := client.BlocksByRange(ctx, id, 1, 30)
	sameObjects(t, c, "blocks by range", blocks, err, node.blocks...)
	blocks, err = client.BlocksByHead(ctx, id, node.roots[4], 5)
	sameObjects(t, c, "blocks by head", blocks, err, node.blocks[4], node.blocks[3], node.blocks[2], node.blocks[1], node.blocks[0])
	envelopes, err := client.EnvelopesByRoot(ctx, id, node.roots[2:])
	sameObjects(t, c, "envelopes by root", envelopes, err, node.envelopes[2:]...)
	columns, err := client.ColumnsByRange(ctx, id, 1, 30, []types.ColumnIndex{5, 9})
	sameObjects(t, c, "columns by range", columns, err, node.columns...)

	node.override = func(yield func(Object, error) bool) {
		yield(Object{Slot: 25, SSZ: node.object(17, node.blocks[3]).SSZ}, nil)
	}
	if blocks, err := client.BlocksByRange(ctx, id, 1, 20); !errors.Is(err, ErrBadResponse) || len(blocks) > 0 {
		t.Errorf("a block of Heze as one of Izar: %d blocks, %v", len(blocks), err)
	}
}

// A peer can answer with anything. What is not the answer to the request is its fault, and what came
// before that is kept.
func TestBadResponses(t *testing.T) {
	c := testConfig(t)
	node := newTestNode(t, c)
	client, h := connect(t, node)
	block := func(i int) Object { return node.object(node.blocks[i].Slot(), node.blocks[i]) }
	column := func(i int) Object { return node.object(node.columns[i].Slot, node.columns[i]) }
	envelope := func(i int) Object {
		return node.object(node.envelopes[i].Slot(), node.envelopes[i])
	}
	byRange := func() (int, error) {
		blocks, err := client.BlocksByRange(t.Context(), h.PeerID(), 1, 3)
		return len(blocks), err
	}
	byRoot := func() (int, error) {
		blocks, err := client.BlocksByRoot(t.Context(), h.PeerID(), node.roots[:3])
		return len(blocks), err
	}
	envelopesByRoot := func() (int, error) {
		envelopes, err := client.EnvelopesByRoot(t.Context(), h.PeerID(), node.roots[:2])
		return len(envelopes), err
	}
	envelopesByRange := func() (int, error) {
		envelopes, err := client.EnvelopesByRange(t.Context(), h.PeerID(), 1, 3)
		return len(envelopes), err
	}
	columnsByRange := func() (int, error) {
		columns, err := client.ColumnsByRange(t.Context(), h.PeerID(), 1, 2, []types.ColumnIndex{5, 9})
		return len(columns), err
	}
	columnsByRoot := func() (int, error) {
		columns, err := client.ColumnsByRoot(t.Context(), h.PeerID(), []izar.DataColumnsByRootIdentifier{{BlockRoot: node.roots[0], Columns: []types.ColumnIndex{5}}, {BlockRoot: node.roots[1], Columns: []types.ColumnIndex{5}}})
		return len(columns), err
	}
	tests := []struct {
		name    string
		request func() (int, error)
		answer  []Object
		kept    int
	}{
		{"block out of range", byRange, []Object{block(0), block(3)}, 1},
		{"blocks out of order", byRange, []Object{block(1), block(0)}, 1},
		{"block twice", byRange, []Object{block(1), block(1)}, 1},
		{"not a block", byRange, []Object{{Slot: 1, SSZ: []byte("junk")}}, 0},
		{"another fork's digest", byRange, []Object{{Slot: types.Slot(c.SlotsPerEpoch), SSZ: block(0).SSZ}}, 0},
		{"another fork's digest of an envelope", envelopesByRange, []Object{{Slot: types.Slot(c.SlotsPerEpoch), SSZ: envelope(0).SSZ}}, 0},
		{"another fork's digest of a column", columnsByRange, []Object{{Slot: types.Slot(c.SlotsPerEpoch), SSZ: column(0).SSZ}}, 0},
		{"block that was not asked for", byRoot, []Object{block(0), block(4)}, 1},
		{"block by root twice", byRoot, []Object{block(0), block(0)}, 1},
		{"envelope that was not asked for", envelopesByRoot, []Object{envelope(2)}, 0},
		{"envelopes out of order", envelopesByRange, []Object{envelope(1), envelope(0)}, 1},
		{"column that was not asked for", columnsByRoot, []Object{column(0), column(1)}, 1},
		{"columns out of order", columnsByRange, []Object{column(1), column(0)}, 1},
		{"column out of range", columnsByRange, []Object{column(0), column(1), column(4)}, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node.override = func(yield func(Object, error) bool) {
				for _, object := range tt.answer {
					if !yield(object, nil) {
						return
					}
				}
			}
			if kept, err := tt.request(); !errors.Is(err, ErrBadResponse) || kept != tt.kept {
				t.Errorf("%d kept, %v, want %d and %v", kept, err, tt.kept, ErrBadResponse)
			}
		})
	}
}

// A peer has more time for a longer answer, but does not get it by sending one slowly. In memory, reads
// have no deadline.
func TestSlowAnswer(t *testing.T) {
	for name, tt := range map[string]struct {
		rate int
		slow bool
	}{"too slow": {1 << 30, true}, "fast enough": {1, false}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			config := testConfig(t)
			node := newTestNode(t, config)
			hosts := newHostsOn(t, config, nil)
			client := New(t.Context(), config, hosts[0], genesisRoot, time.Time{}, newTestNode(t, config))
			client.exchange.Patience, client.exchange.Rate = time.Second, tt.rate
			node.override = func(yield func(Object, error) bool) {
				for _, block := range node.blocks {
					// Each block comes in time, but not all of them do.
					time.Sleep(client.exchange.Patience / time.Duration(len(node.blocks)-1))
					if !yield(node.object(block.Slot(), block), nil) {
						return
					}
				}
			}
			New(t.Context(), config, hosts[1], genesisRoot, time.Time{}, node)
			if err := hosts[0].ConnectPeer(t.Context(), peer.AddrInfo{ID: hosts[1].PeerID(), Addrs: hosts[1].Addrs()}); err != nil {
				t.Fatal(err)
			}
			blocks, err := client.BlocksByRange(t.Context(), hosts[1].PeerID(), 1, uint64(node.blocks[len(node.blocks)-1].Slot()))
			if reqresp.IsStreamTimeout(err) != tt.slow || !tt.slow && (err != nil || len(blocks) != len(node.blocks)) {
				t.Errorf("%d of %d blocks, %v", len(blocks), len(node.blocks), err)
			}
		})
	}
}

// A peer that answers with one block at a time does not get the time of an answer for each.
func TestSlowParts(t *testing.T) {
	for name, tt := range map[string]struct {
		rate         int
		shared, slow bool
	}{"too slow": {1 << 30, true, true}, "fast enough": {1, true, false}, "not of one range": {1 << 30, false, false}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			config := testConfig(t)
			node := newTestNode(t, config)
			hosts := newHostsOn(t, config, nil)
			client := New(t.Context(), config, hosts[0], genesisRoot, time.Time{}, newTestNode(t, config))
			client.exchange.Patience, client.exchange.Rate = time.Second, tt.rate
			node.override = func(yield func(Object, error) bool) {
				time.Sleep(client.exchange.Patience / 3)
				yield(node.object(node.blocks[0].Slot(), node.blocks[0]), nil)
			}
			New(t.Context(), config, hosts[1], genesisRoot, time.Time{}, node)
			if err := hosts[0].ConnectPeer(t.Context(), peer.AddrInfo{ID: hosts[1].PeerID(), Addrs: hosts[1].Addrs()}); err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			if tt.shared {
				ctx = SharePatience(ctx)
			}
			var err error
			answers := 0
			for ; answers < 4 && err == nil; answers++ {
				_, err = client.BlocksByRange(ctx, hosts[1].PeerID(), 1, 1)
			}
			if reqresp.IsStreamTimeout(err) != tt.slow || !tt.slow && err != nil {
				t.Errorf("%d answers, %v", answers, err)
			}
		})
	}
}

func TestInvalidRequests(t *testing.T) {
	node := newTestNode(t, testConfig(t))
	client, h := connect(t, node)
	u64 := func(values ...uint64) (encoded []byte) {
		for _, v := range values {
			encoded = binary.LittleEndian.AppendUint64(encoded, v)
		}
		return encoded
	}
	tests := []struct {
		name     string
		protocol *protocol
		request  []byte
	}{
		{"no blocks", &blocksByRange, u64(1, 0, 1)},
		{"step", &blocksByRange, u64(1, 2, 2)},
		{"cut short", &blocksByRange, u64(1, 2)},
		{"too long", &blocksByRange, u64(1, 2, 1, 1)},
		{"part of a root", &blocksByRoot, make([]byte, 33)},
		{"too many roots", &blocksByRoot, make([]byte, 32*129)},
		{"no such column", &columnsByRange, append(u64(1, 2), append([]byte{20, 0, 0, 0}, u64(128)...)...)},
		{"no status", &statusProtocol, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := client.request(t.Context(), h.PeerID(), tt.protocol, tt.request, 1, func(types.ForkDigest, []byte) error { return nil })
			var refused *exchange.ResponseError
			if !errors.As(err, &refused) || refused.Code != reqresp.RespInvalidRequest {
				t.Errorf("err = %v, want an invalid request", err)
			}
		})
	}
}

// What a request names twice is sent once.
func TestRepeatedRequest(t *testing.T) {
	roots, err := decodeRoots(encodeRoots([]types.Root{{2}, {1}, {2}}))
	if err != nil || !slices.Equal(roots, []types.Root{{2}, {1}}) {
		t.Errorf("roots %x, %v", roots, err)
	}
	node := newTestNode(t, testConfig(t))
	s := &Service{config: node.config, node: node}
	request, err := node.config.SSZ().MarshalSSZ(&[]izar.DataColumnsByRootIdentifier{
		{BlockRoot: node.roots[0], Columns: []types.ColumnIndex{9, 9}}, {BlockRoot: node.roots[0], Columns: []types.ColumnIndex{9, 5}},
	})
	if err != nil {
		t.Fatal(err)
	}
	sent := 0
	for _, err := range s.answerColumnsByRoot("", request) {
		if err != nil {
			t.Fatal(err)
		}
		sent++
	}
	if sent != 2 {
		t.Errorf("%d columns sent, want 2", sent)
	}
}

// An answer stops at maxAnswerSize, and a peer that keeps asking waits instead of being refused.
func TestAnswerSizeAndRate(t *testing.T) {
	node := newTestNode(t, testConfig(t))
	client, h := connect(t, node)
	chunk := make([]byte, 6<<20)
	node.override = func(yield func(Object, error) bool) {
		for yield(Object{Slot: 1, SSZ: chunk}, nil) {
		}
	}
	request, err := node.config.SSZ().MarshalSSZ(&blocksByRangeRequest{StartSlot: 1, Count: 100, Step: 1})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	for range 2 {
		chunks := 0
		if err := client.request(t.Context(), h.PeerID(), &blocksByRange, request, 100,
			func(types.ForkDigest, []byte) error { chunks++; return nil }); err != nil {
			t.Fatal(err)
		}
		if chunks != 3 {
			t.Fatalf("%d chunks of 6 MiB, want 3", chunks)
		}
	}
	// The burst is 32 MiB of the 36, and the rest comes at 8 a second.
	if took := time.Since(started); took < 400*time.Millisecond {
		t.Errorf("sent 36 MiB in %v", took)
	}
}

// Some clients do not have the metadata of Izar yet, only the one with the sync subnets.
func TestMetaDataBeforeIzar(t *testing.T) {
	node := newTestNode(t, testConfig(t))
	want := []byte{
		3, 0, 0, 0, 0, 0, 0, 0, // the sequence number
		1, 0, 0, 0, 0, 0, 0, 0, // the attestation subnets
		0,                      // the sync subnets
		4, 0, 0, 0, 0, 0, 0, 0, // the custody groups
	}
	client, h := connect(t, node)
	if got, err := client.exchange.RequestOne(t.Context(), h.PeerID(), metaDataV3Protocol.wire(client.config), nil); err != nil || !bytes.Equal(got, want) {
		t.Errorf("answered %x, %v, want %x", got, err, want)
	}

	hosts := newHosts(t, node.config)
	client = New(t.Context(), node.config, hosts[0], genesisRoot, time.Time{}, newTestNode(t, node.config))
	hosts[1].HandleStream("/eth2/beacon_chain/req/metadata/3/ssz_snappy", func(stream network.Stream) {
		reqresp.WriteResponse(stream, "metadata", reqresp.RespSuccess, nil, want)
	})
	if err := hosts[0].ConnectPeer(t.Context(), peer.AddrInfo{ID: hosts[1].PeerID(), Addrs: hosts[1].Addrs()}); err != nil {
		t.Fatal(err)
	}
	if metaData, err := client.MetaData(t.Context(), hosts[1].PeerID()); err != nil || metaData != node.MetaData() {
		t.Errorf("metadata %+v, %v, want %+v", metaData, err, node.MetaData())
	}
}

// Until Izar a node says that it is in all sync committee subnets.
func TestSyncnets(t *testing.T) {
	config := configWith(t, map[string]string{"IZAR": "2"})
	s := New(t.Context(), config, newHosts(t, config)[0], genesisRoot, time.Time{}, newTestNodeOf(t, config))
	for epoch, want := range []byte{0x0f, 0x0f, 0} {
		if err := s.UpdateRecord(types.Epoch(epoch)); err != nil { //nolint:gosec // It is small.
			t.Fatal(err)
		}
		var got metaDataV3
		for object, err := range s.answerMetaDataV3("", nil) {
			if err := errors.Join(err, config.SSZ().UnmarshalSSZ(&got, object.SSZ)); err != nil {
				t.Fatal(err)
			}
		}
		if got.Syncnets != [1]byte{want} {
			t.Errorf("epoch %d: sync subnets %x, want %x", epoch, got.Syncnets, want)
		}
	}
}

// FuzzRequests feeds arbitrary requests to every protocol, none of which may panic.
func FuzzRequests(f *testing.F) {
	node := newTestNode(f, testConfig(f))
	s := New(f.Context(), node.config, newHosts(f, node.config)[0], genesisRoot, time.Time{}, node)
	f.Add([]byte{1, 0, 0, 0, 0, 0, 0, 0, 2, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0})
	f.Add(slices.Concat([]byte{4, 0, 0, 0}, node.roots[0][:], []byte{36, 0, 0, 0}, []byte{5, 0, 0, 0, 0, 0, 0, 0}))
	f.Fuzz(func(t *testing.T, request []byte) {
		for _, answer := range []func(peer.ID, []byte) Objects{
			s.answerStatus, s.answerGoodbye, s.answerPing, s.answerMetaData, s.answerMetaDataV3,
			s.answerBlocksByRange, s.answerBlocksByHead, s.answerBlocksByRoot,
			s.answerEnvelopesByRange, s.answerEnvelopesByRoot, s.answerColumnsByRange, s.answerColumnsByRoot,
		} {
			answer("", request)(func(Object, error) bool { return true })
		}
	})
}
