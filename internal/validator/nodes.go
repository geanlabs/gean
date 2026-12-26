package validator

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/types"
)

// rank is how fit a node is to be asked, the best first.
type rank int

const (
	ready    rank = iota
	doubtful      // It has not verified its head, or its execution client is away.
	behind        // Its head is more than some slots old.
	syncing
	failing // It did not answer the last time.
)

func (r rank) String() string {
	return [...]string{"is ready", "has not verified its head, or its execution client is away", "is behind", "is syncing", "does not answer"}[r]
}

// tolerance is how many slots old the head of a node may be that is as good as any.
const tolerance = 8

// beaconNodes has the nodes that the validators can follow. The fittest is asked, and the next one if it fails. Among
// equals that is the one listed first.
type beaconNodes struct {
	list []*beaconNode
	// patience is how long a node may take to answer if there is another to ask.
	patience time.Duration
	clock    clock.Clock
	// genesis is of the network, once a node told.
	genesis genesis
	// forkVersions are those that a node of the network may give for its genesis.
	forkVersions []string
}

func newBeaconNodes(c *types.Config, addresses []string, at clock.Clock) (*beaconNodes, error) {
	// Nodes differ in which they give if the chain starts with a later fork.
	configured, first := c.ForkVersion(types.Phase0), c.ComputeForkVersion(0)
	b := &beaconNodes{
		patience: time.Duration(c.SlotDurationMs) * time.Millisecond / 4, //nolint:gosec // It is some seconds.
		clock:    at, forkVersions: []string{hexString(first[:]), hexString(configured[:])},
	}
	for _, address := range addresses {
		n, err := newBeaconNode(c, address)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(b.list, func(other *beaconNode) bool { return other.url == n.url }) {
			return nil, fmt.Errorf("beacon node %s is given twice", n.name)
		}
		b.list = append(b.list, n)
	}
	if len(b.list) == 0 {
		return nil, errors.New("there is no beacon node")
	}
	return b, nil
}

// standing is what is known of a node.
type standing struct {
	mu sync.Mutex
	// ours is whether it is on the network of the validators.
	ours bool
	rank rank
	// unfit is whether its last answer was that it syncs or has not verified its head. Nothing it says may be signed then.
	unfit bool
	told  string
}

// query is how to choose the nodes to ask.
type query struct {
	// toSign is for what a validator signs.
	toSign bool
	// first is a node to ask before the others, or nil.
	first *beaconNode
	// wait is called before a node is asked, or nil.
	wait func(*beaconNode)
}

// usable returns the nodes to ask, in that order.
func (b *beaconNodes) usable(q query) []*beaconNode {
	ranks := map[*beaconNode]rank{}
	var nodes []*beaconNode
	for _, n := range b.list {
		n.mu.Lock()
		if n.ours && (!q.toSign || !n.unfit) {
			ranks[n] = n.rank
			if n == q.first {
				ranks[n] = -1
			}
			nodes = append(nodes, n)
		}
		n.mu.Unlock()
	}
	slices.SortStableFunc(nodes, func(x, y *beaconNode) int { return int(ranks[x] - ranks[y]) })
	return nodes
}

// errNothing is the answer of a node that has nothing to give. Another may have it.
var errNothing = errors.New("the node has none")

var errNoNode = errors.New("no beacon node of the network is synced and has verified its head")

// ask returns what f gets from the first node that has it. The error is errNothing if no node failed, but none has it.
func ask[T any](ctx context.Context, b *beaconNodes, q query, f func(context.Context, *beaconNode) (T, error)) (T, error) {
	var none T
	var failed nodeErrors
	nothing := false
	nodes := b.usable(q)
	for i, n := range nodes {
		if q.wait != nil {
			q.wait(n)
		}
		if ctx.Err() != nil {
			break
		}
		limited, cancel := ctx, func() {}
		if i < len(nodes)-1 {
			limited, cancel = b.limit(ctx)
		}
		answer, err := f(limited, n)
		cancel()
		if err == nil {
			return answer, nil
		}
		if errors.Is(err, errNothing) {
			nothing = true
			continue
		}
		n.failed(ctx, err)
		failed = append(failed, nodeError{n, err})
	}
	switch {
	case len(failed) == 1:
		return none, failed[0].err
	case len(failed) > 1:
		return none, failed
	case ctx.Err() != nil:
		return none, context.Cause(ctx)
	case nothing:
		return none, errNothing
	}
	return none, errNoNode
}

// tell asks as ask does, without an answer.
func tell(ctx context.Context, b *beaconNodes, q query, f func(context.Context, *beaconNode) error) error {
	_, err := ask(ctx, b, q, func(ctx context.Context, n *beaconNode) (struct{}, error) { return struct{}{}, f(ctx, n) })
	return err
}

// everywhere calls f at once for all nodes that answer, or for all if none does. It returns their errors, or nil for
// those that have none.
func (b *beaconNodes) everywhere(ctx context.Context, f func(context.Context, *beaconNode) error) (map[*beaconNode]error, error) {
	nodes := b.usable(query{})
	if answering := slices.DeleteFunc(slices.Clone(nodes), func(n *beaconNode) bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.rank == failing
	}); len(answering) > 0 {
		nodes = answering
	}
	if len(nodes) == 0 {
		return nil, errNoNode
	}
	errs := make([]error, len(nodes))
	var group sync.WaitGroup
	for i, n := range nodes {
		group.Go(func() {
			limited, cancel := ctx, func() {}
			if len(nodes) > 1 {
				limited, cancel = b.limit(ctx)
			}
			defer cancel()
			errs[i] = f(limited, n)
			n.failed(ctx, errs[i])
		})
	}
	group.Wait()
	results := map[*beaconNode]error{}
	var failed nodeErrors
	for i, n := range nodes {
		if results[n] = errs[i]; errs[i] != nil {
			failed = append(failed, nodeError{n, errs[i]})
		}
	}
	if failed == nil {
		return results, nil
	}
	return results, failed
}

func (b *beaconNodes) limit(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	timer := b.clock.NewTimer(b.patience)
	go func() {
		defer timer.Stop()
		select {
		case <-timer.C():
			cancel(fmt.Errorf("no answer in %v: %w", b.patience, context.DeadlineExceeded))
		case <-ctx.Done():
		}
	}()
	return ctx, func() { cancel(context.Canceled) }
}

// failed notes that a node did not answer, if that is what err says and not the end of ctx.
func (n *beaconNode) failed(ctx context.Context, err error) {
	if answer := (*statusError)(nil); err == nil || ctx.Err() != nil || errors.As(err, &answer) {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.rank = failing
}

// check asks a node whether it is on the network and how fit it is.
func (b *beaconNodes) check(ctx context.Context, n *beaconNode) {
	limited, cancel := b.limit(ctx)
	defer cancel()
	g, err := n.genesis(limited)
	var health health
	ours := g.Time == b.genesis.Time && g.ValidatorsRoot == b.genesis.ValidatorsRoot && slices.Contains(b.forkVersions, g.ForkVersion)
	if err == nil && ours {
		health, err = n.health(limited)
	}
	if ctx.Err() != nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	told := ""
	switch {
	case err != nil:
		n.rank = failing
		told = fmt.Sprintf("%v: %v", n.rank, err)
	case !ours:
		n.ours = false
		told = "is on another network, and is not used"
	default:
		n.ours, n.unfit = true, health.Syncing || health.Optimistic
		switch {
		case health.Syncing:
			n.rank = syncing
		case health.Distance == nil || *health.Distance > tolerance:
			n.rank = behind
		case health.Optimistic || health.Offline:
			n.rank = doubtful
		default:
			n.rank = ready
		}
		told = n.rank.String()
	}
	// The error may differ each time, but the node is no other for it.
	if state, _, _ := strings.Cut(told, ":"); state != n.told {
		n.told = state
		report := logger.Warn
		if state == ready.String() {
			report = logger.Info
		}
		report(logger.Validator, "beacon node %s %s", n.name, told)
	}
}

type health struct {
	Distance   *types.Slot `json:"sync_distance,string"`
	Syncing    bool        `json:"is_syncing"`
	Optimistic bool        `json:"is_optimistic"`
	Offline    bool        `json:"el_offline"`
}

func (n *beaconNode) health(ctx context.Context) (health, error) {
	var answer struct {
		Data health `json:"data"`
	}
	err := n.json(ctx, http.MethodGet, "/eth/v1/node/syncing", nil, &answer)
	return answer.Data, err
}

type nodeError struct {
	node *beaconNode
	err  error
}

// nodeErrors is of the nodes that failed at the same request.
type nodeErrors []nodeError

func (e nodeErrors) Error() string {
	texts := make([]string, len(e))
	for i, one := range e {
		texts[i] = one.node.name + ": " + one.err.Error()
	}
	return strings.Join(texts, "; ")
}

func (e nodeErrors) Unwrap() []error {
	errs := make([]error, len(e))
	for i, one := range e {
		errs[i] = one.err
	}
	return errs
}
