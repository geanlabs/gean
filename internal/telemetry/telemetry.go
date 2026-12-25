package telemetry

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/geanlabs/gean/internal/types"
)

// Events are the kinds of measurements to make.
type Events struct {
	// Objects is of when blocks and payloads are published, received, checked and imported.
	Objects bool
}

// ParseEvents reads a list like that of other clients.
//
// https://github.com/ethDreamer/pq-measurement-spec/blob/main/spec/common.md#common-enable-switch
func ParseEvents(list string) (Events, error) {
	var e Events
	for name := range strings.SplitSeq(list, ",") {
		switch name {
		case "cl":
			e.Objects = true
		default:
			return e, fmt.Errorf("%q is not a kind of event: there is cl", name)
		}
	}
	return e, nil
}

// Options say what to measure, and of which chain.
type Options struct {
	Events Events
	Config *types.Config
	// GenesisRoot is the genesis validators root, and GenesisTime in Unix seconds.
	GenesisRoot types.Root
	GenesisTime uint64
	// Version names the client and its commit.
	Version  string
	Registry prometheus.Registerer
}

// Recorder records what a beacon node does. A nil one records nothing. Its methods may be called from any goroutine,
// and never wait for the collector.
type Recorder struct {
	*recorder
	options Options
	slot    time.Duration

	mu sync.Mutex
	// open are the attempts and publications that have not ended.
	open map[expiring]bool
	// receipts are of gossip messages, by topic and id.
	receipts window[[2]string, ref]
	// owners are the deliveries that the blocks and envelopes being imported came with, by weak pointer.
	owners window[any, delivery]
	// built are the blocks that this node made.
	built window[types.Root, proposal]
}

type proposal struct {
	slot     types.Slot
	proposer types.ValidatorIndex
}

// expiring is what is told as unresolved if it takes too long.
type expiring interface {
	began() time.Time
	expire(cause string)
}

const (
	// maxOpen, maxReceipts and receiptSlots are bounds that the measurements declare.
	maxOpen      = 4096
	maxReceipts  = 4096
	receiptSlots = 64
	openSlots    = 2
)

// New returns a recorder that Run starts. It reads where to send the records from the standard variables of
// OpenTelemetry.
func New(o Options) (*Recorder, error) {
	if !o.Events.Objects {
		return nil, errors.New("no events to record")
	}
	sender, err := newRecorder("gean-bn", objectEvents, o.Registry)
	if err != nil {
		return nil, err
	}
	r := &Recorder{
		recorder: sender, options: o, slot: time.Duration(o.Config.SlotDurationMs) * time.Millisecond, //nolint:gosec // It is seconds.
		open: map[expiring]bool{},
	}
	r.receipts = newWindow[[2]string, ref](maxReceipts, receiptSlots*r.slot, func() {
		r.health.evictions.WithLabelValues(eventReceived).Inc()
	})
	r.owners = newWindow[any, delivery](maxOpen, receiptSlots*r.slot, func() {
		r.health.evictions.WithLabelValues(eventStage).Inc()
	})
	r.built = newWindow[types.Root, proposal](receiptSlots, receiptSlots*r.slot, func() {})
	r.onTick = func() { r.expire(time.Now()) }
	r.emit(eventContext, objectContext, r.started, r.objects)
	return r, nil
}

// Run sends the records until Close.
func (r *Recorder) Run() { r.run() }

// Close sends what is left. What measures has to have stopped.
func (r *Recorder) Close() {
	for _, one := range r.unresolved(time.Time{}) {
		one.expire("interrupted")
	}
	r.close()
}

// start keeps track of what may expire. It returns false if there is no room.
func (r *Recorder) start(event string, one expiring) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.open) >= maxOpen {
		r.health.losses.WithLabelValues(event, "capacity").Inc()
		return false
	}
	r.open[one] = true
	return true
}

func (r *Recorder) end(one expiring) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.open, one)
}

func (r *Recorder) expire(now time.Time) {
	for _, one := range r.unresolved(now.Add(-openSlots * r.slot)) {
		one.expire("expired")
	}
}

// unresolved returns what is open since before a time, or all if that is zero.
func (r *Recorder) unresolved(before time.Time) []expiring {
	r.mu.Lock()
	defer r.mu.Unlock()
	var found []expiring
	for one := range r.open {
		if before.IsZero() || !one.began().After(before) {
			found = append(found, one)
		}
	}
	return found
}

// window is a map that forgets entries after a while, and the oldest when it is full.
type window[K comparable, V any] struct {
	size  int
	age   time.Duration
	evict func()

	entries map[K]windowEntry[V]
	order   []K
}

type windowEntry[V any] struct {
	value V
	since time.Time
}

func newWindow[K comparable, V any](size int, age time.Duration, evict func()) window[K, V] {
	return window[K, V]{size: size, age: age, evict: evict, entries: map[K]windowEntry[V]{}}
}

func (w *window[K, V]) get(key K, now time.Time) (V, bool) {
	w.prune(now)
	entry, ok := w.entries[key]
	return entry.value, ok
}

// put sets an entry. One that is there keeps its age.
func (w *window[K, V]) put(key K, value V, now time.Time) {
	w.prune(now)
	if entry, ok := w.entries[key]; ok {
		w.entries[key] = windowEntry[V]{value, entry.since}
		return
	}
	if len(w.order) >= w.size {
		w.evict()
		w.drop()
	}
	w.entries[key] = windowEntry[V]{value, now}
	w.order = append(w.order, key)
}

func (w *window[K, V]) prune(now time.Time) {
	for len(w.order) > 0 && now.Sub(w.entries[w.order[0]].since) >= w.age {
		w.drop()
	}
}

func (w *window[K, V]) drop() {
	delete(w.entries, w.order[0])
	w.order = w.order[1:]
}
