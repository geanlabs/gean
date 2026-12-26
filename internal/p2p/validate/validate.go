// Package validate decides which gossip messages gean passes on: the validate_*_gossip functions of
// the p2p specification.
//
// Each topic has a method that makes the cheap checks, on the goroutine that owns the chain, and
// returns the expensive ones for another goroutine to make.
package validate

import (
	"errors"
	"fmt"
	"maps"

	"github.com/geanlabs/gean/internal/forkchoice"
	"github.com/geanlabs/gean/internal/importer"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/transition/rules"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// Pending is a message that passed the cheap checks.
type Pending struct {
	// Verify makes the checks that are left: signatures, proofs and hashes. It reads nothing that
	// changes, so any goroutine may call it. A message it fails is rejected.
	Verify func() error
	// Accept records a message that passed Verify, on the goroutine that owns the chain. It returns an
	// error, for which the message is ignored, if another took its place meanwhile.
	Accept func() error
}

// rejection is the error of a message that no honest peer passes on. Any other error is of one that is
// only to be ignored.
type rejection struct{ error }

func (r rejection) Unwrap() error { return r.error }

func reject(format string, args ...any) error { return rejection{fmt.Errorf(format, args...)} }

// Rejected reports whether an error from this package is the fault of the peer that sent the message.
func Rejected(err error) bool {
	var r rejection
	return errors.As(err, &r)
}

// Missing is the error of a message that names a block, or the payload of one, that is not here yet. The
// message may pass once it is.
type Missing struct {
	Block   types.Root
	Payload bool
}

func (m *Missing) Error() string {
	if m.Payload {
		return fmt.Sprintf("payload of block %x is not verified", m.Block)
	}
	return fmt.Sprintf("block %x is not known", m.Block)
}

// ErrSeen is of a message after the first of its kind, which may be the same one or conflict with it.
var ErrSeen = errors.New("not the first of its kind")

type (
	proposal struct {
		slot     types.Slot
		proposer types.ValidatorIndex
	}
	epochVote struct {
		epoch types.Epoch
		voter types.ValidatorIndex
	}
	slotVote struct {
		slot  types.Slot
		voter types.ValidatorIndex
	}
	blockColumn struct {
		block  types.Root
		column types.ColumnIndex
	}
	bidParent struct {
		slot  types.Slot
		hash  types.Hash32
		block types.Root
	}
	builderBids struct {
		bidParent
		builder types.BuilderIndex
	}
	knownPayload struct {
		slot     types.Slot
		gasLimit uint64
	}
	slotCommittees struct {
		state   *versioned.State
		slot    types.Slot
		members [][]types.ValidatorIndex
	}
	preferencesKey struct {
		slot      types.Slot
		dependent types.Root
	}
)

// Checker checks gossip against the chain, and remembers what it accepted. It is not safe for
// concurrent use.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/p2p-interface.md#modified-seen
type Checker struct {
	config *types.Config
	chain  *importer.Importer
	rules  *rules.Rules
	verify rules.Verifiers
	// committees is of the last attestation.
	committees slotCommittees

	blocks              map[proposal]types.Root
	envelopes           map[types.Root]bool
	payloads            map[types.Hash32]knownPayload
	columns             map[blockColumn]bool
	proposalColumns     map[proposalColumn]bool
	attestations        map[epochVote]bool
	payloadAttestations map[slotVote]bool
	bidCounts           map[builderBids]uint64
	bestBids            map[bidParent]types.Gwei
	preferences         map[preferencesKey]*versioned.Preferences
	slashedProposers    map[types.ValidatorIndex]bool
	slashedAttesters    map[types.ValidatorIndex]bool

	// The rest is only of the forks before Izar.

	aggregators             map[epochVote]bool
	aggregates              map[committeeVote]seenBits
	exits                   map[types.ValidatorIndex]bool
	credentialChanges       map[types.ValidatorIndex]bool
	syncMessages            map[syncVote]bool
	contributionAggregators map[syncVote]bool
	contributions           map[syncPart]seenBits
}

// New returns a checker that has seen nothing.
func New(c *types.Config, chain *importer.Importer, verify rules.Verifiers) *Checker {
	return &Checker{
		config:              c,
		chain:               chain,
		rules:               chain.Rules(),
		verify:              verify,
		blocks:              map[proposal]types.Root{},
		envelopes:           map[types.Root]bool{},
		payloads:            map[types.Hash32]knownPayload{},
		columns:             map[blockColumn]bool{},
		proposalColumns:     map[proposalColumn]bool{},
		attestations:        map[epochVote]bool{},
		payloadAttestations: map[slotVote]bool{},
		bidCounts:           map[builderBids]uint64{},
		bestBids:            map[bidParent]types.Gwei{},
		preferences:         map[preferencesKey]*versioned.Preferences{},
		slashedProposers:    map[types.ValidatorIndex]bool{},
		slashedAttesters:    map[types.ValidatorIndex]bool{},

		aggregators:             map[epochVote]bool{},
		aggregates:              map[committeeVote]seenBits{},
		exits:                   map[types.ValidatorIndex]bool{},
		credentialChanges:       map[types.ValidatorIndex]bool{},
		syncMessages:            map[syncVote]bool{},
		contributionAggregators: map[syncVote]bool{},
		contributions:           map[syncPart]seenBits{},
	}
}

// Prune forgets messages that the checks now ignore for their age. It is called once a slot.
func (c *Checker) Prune() {
	store := c.chain.ForkChoice()
	slot := store.CurrentSlot()
	finalized := transition.ComputeStartSlotAtEpoch(c.config, store.Finalized().Epoch)
	epoch := transition.ComputeEpochAtSlot(c.config, slot)
	// The clock disparity lets a message in for one slot or epoch more than its rule names.
	old := func(s types.Slot) bool { return s+2 < slot }
	maps.DeleteFunc(c.blocks, func(k proposal, _ types.Root) bool { return k.slot <= finalized })
	maps.DeleteFunc(c.envelopes, func(root types.Root, _ bool) bool { return !store.Contains(root) })
	// The next bid may still build on the finalized block's payload, however old that is.
	last, _ := store.ExecutionHash(forkchoice.Node{Root: store.Finalized().Root, Status: forkchoice.Empty})
	maps.DeleteFunc(c.payloads, func(hash types.Hash32, p knownPayload) bool { return p.slot < finalized && hash != last })
	maps.DeleteFunc(c.columns, func(k blockColumn, _ bool) bool { return !store.Contains(k.block) })
	maps.DeleteFunc(c.proposalColumns, func(k proposalColumn, _ bool) bool { return k.slot <= finalized })
	maps.DeleteFunc(c.attestations, func(k epochVote, _ bool) bool { return k.epoch+2 < epoch })
	maps.DeleteFunc(c.payloadAttestations, func(k slotVote, _ bool) bool { return old(k.slot) })
	maps.DeleteFunc(c.bidCounts, func(k builderBids, _ uint64) bool { return old(k.slot) })
	maps.DeleteFunc(c.bestBids, func(k bidParent, _ types.Gwei) bool { return old(k.slot) })
	maps.DeleteFunc(c.preferences, func(k preferencesKey, _ *versioned.Preferences) bool { return old(k.slot) })
	maps.DeleteFunc(c.aggregators, func(k epochVote, _ bool) bool { return k.epoch+2 < epoch })
	maps.DeleteFunc(c.aggregates, func(k committeeVote, _ seenBits) bool { return k.data.Target.Epoch+2 < epoch })
	maps.DeleteFunc(c.syncMessages, func(k syncVote, _ bool) bool { return old(k.slot) })
	maps.DeleteFunc(c.contributionAggregators, func(k syncVote, _ bool) bool { return old(k.slot) })
	maps.DeleteFunc(c.contributions, func(k syncPart, _ seenBits) bool { return old(k.slot) })
}

// mark records key in a set of what was seen, unless it is there.
func mark[K comparable](seen map[K]bool, key K) error {
	if seen[key] {
		return ErrSeen
	}
	seen[key] = true
	return nil
}

// hasStarted reports whether slot is no future slot at a Unix time in milliseconds. This and the
// functions below allow for the clocks of two nodes to differ.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/p2p-interface.md#is_future_slot
func (c *Checker) hasStarted(slot types.Slot, nowMs uint64) bool {
	now, genesis := nowMs+c.config.MaximumGossipClockDisparity, c.chain.ForkChoice().SlotStartMs(0)
	// Comparing slots, not times, keeps a slot from the network from overflowing.
	return now >= genesis && uint64(slot) <= (now-genesis)/c.config.SlotDurationMs
}

// epochStarted is hasStarted for the start of an epoch.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/p2p-interface.md#is_future_epoch
func (c *Checker) epochStarted(epoch types.Epoch, nowMs uint64) bool {
	now, genesis := nowMs+c.config.MaximumGossipClockDisparity, c.chain.ForkChoice().SlotStartMs(0)
	return now >= genesis && uint64(epoch) <= (now-genesis)/c.config.SlotDurationMs/c.config.SlotsPerEpoch
}

// within reports whether the time is in one of count slots from first on.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/p2p-interface.md#is_within_slot_range
func (c *Checker) within(first types.Slot, count, nowMs uint64) bool {
	if !c.hasStarted(first, nowMs) {
		return false
	}
	end := c.chain.ForkChoice().SlotStartMs(first + types.Slot(count))
	return nowMs <= end+c.config.MaximumGossipClockDisparity
}

// block returns the post state of a block that a message names.
func (c *Checker) block(root types.Root) (*versioned.State, error) {
	if err := c.checkBlock(root); err != nil {
		return nil, err
	}
	return c.chain.RecentState(root), nil
}

// checkBlock checks a block that a message names.
func (c *Checker) checkBlock(root types.Root) error {
	if c.chain.Invalid(root) {
		if c.chain.PayloadJudged(root) {
			// A peer that did not ask its execution client yet may pass on what builds on it.
			return fmt.Errorf("block %x, or its payload, is invalid", root)
		}
		return reject("block %x is invalid", root)
	}
	switch {
	case c.chain.HasRecentState(root):
		return nil
	case c.chain.ForkChoice().Contains(root):
		// Anyone can name an old block, so its state is not rebuilt for that.
		return fmt.Errorf("block %x is too old", root)
	}
	return &Missing{Block: root}
}

// head returns the post state of the head, for a message of Izar or one from before. The other has other keys, and is
// not checked for the short time that it still comes after the fork.
func (c *Checker) head(ofIzar bool) (*versioned.State, error) {
	s, err := c.chain.State(c.chain.ForkChoice().Head().Root)
	if err == nil && (s.Izar != nil) != ofIzar {
		return nil, fmt.Errorf("the head is of %s", s.Fork())
	}
	return s, err
}

// onFinalized reports whether a block descends from the finalized one.
func (c *Checker) onFinalized(root types.Root) bool {
	finalized := c.chain.ForkChoice().Finalized()
	at, err := c.chain.ForkChoice().CheckpointRoot(root, finalized.Epoch)
	return err == nil && at == finalized.Root
}
