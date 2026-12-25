package telemetry

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

const (
	attestationContext = "gean-bn-attestations"
	ptcContext         = "gean-bn-ptc"

	eventSubscription = "eth.cl.attestation_subscription"

	attestationKind = "single_attestation"
	ptcKind         = "payload_attestation_message"

	// The bounds on what is remembered of votes are smaller, as there are more of them.
	voteSlots       = 4
	maxAttestations = 16384
	maxPTCVotes     = 4096
)

type attestationObject struct {
	Kind      string     `json:"kind"`
	Digest    any        `json:"fork_digest"`
	Slot      types.Slot `json:"slot"`
	BlockRoot string     `json:"beacon_block_root"`
	Root      any        `json:"signed_vote_root"`
	Attester  string     `json:"attester_index"`
	Committee string     `json:"committee_index"`
}

type ptcObject struct {
	Kind      string     `json:"kind"`
	Digest    any        `json:"fork_digest"`
	Slot      types.Slot `json:"slot"`
	Validator string     `json:"validator_index"`
	BlockRoot string     `json:"beacon_block_root"`
	Payload   bool       `json:"payload_present"`
	Blobs     bool       `json:"blob_data_available"`
	Root      any        `json:"signed_vote_root"`
}

// voteSlot returns the kind and slot of a vote. The kind is empty for other messages.
func voteSlot(signed any) (kind string, slot types.Slot) {
	switch m := signed.(type) {
	case *heze.SingleAttestation:
		return attestationKind, m.Data.Slot
	case *izar.SingleAttestation:
		return attestationKind, m.Data.Slot
	case *heze.PayloadAttestationMessage:
		return ptcKind, m.Data.Slot
	case *izar.PayloadAttestationMessage:
		return ptcKind, m.Data.Slot
	}
	return "", 0
}

// measuresVote reports whether votes of a kind are measured in a slot.
func (r *Recorder) measuresVote(kind string, slot types.Slot) bool {
	slots := r.options.Events.AttestationSlots
	if kind == ptcKind {
		slots = r.options.Events.PTCSlots
	}
	return r.contextOf[kind] != "" && (slots == nil || slices.Contains(slots, uint64(slot)%r.options.Config.SlotsPerEpoch))
}

// voteObject returns what a vote says it is, and the subnet that it went to if it is an attestation. It hashes the
// vote, so it is only for the sender's goroutine.
func (r *Recorder) voteObject(signed any, topic string) (described, subnet any) {
	var digest, root any = notExposed, notExposed
	on, isSubnet := uint64(0), false
	if topic != "" {
		var bare string
		bare, on, isSubnet = splitTopic(topic)
		digest = "0x" + bare
	}
	if hashed, err := r.options.Config.SSZ().HashTreeRoot(signed); err == nil {
		root = hexString(hashed[:])
	}
	number := func(index uint64) string { return strconv.FormatUint(index, 10) }
	attestation := func(m *versioned.SingleAttestation) (described, subnet any) {
		if subnet = notExposed; isSubnet {
			subnet = on
		}
		data := m.Data()
		return attestationObject{
			attestationKind, digest, data.Slot, hexString(data.BeaconBlockRoot[:]), root,
			number(uint64(m.Attester())), number(uint64(m.Committee())),
		}, subnet
	}
	ptc := func(m *versioned.PayloadAttestationMessage) (described, subnet any) {
		data := m.Data()
		return ptcObject{
			ptcKind, digest, data.Slot, number(uint64(m.Validator())), hexString(data.BeaconBlockRoot[:]),
			data.PayloadPresent, data.BlobDataAvailable, root,
		}, nil
	}
	switch m := signed.(type) {
	case *heze.SingleAttestation:
		return attestation(&versioned.SingleAttestation{BLS: m})
	case *izar.SingleAttestation:
		return attestation(&versioned.SingleAttestation{Izar: m})
	case *heze.PayloadAttestationMessage:
		return ptc(&versioned.PayloadAttestationMessage{BLS: m})
	case *izar.PayloadAttestationMessage:
		return ptc(&versioned.PayloadAttestationMessage{Izar: m})
	}
	return notExposed, nil
}

// splitTopic returns the fork digest of a gossip topic, and the subnet if it is one of attestations.
func splitTopic(topic string) (digest string, subnet uint64, isSubnet bool) {
	parts := strings.Split(topic, "/")
	if len(parts) != 5 {
		return "", 0, false
	}
	number, ok := strings.CutPrefix(parts[3], "beacon_attestation_")
	subnet, err := strconv.ParseUint(number, 10, 64)
	return parts[2], subnet, ok && err == nil
}

// voteReceived records that gossip delivered a vote at a time.
func (r *Recorder) voteReceived(signed any, m message, at time.Time) {
	kind, slot := voteSlot(signed)
	if !r.measuresVote(kind, slot) {
		return
	}
	receipts := &r.attestations
	if kind == ptcKind {
		receipts = &r.ptcVotes
	}
	r.mu.Lock()
	_, seen := receipts.get(m, at)
	if !seen {
		receipts.put(m, struct{}{}, at)
	}
	r.mu.Unlock()
	if seen {
		return
	}
	r.emit(eventReceived, r.contextOf[kind], at, func() any {
		record := received{Receipt: r.newRef(), Kind: kind, Message: m, Source: "gossip", Received: r.point(at)}
		record.Object, record.Subnet = r.voteObject(signed, m.Topic)
		return record
	})
}

// subscriptions is the history of the attestation subnets that the node is in under one fork digest.
type subscriptions struct {
	next    uint64
	subnets map[uint64]bool
}

type subscription struct {
	Digest    string   `json:"fork_digest"`
	Seq       uint64   `json:"subscription_seq"`
	Operation string   `json:"operation"`
	Subnets   []uint64 `json:"subnets"`
	Observed  any      `json:"observed"`
}

// Joined records that the node is in a gossip topic from now on.
func (r *Recorder) Joined(topic string) { r.changed(topic, true) }

// Left records that the node is not in a gossip topic any more.
func (r *Recorder) Left(topic string) { r.changed(topic, false) }

func (r *Recorder) changed(topic string, joined bool) {
	if r == nil || r.contextOf[attestationKind] == "" {
		return
	}
	digest, subnet, ok := splitTopic(topic)
	if !ok {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.subscribed[digest]
	if s == nil {
		s = &subscriptions{subnets: map[uint64]bool{}}
		if joined {
			s.subnets[subnet] = true
		}
		r.subscribed[digest] = s
		r.snapshot(digest, s)
		return
	}
	operation := "subscribe"
	if s.subnets[subnet] = joined; !joined {
		operation = "unsubscribe"
		delete(s.subnets, subnet)
	}
	r.subscription(digest, s, operation, []uint64{subnet})
}

// EpochStarted records which attestation subnets the node is in.
func (r *Recorder) EpochStarted() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for digest, s := range r.subscribed {
		r.snapshot(digest, s)
		if len(s.subnets) == 0 {
			// The digest is of the past.
			delete(r.subscribed, digest)
		}
	}
}

func (r *Recorder) snapshot(digest string, s *subscriptions) {
	r.subscription(digest, s, "snapshot", slices.AppendSeq([]uint64{}, maps.Keys(s.subnets)))
}

func (r *Recorder) subscription(digest string, s *subscriptions, operation string, subnets []uint64) {
	now, seq := time.Now(), s.next
	s.next++
	slices.Sort(subnets)
	r.emit(eventSubscription, attestationContext, now, func() any {
		return subscription{"0x" + digest, seq, operation, subnets, r.point(now)}
	})
}

type sampling struct {
	SlotsPerEpoch uint64   `json:"slots_per_epoch"`
	Slots         []uint64 `json:"slot_positions"`
}

func (r *Recorder) sampling(slots []uint64) *sampling {
	if slots == nil {
		for slot := range r.options.Config.SlotsPerEpoch {
			slots = append(slots, slot)
		}
	}
	return &sampling{r.options.Config.SlotsPerEpoch, slots}
}

// voteCoverage says what is measured of votes of a kind, and exactly where.
func voteCoverage(kind string) coverage {
	inapplicable := hook{"not_applicable", "A vote has no such step."}
	hooks := hooks{
		Receipt:    available("The topic validator's start in internal/p2p, on a goroutine that pubsub starts for each message after its validation queue. Pubsub has decompressed the message once by then, for its ID. It is recorded once the vote is decoded, with the time from before. Votes that cannot be decoded are not recorded. Gossip only."),
		Decode:     hook{"not_exposed", "Not measured for votes."},
		Validation: hook{"not_exposed", "Not measured for votes."},
		Import:     inapplicable, Available: inapplicable, Execution: inapplicable,
	}
	hooks.publishing()
	return coverage{
		Kind: kind, Hooks: hooks, AfterDecompression: "yes", AfterDeduplication: "yes", AfterQueue: "yes",
		Sources: []string{"gossip"}, Roles: []string{"api_submission"}, Identity: "gossip_id",
	}
}
