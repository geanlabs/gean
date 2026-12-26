// Package p2p is lean Ethereum's network: the gossip topics, and the protocols by which nodes ask each
// other for blocks.
package p2p

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/p2p/exchange"
	"github.com/geanlabs/gean/internal/core/p2p/host"
	"github.com/geanlabs/gean/internal/lean/chain"
	"github.com/geanlabs/gean/internal/lean/types"
)

// MaxRequestBlocks is how many blocks a request may ask for.
const MaxRequestBlocks = 1024

// limits let a peer have all the blocks that it may ask for at once, which are about 200 MB, in the 10
// seconds that some clients wait. Some take an answer that ends early for all there is.
var limits = exchange.Limits{Answer: 1 << 30, Rate: 32 << 20, Burst: 32 << 20}

func protocol(name string, requestSize int64) *exchange.Protocol {
	return &exchange.Protocol{ID: "/leanconsensus/req/" + name + "/1/ssz_snappy", Name: name, RequestSize: requestSize}
}

var (
	statusProtocol = protocol("status", 80)
	// The roots come after the offset of their list.
	blocksByRoot  = protocol("blocks_by_root", 4+32*MaxRequestBlocks)
	blocksByRange = protocol("blocks_by_range", 16)
)

// Service answers and makes requests, and keeps track of the connected peers. Its methods may be called
// from any goroutine.
type Service struct {
	host     *host.Host
	chain    *chain.Chain
	exchange *exchange.Exchange
	timing   timing

	mu      sync.Mutex
	remotes map[peer.ID]*remote
}

// New returns a service of c, and starts to answer requests and to ask peers for their status.
func New(ctx context.Context, h *host.Host, c *chain.Chain, slot time.Duration) *Service {
	return start(ctx, h, c, defaultTiming(slot))
}

func start(ctx context.Context, h *host.Host, c *chain.Chain, timing timing) *Service {
	s := &Service{host: h, chain: c, exchange: exchange.New(h, limits), timing: timing, remotes: map[peer.ID]*remote{}}
	s.exchange.Handle(ctx, statusProtocol, s.answerStatus)
	s.exchange.Handle(ctx, blocksByRoot, s.answerBlocksByRoot)
	s.exchange.Handle(ctx, blocksByRange, s.answerBlocksByRange)
	h.SetPeerHandler(s.keep)
	return s
}

// marshaler is a container, or a pointer to one.
type marshaler interface{ MarshalSSZ() ([]byte, error) }

func one(m marshaler, err error) exchange.Answer {
	return func(yield func(exchange.Chunk, error) bool) {
		if err != nil {
			yield(exchange.Chunk{}, err)
			return
		}
		payload, err := m.MarshalSSZ()
		yield(exchange.Chunk{Payload: payload}, err)
	}
}

func fail(err error) exchange.Answer { return one(nil, err) }

func (s *Service) status() *types.Status {
	status := s.chain.Status()
	return &types.Status{Finalized: status.Finalized, Head: status.Head}
}

func (s *Service) answerStatus(id peer.ID, request []byte) exchange.Answer {
	var theirs types.Status
	if err := theirs.UnmarshalSSZ(request); err != nil {
		return fail(exchange.InvalidRequest("malformed status"))
	}
	s.told(id, theirs)
	return one(s.status(), nil)
}

func (s *Service) answerBlocksByRoot(_ peer.ID, request []byte) exchange.Answer {
	var r types.BlocksByRootRequest
	if err := r.UnmarshalSSZ(request); err != nil {
		return fail(exchange.InvalidRequest("malformed roots"))
	}
	return func(yield func(exchange.Chunk, error) bool) {
		seen := map[types.Root]bool{}
		for _, root := range r.Roots {
			if seen[root] {
				continue
			}
			seen[root] = true
			b, err := s.chain.SignedBlock(root)
			if b == nil && err == nil {
				continue
			}
			if !send(yield, b, err) {
				return
			}
		}
	}
}

func (s *Service) answerBlocksByRange(_ peer.ID, request []byte) exchange.Answer {
	var r types.BlocksByRangeRequest
	if err := r.UnmarshalSSZ(request); err != nil || r.Count == 0 || r.Count > MaxRequestBlocks {
		return fail(exchange.InvalidRequest(fmt.Sprintf("count has to be from 1 to %d", MaxRequestBlocks)))
	}
	// There are no blocks at slots that are so high that this overflows.
	blocks, err := s.chain.Range(r.StartSlot, r.StartSlot+types.Slot(r.Count))
	if errors.Is(err, chain.ErrPruned) {
		err = exchange.ErrUnavailable
	}
	if err != nil {
		return fail(err)
	}
	return func(yield func(exchange.Chunk, error) bool) {
		for _, block := range blocks {
			// Nobody has signed the genesis block.
			if block.Slot == 0 {
				continue
			}
			b, err := s.chain.SignedBlock(block.Root)
			if b == nil && err == nil {
				err = exchange.ErrUnavailable
			}
			if !send(yield, b, err) {
				return
			}
		}
	}
}

// send yields a block, and reports whether to go on.
func send(yield func(exchange.Chunk, error) bool, b *types.SignedBlock, err error) bool {
	if err != nil {
		yield(exchange.Chunk{}, err)
		return false
	}
	payload, err := b.MarshalSSZ()
	return yield(exchange.Chunk{Payload: payload}, err) && err == nil
}

// Status exchanges statuses with a peer.
func (s *Service) Status(ctx context.Context, id peer.ID) (types.Status, error) {
	var theirs types.Status
	request, err := s.status().MarshalSSZ()
	if err != nil {
		return theirs, err
	}
	response, err := s.exchange.RequestOne(ctx, id, statusProtocol, request)
	if err != nil {
		return theirs, err
	}
	if err := theirs.UnmarshalSSZ(response); err != nil {
		return theirs, exchange.Bad("status: %v", err)
	}
	return theirs, nil
}

// The requests below return what arrived before an error along with it: that much is checked to be what
// was asked for, though not to be valid.

// BlocksByRange asks for the blocks of the count slots from start on the peer's chain. It may send only the
// first of them.
func (s *Service) BlocksByRange(ctx context.Context, id peer.ID, start types.Slot, count uint64) ([]*types.SignedBlock, error) {
	var last *types.Block
	var lastRoot types.Root
	return s.blocks(ctx, id, blocksByRange, &types.BlocksByRangeRequest{StartSlot: start, Count: count}, count, func(root types.Root, b *types.Block) error {
		if b.Slot < start || uint64(b.Slot-start) >= count || last != nil && b.Slot <= last.Slot {
			return exchange.Bad("slot %d is out of range or order", b.Slot)
		}
		if last != nil && b.ParentRoot != lastRoot {
			return exchange.Bad("block of slot %d is not on the one before it", b.Slot)
		}
		last, lastRoot = b, root
		return nil
	})
}

// BlocksByRoot asks for blocks by their roots. A peer leaves out those it does not have.
func (s *Service) BlocksByRoot(ctx context.Context, id peer.ID, roots ...types.Root) ([]*types.SignedBlock, error) {
	left := map[types.Root]bool{}
	for _, root := range roots {
		left[root] = true
	}
	return s.blocks(ctx, id, blocksByRoot, &types.BlocksByRootRequest{Roots: roots}, uint64(len(roots)), func(root types.Root, _ *types.Block) error {
		if !left[root] {
			return exchange.Bad("block %x was not asked for, or came twice", root)
		}
		delete(left, root)
		return nil
	})
}

// blocks requests blocks, of which there may be count and each of which check allows.
func (s *Service) blocks(ctx context.Context, id peer.ID, p *exchange.Protocol, request marshaler, count uint64,
	check func(types.Root, *types.Block) error) ([]*types.SignedBlock, error) {
	encoded, err := request.MarshalSSZ()
	if err != nil {
		return nil, err
	}
	var blocks []*types.SignedBlock
	err = s.exchange.Request(ctx, id, p, encoded, count, func(chunk exchange.Chunk) error {
		b := new(types.SignedBlock)
		if err := b.UnmarshalSSZ(chunk.Payload); err != nil {
			return exchange.Bad("block: %v", err)
		}
		root, err := b.Block.HashTreeRoot()
		if err != nil {
			return err
		}
		if err := check(root, &b.Block); err != nil {
			return err
		}
		blocks = append(blocks, b)
		return nil
	})
	return blocks, err
}
