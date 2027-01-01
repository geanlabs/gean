package p2p

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/core/p2p/discovery"
	"github.com/geanlabs/gean/internal/core/p2p/exchange"
	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/types"
)

const (
	// maxPeers is how many peers may be connected before one that dials in is turned away. It leaves room
	// above the number up to which this node dials.
	maxPeers = discovery.TargetPeers + discovery.TargetPeers/10
	// maxMisses is how many checks in a row a peer may fail to answer.
	maxMisses = 3
)

// timing is when peers are checked on, and how long they have for things.
type timing struct {
	// greeting is how long a peer that dialed in has to send its status before it is asked.
	greeting time.Duration
	// check is how often a peer is pinged, or asked for its status if that is older than status.
	check  time.Duration
	status time.Duration
	// settle is how long to wait before asking a peer on another fork digest again: at a change of it,
	// clocks differ.
	settle time.Duration
	// goodbye is how long a peer has to take a goodbye.
	goodbye time.Duration
}

func defaultTiming(c *types.Config) timing {
	return timing{
		greeting: 5 * time.Second, check: 20 * time.Second, settle: 4 * time.Second, goodbye: time.Second,
		status: time.Duration(c.SlotsPerEpoch) * slotDuration(c), //nolint:gosec // An epoch has few slots.
	}
}

// Peer is a connected peer of the same chain, by its own account.
type Peer struct {
	ID     peer.ID
	Status Status
	// Columns are those it keeps, in ascending order. There are none until it has told.
	Columns []types.ColumnIndex
}

// remote is what is known of a connected peer. The service's mutex guards it.
type remote struct {
	status    *Status
	seqNumber uint64
	columns   []types.ColumnIndex
	// doubt has a value when the peer sent a status that is not of this chain.
	doubt chan struct{}
}

// Peers returns the peers that are known to be of this chain.
func (s *Service) Peers() []Peer {
	s.mu.Lock()
	defer s.mu.Unlock()
	var known []Peer
	for id, r := range s.remotes {
		if r.status != nil {
			known = append(known, Peer{ID: id, Status: *r.status, Columns: r.columns})
		}
	}
	return known
}

// Disconnect tells a peer why, and closes its connections. One at fault is kept out for a while.
func (s *Service) Disconnect(ctx context.Context, id peer.ID, reason GoodbyeReason) {
	ctx, cancel := context.WithTimeout(ctx, s.timing.goodbye)
	defer cancel()
	_ = s.Goodbye(ctx, id, reason) // It goes either way.
	disconnect := s.host.Disconnect
	if reason == GoodbyeFault {
		disconnect = s.host.Ban
	}
	if err := disconnect(id); err != nil {
		logger.Warn(logger.Network, "disconnect %s: %v", id, err)
	}
}

// keep checks on a peer for as long as it is connected, and disconnects it if it is of no use.
func (s *Service) keep(ctx context.Context, id peer.ID, outbound bool) {
	r := &remote{doubt: make(chan struct{}, 1)}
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

	reason, err := GoodbyeTooManyPeers, errors.New("too many peers")
	if outbound || s.host.ConnectedPeers() <= maxPeers {
		reason, err = s.check(ctx, id, r, outbound)
	}
	if ctx.Err() != nil {
		return
	}
	logger.Info(logger.Network, "disconnecting %s: %v", id, err)
	s.Disconnect(ctx, id, reason)
}

// check returns why a peer has to go, once it does.
func (s *Service) check(ctx context.Context, id peer.ID, r *remote, outbound bool) (GoodbyeReason, error) {
	if !outbound {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-r.doubt:
		case <-time.After(s.timing.greeting):
		}
	}
	ticker := time.NewTicker(s.timing.check)
	defer ticker.Stop()
	var asked time.Time
	for misses := 0; ; {
		var err error
		if time.Since(asked) >= s.timing.status {
			if err = s.checkStatus(ctx, id, r); err == nil {
				asked = time.Now()
			}
		}
		if err == nil {
			err = s.checkMetaData(ctx, id, r)
		}
		var irrelevant irrelevantError
		var refused *exchange.ResponseError
		switch {
		case errors.As(err, &irrelevant):
			return GoodbyeIrrelevantNetwork, err
		case err == nil:
			misses = 0
		case errors.As(err, &refused) && time.Now().Before(s.genesis):
			// Some clients have no status until the chain starts. One banned now may still be gone at the first block.
			misses = 0
		default:
			if misses++; misses == maxMisses {
				return GoodbyeFault, err
			}
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-r.doubt:
			asked = time.Time{}
		case <-ticker.C:
		}
	}
}

// irrelevantError is of a status that is not of this chain.
type irrelevantError string

func (e irrelevantError) Error() string { return string(e) }

// checkStatus exchanges statuses with a peer.
func (s *Service) checkStatus(ctx context.Context, id peer.ID, r *remote) error {
	status, err := s.Status(ctx, id)
	if err != nil {
		return err
	}
	if status.ForkDigest != s.node.Status().ForkDigest {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.timing.settle):
		}
		if status, err = s.Status(ctx, id); err != nil {
			return err
		}
	}
	if err := s.relevant(status); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r.status = &status
	return nil
}

// relevant checks that a status is of this chain.
func (s *Service) relevant(status Status) error {
	if ours := s.node.Status().ForkDigest; status.ForkDigest != ours {
		return irrelevantError(fmt.Sprintf("fork digest %x, want %x", status.ForkDigest, ours))
	}
	if s.node.Conflicts(status.FinalizedEpoch, status.FinalizedRoot) {
		return irrelevantError(fmt.Sprintf("finalized %x at epoch %d", status.FinalizedRoot, status.FinalizedEpoch))
	}
	return nil
}

// told takes a status that a peer sent of its own accord. If it is not of this chain, the peer is asked
// again before it has to go.
func (s *Service) told(id peer.ID, status Status) {
	err := s.relevant(status)
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.remotes[id]
	if r == nil {
		return
	}
	if err == nil {
		r.status = &status
		return
	}
	select {
	case r.doubt <- struct{}{}:
	default:
	}
}

// checkMetaData pings a peer, and asks for its metadata if it has not told it or it has changed.
func (s *Service) checkMetaData(ctx context.Context, id peer.ID, r *remote) error {
	seqNumber, err := s.Ping(ctx, id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	current := r.columns != nil && seqNumber <= r.seqNumber
	s.mu.Unlock()
	if current {
		return nil
	}
	metaData, err := s.MetaData(ctx, id)
	if err != nil {
		return err
	}
	columns, err := s.custodyColumns(id, metaData.CustodyGroupCount)
	if err != nil {
		return exchange.Bad("metadata: %v", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r.seqNumber, r.columns = metaData.SeqNumber, columns
	return nil
}

// custodyColumns returns the columns, in ascending order, that a node keeps with a number of custody
// groups.
func (s *Service) custodyColumns(id peer.ID, groupCount uint64) ([]types.ColumnIndex, error) {
	nodeID, err := discovery.NodeID(id)
	if err != nil {
		return nil, err
	}
	groups, err := da.CustodyGroups(s.config, nodeID, groupCount)
	if err != nil {
		return nil, err
	}
	columns := []types.ColumnIndex{}
	for _, group := range groups {
		of, err := da.ColumnsForCustodyGroup(s.config, group)
		if err != nil {
			return nil, err
		}
		columns = append(columns, of...)
	}
	slices.Sort(columns)
	return columns, nil
}
