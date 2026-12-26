// Package syncer asks peers for what gossip did not bring: the chain up to its head, blocks and
// payloads that others build on, data columns, and the blocks from before the one the node started at.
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

	"github.com/geanlabs/gean/internal/chain"
	"github.com/geanlabs/gean/internal/core/lifecycle"
	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/forkchoice"
	"github.com/geanlabs/gean/internal/p2p"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

const (
	// window is how many slots are asked for at a time. Blocks take megabytes when they are full of
	// signatures, and two windows are in memory at once.
	window = 16
	// tolerance is how many slots the head may trail a peer's before gossip is not enough.
	tolerance = 2
	// maxAncestors is how far back a lookup goes for a block that is known.
	maxAncestors = 32
	// maxLookups is how many blocks and payloads are looked up at once.
	maxLookups = 8
	// attempts is how many peers are asked for one thing.
	attempts = 3
	// cooldown is how long a peer that failed is left alone.
	cooldown = 30 * time.Second
)

var (
	errNoPeer = errors.New("no peer has it")
	// errLacks is of a peer that does not have a block or payload that was looked up, which may be because nobody does.
	errLacks = errors.New("peer lacks it")
)

// Syncer asks peers for what a chain lacks.
type Syncer struct {
	chain   *chain.Chain
	network *p2p.Service
	config  *types.Config
	// poll is how often the syncer looks for work.
	poll time.Duration

	ctx   context.Context
	group lifecycle.Group
	// behind is set while the head is far from that of peers.
	behind atomic.Bool

	mu sync.Mutex
	// lookups are under way.
	lookups map[validate.Missing]bool
	// cooling has when a peer that failed may be asked again.
	cooling map[peer.ID]time.Time
}

// New returns a syncer that Run starts. It stops when ctx is done.
func New(ctx context.Context, c *chain.Chain, network *p2p.Service) *Syncer {
	return &Syncer{
		chain: c, network: network, config: c.Config, ctx: ctx, poll: time.Second,
		lookups: map[validate.Missing]bool{}, cooling: map[peer.ID]time.Time{},
	}
}

// Run syncs until the context is done, and returns when all its goroutines have.
func (s *Syncer) Run() {
	s.group.Go(func() { s.every(s.fetchWaitedFor) })
	s.group.Go(func() { s.every(s.backfill) })
	s.group.Go(func() { s.every(s.fillGap) })
	s.every(s.catchUp)
	s.group.Close()
}

// every calls f again and again, with a pause after each call.
func (s *Syncer) every(f func()) {
	timer := time.NewTimer(s.poll)
	defer timer.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-timer.C:
			f()
			timer.Reset(s.poll)
		}
	}
}

// Behind reports whether the node is catching up with the chain of its peers.
func (s *Syncer) Behind() bool { return s.behind.Load() }

// pick returns a random peer that ok holds for, or false if there is none that has not just failed.
func (s *Syncer) pick(ok func(*p2p.Peer) bool) (p2p.Peer, bool) {
	peers := s.network.Peers()
	s.mu.Lock()
	defer s.mu.Unlock()
	peers = slices.DeleteFunc(peers, func(p p2p.Peer) bool { return time.Now().Before(s.cooling[p.ID]) || !ok(&p) })
	if len(peers) == 0 {
		return p2p.Peer{}, false
	}
	return peers[rand.IntN(len(peers))], true //nolint:gosec // Which peer it is is no secret.
}

// failed leaves a peer alone for a while, and disconnects one that broke the protocol.
func (s *Syncer) failed(id peer.ID, err error) {
	if s.ctx.Err() != nil {
		return
	}
	logger.Warn(logger.Sync, "%s: %v", id, err)
	s.mu.Lock()
	now := time.Now()
	for other, until := range s.cooling {
		if now.After(until) {
			delete(s.cooling, other)
		}
	}
	s.cooling[id] = now.Add(cooldown)
	s.mu.Unlock()
	if errors.Is(err, p2p.ErrBadResponse) {
		s.network.Disconnect(s.ctx, id, p2p.GoodbyeFault)
	}
}

// fromPeers has several peers tried until get works with one.
func (s *Syncer) fromPeers(ok func(*p2p.Peer) bool, get func(peer.ID) error) error {
	err, asked := errNoPeer, map[peer.ID]bool{}
	for range attempts {
		p, found := s.pick(func(p *p2p.Peer) bool { return !asked[p.ID] && ok(p) })
		if !found {
			return err
		}
		if err = get(p.ID); err == nil || s.ctx.Err() != nil {
			return err
		}
		asked[p.ID] = true
		if !errors.Is(err, errLacks) {
			s.failed(p.ID, err)
		}
	}
	return err
}

func anyPeer(*p2p.Peer) bool { return true }

// Want has a block or payload looked up that a message from a peer was found to need.
func (s *Syncer) Want(from peer.ID, missing validate.Missing) {
	// When the head is far behind, everything new builds on what is unknown.
	if s.behind.Load() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lookups[missing] || len(s.lookups) >= maxLookups {
		return
	}
	s.lookups[missing] = true
	s.group.Go(func() {
		defer func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			delete(s.lookups, missing)
		}()
		if err := s.lookUp(from, missing); err != nil && s.ctx.Err() == nil {
			logger.Warn(logger.Sync, "look up block %x, payload %t: %v", missing.Block, missing.Payload, err)
		}
	})
}

func (s *Syncer) lookUp(from peer.ID, missing validate.Missing) error {
	get := func(id peer.ID) error {
		if missing.Payload {
			return s.importPayloadOf(id, missing.Block)
		}
		return s.importWithAncestors(id, missing.Block)
	}
	// The peer that sent the message should have what it builds on.
	if s.connected(from) {
		err := get(from)
		if err == nil {
			return nil
		}
		s.failed(from, err)
	}
	return s.fromPeers(anyPeer, get)
}

func (s *Syncer) connected(id peer.ID) bool {
	return slices.ContainsFunc(s.network.Peers(), func(p p2p.Peer) bool { return p.ID == id })
}

// importWithAncestors imports a block and those before it that are missing.
func (s *Syncer) importWithAncestors(id peer.ID, root types.Root) error {
	var blocks []*versioned.Block
	for {
		known, err := s.chain.Has(s.ctx, root)
		if err != nil {
			return err
		}
		if known {
			break
		}
		if len(blocks) == maxAncestors {
			return fmt.Errorf("no known block among %d ancestors", maxAncestors)
		}
		got, err := s.network.BlocksByRoot(s.ctx, id, []types.Root{root})
		if err != nil {
			return err
		}
		if len(got) == 0 {
			return fmt.Errorf("block %x: %w", root, errLacks)
		}
		blocks = append(blocks, got[0])
		root = got[0].Header().ParentRoot
	}
	slices.Reverse(blocks)
	return s.importBlocks(id, blocks, nil)
}

// importPayloadOf fetches the payload of an imported block, and imports it.
func (s *Syncer) importPayloadOf(id peer.ID, root types.Root) error {
	envelopes, err := s.network.EnvelopesByRoot(s.ctx, id, []types.Root{root})
	if err != nil {
		return err
	}
	if len(envelopes) == 0 {
		return fmt.Errorf("payload of block %x: %w", root, errLacks)
	}
	return s.importPayload(envelopes[0], nil)
}

// parts are the payloads and columns of blocks.
type parts struct {
	envelopes map[types.Root]*versioned.Envelope
	columns   map[types.Root][]*izar.DataColumnSidecar
}

// importBlocks imports blocks that follow each other, with their payloads. What of comes without is
// fetched if the next block needs it.
func (s *Syncer) importBlocks(id peer.ID, blocks []*versioned.Block, with *parts) error {
	for _, block := range blocks {
		root, err := s.config.SSZ().HashTreeRoot(block.Message())
		if err != nil {
			return err
		}
		if with != nil && block.Fulu != nil {
			// It is only imported with its columns.
			if err := s.chain.AddColumns(s.ctx, with.columns[root]); err != nil {
				return err
			}
		}
		err = s.chain.ImportBlock(s.ctx, block)
		if errors.Is(err, forkchoice.ErrUnknownPayload) {
			if err = s.importPayloadOf(id, block.Header().ParentRoot); err != nil {
				return fmt.Errorf("payload of the block before slot %d: %w", block.Slot(), err)
			}
			err = s.chain.ImportBlock(s.ctx, block)
		}
		if err != nil {
			return s.blame(block, err)
		}
		if with == nil {
			continue
		}
		if envelope := with.envelopes[root]; envelope != nil {
			if err := s.importPayload(envelope, with.columns[root]); err != nil {
				return fmt.Errorf("payload of slot %d: %w", block.Slot(), err)
			}
		}
	}
	return nil
}

// blame makes the error of a block that no honest peer sends one of a bad response.
func (s *Syncer) blame(block *versioned.Block, err error) error {
	root, hashErr := s.config.SSZ().HashTreeRoot(block.Message())
	if hashErr != nil {
		return hashErr
	}
	invalid, doErr := s.chain.Invalid(s.ctx, root)
	if doErr != nil {
		return doErr
	}
	if invalid {
		return fmt.Errorf("%w: block of slot %d: %w", p2p.ErrBadResponse, block.Slot(), err)
	}
	return fmt.Errorf("block of slot %d: %w", block.Slot(), err)
}

// importPayload imports a payload once it has its columns, of which some may be here.
func (s *Syncer) importPayload(envelope *versioned.Envelope, columns []*izar.DataColumnSidecar) error {
	if err := s.chain.AddColumns(s.ctx, columns); err != nil {
		return err
	}
	return s.chain.ImportPayload(s.ctx, envelope)
}
