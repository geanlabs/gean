package p2p

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/core/p2p/discovery"
	"github.com/geanlabs/gean/internal/core/p2p/exchange"
	"github.com/geanlabs/gean/internal/lean/chain"
	"github.com/geanlabs/gean/internal/lean/types"
)

const (
	// maxPeers is how many peers may be connected before one that dials in is turned away. It leaves room
	// above the number up to which this node dials.
	maxPeers = discovery.TargetPeers + discovery.TargetPeers/10
	// maxMisses is how many times in a row a peer may fail to tell its status.
	maxMisses = 3
)

// timing is when peers are asked for their status.
type timing struct {
	greeting time.Duration // how long a peer that dialed in has to send its own
	refresh  time.Duration // how old it may be
}

func defaultTiming(slot time.Duration) timing { return timing{greeting: slot, refresh: 2 * slot} }

// Peer is a connected peer that may be of the same chain.
type Peer struct {
	ID peer.ID
	types.Status
	At time.Time // when it told the status
}

// remote is what is known of a connected peer. The service's mutex guards it.
type remote struct {
	status types.Status
	at     time.Time // zero until it has told
}

// Peers returns the peers that have told their status.
func (s *Service) Peers() []Peer {
	s.mu.Lock()
	defer s.mu.Unlock()
	var known []Peer
	for id, r := range s.remotes {
		if !r.at.IsZero() {
			known = append(known, Peer{id, r.status, r.at})
		}
	}
	return known
}

// Failed is told of a request to a peer that failed. It bans one that broke the protocol.
func (s *Service) Failed(id peer.ID, err error) {
	if !errors.Is(err, exchange.ErrBadResponse) {
		return
	}
	logger.Info(logger.Network, "banning %s for a while: %v", id, err)
	if err := s.host.Ban(id); err != nil {
		logger.Warn(logger.Network, "disconnect %s: %v", id, err)
	}
}

func (s *Service) disconnect(id peer.ID, reason error) {
	logger.Info(logger.Network, "disconnecting %s: %v", id, reason)
	if err := s.host.Disconnect(id); err != nil {
		logger.Warn(logger.Network, "disconnect %s: %v", id, err)
	}
}

// keep asks a peer for its status now and then for as long as it is connected, and disconnects it if it
// is of no use.
func (s *Service) keep(ctx context.Context, id peer.ID, outbound bool) {
	r := new(remote)
	s.mu.Lock()
	s.remotes[id] = r
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		// The peer may be back already, with a remote of its own.
		if s.remotes[id] == r {
			delete(s.remotes, id)
		}
	}()

	err := errors.New("too many peers")
	if outbound || s.host.ConnectedPeers() <= maxPeers {
		err = s.check(ctx, id, r, outbound)
	}
	if ctx.Err() == nil {
		s.disconnect(id, err)
	}
}

// check returns why a peer has to go, once it does.
func (s *Service) check(ctx context.Context, id peer.ID, r *remote, outbound bool) error {
	var wait time.Duration
	if !outbound {
		wait = s.timing.greeting
	}
	for misses := 0; ; {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		// It may have told in the meantime.
		s.mu.Lock()
		age := time.Since(r.at)
		s.mu.Unlock()
		if wait = s.timing.refresh - age; wait > 0 {
			continue
		}
		wait = s.timing.refresh
		status, err := s.Status(ctx, id)
		if err != nil {
			if misses++; misses == maxMisses {
				return err
			}
			continue
		}
		misses = 0
		if err := conflict(s.chain, status); err != nil {
			return err
		}
		s.mu.Lock()
		r.status, r.at = status, time.Now()
		s.mu.Unlock()
	}
}

// told takes a status that a peer sent of its own accord. One that is not of this chain is left for check
// to find.
func (s *Service) told(id peer.ID, status types.Status) {
	if conflict(s.chain, status) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.remotes[id]; r != nil {
		r.status, r.at = status, time.Now()
	}
}

// conflict returns an error if a status cannot be of a node on this chain. A status does not name the
// network, so only the blocks tell.
func conflict(c *chain.Chain, status types.Status) error {
	head, finalized := status.Head, status.Finalized
	// Before the first block, the state at genesis has no root yet for the finalized block.
	unnamed := finalized == types.Checkpoint{}
	switch {
	case head.Root == types.Root{}, finalized.Root == types.Root{} && !unnamed:
		return errors.New("its status has no block")
	case finalized.Slot > head.Slot, finalized.Slot == head.Slot && finalized.Root != head.Root && !unnamed:
		return errors.New("its finalized block is not on its head's chain")
	}
	checkpoints := []types.Checkpoint{finalized}
	if unnamed {
		checkpoints = nil
	}
	if head.Slot == 0 {
		checkpoints = append(checkpoints, head)
	}
	for _, checkpoint := range checkpoints {
		ours, ok, err := c.FinalizedAt(checkpoint.Slot)
		if err != nil {
			logger.Error(logger.Network, "look for the finalized block of slot %d: %v", checkpoint.Slot, err)
			return nil
		}
		if ok && ours != checkpoint.Root {
			return fmt.Errorf("it is on another chain: it has block %x at slot %d, not %x", checkpoint.Root, checkpoint.Slot, ours)
		}
	}
	return nil
}
