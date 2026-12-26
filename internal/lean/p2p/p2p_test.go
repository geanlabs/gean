package p2p

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/p2p/enode"
	"github.com/ethereum/go-ethereum/p2p/enr"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
	pb "github.com/libp2p/go-libp2p-pubsub/pb"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/p2p/exchange"
	"github.com/geanlabs/gean/internal/core/p2p/gossip"
	"github.com/geanlabs/gean/internal/core/p2p/reqresp"
	"github.com/geanlabs/gean/internal/lean/chain"
	"github.com/geanlabs/gean/internal/lean/leantest"
	"github.com/geanlabs/gean/internal/lean/types"
)

var quick = timing{greeting: 50 * time.Millisecond, refresh: 100 * time.Millisecond}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%s: not after 10 seconds", what)
		}
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func rootOf(t *testing.T, b *types.SignedBlock) types.Root {
	t.Helper()
	root, err := b.Block.HashTreeRoot()
	must(t, err)
	return root
}

func TestRequests(t *testing.T) {
	t.Parallel()
	n := leantest.New(t, 4, 15)
	hosts := leantest.Hosts(t, 2)
	ours, theirs := n.Open(t), n.Open(t)
	blocks := n.Extend(t, theirs, 3)
	leantest.Tick(t, 5, theirs)
	blocks = append(blocks, n.Propose(t, theirs, 5))
	client := start(t.Context(), hosts[0], ours, quick)
	start(t.Context(), hosts[1], theirs, quick)
	leantest.Connect(t, hosts[0], hosts[1])
	ctx, id := t.Context(), hosts[1].PeerID()

	status, err := client.Status(ctx, id)
	if want := theirs.Status(); err != nil || status.Head != want.Head || status.Finalized != want.Finalized {
		t.Errorf("status %+v, %v, want %+v", status, err, want)
	}

	slots := func(blocks []*types.SignedBlock) (slots []types.Slot) {
		for _, b := range blocks {
			slots = append(slots, b.Block.Slot)
		}
		return slots
	}
	for _, test := range []struct {
		start types.Slot
		count uint64
		want  []types.Slot
	}{{0, 1024, []types.Slot{1, 2, 3, 5}}, {2, 2, []types.Slot{2, 3}}, {4, 1, nil}, {5, 1, []types.Slot{5}}, {^types.Slot(0), 9, nil}} {
		got, err := client.BlocksByRange(ctx, id, test.start, test.count)
		if err != nil || !slices.Equal(slots(got), test.want) {
			t.Errorf("%d from %d: slots %v, %v, want %v", test.count, test.start, slots(got), err, test.want)
		}
	}
	got, err := client.BlocksByRange(ctx, id, 5, 1)
	if err != nil || !bytes.Equal(got[0].Proof.Proof, blocks[3].Proof.Proof) {
		t.Errorf("a block without its proof, %v", err)
	}
	var refused *exchange.ResponseError
	for _, count := range []uint64{0, MaxRequestBlocks + 1} {
		if _, err := client.exchange.RequestOne(ctx, id, blocksByRange, binary.LittleEndian.AppendUint64(make([]byte, 8), count)); !errors.As(err, &refused) || refused.Code != reqresp.RespInvalidRequest {
			t.Errorf("%d blocks: %v", count, err)
		}
	}

	first, last := rootOf(t, blocks[0]), rootOf(t, blocks[3])
	if got, err := client.BlocksByRoot(ctx, id, last, types.Root{1}, first); err != nil || !slices.Equal(slots(got), []types.Slot{5, 1}) {
		t.Errorf("slots %v, %v", slots(got), err)
	}
	// One that is named twice comes once.
	if got, err := client.BlocksByRoot(ctx, id, first, first); err != nil || len(got) != 1 {
		t.Errorf("%d blocks, %v", len(got), err)
	}
}

// Requests are answered with all blocks that a peer may ask for, though they are more than fit an answer of
// the beacon chain. Some clients would take the rest for empty slots.
func TestLargeAnswer(t *testing.T) {
	t.Parallel()
	hosts := leantest.Hosts(t, 2)
	client, server := exchange.New(hosts[0], limits), exchange.New(hosts[1], limits)
	const count, size = 120, 200 << 10
	payload := make([]byte, size)
	server.Handle(t.Context(), blocksByRange, func(peer.ID, []byte) exchange.Answer {
		return func(yield func(exchange.Chunk, error) bool) {
			for range count {
				if !yield(exchange.Chunk{Payload: payload}, nil) {
					return
				}
			}
		}
	})
	leantest.Connect(t, hosts[0], hosts[1])
	got := 0
	err := client.Request(t.Context(), hosts[1].PeerID(), blocksByRange, make([]byte, 16), count, func(exchange.Chunk) error { got++; return nil })
	if err != nil || got != count {
		t.Errorf("%d chunks, %v", got, err)
	}
}

// A client does not take blocks that it did not ask for.
func TestBadAnswers(t *testing.T) {
	t.Parallel()
	n := leantest.New(t, 4, 15)
	c := n.Open(t)
	blocks := n.Extend(t, c, 3)
	hosts := leantest.Hosts(t, 2)
	client := start(t.Context(), hosts[0], c, quick)
	server := exchange.New(hosts[1], limits)
	var answer []*types.SignedBlock
	serve := func(peer.ID, []byte) exchange.Answer {
		return func(yield func(exchange.Chunk, error) bool) {
			for _, b := range answer {
				if !send(yield, b, nil) {
					return
				}
			}
		}
	}
	server.Handle(t.Context(), blocksByRange, serve)
	server.Handle(t.Context(), blocksByRoot, serve)
	leantest.Connect(t, hosts[0], hosts[1])
	ctx, id := t.Context(), hosts[1].PeerID()
	stray := &types.SignedBlock{Block: types.Block{Slot: 3}}
	for name, test := range map[string]struct {
		answer []*types.SignedBlock
		got    int
	}{
		"before the first slot": {[]*types.SignedBlock{blocks[0]}, 0},
		"after the last slot":   {[]*types.SignedBlock{blocks[1], {Block: types.Block{Slot: 9, ParentRoot: rootOf(t, blocks[1])}}}, 1},
		"twice":                 {[]*types.SignedBlock{blocks[1], blocks[1]}, 1},
		"not on the one before": {[]*types.SignedBlock{blocks[1], stray}, 1},
	} {
		answer = test.answer
		if got, err := client.BlocksByRange(ctx, id, 2, 5); !errors.Is(err, exchange.ErrBadResponse) || len(got) != test.got {
			t.Errorf("range, %s: %d blocks, %v", name, len(got), err)
		}
	}
	answer = []*types.SignedBlock{blocks[1], stray}
	if got, err := client.BlocksByRoot(ctx, id, rootOf(t, blocks[1]), rootOf(t, blocks[2])); !errors.Is(err, exchange.ErrBadResponse) || len(got) != 1 {
		t.Errorf("roots: %d blocks, %v", len(got), err)
	}
}

func TestPeers(t *testing.T) {
	t.Parallel()
	n := leantest.New(t, 4, 15)
	hosts := leantest.Hosts(t, 3)
	one, two := n.Open(t), n.Open(t)
	a, b := start(t.Context(), hosts[0], one, quick), start(t.Context(), hosts[1], two, quick)
	leantest.Connect(t, hosts[0], hosts[1])
	knows := func(s *Service, id peer.ID, head types.Checkpoint) func() bool {
		return func() bool {
			peers := s.Peers()
			return len(peers) == 1 && peers[0].ID == id && peers[0].Head == head
		}
	}
	eventually(t, "both know each other", func() bool {
		return knows(a, hosts[1].PeerID(), two.Status().Head)() && knows(b, hosts[0].PeerID(), one.Status().Head)()
	})
	n.Extend(t, two, 1)
	eventually(t, "the new head is known", knows(a, hosts[1].PeerID(), two.Status().Head))

	// A node of another network has another genesis block.
	other := leantest.New(t, 3, 15)
	start(t.Context(), hosts[2], other.Open(t), quick)
	leantest.Connect(t, hosts[2], hosts[0])
	// Either may find out first.
	eventually(t, "the node of another network is gone", func() bool {
		return hosts[2].ConnectedPeers() == 0 && hosts[0].ConnectedPeers() == 1
	})
	if !knows(a, hosts[1].PeerID(), two.Status().Head)() {
		t.Error("the other peer is gone too")
	}
	a.Failed(hosts[1].PeerID(), errors.New("it is slow"))
	if hosts[0].ConnectedPeers() != 1 {
		t.Error("disconnected a peer that is slow")
	}
	a.Failed(hosts[1].PeerID(), exchange.Bad("made up"))
	eventually(t, "a peer that breaks the protocol is gone", func() bool { return hosts[0].ConnectedPeers() == 0 && len(a.Peers()) == 0 })
}

func TestSilentPeer(t *testing.T) {
	t.Parallel()
	hosts := leantest.Hosts(t, 2)
	start(t.Context(), hosts[0], leantest.New(t, 4, 15).Open(t), quick)
	leantest.Connect(t, hosts[1], hosts[0])
	eventually(t, "it is gone", func() bool { return hosts[1].ConnectedPeers() == 0 })
}

func TestConflict(t *testing.T) {
	t.Parallel()
	n := leantest.New(t, 4, 15)
	c := n.Open(t)
	genesis := c.Status().Head
	n.Extend(t, c, 2)
	head := c.Status().Head
	zero, other := types.Root{}, types.Root{7}
	for name, test := range map[string]struct {
		finalized, head types.Checkpoint
		ok              bool
	}{
		"ours":                        {genesis, head, true},
		"genesis alone":               {genesis, genesis, true},
		"genesis without its root":    {types.Checkpoint{}, genesis, true},
		"ahead of us":                 {types.Checkpoint{Root: other, Slot: 90}, types.Checkpoint{Root: types.Root{8}, Slot: 99}, true},
		"no head":                     {genesis, types.Checkpoint{Root: zero, Slot: 5}, false},
		"no finalized block":          {types.Checkpoint{Slot: 3}, head, false},
		"finalized after the head":    {types.Checkpoint{Root: other, Slot: 9}, head, false},
		"two blocks of a slot":        {types.Checkpoint{Root: other, Slot: 2}, head, false},
		"another genesis finalized":   {types.Checkpoint{Root: other}, head, false},
		"another genesis as its head": {types.Checkpoint{}, types.Checkpoint{Root: other}, false},
	} {
		if err := conflict(c, types.Status{Finalized: test.finalized, Head: test.head}); (err == nil) != test.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// receiver takes everything, unless refuse is set.
type receiver struct {
	got    chan any
	refuse error
}

func (r *receiver) take(m any) error {
	if r.refuse == nil {
		r.got <- m
	}
	return r.refuse
}
func (r *receiver) Block(_ peer.ID, b *types.SignedBlock) error                 { return r.take(b) }
func (r *receiver) Vote(_ peer.ID, v *types.SignedAttestation) error            { return r.take(v) }
func (r *receiver) Proof(_ peer.ID, p *types.SignedAggregatedAttestation) error { return r.take(p) }

func TestGossip(t *testing.T) {
	t.Parallel()
	hosts := leantest.Hosts(t, 2)
	in, out := &receiver{got: make(chan any, 100)}, &receiver{got: make(chan any, 100)}
	from, err := JoinGossip(hosts[0], out, 4, nil)
	must(t, err)
	_, err = JoinGossip(hosts[1], in, 4, []uint64{1, 3})
	must(t, err)
	leantest.Connect(t, hosts[0], hosts[1])

	proof := types.SingleMessageAggregate{Participants: types.BitlistOf(1), Proof: []byte{1}}
	slot := types.Slot(0)
	for name, publish := range map[string]func(context.Context) (any, error){
		"block": func(ctx context.Context) (any, error) {
			b := &types.SignedBlock{Block: types.Block{Slot: slot}}
			return b, from.PublishBlock(ctx, b)
		},
		"vote": func(ctx context.Context) (any, error) {
			v := &types.SignedAttestation{ValidatorIndex: 7, Data: types.AttestationData{Slot: slot}}
			return v, from.PublishVote(ctx, v)
		},
		"proof": func(ctx context.Context) (any, error) {
			p := &types.SignedAggregatedAttestation{Data: types.AttestationData{Slot: slot}, Proof: proof}
			return p, from.PublishProof(ctx, p)
		},
	} {
		// Until the mesh is there nothing comes through.
		eventually(t, name, func() bool {
			slot++
			want, err := publish(t.Context())
			must(t, err)
			select {
			case got := <-in.got:
				a, err := got.(marshaler).MarshalSSZ()
				must(t, err)
				b, err := want.(marshaler).MarshalSSZ()
				must(t, err)
				if len(a) != len(b) {
					t.Errorf("got %x, want %x", a, b)
				}
				return true
			case <-time.After(100 * time.Millisecond):
				return false
			}
		})
	}
	if _, err := JoinGossip(leantest.Hosts(t, 1)[0], in, 4, []uint64{4}); err == nil {
		t.Error("joined a subnet that there is not")
	}
	if len(out.got) != 0 {
		t.Error("the node got what it published itself")
	}
}

func TestVerdicts(t *testing.T) {
	t.Parallel()
	r := &receiver{got: make(chan any, 10)}
	g := &Gossip{receiver: r, committees: 4, checking: make(chan struct{}, 1)}
	vote, err := (&types.SignedAttestation{ValidatorIndex: 5}).MarshalSSZ()
	must(t, err)
	onSubnet := func(subnet uint64) func(peer.ID, []byte) error {
		return func(from peer.ID, encoded []byte) error { return g.vote(from, subnet, encoded) }
	}
	for name, test := range map[string]struct {
		receive func(peer.ID, []byte) error
		data    []byte
		refuse  error
		want    pubsub.ValidationResult
	}{
		"good":            {onSubnet(1), gossip.Compress(vote), nil, pubsub.ValidationAccept},
		"waits":           {onSubnet(1), gossip.Compress(vote), &chain.Missing{Err: chain.ErrUnknownBlock}, pubsub.ValidationIgnore},
		"known":           {onSubnet(1), gossip.Compress(vote), chain.ErrKnownBlock, pubsub.ValidationIgnore},
		"invalid":         {onSubnet(1), gossip.Compress(vote), chain.ErrVoteSignature, pubsub.ValidationReject},
		"another subnet":  {onSubnet(2), gossip.Compress(vote), nil, pubsub.ValidationReject},
		"not compressed":  {onSubnet(1), []byte{0xff, 0xff, 0xff}, nil, pubsub.ValidationReject},
		"too short":       {onSubnet(1), gossip.Compress(vote[1:]), nil, pubsub.ValidationReject},
		"no proof at all": {g.proof, gossip.Compress(nil), nil, pubsub.ValidationReject},
	} {
		r.refuse = test.refuse
		topic := "topic"
		if got := g.validator(test.receive)(t.Context(), "a", &pubsub.Message{Message: &pb.Message{Data: test.data, Topic: &topic}}); got != test.want {
			t.Errorf("%s: %v, want %v", name, got, test.want)
		}
	}
}

func TestSubnets(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		validators []types.ValidatorIndex
		aggregator bool
		extra      []uint64
		want       []uint64
	}{
		{nil, false, []uint64{2}, nil},
		{nil, true, nil, []uint64{0}},
		{[]types.ValidatorIndex{9, 1, 6}, false, []uint64{3}, []uint64{1, 2}},
		{[]types.ValidatorIndex{9, 1, 6}, true, []uint64{3, 1}, []uint64{1, 2, 3}},
	} {
		if got := Subnets(test.validators, 4, test.aggregator, test.extra); !slices.Equal(got, test.want) {
			t.Errorf("%+v: %v", test, got)
		}
	}
	if got := voteTopic(7); got != "/leanconsensus/12345678/attestation_7/ssz_snappy" {
		t.Error(got)
	}
}

func TestAdmits(t *testing.T) {
	t.Parallel()
	key, err := crypto.GenerateKey()
	must(t, err)
	node := func(entries ...enr.Entry) *enode.Node {
		var r enr.Record
		for _, entry := range entries {
			r.Set(entry)
		}
		must(t, enode.SignV4(&r, key))
		n, err := enode.New(enode.ValidSchemes, &r)
		must(t, err)
		return n
	}
	beacon := slices.Clone(eth2)
	beacon[0]++
	if !Admits(node(enr.WithEntry("eth2", eth2))) || Admits(node()) || Admits(node(enr.WithEntry("eth2", beacon))) || Admits(node(enr.WithEntry("eth2", eth2[:4]))) {
		t.Error("admits the wrong nodes")
	}
	if want := []byte{0x12, 0x34, 0x56, 0x78, 0, 0, 0, 0, 255, 255, 255, 255, 255, 255, 255, 255}; !bytes.Equal(eth2, want) {
		t.Errorf("eth2 %x", eth2)
	}
}
