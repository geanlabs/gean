package telemetry

import (
	"context"
	"errors"
	"time"

	"github.com/geanlabs/gean/internal/importer"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

const (
	eventOrbitContext = "eth.orbit.context"
	eventScheduled    = "eth.orbit.duty_scheduled"
	eventDuty         = "eth.orbit.duty_completed"
	eventProposal     = "eth.orbit.proposal_attempt"
	eventVerification = "eth.orbit.block_verification"
)

type signatureLimits struct {
	Total     uint64 `json:"total"`
	Orbit     uint64 `json:"orbit"`
	Slashings uint64 `json:"attester_slashing"`
	Bytes     int    `json:"xmss_signature_bytes"`
}

type orbitHooks struct {
	Duty         hook `json:"duty"`
	Packing      hook `json:"packing"`
	Verification hook `json:"verification"`
}

type orbitContext struct {
	Chain           chainInfo       `json:"chain"`
	Digest          string          `json:"fork_digest"`
	Client          string          `json:"client_revision"`
	Instrumentation string          `json:"instrumentation_revision"`
	Deployment      string          `json:"deployment_ref"`
	Clock           clockInfo       `json:"clock"`
	Hooks           orbitHooks      `json:"hooks"`
	Limits          signatureLimits `json:"signature_limits"`
}

// emitOrbit emits a record of a slot, after the context of its fork if that is new.
func (r *Recorder) emitOrbit(event string, slot types.Slot, at time.Time, data func() any) {
	c := r.options.Config
	digest := c.ComputeForkDigest(r.options.GenesisRoot, types.Epoch(uint64(slot)/c.SlotsPerEpoch))
	id := r.settings.service + "-orbit-" + hexString(digest[:])
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.forks[digest] {
		r.forks[digest] = true
		now := time.Now()
		hooks := orbitHooks{
			Duty: hook{"not_applicable", "The validator client has the duties."},
			Packing: available("transition.Pack, called by chain.Produce for each block that the API is asked for, once its parent and proposer are known. Votes that are valid on the parent and earn a reward count as eligible: all of the snapshot, or those examined before the block was full. " +
				"The snapshot is copied before the parent's state is prepared and the payload is waited for. The space for attester slashings is what those chosen take. If the block with its operations turns out invalid, one without is built, which the counts do not show."),
			Verification: available("importer.PendingBlock.Transition, for each block that is imported from any source and has passed the checks before it. The attestations' signatures are verified after all else but the import, in parallel on threads of their own. The cache has the good signatures of gossip, of the blocks that this node made and of those that it imported, by the hash of key, message and signature. Its lookups are part of the interval. A failure stops the rest."),
		}
		if r.options.Validator {
			elsewhere := hook{"not_applicable", "The beacon node does this."}
			hooks = orbitHooks{
				Duty: available("Known when the beacon node's answer about the duties of an epoch has been read, which is once per slot for this epoch and the next. Closed when the beacon node has answered to the signed block, or at what went wrong before. " +
					"An answer of success says that the block was broadcast. The client gives up at the end of the slot."),
				Packing: elsewhere, Verification: elsewhere,
			}
		}
		data := orbitContext{
			Chain: r.chain(), Digest: hexString(digest[:]), Client: r.options.Version, Instrumentation: r.instrumentation("orbit"),
			Deployment: r.settings.resource[nodeID], Clock: r.clock(), Hooks: hooks,
			Limits: signatureLimits{
				c.MaxAttestationSignaturesPerBlock, c.MaxOrbitAttestationSignaturesPerBlock, c.MaxAttesterSlashingSignaturesPerBlock, len(izar.XMSSSignature{}),
			},
		}
		r.emit(eventOrbitContext, id, now, func() any { return data })
	}
	r.emit(event, id, at, data)
}

type signatureCounts struct {
	Core  any `json:"core"`
	Orbit any `json:"orbit"`
}

type eligibleCounts struct {
	Scope string `json:"scope"`
	signatureCounts
}

type slashingBudget struct {
	Reserved any `json:"reserved"`
	Selected any `json:"selected"`
}

type packingRecord struct {
	Cut       any             `json:"selection_cut"`
	Started   any             `json:"started"`
	Finished  any             `json:"finished"`
	Outcome   string          `json:"outcome"`
	Eligible  eligibleCounts  `json:"eligible"`
	Selected  signatureCounts `json:"selected"`
	Slashings slashingBudget  `json:"attester_slashing"`
	Limit     any             `json:"ordinary_limit"`
}

type proposalRecord struct {
	Attempt  ref                  `json:"attempt"`
	Duty     missing              `json:"duty"`
	Slot     types.Slot           `json:"slot"`
	Proposer types.ValidatorIndex `json:"proposer_index"`
	Closed   closing              `json:"closed"`
	Outcome  string               `json:"outcome"`
	Reason   string               `json:"reason"`
	Root     any                  `json:"candidate_root"`
	Packing  packingRecord        `json:"packing"`
	Parent   string               `json:"parent_root"`
}

func (p proposalRecord) failure() string {
	if p.Outcome == "failed" {
		return p.Reason
	}
	return ""
}

// Proposal is how making a block went.
type Proposal struct {
	Slot     types.Slot
	Proposer types.ValidatorIndex
	Parent   types.Root
	// Selected is when the operations were copied to choose from.
	Selected time.Time
	// Started and Finished are of packing them. They are zero if it did not come to that.
	Started, Finished time.Time
	Packed            transition.Packed
	PackErr           error
}

// Proposed records that this node made a block to propose, or could not. The root is zero then.
func (r *Recorder) Proposed(p *Proposal, root types.Root, err error) {
	if r == nil || !r.options.Events.Orbit {
		return
	}
	now := time.Now()
	record := proposalRecord{
		Attempt: r.newRef(), Duty: notExposed, Slot: p.Slot, Proposer: p.Proposer, Closed: closing{r.point(now), "resolved"},
		Outcome: "built", Reason: "none", Root: hexString(root[:]), Parent: hexString(p.Parent[:]),
	}
	if err != nil {
		record.Outcome, record.Reason, record.Root = "failed", "construction", notReached
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			record.Outcome, record.Reason = "cancelled", "other"
		}
	}
	none := signatureCounts{notReached, notReached}
	switch pack := &p.Packed; {
	case p.Started.IsZero():
		record.Packing = packingRecord{
			notReached, notReached, notReached, "not_reached", eligibleCounts{"not_reached", none}, none, slashingBudget{notReached, notReached}, notReached,
		}
	case p.PackErr != nil:
		record.Packing = packingRecord{
			r.point(p.Selected), r.point(p.Started), r.point(p.Finished), "failed",
			eligibleCounts{"not_exposed", signatureCounts{notExposed, notExposed}}, none, slashingBudget{notExposed, notExposed}, notExposed,
		}
	default:
		scope := "snapshot"
		if pack.Cut {
			scope = "examined"
		}
		record.Packing = packingRecord{
			r.point(p.Selected), r.point(p.Started), r.point(p.Finished), "completed",
			eligibleCounts{scope, signatureCounts{pack.Eligible.Core, pack.Eligible.Orbit}},
			signatureCounts{pack.Selected.Core, pack.Selected.Orbit}, slashingBudget{pack.Slashings, pack.Slashings}, pack.Limit,
		}
	}
	r.emitOrbit(eventProposal, p.Slot, now, func() any { return record })
}

type verificationRecord struct {
	Attempt    ref        `json:"attempt"`
	Slot       types.Slot `json:"slot"`
	Root       any        `json:"block_root"`
	Processing any        `json:"cl_processing"`
	Closed     closing    `json:"closed"`
	Outcome    string     `json:"outcome"`
	Reason     string     `json:"reason"`
	Started    any        `json:"started"`
	Finished   any        `json:"finished"`
	Coverage   string     `json:"counts_coverage"`
	Input      int        `json:"input_signatures"`
	Fresh      any        `json:"fresh_verifications"`
	Cached     any        `json:"cache_hits"`
}

func (v verificationRecord) failure() string {
	if v.Outcome == "invalid" {
		return v.Reason
	}
	return ""
}

// Verified records what became of the attestations' signatures of a block. The root is zero if it is not known.
func (r *Recorder) Verified(block *versioned.Block, root types.Root, v importer.Verification) {
	if r == nil || !r.options.Events.Orbit || block.Izar == nil {
		return
	}
	signed := block.Izar
	now := time.Now()
	record := verificationRecord{
		Attempt: r.newRef(), Slot: signed.Message.Slot, Root: hexString(root[:]), Closed: closing{r.point(now), "resolved"},
		Outcome: "valid", Reason: "none", Started: r.point(v.Started), Finished: r.point(v.Finished),
		Coverage: "complete", Fresh: v.Fresh, Cached: v.Known,
	}
	_, _, key := object(signed, notExposed)
	record.Processing = r.owner(key, now).attempt
	if root == (types.Root{}) {
		record.Root = notExposed
	}
	for i := range signed.Message.Body.Attestations {
		record.Input += len(signed.Message.Body.Attestations[i].Signature)
	}
	switch {
	case v.Started.IsZero():
		record.Outcome, record.Reason, record.Coverage = "not_reached", "early_gate", "not_reached"
		record.Fresh, record.Cached = notReached, notReached
	case v.Err != nil:
		record.Outcome, record.Reason = "invalid", "invalid_signature"
	case record.Input == 0:
		record.Started, record.Finished = notApplicable, notApplicable
	}
	r.emitOrbit(eventVerification, record.Slot, now, func() any { return record })
}

type scheduledRecord struct {
	Duty     ref                  `json:"duty"`
	Revision int                  `json:"revision"`
	Slot     types.Slot           `json:"slot"`
	Proposer types.ValidatorIndex `json:"proposer_index"`
	Known    any                  `json:"known"`
	Due      int64                `json:"scheduled_publish_unix_ns,string"`
}

type dutyRecord struct {
	Duty        ref                  `json:"duty"`
	Revision    int                  `json:"revision"`
	Slot        types.Slot           `json:"slot"`
	Proposer    types.ValidatorIndex `json:"proposer_index"`
	Closed      closing              `json:"closed"`
	Outcome     string               `json:"outcome"`
	Reason      string               `json:"reason"`
	Attempt     any                  `json:"proposal_attempt"`
	Root        any                  `json:"block_root"`
	Publication any                  `json:"cl_publication"`
	Published   any                  `json:"published_at"`
	Deadline    int64                `json:"deadline_unix_ns,string,omitempty"`
}

func (d dutyRecord) failure() string {
	if d.Outcome == "failed" || d.Outcome == "missed_deadline" {
		return d.Reason
	}
	return ""
}

// duty is a proposal that a validator has to make.
type duty struct {
	id       ref
	proposer types.ValidatorIndex
}

// startOf returns the start of a slot in Unix nanoseconds.
func (r *Recorder) startOf(slot types.Slot) int64 {
	return time.Unix(int64(r.options.GenesisTime), 0).Add(time.Duration(slot) * r.slot).UnixNano() //nolint:gosec // It is centuries before the last one.
}

// Scheduled records which of the slots of an epoch the validators have to propose in, as far as is known in the slot
// now. It is called again when that may have changed. Slots that have begun do not count.
func (r *Recorder) Scheduled(now types.Slot, epoch types.Epoch, proposers map[types.Slot]types.ValidatorIndex) {
	if r == nil || !r.options.Events.Orbit {
		return
	}
	for slot, d := range r.takeDuties(func(slot types.Slot, d duty) bool {
		proposer, still := proposers[slot]
		return slot > now && types.Epoch(uint64(slot)/r.options.Config.SlotsPerEpoch) == epoch && (!still || proposer != d.proposer)
	}) {
		r.complete(slot, d, dutyRecord{Outcome: "cancelled", Reason: "reorg"}, "resolved")
	}
	for slot, d := range r.takeDuties(func(slot types.Slot, _ duty) bool { return slot+openSlots < now }) {
		r.complete(slot, d, dutyRecord{Outcome: "unknown", Reason: "none"}, "expired")
	}
	for slot, proposer := range proposers {
		r.mu.Lock()
		_, known := r.duties[slot]
		d := duty{r.newRef(), proposer}
		if !known && slot > now {
			r.duties[slot] = d
		}
		r.mu.Unlock()
		if known || slot <= now {
			continue
		}
		at := time.Now()
		record := scheduledRecord{d.id, 0, slot, proposer, r.point(at), r.startOf(slot)}
		r.emitOrbit(eventScheduled, slot, at, func() any { return record })
	}
}

// takeDuties removes the open duties that are wanted, and returns them.
func (r *Recorder) takeDuties(wanted func(types.Slot, duty) bool) map[types.Slot]duty {
	r.mu.Lock()
	defer r.mu.Unlock()
	taken := map[types.Slot]duty{}
	for slot, d := range r.duties {
		if wanted(slot, d) {
			taken[slot] = d
			delete(r.duties, slot)
		}
	}
	return taken
}

// Step is where a proposal failed.
type Step string

const (
	Construction Step = "construction"
	Signing      Step = "signing"
	Publishing   Step = "publication"
	// Unconfirmed is of a block that was sent to the node, which did not say what became of it.
	Unconfirmed Step = "unconfirmed"
)

// ProposalEnded records what became of the proposal of a slot: without an error the block was published, and otherwise
// a step of it failed. The root is of the signed block, or zero if there is none.
func (r *Recorder) ProposalEnded(slot types.Slot, root types.Root, step Step, err error) {
	if r == nil || !r.options.Events.Orbit {
		return
	}
	for _, d := range r.takeDuties(func(one types.Slot, _ duty) bool { return one == slot }) {
		record := dutyRecord{Outcome: "published", Reason: "none"}
		if root != (types.Root{}) {
			record.Root = hexString(root[:])
		}
		switch {
		case err == nil:
			record.Published = notExposed
		case step == Unconfirmed:
			record.Outcome, record.Reason = "unknown", "none"
		case errors.Is(err, context.Canceled):
			record.Outcome, record.Reason = "cancelled", "shutdown"
		case errors.Is(err, context.DeadlineExceeded):
			record.Outcome, record.Reason, record.Deadline = "missed_deadline", "deadline", r.startOf(slot+1)
		default:
			record.Outcome, record.Reason = "failed", string(step)
		}
		if step == Publishing || step == Unconfirmed {
			// The node may have got it.
			record.Published, record.Publication = notExposed, notExposed
		}
		if step != Construction {
			record.Attempt = notExposed
		}
		r.complete(slot, d, record, "resolved")
	}
}

// complete ends a duty. What the record does not say was not reached, or is not known if the duty just expired.
func (r *Recorder) complete(slot types.Slot, d duty, record dutyRecord, cause string) {
	now := time.Now()
	record.Duty, record.Slot, record.Proposer, record.Closed = d.id, slot, d.proposer, closing{r.point(now), cause}
	for _, field := range []*any{&record.Attempt, &record.Root, &record.Publication, &record.Published} {
		if *field == nil {
			*field = notReached
			if cause != "resolved" {
				*field = notExposed
			}
		}
	}
	r.emitOrbit(eventDuty, slot, now, func() any { return record })
}
