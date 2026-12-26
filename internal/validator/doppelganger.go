package validator

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"

	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/types"
)

// ErrDoppelganger is of a validator that another client runs too.
var ErrDoppelganger = errors.New("another client runs these validators, which would have them slashed and their signatures forged: " +
	"stop it before this one is started again")

// watch is of a validator that signs nothing yet, as another client may run it. Every signature uses a leaf of
// its key, which the other client may use too, so it is not only votes and blocks that are held back.
type watch struct {
	// from is the first epoch in which a message of the validator is not one that this client sent before a restart.
	from types.Epoch
	// whole is the first epoch from which on the node was asked in every slot, and answered.
	whole types.Epoch
	// busy has the epochs in which the validator had to vote. Most do not vote in every epoch, and the silence of one
	// that had nothing to say tells nothing. Nor do other duties: there may have been no payload to vote on.
	busy map[types.Epoch]bool
}

// watchNew holds back a validator that was found in an epoch. In the first epoch of a chain it does not, as a chain
// whose validators all wait does not start.
func (c *client) watchNew(validator types.ValidatorIndex, epoch types.Epoch) {
	if c.Doppelganger && epoch > 0 {
		c.watched[validator] = &watch{from: epoch + 1, whole: epoch + 1, busy: map[types.Epoch]bool{}}
	}
}

// withoutWatched returns the duties of the validators that may sign.
func (c *client) withoutWatched(d *epochDuties) *epochDuties {
	if d == nil || len(c.watched) == 0 {
		return d
	}
	free := &epochDuties{
		proposers: maps.Clone(d.proposers), attesters: map[types.Slot][]duty{}, dependentRoot: d.dependentRoot,
	}
	if d.payload != nil {
		free.payload = map[types.Slot][]types.ValidatorIndex{}
	}
	maps.DeleteFunc(free.proposers, func(_ types.Slot, v types.ValidatorIndex) bool { return c.watched[v] != nil })
	for slot, list := range d.attesters {
		if list = slices.DeleteFunc(slices.Clone(list), func(d duty) bool { return c.watched[d.Validator] != nil }); len(list) > 0 {
			free.attesters[slot] = list
		}
	}
	for slot, list := range d.payload {
		if list = slices.DeleteFunc(slices.Clone(list), func(v types.ValidatorIndex) bool { return c.watched[v] != nil }); len(list) > 0 {
			free.payload[slot] = list
		}
	}
	free.sync = slices.DeleteFunc(slices.Clone(d.sync), func(d syncDuty) bool { return c.watched[d.Validator] != nil })
	return free
}

// votes reports whether a validator has to vote.
func (d *epochDuties) votes(validator types.ValidatorIndex) bool {
	for _, list := range d.attesters {
		if slices.ContainsFunc(list, func(d duty) bool { return d.Validator == validator }) {
			return true
		}
	}
	return false
}

// watchOthers looks for the watched validators in every slot until ctx is done, or until it sees one.
func (c *client) watchOthers(ctx context.Context) error {
	// The messages of the slot are out by then.
	const late = 9000
	for slot := c.currentSlot(); c.sleepUntil(ctx, c.dueAt(slot, late)); slot = max(slot, c.currentSlot()) + 1 {
		limited, cancel := c.until(ctx, c.startOf(slot+1))
		err := c.lookForOthers(limited, slot)
		cancel()
		if errors.Is(err, ErrDoppelganger) {
			return err
		}
		if err != nil && ctx.Err() == nil {
			logger.Warn(logger.Validator, "slot %d: look for other clients with these validators, which sign nothing until that is done: %v", slot, err)
		}
	}
	return nil
}

// lookForOthers asks the node whether it saw the watched validators. One may sign after an epoch in which it had to
// vote and was not seen. That is decided at the end of the next epoch, as a vote may come late or only in a block.
func (c *client) lookForOthers(ctx context.Context, slot types.Slot) error {
	epoch := c.epoch(slot)
	// Nobody watched in the slots that were passed over, as the machine was suspended or too busy.
	skipped := slot > c.looked+1
	c.looked = slot
	var asked, askedBefore []string
	c.mu.Lock()
	for validator, w := range c.watched {
		if skipped {
			w.whole = max(w.whole, epoch+1)
		}
		if w.from > epoch {
			continue
		}
		text := strconv.FormatUint(uint64(validator), 10)
		asked = append(asked, text)
		if w.from < epoch {
			askedBefore = append(askedBefore, text)
		}
		if d := c.known[epoch]; d != nil && d.votes(validator) {
			w.busy[epoch] = true
		}
	}
	c.mu.Unlock()
	if len(asked) == 0 {
		return nil
	}
	var all sync.Mutex
	var seen []types.ValidatorIndex
	// unknown is the last epoch in which a node's silence tells nothing, if it has an error.
	unknown := map[*beaconNode]types.Epoch{}
	results, err := c.nodes.everywhere(ctx, func(ctx context.Context, n *beaconNode) error {
		live, err := n.live(ctx, epoch, asked)
		last := epoch
		if err == nil {
			err = n.connected(ctx, types.Slot(c.config.SlotsPerEpoch))
		}
		if len(askedBefore) > 0 {
			before, errBefore := n.live(ctx, epoch-1, askedBefore)
			live = append(live, before...)
			if err == nil && errBefore != nil {
				err, last = errBefore, epoch-1
			}
		}
		all.Lock()
		defer all.Unlock()
		seen = append(seen, live...)
		unknown[n] = last
		return err
	})
	if len(seen) > 0 {
		slices.Sort(seen)
		return fmt.Errorf("validators %d: %w", slices.Compact(seen), ErrDoppelganger)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.witness == nil {
		c.witness = c.nodes.list[0]
	}
	if known, asked := results[c.witness]; asked && known == nil {
		err = nil
	} else {
		// A node that cannot answer may not have seen what there was either.
		silent, answered := unknown[c.witness]
		if !answered {
			silent = epoch
		}
		for _, n := range c.nodes.list {
			if known, asked := results[n]; asked && known == nil {
				// This one may not have run for as long, so its silence counts from the next epoch on.
				logger.Warn(logger.Validator, "beacon node %s now tells of other clients with these validators, which takes a whole epoch again", n.name)
				c.witness, silent, err = n, epoch, nil
				break
			}
		}
		for _, w := range c.watched {
			w.whole = max(w.whole, silent+1)
		}
	}
	if err != nil {
		return err
	}
	if c.epoch(slot+1) == epoch {
		return nil
	}
	maps.DeleteFunc(c.watched, func(validator types.ValidatorIndex, w *watch) bool {
		alone := w.whole < epoch && w.busy[epoch-1]
		if alone {
			logger.Info(logger.Validator, "validator %d signs from now on, as no other client was seen with it", validator)
		}
		delete(w.busy, epoch-1)
		return alone
	})
	return nil
}
