package syncer

import (
	"errors"
	"fmt"
	"slices"

	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/p2p"
	"github.com/geanlabs/gean/internal/store"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/transition/rules"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// backfill fetches the blocks that nodes have to serve and that come before the oldest one here. It
// waits while the node is catching up.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/p2p-interface.md#beaconblocksbyrange-v1
func (s *Syncer) backfill() {
	for s.ctx.Err() == nil && !s.behind.Load() {
		oldest, err := s.chain.Store.Oldest()
		if err != nil {
			logger.Error(logger.Sync, "read the oldest block: %v", err)
			return
		}
		if oldest.Slot <= s.firstServed() {
			return
		}
		if err := s.backfillBefore(oldest); err != nil {
			// Peers that kept blocks from longer ago may still come.
			if s.ctx.Err() == nil && !errors.Is(err, errNoPeer) {
				logger.Warn(logger.Sync, "fetch blocks before slot %d: %v", oldest.Slot, err)
			}
			return
		}
	}
}

// firstServed returns the first slot that peers may ask for blocks of.
func (s *Syncer) firstServed() types.Slot {
	now := transition.ComputeEpochAtSlot(s.config, s.chain.CurrentSlot())
	return max(transition.ComputeStartSlotAtEpoch(s.config, now-min(now, s.config.MinEpochsForBlockRequests())), s.firstKnown())
}

// firstKnown returns the first slot whose blocks gean can read. A network may go without some forks.
func (s *Syncer) firstKnown() types.Slot {
	return transition.ComputeStartSlotAtEpoch(s.config,
		min(s.config.ForkEpoch(types.Fulu), s.config.ForkEpoch(types.Gloas), s.config.ForkEpoch(types.Heze), s.config.ForkEpoch(types.Izar)))
}

// backfillBefore fetches the last blocks before the oldest one.
func (s *Syncer) backfillBefore(oldest store.Entry) error {
	var g *segment
	// Peers need not have what comes before the first slot, but if all from there on are empty, the block
	// to find does.
	first := s.firstServed()
	for start := oldest.Slot; ; {
		if start == s.firstKnown() {
			return fmt.Errorf("%w: no block before slot %d", errNoPeer, oldest.Slot)
		}
		if start > first {
			start -= min(start-first, window)
		} else {
			start -= min(start-s.firstKnown(), window)
		}
		p, ok := s.pick(func(p *p2p.Peer) bool { return p.Status.EarliestAvailableSlot <= start })
		if !ok {
			return errNoPeer
		}
		var err error
		if g, err = s.download(p.ID, start, oldest.Slot); err == nil && len(g.blocks) > 0 && g.roots[len(g.roots)-1] != oldest.Parent {
			err = fmt.Errorf("%w: its last block before slot %d is not the parent", p2p.ErrBadResponse, oldest.Slot)
		}
		if err != nil {
			s.failed(p.ID, err)
			return err
		}
		if len(g.blocks) > 0 {
			break
		}
	}
	ancients, err := s.verifyAncients(g, oldest)
	if err != nil {
		s.failed(g.from, err)
		return err
	}
	return s.chain.Prepend(s.ctx, ancients)
}

// verifyAncients returns a segment that ends in the parent of the oldest block, newest block first. The
// hashes that link the blocks to it vouch for them, but the payloads have to be checked.
func (s *Syncer) verifyAncients(g *segment, oldest store.Entry) ([]store.Ancient, error) {
	state, err := s.chain.FinalizedState(s.ctx)
	if err != nil {
		return nil, err
	}
	var ancients []store.Ancient
	parentHash := oldest.ParentHash
	for n, block := range slices.Backward(g.blocks) {
		root := g.roots[n]
		own, parent := block.ExecutionHashes()
		ancient := store.Ancient{Root: root, Block: block}
		switch {
		case block.Fulu != nil:
			ancient.Columns = g.columns[root]
		case parentHash == own:
			envelope := g.envelopes[root]
			if envelope == nil {
				return nil, fmt.Errorf("peer lacks the payload of slot %d", block.Slot())
			}
			if err := s.verifyAncientPayload(state, block, envelope); err != nil {
				return nil, fmt.Errorf("%w: payload of slot %d: %w", p2p.ErrBadResponse, block.Slot(), err)
			}
			ancient.Envelope, ancient.Columns = envelope, g.columns[root]
		}
		ancients = append(ancients, ancient)
		parentHash = parent
	}
	return ancients, nil
}

func (s *Syncer) verifyAncientPayload(state *versioned.State, block *versioned.Block, envelope *versioned.Envelope) error {
	i := s.chain.Importer
	if err := i.Rules().CheckBackfilledEnvelope(state, block, envelope, rules.Verifiers{BLS: i.VerifyBLS, XMSS: i.Verify}); err != nil {
		return err
	}
	hash, err := execution.BlockHash(s.config, envelope.Message())
	if err != nil {
		return err
	}
	if hash != envelope.Message().Payload.BlockHash {
		return fmt.Errorf("its hash is %x", hash)
	}
	return nil
}
