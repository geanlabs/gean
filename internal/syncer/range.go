package syncer

import (
	"context"
	"errors"
	"fmt"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/chain"
	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/forkchoice"
	"github.com/geanlabs/gean/internal/p2p"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// segment is a part of a peer's chain.
type segment struct {
	from   peer.ID
	blocks []*izar.SignedBeaconBlock
	roots  []types.Root
	parts
}

// catchUp imports the chain of peers whose head is ahead.
func (s *Syncer) catchUp() {
	target, ok := s.target()
	s.behind.Store(ok)
	if !ok {
		return
	}
	defer s.behind.Store(false)
	before := s.chain.Status().HeadSlot
	logger.Info(logger.Sync, "at slot %d, peers are at %d", before, target)
	err := s.importRange(before+1, target)
	if s.ctx.Err() != nil {
		return
	}
	// The peers may be on a fork from before the head.
	if finalized := s.finalizedSlot(); errors.Is(err, errFork) && finalized < before {
		err = s.importRange(finalized+1, target)
	}
	if err != nil {
		logger.Warn(logger.Sync, "catch up to slot %d: %v", target, err)
	}
}

// target returns the highest slot that a peer's head is at, if that is far enough ahead.
func (s *Syncer) target() (types.Slot, bool) {
	head, now := s.chain.Status().HeadSlot, s.chain.CurrentSlot()
	p, ok := s.pick(func(p *p2p.Peer) bool {
		return p.Status.HeadSlot > head+tolerance && p.Status.HeadSlot <= now+1
	})
	return p.Status.HeadSlot, ok
}

func (s *Syncer) finalizedSlot() types.Slot {
	return transition.ComputeStartSlotAtEpoch(s.config, s.chain.Status().FinalizedEpoch)
}

// errFork is of a segment that builds on nothing known.
var errFork = errors.New("peer is on a fork from before what was asked for")

// importRange imports the slots from start to end. While it imports one segment it downloads the next.
func (s *Syncer) importRange(start, end types.Slot) error {
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	type result struct {
		*segment
		err error
	}
	segments := make(chan result)
	s.group.Go(func() {
		defer close(segments)
		for ; start <= end; start += window {
			var next *segment
			err := s.fromPeers(func(p *p2p.Peer) bool {
				return p.Status.HeadSlot >= min(end, start+window-1) && p.Status.EarliestAvailableSlot <= start
			}, func(id peer.ID) (err error) {
				next, err = s.download(id, start, start+window)
				return err
			})
			select {
			case segments <- result{next, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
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
		err := s.importBlocks(next.from, next.blocks, &next.parts)
		if errors.Is(err, forkchoice.ErrUnknownBlock) {
			// Some of what comes before was left out, or is on another fork.
			if err = s.importWithAncestors(next.from, next.blocks[0].Message.ParentRoot); err != nil {
				return errors.Join(errFork, err)
			}
			err = s.importBlocks(next.from, next.blocks, &next.parts)
		}
		if err != nil {
			s.failed(next.from, err)
			return err
		}
	}
	if empty && s.ctx.Err() == nil && last != "" {
		err := fmt.Errorf("no block up to slot %d, where it says its head is", end)
		s.failed(last, err)
		return err
	}
	return nil
}

// download fetches the blocks of the slots from start up to end, which it leaves out, with their
// payloads and columns.
func (s *Syncer) download(id peer.ID, start, end types.Slot) (*segment, error) {
	g := &segment{from: id}
	for start < end {
		// A peer may send only the first part of what it has.
		blocks, err := s.network.BlocksByRange(s.ctx, id, start, uint64(end-start))
		if err != nil {
			return nil, err
		}
		if len(blocks) == 0 {
			break
		}
		for _, block := range blocks {
			root, err := s.config.SSZ().HashTreeRoot(&block.Message)
			if err != nil {
				return nil, err
			}
			if n := len(g.roots); n > 0 && block.Message.ParentRoot != g.roots[n-1] {
				return nil, fmt.Errorf("%w: block of slot %d is not on the one before it", p2p.ErrBadResponse, block.Message.Slot)
			}
			g.blocks, g.roots = append(g.blocks, block), append(g.roots, root)
		}
		start = blocks[len(blocks)-1].Message.Slot + 1
	}
	return g, s.downloadParts(g)
}

// downloadParts fetches the payloads of a segment's blocks, and the columns of those. The payload that
// the last block has may not be part of the chain, and is left out if the peer lacks it.
func (s *Syncer) downloadParts(g *segment) error {
	g.envelopes = map[types.Root]*izar.SignedExecutionPayloadEnvelope{}
	missing := map[types.Root]bool{}
	for n, root := range g.roots {
		if n == len(g.roots)-1 || buildsOnPayload(g.blocks[n+1], g.blocks[n]) {
			missing[root] = true
		}
	}
	for len(missing) > 0 {
		var roots []types.Root
		for _, root := range g.roots {
			if missing[root] {
				roots = append(roots, root)
			}
		}
		envelopes, err := s.network.EnvelopesByRoot(s.ctx, g.from, roots)
		if err != nil {
			return err
		}
		if len(envelopes) == 0 {
			if len(missing) == 1 && missing[g.roots[len(g.roots)-1]] {
				break
			}
			return fmt.Errorf("peer lacks %d payloads of its chain", len(missing))
		}
		for _, envelope := range envelopes {
			g.envelopes[envelope.Message.BeaconBlockRoot] = envelope
			delete(missing, envelope.Message.BeaconBlockRoot)
		}
	}

	wanted := map[types.Root]chain.Lacking{}
	for n, root := range g.roots {
		if g.envelopes[root] != nil && len(commitments(g.blocks[n])) > 0 && !s.chain.ColumnsExpired(g.blocks[n].Message.Slot) {
			wanted[root] = chain.Lacking{Slot: g.blocks[n].Message.Slot, Commitments: commitments(g.blocks[n]), Columns: s.chain.Sampled(g.blocks[n].Message.Slot)}
		}
	}
	var err error
	g.columns, err = s.fetchColumns(wanted)
	return err
}

// buildsOnPayload reports whether a block builds on the payload of its parent.
func buildsOnPayload(block, parent *izar.SignedBeaconBlock) bool {
	return block.Message.Body.SignedExecutionPayloadBid.Message.ParentBlockHash ==
		parent.Message.Body.SignedExecutionPayloadBid.Message.BlockHash
}

func commitments(block *izar.SignedBeaconBlock) []types.KZGCommitment {
	return block.Message.Body.SignedExecutionPayloadBid.Message.BlobKZGCommitments
}
