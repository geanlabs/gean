package chain

import (
	"cmp"
	"context"
	"errors"
	"math/bits"
	"slices"

	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/transition/heze"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	hezetypes "github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// fits reports of votes whether they are of the committees that a block's chain has. Another chain's committees may have the
// voters in other places, which would make the bits of an aggregate those of validators that did not vote.
func (c *Chain) fits(block types.Root) func(*izar.AttestationData) bool {
	return func(data *izar.AttestationData) bool {
		return c.Importer.SameCommittees(block, data.BeaconBlockRoot, data.Target.Epoch)
	}
}

// Pool returns the operations that wait for a block on the head, those from before Izar and those from then on. The payload votes
// are of all slots.
func (c *Chain) Pool(ctx context.Context) (bls *heze.Operations, pq *transition.Operations, err error) {
	err = c.Do(ctx, func(*validate.Checker) {
		fits := c.fits(c.Importer.ForkChoice().Head().Root)
		bls, pq = c.blsPool.Operations(0, fits), c.pool.Operations(fits)
		bls.PayloadVotes = c.blsPool.PayloadVotes()
	})
	return bls, pq, err
}

// Aggregates returns the aggregates of the votes from before Izar that wait for a block and that wanted holds for: one of
// the single votes of each committee, and those that came as such and differ from these.
func (c *Chain) Aggregates(ctx context.Context, wanted func(types.Slot, types.CommitteeIndex) bool) ([]*hezetypes.Attestation, error) {
	operations, _, err := c.Pool(ctx)
	if err != nil {
		return nil, err
	}
	type key struct {
		data  izar.AttestationData
		index types.CommitteeIndex
	}
	votes := map[key][]*hezetypes.SingleAttestation{}
	for _, vote := range operations.Votes {
		if wanted(vote.Data.Slot, vote.CommitteeIndex) {
			k := key{vote.Data, vote.CommitteeIndex}
			votes[k] = append(votes[k], vote)
		}
	}
	var all []*hezetypes.Attestation
	made := map[key]string{}
	states := map[types.Epoch]*versioned.State{}
	for k, of := range votes {
		epoch := k.data.Target.Epoch
		if _, ok := states[epoch]; !ok {
			_, s, err := c.DutyState(ctx, epoch)
			if err != nil && !errors.Is(err, ErrNoDuty) {
				return nil, err
			}
			states[epoch] = s
		}
		// No block can have votes whose committees the head's chain no longer has.
		if states[epoch] == nil {
			continue
		}
		committees, err := c.Importer.Rules().Committees(states[epoch], k.data.Slot)
		if err != nil {
			return nil, err
		}
		aggregate, err := heze.Aggregate(c.Config, &k.data, committees, k.index, of)
		if err != nil {
			return nil, err
		}
		if aggregate != nil {
			made[k] = string(aggregate.AggregationBits)
			all = append(all, aggregate)
		}
	}
	for _, aggregate := range operations.Aggregates {
		k := key{aggregate.Data, committeeOf(aggregate)}
		if wanted(k.data.Slot, k.index) && made[k] != string(aggregate.AggregationBits) {
			all = append(all, aggregate)
		}
	}
	slices.SortStableFunc(all, func(a, b *hezetypes.Attestation) int {
		return cmp.Or(cmp.Compare(a.Data.Slot, b.Data.Slot), cmp.Compare(committeeOf(a), committeeOf(b)))
	})
	return all, nil
}

// Preferences returns those known of the proposers of this slot and later ones, by slot.
func (c *Chain) Preferences(ctx context.Context) (all []*versioned.Preferences, err error) {
	err = c.Do(ctx, func(checker *validate.Checker) { all = checker.KnownPreferences(c.CurrentSlot()) })
	slices.SortFunc(all, func(a, b *versioned.Preferences) int {
		x, y := a.Message(), b.Message()
		return cmp.Or(cmp.Compare(x.ProposalSlot, y.ProposalSlot), slices.Compare(x.DependentRoot[:], y.DependentRoot[:]))
	})
	return all, err
}

// committeeOf returns the committee that an aggregate from gossip is of, which has to be one.
func committeeOf(aggregate *hezetypes.Attestation) types.CommitteeIndex {
	for i, b := range aggregate.CommitteeBits {
		if b != 0 {
			return types.CommitteeIndex(8*i + bits.TrailingZeros8(b)) //nolint:gosec // It is an index.
		}
	}
	return 0
}
