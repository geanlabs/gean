package chain

import (
	"errors"
	"fmt"

	"github.com/geanlabs/gean/internal/lean/store"
	"github.com/geanlabs/gean/internal/lean/transition"
	"github.com/geanlabs/gean/internal/lean/types"
	"github.com/geanlabs/gean/internal/lean/xmss"
)

var (
	ErrUnknownParent = errors.New("block's parent is not here")
	ErrBlockTooEarly = errors.New("block is from a slot that has not started")
	ErrRepeatedVotes = errors.New("block has the same attestation data twice")
	ErrBlockProof    = errors.New("proof of the block's signatures is not valid")
)

// AddBlock checks a block and makes it part of the chain. One that is there already changes nothing.
func (c *Chain) AddBlock(signed *types.SignedBlock) error { return c.addBlock(signed, true) }

// AddOwnBlock is AddBlock of a block whose proof this node has made.
func (c *Chain) AddOwnBlock(signed *types.SignedBlock) error { return c.addBlock(signed, false) }

func (c *Chain) addBlock(signed *types.SignedBlock, verify bool) error {
	b := &signed.Block
	root, err := b.HashTreeRoot()
	if err != nil {
		return err
	}
	parent, err := c.checkBlock(root, b)
	if err != nil || parent == nil {
		return err
	}
	state := parent.Copy()
	if err := transition.StateTransition(state, b); err != nil {
		return err
	}
	if verify {
		if err := c.verifyBlock(root, signed); err != nil {
			return err
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	return c.include(root, signed, state)
}

// checkBlock makes the checks that are quick, and returns the state after b's parent, or nil if b is
// there already.
func (c *Chain) checkBlock(root types.Root, b *types.Block) (*types.State, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok, err := c.slotOf(root); err != nil || ok {
		return nil, err
	}
	if c.blocks[b.ParentRoot] == nil {
		return nil, fmt.Errorf("%w: %x", ErrUnknownParent, b.ParentRoot)
	}
	// A block may come up to a slot early.
	if now := c.intervals / types.IntervalsPerSlot; uint64(b.Slot) > now+1 {
		return nil, fmt.Errorf("%w: %d, now is %d", ErrBlockTooEarly, b.Slot, now)
	}
	seen := make(map[types.AttestationData]bool)
	for i := range b.Body.Attestations {
		data := b.Body.Attestations[i].Data
		if seen[data] {
			return nil, ErrRepeatedVotes
		}
		seen[data] = true
	}
	return c.state(b.ParentRoot)
}

// verifyBlock checks the proof that the voters of each attestation signed it, and the proposer the block.
func (c *Chain) verifyBlock(root types.Root, signed *types.SignedBlock) error {
	claims, err := c.blockClaims(root, &signed.Block)
	if err != nil {
		return err
	}
	if err := (&xmss.Proof{Claims: claims, Data: signed.Proof.Proof}).Verify(); err != nil {
		return ErrBlockProof
	}
	return nil
}

func (c *Chain) blockClaims(root types.Root, b *types.Block) ([]xmss.Claim, error) {
	var claims []xmss.Claim
	for i := range b.Body.Attestations {
		a := &b.Body.Attestations[i]
		root, err := a.Data.HashTreeRoot()
		if err != nil {
			return nil, err
		}
		claim, err := c.claim(root, a.Data.Slot, a.AggregationBits.Indices())
		if err != nil {
			return nil, err
		}
		claims = append(claims, claim)
	}
	// The transition has found that the proposer is a validator.
	proposer := c.network.Validators[b.ProposerIndex].ProposalPubkey
	return append(claims, xmss.Claim{Slot: b.Slot, Message: root, Keys: []types.Pubkey{proposer}}), nil
}

// include makes a block that has been checked part of the chain.
func (c *Chain) include(root types.Root, signed *types.SignedBlock, state *types.State) error {
	b := &signed.Block
	parent := c.blocks[b.ParentRoot]
	if parent == nil {
		return fmt.Errorf("%w any more: %x", ErrUnknownParent, b.ParentRoot)
	}
	summary := store.Summary{
		Slot: b.Slot, Root: root, Parent: b.ParentRoot,
		Justified: state.LatestJustified, Finalized: state.LatestFinalized,
	}
	if err := c.store.AddBlock(summary, signed); err != nil {
		return err
	}
	if b.Slot/stateSlots != parent.Slot/stateSlots {
		if err := c.store.AddState(b.Slot, root, state); err != nil {
			return err
		}
	}
	c.states.add(root, state)
	if err := c.insert(summary); err != nil {
		return err
	}
	// Votes in a block count for the head at once.
	if err := countVotes(&c.known, b); err != nil {
		return err
	}
	return c.updateHead()
}

// stateSlots is how often the state goes to disk. Those between are made from the blocks since.
const stateSlots = 32

// maxStates is how many states stay in memory: that of the head, and of blocks around it. A state has
// the roots of all blocks since genesis, so many of them would take much memory.
const maxStates = 16

// states has the states that were used last, the latest at the end.
type states []struct {
	root  types.Root
	state *types.State
}

func (s *states) add(root types.Root, state *types.State) {
	*s = append(*s, struct {
		root  types.Root
		state *types.State
	}{root, state})
	if len(*s) > maxStates {
		*s = append(states(nil), (*s)[1:]...)
	}
}

func (s states) get(root types.Root) *types.State {
	for i := range s {
		if s[i].root == root {
			return s[i].state
		}
	}
	return nil
}

// state returns the state after a block of the tree.
func (c *Chain) state(root types.Root) (*types.State, error) {
	var missing []*types.Block
	state := c.states.get(root)
	for at := root; state == nil; {
		slot, ok, err := c.slotOf(at)
		if err != nil || !ok {
			return nil, errors.Join(err, fmt.Errorf("no block %x to make a state from", at))
		}
		if state, err = c.store.State(slot, at); err != nil {
			return nil, err
		}
		if state != nil {
			break
		}
		b, err := c.store.Block(at)
		if err != nil || b == nil {
			return nil, errors.Join(err, fmt.Errorf("no block %x to make a state from", at))
		}
		missing = append(missing, b)
		at = b.ParentRoot
		state = c.states.get(at)
	}
	if len(missing) > 0 {
		state = state.Copy()
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := transition.ApplyBlock(state, missing[i]); err != nil {
			return nil, err
		}
	}
	if c.states.get(root) == nil {
		c.states.add(root, state)
	}
	return state, nil
}
