package telemetry

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/google/uuid"

	"github.com/geanlabs/gean/internal/core/p2p/gossip"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

const (
	objectContext = "gean-bn-objects"

	eventContext     = "eth.cl.context"
	eventPublication = "eth.cl.object_publication"
	eventReceived    = "eth.cl.object_received"
	eventProcessed   = "eth.cl.object_processed"
	eventStage       = "eth.cl.object_stage"
)

const (
	blockKind    = "beacon_block"
	envelopeKind = "execution_payload_envelope"
)

// missing stands for a value that there is none of.
type missing struct {
	Missing string `json:"missing"`
}

var (
	notReached    = missing{"not_reached"}
	notExposed    = missing{"not_exposed"}
	notApplicable = missing{"not_applicable"}
	notDecoded    = missing{"not_decoded"}
)

// ref names something that this process did.
type ref struct {
	Process string `json:"process_id"`
	ID      string `json:"id"`
}

func (r *Recorder) newRef() ref { return ref{r.process, uuid.NewString()} }

type point struct {
	Process string `json:"process_id"`
	Unix    int64  `json:"unix_ns,string"`
	Mono    int64  `json:"mono_ns,string"`
}

// point returns a time by both clocks. The zero time is of what was not reached.
func (r *Recorder) point(t time.Time) any {
	if t.IsZero() {
		return notReached
	}
	return point{r.process, t.UnixNano(), t.Sub(r.started).Nanoseconds()}
}

type message struct {
	Topic string `json:"topic"`
	ID    string `json:"gossip_id"`
}

// delivery is how an object came here. The fields are a message, a ref and a ref, or missing.
type delivery struct{ message, receipt, attempt any }

var unknownDelivery = delivery{notExposed, notExposed, notExposed}

type closing struct {
	At    any    `json:"at"`
	Cause string `json:"cause"`
}

type blockObject struct {
	Kind     string               `json:"kind"`
	Slot     types.Slot           `json:"slot"`
	Root     any                  `json:"beacon_block_root"`
	Proposer types.ValidatorIndex `json:"proposer_index"`
}

type envelopeObject struct {
	Kind         string `json:"kind"`
	Slot         uint64 `json:"slot"`
	Root         string `json:"beacon_block_root"`
	Builder      string `json:"builder_index"`
	BlockHash    string `json:"execution_block_hash"`
	EnvelopeRoot any    `json:"signed_envelope_root"`
}

// object returns the kind of a block or envelope, what it says it is, and a key for it. The kind is empty for
// messages that are not measured. The root is of a block, if it is known.
func object(signed any, root any) (kind string, described, key any) {
	if b := versioned.BlockOf(signed); b != nil {
		header := b.Header()
		return blockKind, blockObject{blockKind, header.Slot, root, header.ProposerIndex}, weakly(signed)
	}
	if e := versioned.EnvelopeOf(signed); e != nil {
		m := e.Message()
		return envelopeKind, envelopeObject{
			envelopeKind, m.Payload.SlotNumber, hexString(m.BeaconBlockRoot[:]),
			strconv.FormatUint(uint64(m.BuilderIndex), 10), hexString(m.Payload.BlockHash[:]), notExposed,
		}, weakly(signed)
	}
	return "", nil, nil
}

// weakly returns a key for a block or envelope that does not keep it in memory.
func weakly(signed any) any {
	switch m := signed.(type) {
	case *fulu.SignedBeaconBlock:
		return weak.Make(m)
	case *gloas.SignedBeaconBlock:
		return weak.Make(m)
	case *heze.SignedBeaconBlock:
		return weak.Make(m)
	case *izar.SignedBeaconBlock:
		return weak.Make(m)
	case *gloas.SignedExecutionPayloadEnvelope:
		return weak.Make(m)
	case *heze.SignedExecutionPayloadEnvelope:
		return weak.Make(m)
	case *izar.SignedExecutionPayloadEnvelope:
		return weak.Make(m)
	}
	return nil
}

func hexString(data []byte) string { return fmt.Sprintf("0x%x", data) }

type received struct {
	Receipt  ref     `json:"receipt"`
	Kind     string  `json:"object_kind"`
	Message  message `json:"message"`
	Source   string  `json:"source"`
	Received any     `json:"received"`
	// Object and Subnet are of votes only.
	Object any `json:"object,omitempty"`
	Subnet any `json:"attestation_subnet,omitempty"`
}

// Attempt is of checking a block or envelope that came by gossip. Of a vote it only records that it came. A nil one
// records nothing. Its methods are called by one goroutine.
type Attempt struct {
	recorder *Recorder
	// vote is set for votes, of which only the message and the start are used.
	vote     bool
	kind     string
	delivery delivery
	start    time.Time

	mu                                    sync.Mutex
	decodeStarted, decodeFinished, checks time.Time
	// predecoded is of a message that was checked before.
	predecoded bool
	object     any
	closed     bool
}

// Received records that gossip delivered a message, if messages like into are measured, which it is going to be decoded
// to.
func (r *Recorder) Received(into any, topic, id string) *Attempt {
	if r == nil {
		return nil
	}
	now := time.Now()
	m := message{topic, hexString([]byte(id))}
	if kind, _ := voteSlot(into); r.contextOf[kind] != "" {
		return &Attempt{recorder: r, vote: true, delivery: delivery{message: m}, start: now}
	}
	kind, _, _ := object(into, notExposed)
	if r.contextOf[kind] == "" {
		return nil
	}
	r.mu.Lock()
	receipt, seen := r.receipts.get(m, now)
	if !seen {
		receipt = r.newRef()
		r.receipts.put(m, receipt, now)
	}
	r.mu.Unlock()
	if !seen {
		r.emit(eventReceived, objectContext, now, func() any {
			return received{Receipt: receipt, Kind: kind, Message: m, Source: "gossip", Received: r.point(now)}
		})
	}
	a := &Attempt{
		recorder: r, kind: kind, delivery: delivery{m, receipt, r.newRef()}, start: now, decodeStarted: now, object: notExposed,
	}
	if !r.start(eventProcessed, a) {
		return nil
	}
	return a
}

// Again returns an attempt to check a block or envelope that lacked something before.
func (r *Recorder) Again(signed any) *Attempt {
	if r == nil {
		return nil
	}
	kind, described, key := object(signed, notExposed)
	if r.contextOf[kind] == "" {
		return nil
	}
	now := time.Now()
	d := r.owner(key, now)
	d.attempt = r.newRef()
	a := &Attempt{recorder: r, kind: kind, delivery: d, start: now, checks: now, predecoded: true, object: described}
	if !r.start(eventProcessed, a) {
		return nil
	}
	r.mu.Lock()
	r.owners.put(key, d, now)
	r.mu.Unlock()
	return a
}

func (r *Recorder) owner(key any, now time.Time) delivery {
	r.mu.Lock()
	defer r.mu.Unlock()
	if d, ok := r.owners.get(key, now); ok {
		return d
	}
	return unknownDelivery
}

// Decoded records the end of decoding, after which the message is checked.
func (a *Attempt) Decoded(signed any, err error) {
	if a == nil {
		return
	}
	if a.vote {
		if m, ok := a.delivery.message.(message); ok && err == nil {
			a.recorder.voteReceived(signed, m, a.start)
		}
		return
	}
	now := time.Now()
	a.mu.Lock()
	a.decodeFinished = now
	if err == nil {
		a.checks = now
		var key any
		_, a.object, key = object(signed, notExposed)
		a.recorder.mu.Lock()
		a.recorder.owners.put(key, a.delivery, now)
		a.recorder.mu.Unlock()
	}
	a.mu.Unlock()
	if err != nil {
		a.close(now, "decode_error", "decode_error", "resolved")
	}
}

// Judged records what the checks found. Without an error the message is good, and rejected says that it was the
// fault of its sender otherwise.
func (a *Attempt) Judged(rejected bool, err error) {
	if a == nil || a.vote {
		return
	}
	outcome, reason := "ignored", "other"
	var lacks *validate.Missing
	switch {
	case err == nil:
		outcome, reason = "accepted", "none"
	case rejected:
		outcome, reason = "rejected", "invalid"
	case errors.Is(err, validate.ErrSeen):
		reason = "duplicate"
	case errors.As(err, &lacks):
		outcome = "deferred"
		if !lacks.Payload {
			reason = "unknown_parent"
		}
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		outcome, reason = "cancelled", "cancelled"
	}
	a.close(time.Now(), outcome, reason, "resolved")
}

func (a *Attempt) began() time.Time { return a.start }

func (a *Attempt) expire(cause string) { a.close(time.Now(), "pending", "none", cause) }

type processed struct {
	Attempt            any     `json:"attempt"`
	Receipt            any     `json:"receipt"`
	Kind               string  `json:"object_kind"`
	Object             any     `json:"object"`
	Message            any     `json:"message"`
	DecodeStarted      any     `json:"decode_started"`
	DecodeFinished     any     `json:"decode_finished"`
	ValidationStarted  any     `json:"validation_started"`
	ValidationFinished any     `json:"validation_finished"`
	Outcome            string  `json:"outcome"`
	Reason             string  `json:"reason"`
	Submitted          any     `json:"submitted"`
	Admission          outcome `json:"admission"`
	Closed             closing `json:"closed"`
}

type outcome struct {
	Outcome string `json:"outcome"`
}

func (p processed) failure() string {
	switch p.Outcome {
	case "rejected", "error", "dropped", "decode_error":
		return p.Reason
	}
	return ""
}

func (a *Attempt) close(now time.Time, result, reason, cause string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return
	}
	a.closed = true
	r := a.recorder
	r.end(a)
	p := processed{
		Attempt: a.delivery.attempt, Receipt: a.delivery.receipt, Kind: a.kind, Object: a.object, Message: a.delivery.message,
		DecodeStarted: r.point(a.decodeStarted), DecodeFinished: r.point(a.decodeFinished),
		ValidationStarted: r.point(a.checks), ValidationFinished: notReached,
		Outcome: result, Reason: reason, Submitted: notApplicable, Admission: outcome{"not_applicable"},
		Closed: closing{r.point(now), cause},
	}
	if a.predecoded {
		p.DecodeStarted, p.DecodeFinished = notApplicable, notApplicable
	}
	if result == "decode_error" {
		p.Object = notDecoded
	}
	if !a.checks.IsZero() && cause == "resolved" {
		p.ValidationFinished = p.Closed.At
	}
	r.emit(eventProcessed, objectContext, now, func() any { return p })
}

// Built records that this node made a block, which its proposer may have it publish.
func (r *Recorder) Built(root types.Root, slot types.Slot, proposer types.ValidatorIndex) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.built.put(root, proposal{slot, proposer}, time.Now())
}

// Publication is of sending a message to peers. A nil one records nothing. Its methods are called by one
// goroutine.
type Publication struct {
	recorder *Recorder
	signed   any
	kind     string
	id       ref
	handoff  time.Time

	mu      sync.Mutex
	invoked time.Time
	topic   string
	data    []byte
	closed  bool
}

// Publishing records that the node was handed a message to publish, if messages like it are measured.
func (r *Recorder) Publishing(signed any) *Publication {
	if r == nil {
		return nil
	}
	now := time.Now()
	kind, slot := voteSlot(signed)
	if kind != "" {
		if !r.measuresVote(kind, slot) {
			return nil
		}
	} else {
		var key any
		kind, _, key = object(signed, notExposed)
		if r.contextOf[kind] == "" {
			return nil
		}
		r.mu.Lock()
		r.owners.put(key, delivery{notExposed, notApplicable, notApplicable}, now)
		r.mu.Unlock()
	}
	p := &Publication{recorder: r, signed: signed, kind: kind, id: r.newRef(), handoff: now}
	if !r.start(eventPublication, p) {
		return nil
	}
	return p
}

// Refused records that a message did not pass the node's own checks. It says whether the message is wrong.
func (p *Publication) Refused(wrong bool, err error) {
	if p == nil {
		return
	}
	now := time.Now()
	result := publicationResult{Outcome: "failed", Stage: "local", Reason: "other", At: p.recorder.point(now)}
	switch {
	case wrong:
		result.Reason = "invalid"
	case errors.Is(err, validate.ErrSeen):
		result.Outcome, result.Reason = "duplicate_suppressed", "duplicate"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		result.Outcome, result.Reason = "cancelled", "cancelled"
	}
	p.close(now, result, "resolved")
}

// Sending records that the network is about to get the message, compressed, for a topic.
func (p *Publication) Sending(topic string, data []byte) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.invoked, p.topic, p.data = time.Now(), topic, data
}

// Sent records what the network made of the message.
func (p *Publication) Sent(err error) {
	if p == nil {
		return
	}
	now := time.Now()
	result := publicationResult{Outcome: "accepted", Stage: "network", Reason: "none", At: p.recorder.point(now)}
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		result.Outcome, result.Reason = "cancelled", "cancelled"
	case err != nil:
		result.Outcome, result.Reason = "failed", "other"
	}
	p.close(now, result, "resolved")
}

func (p *Publication) began() time.Time { return p.handoff }

func (p *Publication) expire(cause string) {
	p.close(time.Now(), publicationResult{Outcome: "pending"}, cause)
}

type publicationResult struct {
	Outcome string `json:"outcome"`
	Stage   string `json:"stage,omitempty"`
	At      any    `json:"at,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

type origin struct {
	Basis     string `json:"basis"`
	Reference string `json:"reference,omitempty"`
}

type published struct {
	Publication ref               `json:"publication"`
	Kind        string            `json:"object_kind"`
	Object      any               `json:"object"`
	Message     any               `json:"message"`
	Role        string            `json:"role"`
	Origin      origin            `json:"origin"`
	Handoff     any               `json:"handoff"`
	Invoked     any               `json:"invoked"`
	Result      publicationResult `json:"result"`
	Closed      closing           `json:"closed"`
	// Subnet is of attestations only.
	Subnet any `json:"attestation_subnet,omitempty"`
}

func (p published) failure() string {
	if p.Result.Outcome == "failed" {
		return p.Result.Reason
	}
	return ""
}

func (p *Publication) close(now time.Time, result publicationResult, cause string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	r := p.recorder
	r.end(p)
	invoked, topic, data := p.invoked, p.topic, p.data
	p.data = nil
	// Hashing is left to the sender's goroutine, off the proposer's path.
	r.emit(eventPublication, r.contextOf[p.kind], now, func() any {
		record := published{
			Publication: p.id, Kind: p.kind, Message: notExposed, Role: "api_submission", Origin: origin{Basis: "unknown"},
			Handoff: r.point(p.handoff), Invoked: r.point(invoked), Result: result, Closed: closing{r.point(now), cause},
		}
		if data != nil {
			record.Message = message{topic, hexString(gossip.MessageID(topic, data))}
		}
		if vote, _ := voteSlot(p.signed); vote != "" {
			record.Object, record.Subnet = r.voteObject(p.signed, topic)
			return record
		}
		var root types.Root
		var described any = notExposed
		var err error
		if b := versioned.BlockOf(p.signed); b != nil {
			if root, err = r.options.Config.SSZ().HashTreeRoot(b.Message()); err == nil {
				described = hexString(root[:])
			}
		} else if e := versioned.EnvelopeOf(p.signed); e != nil {
			root = e.Message().BeaconBlockRoot
		}
		_, record.Object, _ = object(p.signed, described)
		r.mu.Lock()
		defer r.mu.Unlock()
		if made, ok := r.built.get(root, now); ok {
			record.Role = "originator"
			record.Origin = origin{"local_duty", fmt.Sprintf("proposer_duty/%d/%d", made.slot, made.proposer)}
		}
		return record
	})
}

// Stage is a result of importing a block or payload.
type Stage string

const (
	Import           Stage = "import"
	DataAvailability Stage = "data_availability"
	Execution        Stage = "execution"
)

type stageRecord struct {
	ID       ref    `json:"stage_id"`
	Kind     string `json:"object_kind"`
	Object   any    `json:"object"`
	Message  any    `json:"message"`
	Receipt  any    `json:"related_receipt"`
	Attempt  any    `json:"related_attempt"`
	Stage    Stage  `json:"stage"`
	Observed any    `json:"observed"`
	Outcome  string `json:"outcome"`
	Reason   string `json:"reason"`
}

func (s stageRecord) failure() string {
	if s.Outcome == "invalid" || s.Outcome == "error" {
		return s.Reason
	}
	return ""
}

// Reached records that a stage went well for a block or envelope. The root is the block's.
func (r *Recorder) Reached(signed any, root types.Root, stage Stage) {
	r.stage(signed, root, stage, "success", "none")
}

// Failed records that a stage ended with an error, which may be the object's fault. The root is zero if it is not
// known.
func (r *Recorder) Failed(signed any, root types.Root, stage Stage, invalid bool) {
	reason := "other"
	if invalid {
		reason = "invalid_object"
	}
	r.stage(signed, root, stage, "error", reason)
}

// Executed records what the execution client said of a payload, in its words, or that it did not answer.
func (r *Recorder) Executed(signed any, root types.Root, status string, err error) {
	switch {
	case errors.Is(err, context.Canceled):
		r.stage(signed, root, Execution, "cancelled", "cancelled")
	case errors.Is(err, context.DeadlineExceeded):
		r.stage(signed, root, Execution, "error", "timeout")
	case err != nil:
		r.stage(signed, root, Execution, "error", "rpc_error")
	case status == "INVALID":
		r.stage(signed, root, Execution, "invalid", "invalid_object")
	case status == "INVALID_BLOCK_HASH":
		r.stage(signed, root, Execution, "invalid", "invalid_block_hash")
	default:
		r.stage(signed, root, Execution, strings.ToLower(status), "none")
	}
}

func (r *Recorder) stage(signed any, root types.Root, stage Stage, outcome, reason string) {
	if r == nil || r.contextOf[blockKind] == "" {
		return
	}
	now := time.Now()
	var known any = notExposed
	if root != (types.Root{}) {
		known = hexString(root[:])
	}
	kind, described, key := object(signed, known)
	d := r.owner(key, now)
	r.emit(eventStage, objectContext, now, func() any {
		return stageRecord{r.newRef(), kind, described, d.message, d.receipt, d.attempt, stage, r.point(now), outcome, reason}
	})
}

type hook struct {
	Status      string `json:"status"`
	Description string `json:"description"`
}

type hooks struct {
	Handoff       hook `json:"handoff"`
	NetworkResult hook `json:"network_result"`
	Receipt       hook `json:"receipt"`
	Decode        hook `json:"decode"`
	Validation    hook `json:"validation"`
	Import        hook `json:"import"`
	Available     hook `json:"payload_available"`
	Execution     hook `json:"execution_validation"`
}

type coverage struct {
	Kind               string   `json:"object_kind"`
	Hooks              hooks    `json:"hooks"`
	AfterDecompression string   `json:"receipt_after_decompression"`
	AfterDeduplication string   `json:"receipt_after_deduplication"`
	AfterQueue         string   `json:"receipt_after_validation_queue"`
	Sources            []string `json:"receive_sources"`
	Roles              []string `json:"publication_roles"`
	// Identity is what tells votes apart.
	Identity string `json:"receipt_identity,omitempty"`
}

type chainInfo struct {
	GenesisRoot  string `json:"genesis_validators_root"`
	GenesisTime  uint64 `json:"genesis_time_unix_seconds"`
	SlotDuration int64  `json:"slot_duration_ns,string"`
}

type clockInfo struct {
	Process string `json:"source_process_id"`
	Wall    int64  `json:"wall_resolution_ns,string"`
	Mono    int64  `json:"monotonic_resolution_ns,string"`
	Origin  string `json:"monotonic_origin"`
}

type limits struct {
	Slots    int `json:"dedup_slots"`
	Receipts int `json:"max_tracked_receipts"`
	Timeout  int `json:"summary_timeout_slots"`
}

type contextData struct {
	Chain           chainInfo  `json:"chain"`
	Client          string     `json:"client_revision"`
	Instrumentation string     `json:"instrumentation_revision"`
	Protocol        string     `json:"protocol"`
	Variant         string     `json:"protocol_variant"`
	GossipIDRule    string     `json:"gossip_id_rule"`
	Deployment      string     `json:"deployment_ref"`
	Clock           clockInfo  `json:"clock"`
	Coverage        []coverage `json:"coverage"`
	Limits          limits     `json:"limits"`
	// The rest is of votes only.
	AttestationSampling *sampling `json:"attestation_sampling,omitempty"`
	Subscriptions       *hook     `json:"attestation_subscriptions,omitempty"`
	PTCSampling         *sampling `json:"ptc_sampling,omitempty"`
}

func available(text string) hook { return hook{"available", text} }

// publishing says where the publication of any message is measured.
func (h *hooks) publishing() {
	h.Handoff = available("p2p.Gossip.Submit is called by the Beacon API with the decoded object, before this node's own gossip checks. Nothing that is measured is published another way.")
	h.NetworkResult = available("The return of go-libp2p-pubsub's Topic.Publish, called with the compressed message. It is nil also if no peer got the message, or if it had been published before. An object that fails this node's checks is a local result.")
}

// objectCoverage says what is measured of blocks and envelopes, and exactly where.
func objectCoverage() []coverage {
	inapplicable := hook{"not_applicable", "The payload comes apart from the block."}
	of := func(kind string, stages hooks) coverage {
		stages.publishing()
		stages.Receipt = available("The topic validator's start in internal/p2p, on a goroutine that pubsub starts for each message after its validation queue. Pubsub has decompressed the message once by then, for its ID. Gossip only: objects from request and response, the API and the store have no receipt.")
		stages.Decode = available("From the receipt to the end of SSZ decoding, with the Snappy decompression.")
		stages.Validation = available("From the end of decoding to the gossip decision: checks on the chain's goroutine, with the wait for it, then signatures and hashes on a thread of their own, with the wait for one. A block or envelope that lacks its parent is deferred, and each later check of it is an attempt, which starts on the chain's goroutine. The block root is not exposed, as the checks do not compute it.")
		return coverage{
			Kind: kind, Hooks: stages, AfterDecompression: "yes", AfterDeduplication: "yes", AfterQueue: "yes",
			Sources: []string{"gossip"}, Roles: []string{"originator", "api_submission"},
		}
	}
	return []coverage{
		of(blockKind, hooks{
			Import:    available("The return of importer.AddBlock, when fork choice and the store have the block, or of what failed before it. From every source."),
			Available: inapplicable, Execution: inapplicable,
		}),
		of(envelopeKind, hooks{
			Import:    available("The return of importer.OnPayloadStatus, when fork choice and the store have the payload. It waits for the execution client's answer and for the data columns. From every source."),
			Available: available("When the node has every column it samples, checked or computed from others. That may be at the start of the import, as it is for a payload without blobs. Independent of the execution client. Not reported for payloads so old that their columns are not asked for."),
			Execution: available("The return of engine_newPayload, for each request. A payload whose block hash this node finds wrong is not sent."),
		}),
	}
}

func (r *Recorder) chain() chainInfo {
	return chainInfo{hexString(r.options.GenesisRoot[:]), r.options.GenesisTime, r.slot.Nanoseconds()}
}

func (r *Recorder) clock() clockInfo { return clockInfo{r.process, 1, 1, "recorder start"} }

func (r *Recorder) instrumentation(selector string) string {
	return "gean " + schemaVersion + " registry 0.19.0: " + selector
}

// declare sends the context that the records of a selector refer to.
func (r *Recorder) declare(selector, id string, slots, receipts int, covered ...coverage) {
	data := contextData{
		Chain: r.chain(), Client: r.options.Version, Instrumentation: r.instrumentation(selector),
		Protocol: "gossipsub", Variant: "control",
		GossipIDRule: "consensus-specs altair p2p-interface message-id, 20 bytes as 0x hex", Deployment: r.settings.resource[nodeID],
		Clock: r.clock(), Coverage: covered, Limits: limits{slots, receipts, openSlots},
	}
	for _, one := range covered {
		r.contextOf[one.Kind] = id
		switch one.Kind {
		case attestationKind:
			history := available("The attestation topics that internal/p2p.Gossip has joined and not left, by the returns of the host's JoinTopic and LeaveTopic.")
			data.AttestationSampling, data.Subscriptions = r.sampling(r.options.Events.AttestationSlots), &history
		case ptcKind:
			data.PTCSampling = r.sampling(r.options.Events.PTCSlots)
		}
	}
	r.emit(eventContext, id, r.started, func() any { return data })
}
