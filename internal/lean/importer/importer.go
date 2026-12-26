// Package importer gives the chain what comes from peers. A block or vote that needs a block which is not
// here waits for it.
package importer

import (
	"errors"
	"slices"
	"sync"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/lean/chain"
	"github.com/geanlabs/gean/internal/lean/types"
)

const (
	// maxBlocks and maxProofs are how many of them wait. Each takes up to half a megabyte.
	maxBlocks = 64
	maxProofs = 64
	// maxVotes is how many votes wait: two slots of as many validators as there may be.
	maxVotes = 2 * types.ValidatorRegistryLimit
)

// Importer is safe for concurrent use.
type Importer struct {
	chain *chain.Chain
	keep  func(types.ValidatorIndex) bool
	want  func(from peer.ID, root types.Root)

	mu                    sync.Mutex
	blocks, proofs, votes queue
}

// New returns an importer to c. keep says of which validators to keep the votes' signatures, to make
// proofs of. want is told of a block that something from a peer needs, each time.
func New(c *chain.Chain, keep func(types.ValidatorIndex) bool, want func(from peer.ID, root types.Root)) *Importer {
	return &Importer{
		chain: c, keep: keep, want: want,
		// The next block to add is the oldest, but old votes hardly matter.
		blocks: queue{max: maxBlocks, keepOld: true}, proofs: queue{max: maxProofs}, votes: queue{max: maxVotes},
	}
}

// Block takes a block. The error is a chain.Missing if it has to wait for its parent, which may be over by
// the time that Block returns.
func (i *Importer) Block(from peer.ID, b *types.SignedBlock) error {
	root, err := b.Block.HashTreeRoot()
	if err != nil {
		return err
	}
	err = i.take(&i.blocks, waiting{slot: b.Block.Slot, from: from, again: func() error { return i.Block(from, b) }},
		i.chain.AddBlock(b), func() error { return i.chain.VerifyBlock(b) })
	if err == nil {
		i.arrived(root)
	}
	return err
}

// Vote takes a validator's vote. Its error is as Block's.
func (i *Importer) Vote(from peer.ID, v *types.SignedAttestation) error {
	return i.take(&i.votes, waiting{slot: v.Data.Slot, from: from, again: func() error { return i.Vote(from, v) }},
		i.chain.AddVote(v, i.keep(v.ValidatorIndex)), func() error { return i.chain.VerifyVote(v) })
}

// Proof takes a proof of votes. Its error is as Block's.
func (i *Importer) Proof(from peer.ID, p *types.SignedAggregatedAttestation) error {
	return i.take(&i.proofs, waiting{slot: p.Data.Slot, from: from, again: func() error { return i.Proof(from, p) }},
		i.chain.AddProof(p), func() error { return i.chain.VerifyProof(p) })
}

// take has w wait in q if err, of adding it to the chain, says that a block is missing. All signatures are
// of validators known from genesis, so verify works before that block is here, and keeps what others make
// up from filling the queue.
func (i *Importer) take(q *queue, w waiting, err error, verify func() error) error {
	var missing *chain.Missing
	if !errors.As(err, &missing) {
		return err
	}
	// Nothing at the finalized slot or before is of use any more, and nothing is from a slot after the next.
	status := i.chain.Status()
	if w.slot <= status.Finalized.Slot || uint64(w.slot) > status.Intervals/types.IntervalsPerSlot+1 {
		return err
	}
	if invalid := verify(); invalid != nil {
		return invalid
	}
	w.block = missing.Root
	i.mu.Lock()
	q.add(w, status.Finalized.Slot)
	i.mu.Unlock()
	// The block may have come in the meantime.
	here, hasErr := i.chain.Has(w.block)
	switch {
	case hasErr != nil:
		return hasErr
	case here:
		i.arrived(w.block)
	default:
		i.want(w.from, w.block)
	}
	return err
}

// arrived takes what waited for a block again.
func (i *Importer) arrived(block types.Root) {
	i.mu.Lock()
	ready := slices.Concat(i.blocks.take(block), i.proofs.take(block), i.votes.take(block))
	i.mu.Unlock()
	for _, w := range ready {
		if err := w.again(); chain.Invalid(err) {
			logger.Warn(logger.Chain, "slot %d from %s, which waited for block %x: %v", w.slot, w.from, block, err)
		}
	}
}
