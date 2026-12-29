package replay

import (
	"errors"
	"fmt"
	"time"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/transition/rules"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// replay imports blocks into a chain, as a node does that is given each as its slot starts.
type replay struct {
	config *types.Config
	rules  *rules.Rules
	store  *store.Store
	// state is that of the last block until the chain starts.
	state *versioned.State
	chain *importer.Importer
	last  *versioned.Block
	root  types.Root
	// took has how long each import was, by slot.
	took map[types.Slot]time.Duration
	// prepared has how long it took to prepare each epoch that has a block. A node does so before the epoch starts.
	prepared []time.Duration
}

// start gets to a block that a node can start from, which is one of an epoch's first slot, and opens the chain there.
func (r *replay) start(block *versioned.Block) (err error) {
	if r.state.Slot() < block.Slot() {
		if r.state, err = r.rules.Apply(r.state, block, rules.Trusting); err != nil {
			return fmt.Errorf("block of slot %d: %w", block.Slot(), err)
		}
	}
	if uint64(block.Slot())%r.config.SlotsPerEpoch != 0 {
		return nil
	}
	// This compares the root of the state with that in the block.
	r.chain, err = importer.New(r.config, r.store, block, r.state, xmss.Verify)
	r.state = nil
	return errors.Join(err, r.is(block))
}

func (r *replay) is(block *versioned.Block) (err error) {
	r.last = block
	r.root, err = r.config.SSZ().HashTreeRoot(block.Message())
	return err
}

// add imports a block on the last one.
func (r *replay) add(block *versioned.Block) error {
	fc := r.chain.ForkChoice()
	// The files have no payloads of Gloas. If a block is on that of its parent, it was there and valid.
	own, _ := r.last.ExecutionHashes()
	if _, parent := block.ExecutionHashes(); r.last.Bid() != nil && parent == own {
		if err := fc.OnPayload(r.root, true); err != nil {
			return err
		}
	}
	s := r.chain.RecentState(r.root)
	if s == nil {
		return fmt.Errorf("the state of slot %d is not in memory", r.last.Slot())
	}
	if err := r.chain.OnTick(s.GenesisTime()*1000 + uint64(block.Slot())*r.config.SlotDurationMs); err != nil {
		return err
	}
	if epoch := uint64(block.Slot()) / r.config.SlotsPerEpoch; epoch > uint64(r.last.Slot())/r.config.SlotsPerEpoch {
		if err := r.prepare(types.Epoch(epoch)); err != nil {
			return fmt.Errorf("prepare epoch %d: %w", epoch, err)
		}
	}
	start := time.Now()
	if err := r.chain.OnBlock(block); err != nil {
		return fmt.Errorf("block of slot %d: %w", block.Slot(), err)
	}
	r.took[block.Slot()] = time.Since(start)
	return r.is(block)
}

func (r *replay) prepare(epoch types.Epoch) error {
	start := time.Now()
	prepare, err := r.chain.PrepareEpoch(r.root, epoch)
	if err != nil || prepare == nil {
		return err
	}
	err = prepare()
	r.prepared = append(r.prepared, time.Since(start))
	return err
}

// run imports up to count blocks of the files, or all if that is 0. The first file is there for its state, and each of the
// others goes on where the one before it ends.
func (r *replay) run(paths []string, count int, progress func()) error {
	for i, path := range paths {
		e, err := openEra(r.config, path)
		if err != nil {
			return err
		}
		defer func() { _ = e.file.Close() }()
		if i == 0 {
			if r.state, err = e.readState(); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			continue
		}
		for slot := range e.blocks.at {
			block, err := e.readBlock(slot)
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			if block == nil {
				continue
			}
			if r.chain == nil {
				err = r.start(block)
			} else {
				err = r.add(block)
			}
			if err != nil {
				return err
			}
			progress()
			if count > 0 && len(r.took) == count {
				return nil
			}
		}
	}
	return nil
}

func newReplay(c *types.Config, st *store.Store) *replay {
	return &replay{config: c, rules: rules.New(c), store: st, took: map[types.Slot]time.Duration{}}
}
