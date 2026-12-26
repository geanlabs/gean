package duties

import (
	"context"
	"slices"
	"time"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/lean/types"
)

const (
	// headStart is how long before interval 2 proofs may be started on, if most votes are there. It is less
	// than the shortest interval.
	headStart = 600 * time.Millisecond
	// peek is how often to look if they are.
	peek = 25 * time.Millisecond
	// maxJobs is how many proofs to make in a slot. Few get done in an interval.
	maxJobs = 2
)

// proveSlots makes proofs at each slot that it is given.
func (d *Duties) proveSlots(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case slot := <-d.prove:
			d.proveVotes(ctx, slot)
		}
	}
}

// proveVotes makes proofs of the votes that are there at interval 2 of a slot, or somewhat earlier.
func (d *Duties) proveVotes(ctx context.Context, slot types.Slot) {
	due := clock.FromUnixMilli(d.Slots.StartOf(uint64(slot)*types.IntervalsPerSlot + proveInterval))
	next := clock.FromUnixMilli(d.Slots.StartOf(uint64(slot)*types.IntervalsPerSlot + proveInterval + 1))
	if !d.sleepUntil(ctx, due.Add(-headStart)) {
		return
	}
	expected := d.expectedVotes()
	for d.Clock.Now().Before(due) && (expected == 0 || 3*d.Chain.Signers(slot) < 2*expected) {
		if !d.sleepUntil(ctx, d.Clock.Now().Add(min(peek, due.Sub(d.Clock.Now())))) {
			return
		}
	}
	if !d.holdProver(ctx) {
		return
	}
	defer func() { <-d.prover }()
	// If it was the node's own block that took long, these votes are late.
	started := d.Clock.Now()
	if !started.Before(next) {
		return
	}
	end := started.Add(next.Sub(due))
	// The prover needs all of the machine, as does the block of the next slot.
	limit := maxJobs
	if d.mayAct() && d.proposes(slot+1) {
		limit = 1
	}
	d.report(proving, votersOf(d.Chain.Fresh(), nil))
	jobs, err := d.Chain.Jobs(slot, limit, d.Committees)
	if err != nil {
		logger.Error(logger.Validator, "find what to prove at slot %d: %v", slot, err)
		return
	}
	for _, job := range jobs {
		// A proof that is under way is finished, but none is started late.
		if ctx.Err() != nil || !d.Clock.Now().Before(end) {
			return
		}
		start := time.Now()
		proof, err := job.Run()
		if err != nil {
			logger.Error(logger.Validator, "prove votes of slot %d: %v", job.Data.Slot, err)
			continue
		}
		took := time.Since(start)
		d.metrics.proveTime.Observe(took.Seconds())
		if !d.sleepUntil(ctx, due) {
			return
		}
		if err := d.Chain.AddOwnProof(proof); err != nil {
			logger.Error(logger.Validator, "take the proof of votes of slot %d: %v", job.Data.Slot, err)
			continue
		}
		if err := d.Publisher.PublishProof(ctx, proof); err != nil {
			if ctx.Err() == nil {
				logger.Error(logger.Validator, "publish the proof of votes of slot %d: %v", job.Data.Slot, err)
			}
			continue
		}
		logger.Info(logger.Validator, "proved %d votes of slot %d from %d signatures and %d proofs in %s",
			len(job.Voters.Indices()), job.Data.Slot, len(job.Signatures), len(job.Proofs), took.Round(time.Millisecond))
	}
}

// expectedVotes returns how many validators there are on the node's subnets.
func (d *Duties) expectedVotes() int {
	count := 0
	for i := range d.Validators {
		if slices.Contains(d.Subnets, uint64(i)%d.Committees.Count) { //nolint:gosec // a count is not negative
			count++
		}
	}
	return count
}
