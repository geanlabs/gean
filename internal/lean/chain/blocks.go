package chain

import (
	"errors"
	"fmt"
	"time"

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
	ErrBlockContent  = errors.New("block breaks the rules of the chain")
	ErrKnownBlock    = errors.New("block is here already")
)

// Missing is the error of a block or vote that needs a block which is not here.
type Missing struct {
	Err  error
	Root types.Root
}

func (m *Missing) Error() string { return fmt.Sprintf("%v: %x", m.Err, m.Root) }
func (m *Missing) Unwrap() error { return m.Err }

// Invalid reports whether err is of a block, vote or proof that no node would take, at any time.
func Invalid(err error) bool {
	for _, invalid := range []error{
		ErrRepeatedVotes, ErrBlockProof, ErrBlockContent,
		ErrWrongSlot, ErrVoteOrder, ErrVoteBranches, ErrVoteBeforeHead,
		ErrNoVoters, ErrUnknownVoter, ErrVoteSignature, ErrVoteProof,
	} {
		if errors.Is(err, invalid) {
			return true
		}
	}
	return false
}

// AddBlock checks a block and makes it part of the chain. ErrKnownBlock does not tell whether its proof
// is valid.
func (c *Chain) AddBlock(signed *types.SignedBlock) error { return c.addBlock(signed, true) }

// AddOwnBlock is AddBlock of a block whose proof this node has made.
func (c *Chain) AddOwnBlock(signed *types.SignedBlock) error { return c.addBlock(signed, false) }

func (c *Chain) addBlock(signed *types.SignedBlock, verify bool) error {
	begun := time.Now()
	b := &signed.Block
	root, err := b.HashTreeRoot()
	if err != nil {
		return err
	}
	if err := c.checkBlock(root, b); err != nil {
		return err
	}
	// Before the parent's state, which may take long to make: anyone can send a block with a bad proof.
	if verify {
		if err := c.VerifyBlock(signed); err != nil {
			return err
		}
	}
	c.mu.Lock()
	parent, err := c.state(b.ParentRoot)
	c.mu.Unlock()
	if err != nil {
		return err
	}
	applied := time.Now()
	state := parent.Copy()
	if err := transition.StateTransition(state, b); err != nil {
		return fmt.Errorf("%w: %w", ErrBlockContent, err)
	}
	since(c.metrics.transitionTime, applied)

	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.include(root, signed, state); err != nil {
		return err
	}
	since(c.metrics.blockTime, begun)
	return nil
}

// checkBlock makes the checks that are quick.
func (c *Chain) checkBlock(root types.Root, b *types.Block) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok, err := c.slotOf(root); err != nil {
		return err
	} else if ok {
		return ErrKnownBlock
	}
	parent := c.blocks[b.ParentRoot]
	if parent == nil {
		return &Missing{ErrUnknownParent, b.ParentRoot}
	}
	if b.Slot <= parent.Slot {
		return fmt.Errorf("%w: its slot %d is not after its parent's, %d", ErrBlockContent, b.Slot, parent.Slot)
	}
	// A block may come up to a slot early.
	if now := c.intervals / types.IntervalsPerSlot; uint64(b.Slot) > now+1 {
		return fmt.Errorf("%w: %d, now is %d", ErrBlockTooEarly, b.Slot, now)
	}
	return c.checkContent(b)
}

// checkContent makes the checks for which nothing else has to be here.
func (c *Chain) checkContent(b *types.Block) error {
	if b.ProposerIndex != transition.Proposer(b.Slot, len(c.network.Validators)) {
		return fmt.Errorf("%w: validator %d is not the proposer of slot %d", ErrBlockContent, b.ProposerIndex, b.Slot)
	}
	if n := len(b.Body.Attestations); n > types.MaxAttestationsData {
		return fmt.Errorf("%w: it has %d attestations", ErrBlockContent, n)
	}
	seen := make(map[types.AttestationData]bool)
	for i := range b.Body.Attestations {
		data := b.Body.Attestations[i].Data
		if seen[data] {
			return ErrRepeatedVotes
		}
		seen[data] = true
	}
	return nil
}

// VerifyBlock checks the proof that the voters of each attestation signed it, and the slot's proposer the
// block. The block's parent need not be here.
func (c *Chain) VerifyBlock(signed *types.SignedBlock) error {
	if err := c.checkContent(&signed.Block); err != nil {
		return err
	}
	root, err := signed.Block.HashTreeRoot()
	if err != nil {
		return err
	}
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
	var keep *types.State
	if b.Slot/stateSlots != parent.Slot/stateSlots {
		keep = state
	}
	if err := c.store.AddBlock(summary, signed, keep); err != nil {
		return err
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
	for i, found := range s {
		if found.root == root {
			copy(s[i:], s[i+1:])
			s[len(s)-1] = found
			return found.state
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
		// The next block needs the hash of this state, which takes long to compute and was checked before.
		if i > 0 {
			state.LatestBlockHeader.StateRoot = missing[i].StateRoot
		}
	}
	if c.states.get(root) == nil {
		c.states.add(root, state)
	}
	return state, nil
}
