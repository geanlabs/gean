package forkchoice

import (
	"fmt"
	"slices"

	"github.com/geanlabs/gean/internal/core/logger"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// FastConfirmation finds the latest block that stays in the chain as long as votes arrive within their slot and no more
// than CONFIRMATION_BYZANTINE_THRESHOLD percent of the stake is dishonest. It is not safe for concurrent use, like its Store.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/fast-confirmation.md#fastconfirmationstore
type FastConfirmation struct {
	store *Store
	// committeeAt returns every attester of a slot, by the state of the last block of the chain that is no later.
	committeeAt func(block types.Root, slot types.Slot) ([]types.ValidatorIndex, error)

	// slot is that of the last run, if there was one.
	slot types.Slot
	ran  bool
	Confirmation
	// sources has the balances at the observed checkpoints that were needed.
	sources map[izar.Checkpoint]*balances
}

// Confirmation is what the rule keeps from one slot to the next.
type Confirmation struct {
	Confirmed types.Root
	// PreviousObserved and CurrentObserved are what every honest node held for justified as those epochs began.
	PreviousObserved, CurrentObserved izar.Checkpoint
	// GreatestUnrealized is the unrealized justified checkpoint as the last slot of the previous epoch began.
	GreatestUnrealized izar.Checkpoint
	// PreviousHead and CurrentHead are the heads as those slots began.
	PreviousHead, CurrentHead types.Root
}

// NewFastConfirmation returns the rule for a store, with nothing confirmed but the finalized block.
func NewFastConfirmation(s *Store, committeeAt func(types.Root, types.Slot) ([]types.ValidatorIndex, error)) *FastConfirmation {
	f := &FastConfirmation{store: s, committeeAt: committeeAt}
	f.reset()
	return f
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/fast-confirmation.md#get_fast_confirmation_store
func (f *FastConfirmation) reset() {
	at := f.store.finalized
	f.Confirmation = Confirmation{
		Confirmed: at.Root, PreviousObserved: at, CurrentObserved: at, GreatestUnrealized: at, PreviousHead: at.Root, CurrentHead: at.Root,
	}
	f.ran, f.sources = false, map[izar.Checkpoint]*balances{}
}

// Safe returns the confirmed block, or the finalized one if the head has since moved to a chain without it, or if the rule
// has not run for so long that it would start over.
func (f *FastConfirmation) Safe() types.Root {
	s := f.store
	if i, ok := s.indices[f.Confirmed]; ok && transition.ComputeEpochAtSlot(s.config, s.blocks[i].slot)+1 >= s.currentEpoch() &&
		s.descends(s.indices[s.Head().Root], i) {
		return f.Confirmed
	}
	return s.finalized.Root
}

// RanIn reports whether the rule has run in a slot, which was the last.
func (f *FastConfirmation) RanIn(slot types.Slot) bool { return f.ran && f.slot == slot }

// Run applies the rule to the current slot. It is to be called once the votes of the slots before are counted, and before
// the slot's attestations are due. A second call in a slot does nothing. After a slot without a run, and after an error,
// it starts over from the finalized block, as votes may not have come in time.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/fast-confirmation.md#on_fast_confirmation
func (f *FastConfirmation) Run() error {
	slot := f.store.CurrentSlot()
	if f.RanIn(slot) {
		return nil
	}
	if !f.ran || slot != f.slot+1 {
		f.reset()
	}
	f.update(slot)
	r := f.begin(slot)
	confirmed := r.latestConfirmed()
	if r.err != nil {
		f.reset()
		return r.err
	}
	f.Confirmed, f.slot, f.ran = r.blocks[confirmed].root, slot, true
	return nil
}

func (f *FastConfirmation) begin(slot types.Slot) *confirming {
	r := &confirming{FastConfirmation: f, Store: f.store, slot: slot, epoch: f.store.currentEpoch(), committees: map[types.Slot][]types.ValidatorIndex{}}
	r.epochStart = transition.ComputeStartSlotAtEpoch(r.config, r.epoch)
	r.head = r.indices[r.Head().Root]
	return r
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/fast-confirmation.md#update_fast_confirmation_variables
func (f *FastConfirmation) update(slot types.Slot) {
	f.PreviousHead, f.CurrentHead = f.CurrentHead, f.store.Head().Root
	if uint64(slot+1)%f.store.config.SlotsPerEpoch == 0 {
		f.GreatestUnrealized = f.store.unrealizedJustified
	}
	if uint64(slot)%f.store.config.SlotsPerEpoch == 0 {
		f.PreviousObserved, f.CurrentObserved = f.CurrentObserved, f.GreatestUnrealized
		kept := map[izar.Checkpoint]*balances{}
		for _, observed := range []izar.Checkpoint{f.PreviousObserved, f.CurrentObserved} {
			at := f.store.stateCheckpoint(observed, f.store.currentEpoch())
			if b, ok := f.sources[at]; ok {
				kept[at] = b
			}
		}
		f.sources = kept
	}
}

// balances are the voters of a state, with what a run has added up of them.
type balances struct {
	voters []Voter // sorted by index
	// active is the balance of all voters that are active, and unslashed that of those whose votes count.
	active, unslashed types.Gwei

	// slot is that of the run that the rest is of.
	slot   types.Slot
	scores weights
	// until has the committees of the last slots before the current one, the latest first.
	until []committeeWeight
	seen  seen
}

// seen has the validators that were counted, by index.
type seen []bool

// add reports whether the validator was not in it yet.
func (s *seen) add(index types.ValidatorIndex) bool {
	if known := uint64(len(*s)); uint64(index) >= known {
		*s = append(*s, make([]bool, uint64(index)+1-known)...)
	}
	added := !(*s)[index]
	(*s)[index] = true
	return added
}

// committeeWeight is the balance of those in the committees of some slots, each counted once.
type committeeWeight struct{ all, equivocating types.Gwei }

func (b *balances) voter(index types.ValidatorIndex) (Voter, bool) {
	// Before Izar every validator is there.
	if uint64(index) < uint64(len(b.voters)) && b.voters[index].Index == index {
		return b.voters[index], true
	}
	return findVoter(b.voters, index)
}

// confirming is one run of the rule. What fails sets err, after which its answers mean nothing.
type confirming struct {
	*FastConfirmation
	*Store
	slot       types.Slot
	epoch      types.Epoch
	epochStart types.Slot
	head       int
	committees map[types.Slot][]types.ValidatorIndex
	pulledUp   *balances
	honest     *types.Gwei
	err        error
}

func (r *confirming) threshold() types.Gwei {
	return types.Gwei(r.config.ConfirmationByzantineThreshold)
}

func (r *confirming) epochOf(i int) types.Epoch {
	return transition.ComputeEpochAtSlot(r.config, r.blocks[i].slot)
}

// source returns the balances of the state at an observed checkpoint. It returns nil if that is from before Izar and cannot
// be advanced to it, as too few validators had registered a key. The spec has no answer then, and nothing is confirmed by it.
func (r *confirming) source(observed izar.Checkpoint) *balances {
	at := r.stateCheckpoint(observed, r.epoch)
	b, ok := r.sources[at]
	if !ok {
		if at == r.JustifiedState() && r.late == nil && !r.lateFailed {
			b = newBalances(r.config, r.voters)
		} else if voters, err := r.votersAt(at); err == nil {
			b = newBalances(r.config, voters)
		} else if at != observed {
			logger.Warn(logger.Chain, "nothing is confirmed by the balances of epoch %d: %v", observed.Epoch, err)
		} else {
			r.fail(fmt.Errorf("balances of epoch %d: %w", at.Epoch, err))
		}
		r.sources[at] = b
	}
	if b == nil {
		return nil
	}
	return r.fresh(b)
}

// headState returns the balances of the head's state, advanced to the current epoch.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/fast-confirmation.md#get_pulled_up_head_state
func (r *confirming) headState() *balances {
	if r.pulledUp == nil {
		voters, err := r.votersAt(izar.Checkpoint{Epoch: r.epoch, Root: r.blocks[r.head].root})
		if err != nil {
			r.fail(fmt.Errorf("balances of the head: %w", err))
		}
		r.pulledUp = newBalances(r.config, voters)
	}
	return r.fresh(r.pulledUp)
}

func (r *confirming) fail(err error) {
	if r.err == nil {
		r.err = err
	}
}

func newBalances(c *types.Config, voters []Voter) *balances {
	b := &balances{voters: voters}
	for i := range voters {
		if voters[i].Active {
			b.active += voters[i].Balance
		}
		if voters[i].Counts {
			b.unslashed += voters[i].Balance
		}
	}
	b.active, b.unslashed = max(b.active, c.EffectiveBalanceIncrement), max(b.unslashed, c.EffectiveBalanceIncrement)
	return b
}

// fresh drops what an earlier run added up.
func (r *confirming) fresh(b *balances) *balances {
	if b.scores == nil || b.slot != r.slot {
		b.slot, b.scores = r.slot, r.attestationScores(b.voters)
		b.until, b.seen = nil, nil
	}
	return b
}

// committee returns every attester of a slot in the head's chain.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-get_slot_committee
func (r *confirming) committee(slot types.Slot) []types.ValidatorIndex {
	if known, ok := r.committees[slot]; ok {
		return known
	}
	i, _ := r.ancestor(r.head, Pending, slot)
	committee := r.blocks[i].committee
	if r.blocks[i].slot != slot {
		var err error
		if committee, err = r.committeeAt(r.blocks[i].root, slot); err != nil {
			r.fail(fmt.Errorf("committees of slot %d: %w", slot, err))
		}
	}
	r.committees[slot] = committee
	return committee
}

// add adds those of a slot's committees that are not in seen yet.
func (r *confirming) add(w committeeWeight, b *balances, slot types.Slot, seen *seen) committeeWeight {
	for _, index := range r.committee(slot) {
		if !seen.add(index) {
			continue
		}
		v, ok := b.voter(index)
		if !ok || !v.Active {
			continue
		}
		w.all += v.Balance
		if uint64(index) < uint64(len(r.messages)) && r.messages[index].equivocating {
			w.equivocating += v.Balance
		}
	}
	return w
}

// weigh adds up the committees of the slots from start up to, but not including, end.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-compute_committee_weight_between_slots
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-get_equivocation_score
func (r *confirming) weigh(b *balances, start, end types.Slot) committeeWeight {
	if start >= end {
		return committeeWeight{}
	}
	var w committeeWeight
	if end == r.slot {
		// Most ranges end here, so each goes on from the one before.
		for types.Slot(len(b.until)) < end-start {
			if n := len(b.until); n > 0 {
				w = b.until[n-1]
			}
			b.until = append(b.until, r.add(w, b, end-1-types.Slot(len(b.until)), &b.seen))
		}
		w = b.until[end-start-1]
	} else {
		var seen seen
		for slot := start; slot < end; slot++ {
			w = r.add(w, b, slot, &seen)
		}
	}
	w.all = max(w.all, r.config.EffectiveBalanceIncrement)
	// Before Izar, an epoch's committees have every active validator.
	perEpoch := types.Slot(r.config.SlotsPerEpoch)
	if !r.inIzar() && transition.ComputeEpochAtSlot(r.config, start+perEpoch-1) < transition.ComputeEpochAtSlot(r.config, end) {
		w.all = b.active
	}
	return w
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/fast-confirmation.md#compute_adversarial_weight
func (r *confirming) adversarial(b *balances, start, end types.Slot) types.Gwei {
	w := r.weigh(b, start, end)
	return saturatingSub(w.all/100*r.threshold(), w.equivocating)
}

// emptySlotDiscount returns the weight of the votes for the parent that were cast in the empty slots before block i, less
// what of it may be dishonest.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/fast-confirmation.md#modified-compute_empty_slot_support_discount
func (r *confirming) emptySlotDiscount(b *balances, i int) types.Gwei {
	block := &r.blocks[i]
	start := r.blocks[block.parent].slot + 1
	support, seen := types.Gwei(0), seen(nil)
	for slot := start; slot < block.slot; slot++ {
		for _, index := range r.committee(slot) {
			if !seen.add(index) || uint64(index) >= uint64(len(r.messages)) {
				continue
			}
			m := &r.messages[index]
			if !m.voted || m.equivocating || m.block != block.parent {
				continue
			}
			if status := r.supportedStatus(m); status != Pending && status != block.parentStatus {
				continue
			}
			if v, ok := b.voter(index); ok && v.Counts {
				support += v.Balance
			}
		}
	}
	return saturatingSub(support, r.adversarial(b, start, block.slot))
}

// oneConfirmed reports whether block i outweighs any that conflicts with it, whatever the votes still to come.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/fast-confirmation.md#is_one_confirmed
func (r *confirming) oneConfirmed(b *balances, i int) bool {
	block := &r.blocks[i]
	if b == nil || r.Optimistic(Node{Root: block.root, Status: Empty}) {
		return false
	}
	start := block.slot
	if epoch := r.epochOf(i); epoch > r.epochOf(block.parent) {
		start = transition.ComputeStartSlotAtEpoch(r.config, epoch)
	}
	most := r.weigh(b, r.blocks[block.parent].slot+1, r.slot).all + r.fractionOf(b.unslashed, r.config.ProposerScoreBoost)
	threshold := saturatingSub(most+2*r.adversarial(b, start, r.slot), r.emptySlotDiscount(b, i)) / 2
	return b.scores[i][Pending] > threshold
}

// chain returns the blocks after one up to block i, oldest first, or none if i does not descend from it. If after is -1,
// it starts with the child of the oldest block.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/fast-confirmation.md#get_ancestor_roots
func (r *confirming) chain(i, after int) []int {
	var blocks []int
	for ; i > max(after, 0) && r.blocks[i].parent >= 0; i = r.blocks[i].parent {
		blocks = append(blocks, i)
	}
	if i != max(after, 0) {
		return nil
	}
	slices.Reverse(blocks)
	return blocks
}

// chainSafe reports whether the confirmed chain, from the observed justified block on, still holds as an epoch starts.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/fast-confirmation.md#is_confirmed_chain_safe
func (r *confirming) chainSafe(confirmed int) bool {
	observed := r.CurrentObserved
	if r.checkpointBlock(confirmed, observed.Epoch) != observed.Root {
		return false
	}
	after := r.indices[observed.Root]
	if observed.Epoch+1 < r.epoch {
		// If the first block of the previous epoch holds, so do those before it.
		after, _ = r.ancestor(confirmed, Pending, transition.ComputeStartSlotAtEpoch(r.config, r.epoch-1))
		if r.epochOf(after)+1 == r.epoch {
			after = r.blocks[after].parent
		}
	}
	for _, i := range r.chain(confirmed, after) {
		if !r.oneConfirmed(r.source(r.PreviousObserved), i) {
			return false
		}
	}
	return true
}

func (r *confirming) target() izar.Checkpoint {
	return izar.Checkpoint{Epoch: r.epoch, Root: r.checkpointBlock(r.head, r.epoch)}
}

// targetScore returns the balance of those whose latest vote is for the current target.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-get_current_target_score
func (r *confirming) targetScore(b *balances) types.Gwei {
	target, score := r.target().Root, types.Gwei(0)
	agrees := make([]bool, len(r.blocks))
	for i := range agrees {
		agrees[i] = r.checkpointBlock(i, r.epoch) == target
	}
	for _, v := range b.voters {
		if !v.Counts || uint64(v.Index) >= uint64(len(r.messages)) {
			continue
		}
		if m := &r.messages[v.Index]; m.voted && !m.equivocating && m.block >= 0 && agrees[m.block] &&
			transition.ComputeEpochAtSlot(r.config, m.slot) == r.epoch {
			score += v.Balance
		}
	}
	return score
}

// honestSupport returns how much honest stake at least will have voted for the current target by the end of the epoch.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-compute_honest_ffg_support_for_current_target
func (r *confirming) honestSupport() types.Gwei {
	if r.honest == nil {
		b := r.headState()
		remaining := saturatingSub(b.active, r.weigh(b, r.epochStart, r.slot).all)
		honest := saturatingSub(r.targetScore(b), r.adversarial(b, r.epochStart, r.slot)) + remaining/100*(100-r.threshold())
		r.honest = &honest
	}
	return *r.honest
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-will_no_conflicting_checkpoint_be_justified
func (r *confirming) noConflictJustified() bool {
	return r.target() == r.unrealizedJustified || 3*r.honestSupport() > r.headState().active
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-will_current_target_be_justified
func (r *confirming) targetJustified() bool { return 3*r.honestSupport() >= 2*r.headState().active }

// recentSource reports whether votes for block i have a source that will not be filtered out in this epoch or the next.
func (r *confirming) recentSource(i int) bool { return r.votingSource(i).Epoch+2 >= r.epoch }

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/fast-confirmation.md#find_latest_confirmed_descendant
func (r *confirming) confirmedDescendant(confirmed int) int {
	atStart := r.slot == r.epochStart
	headJustifies := r.blocks[r.head].unrealized.Epoch+1 >= r.epoch
	previous, ok := r.indices[r.PreviousHead]
	if ok && r.epochOf(confirmed)+1 == r.epoch && r.recentSource(previous) && (atStart ||
		r.noConflictJustified() && (r.blocks[previous].unrealized.Epoch+1 >= r.epoch || headJustifies)) {
		for _, i := range r.chain(r.head, confirmed) {
			if r.epochOf(i) == r.epoch || !r.descends(previous, i) || !r.oneConfirmed(r.source(r.CurrentObserved), i) {
				break
			}
			confirmed = i
		}
	}
	if !atStart && !headJustifies {
		return confirmed
	}
	tentative := confirmed
	for _, i := range r.chain(r.head, confirmed) {
		// This holds only once, for the first block of the current epoch.
		if r.epochOf(i) > r.epochOf(tentative) && !r.targetJustified() {
			break
		}
		if !r.oneConfirmed(r.source(r.CurrentObserved), i) {
			break
		}
		tentative = i
	}
	if r.epochOf(tentative) == r.epoch || r.recentSource(tentative) && (atStart || r.noConflictJustified()) {
		return tentative
	}
	return confirmed
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/fast-confirmation.md#get_latest_confirmed
func (r *confirming) latestConfirmed() int {
	atStart := r.slot == r.epochStart
	confirmed, ok := r.indices[r.Confirmed]
	if !ok || r.epochOf(confirmed)+1 < r.epoch || !r.descends(r.head, confirmed) || atStart && !r.chainSafe(confirmed) {
		confirmed = r.indices[r.finalized.Root]
	}
	if observed, ok := r.indices[r.CurrentObserved.Root]; ok && atStart && r.epochOf(observed)+1 == r.epoch &&
		r.CurrentObserved == r.blocks[r.head].unrealized && r.blocks[confirmed].slot < r.blocks[observed].slot {
		confirmed = observed
	}
	if r.epochOf(confirmed)+1 >= r.epoch {
		return r.confirmedDescendant(confirmed)
	}
	return confirmed
}

func saturatingSub(a, b types.Gwei) types.Gwei { return a - min(a, b) }
