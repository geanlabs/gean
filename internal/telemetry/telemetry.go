package telemetry

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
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
	// Attestations is of when attestations are published and received, and PTC the same of payload attestations.
	Attestations, PTC bool
	// Orbit is of proposal duties in a validator client, and of making and verifying blocks in a beacon node.
	Orbit bool
	// AttestationSlots and PTCSlots are the slots of an epoch whose votes to measure, in order. All are if it is nil.
	AttestationSlots, PTCSlots []uint64
}

// None reports whether nothing was asked for.
func (e Events) None() bool {
	return !e.Objects && !e.Attestations && !e.PTC && !e.Orbit && e.AttestationSlots == nil && e.PTCSlots == nil
}

// Select adds the events of a list like that of other clients.
//
// https://github.com/ethDreamer/pq-measurement-spec/blob/main/spec/common.md#common-enable-switch
func (e *Events) Select(list string) error {
	if e.Objects || e.Attestations || e.PTC || e.Orbit {
		return errors.New("given twice")
	}
	for name := range strings.SplitSeq(list, ",") {
		switch name {
		case "cl":
			e.Objects = true
		case "cl-attestation":
			e.Attestations = true
		case "cl-ptc":
			e.PTC = true
		case "orbit":
			e.Orbit = true
		default:
			return fmt.Errorf("%q is not a kind of event: there are cl, cl-attestation, cl-ptc and orbit", name)
		}
	}
	return nil
}

// ParseSlots reads a list of slots of an epoch into slots, which has to be nil.
//
// https://github.com/ethDreamer/pq-measurement-spec/blob/main/spec/cl.md#vote-slot-sampling
func ParseSlots(slots *[]uint64, list string) error {
	if *slots != nil {
		return errors.New("given twice")
	}
	for text := range strings.SplitSeq(list, ",") {
		slot, err := strconv.ParseUint(text, 10, 64)
		if err != nil {
			return fmt.Errorf("%q is not a slot", text)
		}
		if slices.Contains(*slots, slot) {
			return fmt.Errorf("slot %d is given twice", slot)
		}
		*slots = append(*slots, slot)
	}
	slices.Sort(*slots)
	return nil
}

// check reports events that a chain cannot have.
func (e Events) check(slotsPerEpoch uint64) error {
	for _, votes := range []struct {
		name     string
		selected bool
		slots    []uint64
	}{{"attestation", e.Attestations, e.AttestationSlots}, {"ptc", e.PTC, e.PTCSlots}} {
		if votes.slots == nil {
			continue
		}
		if !votes.selected {
			return fmt.Errorf("slots are given for cl-%s, which is not among the events", votes.name)
		}
		if last := votes.slots[len(votes.slots)-1]; last >= slotsPerEpoch {
			return fmt.Errorf("slot %d is given for cl-%s, and an epoch has %d", last, votes.name, slotsPerEpoch)
		}
	}
	return nil
}

// Options say what to measure, and of which chain.
type Options struct {
	// Validator is set in a validator client, and not in a beacon node.
	Validator bool
	Events    Events
	Config    *types.Config
	// GenesisRoot is the genesis validators root, and GenesisTime in Unix seconds.
	GenesisRoot types.Root
	GenesisTime uint64
	// Version names the client and its commit.
	Version  string
	Registry prometheus.Registerer
}

// Recorder records what a beacon node or validator client does. A nil one records nothing. Its methods may be called from any goroutine,
// and never wait for the collector.
type Recorder struct {
	*recorder
	options Options
	slot    time.Duration
	// contextOf has the names of the contexts by the kinds of objects that are measured.
	contextOf map[string]string

	mu sync.Mutex
	// open are the attempts and publications that have not ended.
	open map[expiring]bool
	// receipts are of gossip messages, by topic and id.
	receipts window[message, ref]
	// attestations and ptcVotes are the votes that came.
	attestations, ptcVotes window[message, struct{}]
	// subscribed is by fork digest.
	subscribed map[string]*subscriptions
	// owners are the deliveries that the blocks and envelopes being imported came with, by weak pointer.
	owners window[any, delivery]
	// built are the blocks that this node made.
	built window[types.Root, proposal]
	// forks are those with a context of the Orbit events, and duties the proposals to come.
	forks  map[types.ForkDigest]bool
	duties map[types.Slot]duty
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
	if err := o.Events.check(o.Config.SlotsPerEpoch); err != nil {
		return nil, err
	}
	cl := o.Events.Objects || o.Events.Attestations || o.Events.PTC
	if o.Validator && cl {
		return nil, errors.New("the cl events are of the beacon node")
	}
	var events []string
	if cl {
		events = append(events, eventContext, eventPublication, eventReceived)
	}
	if o.Events.Objects {
		events = append(events, eventProcessed, eventStage)
	}
	if o.Events.Attestations {
		events = append(events, eventSubscription)
	}
	service := "gean-bn"
	if o.Validator {
		service = "gean-vc"
		events = append(events, eventOrbitContext, eventScheduled, eventDuty)
	} else if o.Events.Orbit {
		events = append(events, eventOrbitContext, eventProposal, eventVerification)
	}
	sender, err := newRecorder(service, events, o.Registry)
	if err != nil {
		return nil, err
	}
	r := &Recorder{
		recorder: sender, options: o, slot: time.Duration(o.Config.SlotDurationMs) * time.Millisecond, //nolint:gosec // It is seconds.
		contextOf: map[string]string{}, open: map[expiring]bool{}, subscribed: map[string]*subscriptions{},
		forks: map[types.ForkDigest]bool{}, duties: map[types.Slot]duty{},
	}
	forgotten := func() { r.health.evictions.WithLabelValues(eventReceived).Inc() }
	r.receipts = newWindow[message, ref](maxReceipts, receiptSlots*r.slot, forgotten)
	r.attestations = newWindow[message, struct{}](maxAttestations, voteSlots*r.slot, forgotten)
	r.ptcVotes = newWindow[message, struct{}](maxPTCVotes, voteSlots*r.slot, forgotten)
	r.owners = newWindow[any, delivery](maxOpen, receiptSlots*r.slot, func() {
		r.health.evictions.WithLabelValues(eventStage).Inc()
	})
	r.built = newWindow[types.Root, proposal](receiptSlots, receiptSlots*r.slot, func() {})
	r.onTick = func() { r.expire(time.Now()) }
	if o.Events.Objects {
		r.declare("cl", objectContext, receiptSlots, maxReceipts, objectCoverage()...)
	}
	if o.Events.Attestations {
		r.declare("cl-attestation", attestationContext, voteSlots, maxAttestations, voteCoverage(attestationKind))
	}
	if o.Events.PTC {
		r.declare("cl-ptc", ptcContext, voteSlots, maxPTCVotes, voteCoverage(ptcKind))
	}
	return r, nil
}

// Run sends the records until Close.
func (r *Recorder) Run() { r.run() }

// Close sends what is left. What measures has to have stopped.
func (r *Recorder) Close() {
	for _, one := range r.unresolved(time.Time{}) {
		one.expire("interrupted")
	}
	for slot, d := range r.takeDuties(func(types.Slot, duty) bool { return true }) {
		r.complete(slot, d, dutyRecord{Outcome: "cancelled", Reason: "shutdown"}, "resolved")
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
