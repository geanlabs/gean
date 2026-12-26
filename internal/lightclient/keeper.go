package lightclient

import (
	"errors"
	"fmt"
	"maps"
	"sync"

	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/transition/rules"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// Keeper has the light client data of a chain. States are gone soon after their blocks, long before those are final. So
// what may have to be stored once a block is final is made when the block after it comes, whose import has the state.
// The rest is made when it is asked for.
type Keeper struct {
	config *types.Config
	store  *store.Store

	mu sync.Mutex
	// signed has the blocks after the finalized one.
	signed map[types.Root]*signature
	// lastFinalized is the finalized block that was found last. All blocks of an epoch have the same.
	lastFinalized Place
	// starts has the bootstraps of blocks from the finalized one on that a checkpoint may have.
	starts map[types.Root]*gloas.LightClientBootstrap
}

// signature is what is known of the update that a block has the signature for, if anybody signed.
type signature struct {
	facts
	rank Rank
	// top is the best rank of the updates for the same period up to this one in the block's chain.
	top Rank
	// parent is the block that was signed.
	parent types.Root
	// finalized is the last finalized block in the state of that, if finality is set.
	finalized types.Root
	// update is set if it was the best so far, or was asked for.
	update *gloas.LightClientUpdate
}

// A StateFunc returns the post state of a block.
type StateFunc func(types.Root) (*versioned.State, error)

// NewKeeper returns a keeper that has nothing but what is stored.
func NewKeeper(c *types.Config, st *store.Store) *Keeper {
	return &Keeper{config: c, store: st, signed: map[types.Root]*signature{}, starts: map[types.Root]*gloas.LightClientBootstrap{}}
}

// Add notes a stored block. It takes the post state of its parent.
func (k *Keeper) Add(r *rules.Rules, root types.Root, b *versioned.Block, parent *versioned.State) error {
	aggregate := SyncAggregate(b)
	if parent.Izar != nil {
		return nil
	}
	s := &signature{parent: b.Header().ParentRoot}
	s.attested, s.signedAt, s.participants, s.committee = parent.AsHeze().LatestBlockHeader.Slot, b.Slot(), participants(aggregate), true
	err := k.addStart(r, s, parent)
	// The first block of Izar has no signature, but may follow one that a checkpoint has.
	if aggregate == nil {
		return err
	}
	_, checkpoint := parent.Checkpoints()
	var problem error
	if s.finalized, s.facts.finalized, s.finality, problem = k.finalizedBlock(checkpoint.Root); problem != nil {
		return errors.Join(err, problem)
	}
	s.rank = s.rankFor(k.config)
	period := PeriodAt(k.config, s.attested)

	k.mu.Lock()
	if last := k.signed[s.parent]; last != nil && PeriodAt(k.config, last.attested) == period {
		s.top = last.top
	}
	best := s.counts(k.config) && s.rank.Better(s.top)
	if best {
		s.top = s.rank
	}
	k.signed[root] = s
	k.mu.Unlock()
	if best {
		_, problem = k.better(r, period, root, func(types.Root) (*versioned.State, error) { return parent, nil })
	}
	return errors.Join(err, problem)
}

// counts reports whether the update may be the best of its period: the committee of that has to have signed.
func (s *signature) counts(c *types.Config) bool {
	return s.participants > 0 && PeriodAt(c, s.attested) == PeriodAt(c, s.signedAt)
}

// addStart makes the bootstrap of the block that was signed, from its post state, if it is that of a checkpoint in this chain.
func (k *Keeper) addStart(r *rules.Rules, s *signature, parent *versioned.State) error {
	k.mu.Lock()
	known := k.starts[s.parent] != nil
	k.mu.Unlock()
	if known || !k.ofCheckpoint(s.attested, s.signedAt) {
		return nil
	}
	start, err := k.newBootstrap(r, s.parent, parent)
	if err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.starts[s.parent] = start
	return nil
}

// ofCheckpoint reports whether a block is the last one up to the start of an epoch, by the slot of the block after it.
func (k *Keeper) ofCheckpoint(slot, next types.Slot) bool {
	perEpoch := types.Slot(k.config.SlotsPerEpoch)
	start := (slot + perEpoch - 1) / perEpoch * perEpoch
	return start == slot || next > start
}

// finalizedBlock returns the finalized block of a state, and whether it is here. Before the first, that is the genesis
// block.
func (k *Keeper) finalizedBlock(root types.Root) (types.Root, types.Slot, bool, error) {
	if root == (types.Root{}) {
		oldest, err := k.store.Oldest()
		return oldest.Root, 0, oldest.Slot == 0, err
	}
	k.mu.Lock()
	last := k.lastFinalized
	k.mu.Unlock()
	if last.Root == root {
		return root, last.Slot, true, nil
	}
	block, err := k.store.EncodedBlock(root)
	if err != nil || block == nil {
		return root, 0, false, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.lastFinalized = Place{block.Slot, root}
	return root, block.Slot, true, nil
}

// Place is where a block is.
type Place struct {
	Slot types.Slot
	Root types.Root
}

// Settle stores the light client data of blocks that become final: a chain from the last finalized block to the new one.
func (k *Keeper) Settle(chain []Place) error {
	best, starts := map[uint64]*gloas.LightClientUpdate{}, map[types.Root]*gloas.LightClientBootstrap{}
	last := chain[len(chain)-1]
	var errs []error
	for period, root := range k.bestOf(chain[1:]) {
		k.mu.Lock()
		rank, update := k.signed[root].rank, k.signed[root].update
		k.mu.Unlock()
		// It was not made if a better one is stored.
		if update == nil {
			continue
		}
		stored, err := k.store.LightClientUpdate(period)
		if err != nil {
			errs = append(errs, err)
		} else if stored == nil || rank.Better(RankOf(k.config, stored)) {
			best[period] = update
		}
	}
	k.mu.Lock()
	for i, block := range chain {
		// Another chain may have more blocks before the start of the epoch.
		if start := k.starts[block.Root]; start != nil && (block == last || k.ofCheckpoint(block.Slot, chain[i+1].Slot)) {
			starts[block.Root] = start
		}
	}
	k.mu.Unlock()
	if len(best)+len(starts) > 0 {
		errs = append(errs, k.store.PutLightClientData(best, starts))
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	maps.DeleteFunc(k.signed, func(_ types.Root, s *signature) bool { return s.signedAt <= last.Slot })
	maps.DeleteFunc(k.starts, func(_ types.Root, b *gloas.LightClientBootstrap) bool { return b.Header.Beacon.Slot <= last.Slot })
	return errors.Join(errs...)
}

// bestOf returns the block of a chain with the best update for each period.
func (k *Keeper) bestOf(chain []Place) map[uint64]types.Root {
	k.mu.Lock()
	defer k.mu.Unlock()
	best := map[uint64]types.Root{}
	for _, block := range chain {
		s := k.signed[block.Root]
		if s == nil || !s.counts(k.config) {
			continue
		}
		period := PeriodAt(k.config, s.attested)
		if last, ok := best[period]; !ok || s.rank.Better(k.signed[last].rank) {
			best[period] = block.Root
		}
	}
	return best
}

// better returns the update that a block has the signature for, or nil if that stored for the period is as good.
func (k *Keeper) better(r *rules.Rules, period uint64, root types.Root, state StateFunc) (*gloas.LightClientUpdate, error) {
	stored, err := k.store.LightClientUpdate(period)
	if err != nil {
		return nil, err
	}
	k.mu.Lock()
	s := k.signed[root]
	k.mu.Unlock()
	if s == nil || stored != nil && !s.rank.Better(RankOf(k.config, stored)) {
		return nil, nil
	}
	return k.updateOf(r, root, state)
}

// updateOf returns the update that a block has the signature for, or nil if it has been finalized since.
func (k *Keeper) updateOf(r *rules.Rules, root types.Root, state StateFunc) (*gloas.LightClientUpdate, error) {
	k.mu.Lock()
	s := k.signed[root]
	var known *gloas.LightClientUpdate
	if s != nil {
		known = s.update
	}
	k.mu.Unlock()
	if s == nil || known != nil {
		return known, nil
	}
	attestedState, err := state(s.parent)
	if err != nil {
		return nil, err
	}
	b, attested, err := k.pair(root, s.parent)
	if err != nil {
		return nil, err
	}
	var finalized *versioned.Block
	if s.finality {
		if finalized, err = k.block(s.finalized); err != nil {
			return nil, err
		}
	}
	u, err := NewUpdate(k.config, r, b, attested, attestedState, finalized)
	if err != nil {
		return nil, fmt.Errorf("light client update of slot %d: %w", s.signedAt, err)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	s.update = u
	return u, nil
}

func (k *Keeper) block(root types.Root) (*versioned.Block, error) {
	b, err := k.store.Block(root)
	if err == nil && b == nil {
		err = fmt.Errorf("block %x is not stored", root)
	}
	return b, err
}

func (k *Keeper) pair(root, parent types.Root) (b, attested *versioned.Block, err error) {
	if b, err = k.block(root); err != nil {
		return nil, nil, err
	}
	attested, err = k.block(parent)
	return b, attested, err
}

func (k *Keeper) newBootstrap(r *rules.Rules, root types.Root, s *versioned.State) (*gloas.LightClientBootstrap, error) {
	b, err := k.block(root)
	if err != nil {
		return nil, err
	}
	start, err := NewBootstrap(k.config, r, s, b)
	if err != nil {
		return nil, fmt.Errorf("light client bootstrap of slot %d: %w", b.Slot(), err)
	}
	return start, nil
}

// Bootstrap returns the bootstrap of a block, or nil if it is of Izar or unknown.
func (k *Keeper) Bootstrap(r *rules.Rules, root types.Root, state StateFunc) (*gloas.LightClientBootstrap, error) {
	block, err := k.store.EncodedBlock(root)
	if err != nil || block == nil || k.config.ForkAt(types.Epoch(uint64(block.Slot)/k.config.SlotsPerEpoch)) >= types.Izar {
		return nil, err
	}
	if stored, err := k.store.LightClientBootstrap(block.Slot, root); err != nil || stored != nil {
		return stored, err
	}
	k.mu.Lock()
	start := k.starts[root]
	k.mu.Unlock()
	if start != nil {
		return start, nil
	}
	s, err := state(root)
	if err != nil {
		return nil, err
	}
	return k.newBootstrap(r, root, s)
}

// Best returns the best update of a period, or nil if there is none. The chain has the blocks of the head's chain after
// the finalized one.
func (k *Keeper) Best(r *rules.Rules, period uint64, chain []Place, state StateFunc) (*gloas.LightClientUpdate, error) {
	if root, ok := k.bestOf(chain)[period]; ok {
		if update, err := k.better(r, period, root, state); err != nil || update != nil {
			return update, err
		}
	}
	return k.store.LightClientUpdate(period)
}

// latest returns the last block of a chain with a signature that ok holds for.
func (k *Keeper) latest(chain []Place, ok func(*signature) bool) (root types.Root, s *signature) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for i := len(chain) - 1; i >= 0; i-- {
		if s := k.signed[chain[i].Root]; s != nil && s.participants > 0 && ok(s) {
			return chain[i].Root, s
		}
	}
	return types.Root{}, nil
}

// Finality returns the last update of a chain that has a finalized header, or nil if there is none.
func (k *Keeper) Finality(r *rules.Rules, chain []Place, state StateFunc) (*gloas.LightClientFinalityUpdate, error) {
	root, s := k.latest(chain, func(s *signature) bool { return s.finality })
	if s == nil {
		return nil, nil
	}
	u, err := k.updateOf(r, root, state)
	if err != nil || u == nil {
		return nil, err
	}
	return FinalityOf(u), nil
}

// Optimistic returns the last update of a chain, or nil if there is none.
func (k *Keeper) Optimistic(chain []Place) (*gloas.LightClientOptimisticUpdate, error) {
	root, s := k.latest(chain, func(*signature) bool { return true })
	if s == nil {
		return nil, nil
	}
	b, attested, err := k.pair(root, s.parent)
	if err != nil {
		return nil, err
	}
	return NewOptimisticUpdate(k.config, b, attested)
}
