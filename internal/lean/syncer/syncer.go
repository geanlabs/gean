// Package syncer asks peers for what gossip did not bring: the chain up to their heads, and blocks that
// others need.
package syncer

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/lifecycle"
	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/core/p2p/exchange"
	"github.com/geanlabs/gean/internal/lean/chain"
	"github.com/geanlabs/gean/internal/lean/importer"
	"github.com/geanlabs/gean/internal/lean/p2p"
	"github.com/geanlabs/gean/internal/lean/types"
)

const (
	// tolerance is how many slots the head may trail a peer's before gossip is not enough.
	tolerance = 1
	// maxLookups is how many blocks are looked up at once.
	maxLookups = 8
	// attempts is how many peers are asked for one thing.
	attempts = 3
	// cooldown is how long a peer that failed is left alone.
	cooldown = 30 * time.Second
	// lifetime is for how many slots a peer's status counts. It outlasts one that the peer fails to renew.
	lifetime = 8
)

var (
	errNoPeer = errors.New("no peer has it")
	// errLacks is of a peer that does not have a block that was looked up, which may be because nobody does.
	errLacks = errors.New("peer lacks it")
	// errFork is of blocks that build on nothing known.
	errFork = errors.New("peer is on a fork from before what was asked for")
)

// Syncer asks peers for what a chain lacks.
type Syncer struct {
	chain    *chain.Chain
	importer *importer.Importer
	network  *p2p.Service
	slot     time.Duration
	// poll is how often the syncer looks whether peers are ahead.
	poll time.Duration
	// window is how many slots are asked for at a time. A block takes 200 KB or more, and two windows are
	// in memory at once.
	window types.Slot
	// maxAncestors is how far back a lookup goes for a block that is known.
	maxAncestors int

	ctx   context.Context
	group lifecycle.Group
	// behind is set while the head is far from that of peers.
	behind atomic.Bool

	mu sync.Mutex
	// lookups are under way.
	lookups map[types.Root]bool
	// cooling has when a peer that failed may be asked again.
	cooling map[peer.ID]time.Time
}

// New returns a syncer that Run starts, and the importer that it gives blocks to, which has it look up
// what is missing. It stops when ctx is done. keep is as for the importer.
func New(ctx context.Context, c *chain.Chain, network *p2p.Service, slot time.Duration, keep func(types.ValidatorIndex) bool) (*Syncer, *importer.Importer) {
	s := &Syncer{
		chain: c, network: network, slot: slot, ctx: ctx,
		poll: time.Second, window: 64, maxAncestors: 32,
		lookups: map[types.Root]bool{}, cooling: map[peer.ID]time.Time{},
	}
	s.importer = importer.New(c, keep, s.want)
	return s, s.importer
}

// Run syncs until the context is done, and returns when all its goroutines have.
func (s *Syncer) Run() {
	timer := time.NewTimer(s.poll)
	defer timer.Stop()
	defer s.group.Close()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-timer.C:
			s.catchUp()
			timer.Reset(s.poll)
		}
	}
}

// ahead returns the peers with a head that is not here, though of a slot after our head's. Those that
// lately failed to send what they say they have do not count.
func (s *Syncer) ahead() ([]p2p.Peer, error) {
	status := s.chain.Status()
	now := types.Slot(status.Intervals / types.IntervalsPerSlot)
	var ahead []p2p.Peer
	for _, p := range s.network.Peers() {
		// Clocks may differ by a little.
		if p.Head.Slot <= status.Head.Slot || p.Head.Slot > now+1 || time.Since(p.At) > lifetime*s.slot || s.isCooling(p.ID) {
			continue
		}
		here, err := s.chain.Has(p.Head.Root)
		if err != nil {
			return nil, err
		}
		if !here {
			ahead = append(ahead, p)
		}
	}
	return ahead, nil
}

// NetworkHead returns the slot of the highest head that peers have and this node lacks, or 0 if there is none.
func (s *Syncer) NetworkHead() (types.Slot, error) {
	ahead, err := s.ahead()
	var highest types.Slot
	for _, p := range ahead {
		highest = max(highest, p.Head.Slot)
	}
	return highest, err
}

// catchUp imports the chain of peers whose head is ahead.
func (s *Syncer) catchUp() {
	target, err := s.NetworkHead()
	if err != nil {
		logger.Error(logger.Sync, "look for the heads of peers: %v", err)
		return
	}
	status := s.chain.Status()
	if target <= status.Head.Slot+tolerance {
		return
	}
	s.behind.Store(true)
	defer s.behind.Store(false)
	logger.Info(logger.Sync, "at slot %d, peers are at %d", status.Head.Slot, target)
	err = s.importRange(status.Head.Slot+1, target)
	// The peers may be on a fork from before the head.
	if errors.Is(err, errFork) && status.Finalized.Slot < status.Head.Slot {
		err = s.importRange(status.Finalized.Slot+1, target)
	}
	if err != nil && s.ctx.Err() == nil {
		logger.Warn(logger.Sync, "catch up to slot %d: %v", target, err)
	}
}

// segment is a part of a peer's chain.
type segment struct {
	from   peer.ID
	blocks []*types.SignedBlock
	err    error
}

// importRange imports the slots from start to end. While it imports one segment it downloads the next.
func (s *Syncer) importRange(start, end types.Slot) error {
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	segments := make(chan segment)
	s.group.Go(func() {
		defer close(segments)
		for ; start <= end; start += s.window {
			var next segment
			next.err = s.fromPeers(func(p *p2p.Peer) bool {
				return p.Head.Slot >= min(end, start+s.window-1)
			}, func(id peer.ID) (err error) {
				next.from = id
				next.blocks, err = s.download(ctx, id, start, min(end+1, start+s.window))
				return err
			})
			select {
			case segments <- next:
			case <-ctx.Done():
				return
			}
			if next.err != nil {
				return
			}
		}
	})
	empty := true
	var last peer.ID
	for next := range segments {
		if next.err != nil {
			return next.err
		}
		last = next.from
		if len(next.blocks) == 0 {
			continue
		}
		empty = false
		err := s.importBlocks(next.from, next.blocks)
		if errors.As(err, new(*chain.Missing)) {
			// Some of what comes before was left out, or is on another fork.
			if err = s.importWithAncestors(next.from, next.blocks[0].Block.ParentRoot); err != nil {
				return errors.Join(errFork, err)
			}
			err = s.importBlocks(next.from, next.blocks)
		}
		if err != nil {
			s.failed(next.from, err)
			return err
		}
	}
	if empty && last != "" && s.ctx.Err() == nil {
		err := fmt.Errorf("no block up to slot %d, where it says its head is", end)
		s.failed(last, err)
		return err
	}
	return nil
}

// download fetches the blocks of the slots from start up to end, which it leaves out.
func (s *Syncer) download(ctx context.Context, id peer.ID, start, end types.Slot) ([]*types.SignedBlock, error) {
	var blocks []*types.SignedBlock
	for start < end {
		// A peer may send only the first part of what it has.
		more, err := s.network.BlocksByRange(ctx, id, start, uint64(end-start))
		if err != nil {
			return nil, err
		}
		if len(more) == 0 {
			break
		}
		blocks = append(blocks, more...)
		start = more[len(more)-1].Block.Slot + 1
	}
	return blocks, nil
}

// importBlocks imports blocks that follow each other.
func (s *Syncer) importBlocks(id peer.ID, blocks []*types.SignedBlock) error {
	for _, b := range blocks {
		if s.ctx.Err() != nil {
			return s.ctx.Err()
		}
		switch err := s.importer.Block(id, b); {
		case err == nil, errors.Is(err, chain.ErrKnownBlock):
		case chain.Invalid(err):
			return fmt.Errorf("%w: block of slot %d: %w", exchange.ErrBadResponse, b.Block.Slot, err)
		default:
			return fmt.Errorf("block of slot %d: %w", b.Block.Slot, err)
		}
	}
	return nil
}

// importWithAncestors imports a block and those before it that are missing.
func (s *Syncer) importWithAncestors(id peer.ID, root types.Root) error {
	var blocks []*types.SignedBlock
	for {
		here, err := s.chain.Has(root)
		if err != nil {
			return err
		}
		if here {
			break
		}
		if len(blocks) == s.maxAncestors {
			return fmt.Errorf("no known block among %d ancestors", s.maxAncestors)
		}
		got, err := s.network.BlocksByRoot(s.ctx, id, root)
		if err != nil {
			return err
		}
		if len(got) == 0 {
			return fmt.Errorf("block %x: %w", root, errLacks)
		}
		blocks = append(blocks, got[0])
		root = got[0].Block.ParentRoot
	}
	slices.Reverse(blocks)
	return s.importBlocks(id, blocks)
}

// want has a block looked up that something from a peer was found to need.
func (s *Syncer) want(from peer.ID, root types.Root) {
	// When the head is far behind, everything new builds on what is unknown.
	if s.behind.Load() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lookups[root] || len(s.lookups) >= maxLookups {
		return
	}
	s.lookups[root] = true
	s.group.Go(func() {
		defer func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			delete(s.lookups, root)
		}()
		if err := s.lookUp(from, root); err != nil && s.ctx.Err() == nil {
			logger.Warn(logger.Sync, "look up block %x: %v", root, err)
		}
	})
}

func (s *Syncer) lookUp(from peer.ID, root types.Root) error {
	get := func(id peer.ID) error { return s.importWithAncestors(id, root) }
	// The peer that sent what needs it should have it.
	if !s.isCooling(from) && slices.ContainsFunc(s.network.Peers(), func(p p2p.Peer) bool { return p.ID == from }) {
		err := get(from)
		if err == nil {
			return nil
		}
		if !errors.Is(err, errLacks) {
			s.failed(from, err)
		}
	}
	return s.fromPeers(func(p *p2p.Peer) bool { return p.ID != from }, get)
}

// fromPeers has several peers that ok holds for tried, in random order, until get works with one.
func (s *Syncer) fromPeers(ok func(*p2p.Peer) bool, get func(peer.ID) error) error {
	peers := s.network.Peers()
	peers = slices.DeleteFunc(peers, func(p p2p.Peer) bool { return !ok(&p) || s.isCooling(p.ID) })
	rand.Shuffle(len(peers), func(i, j int) { peers[i], peers[j] = peers[j], peers[i] })
	err := errNoPeer
	for _, p := range peers[:min(attempts, len(peers))] {
		if err = get(p.ID); err == nil || s.ctx.Err() != nil {
			return err
		}
		if !errors.Is(err, errLacks) {
			s.failed(p.ID, err)
		}
	}
	return err
}

func (s *Syncer) isCooling(id peer.ID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return time.Now().Before(s.cooling[id])
}

// failed leaves a peer alone for a while, and disconnects one that broke the protocol.
func (s *Syncer) failed(id peer.ID, err error) {
	if s.ctx.Err() != nil {
		return
	}
	logger.Warn(logger.Sync, "%s: %v", id, err)
	now := time.Now()
	s.mu.Lock()
	for other, until := range s.cooling {
		if now.After(until) {
			delete(s.cooling, other)
		}
	}
	s.cooling[id] = now.Add(cooldown)
	s.mu.Unlock()
	s.network.Failed(id, err)
}
