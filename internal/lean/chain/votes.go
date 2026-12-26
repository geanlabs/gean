package chain

import (
	"errors"
	"fmt"
	"time"

	"github.com/geanlabs/gean/internal/lean/transition"
	"github.com/geanlabs/gean/internal/lean/types"
	"github.com/geanlabs/gean/internal/lean/xmss"
)

var (
	ErrUnknownBlock     = errors.New("vote names a block that is not here")
	ErrWrongSlot        = errors.New("vote names a block at a slot that is not its own")
	ErrVoteOrder        = errors.New("vote's source, target and head are not in order")
	ErrVoteBranches     = errors.New("vote's source, target and head are not on one chain")
	ErrVoteNotFinalized = errors.New("vote's head is not after the finalized block")
	ErrVoteBeforeHead   = errors.New("vote is from before its head")
	ErrVoteTooEarly     = errors.New("vote is from a slot that has not started")
	ErrNoVoters         = errors.New("proof has no voters")
	ErrUnknownVoter     = errors.New("voter is not a validator")
	ErrVoteSignature    = errors.New("vote's signature is not valid")
	ErrVoteProof        = errors.New("proof of votes is not valid")
)

// CheckVote returns an error unless data is a vote that fork choice can use.
func (c *Chain) CheckVote(data *types.AttestationData) error {
	defer since(c.metrics.voteTime, time.Now())
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.checkVote(data)
}

func (c *Chain) checkVote(data *types.AttestationData) error {
	for i, checkpoint := range []types.Checkpoint{data.Head, data.Target, data.Source} {
		slot, ok, err := c.slotOf(checkpoint.Root)
		if err != nil {
			return err
		}
		if !ok && i == 0 {
			return &Missing{ErrUnknownBlock, checkpoint.Root}
		}
		// The head's ancestors are here, so this is not one, or from before the block the chain started at.
		if !ok {
			return fmt.Errorf("%w: %x", ErrUnknownBlock, checkpoint.Root)
		}
		if slot != checkpoint.Slot {
			return fmt.Errorf("%w: %d, not %d", ErrWrongSlot, checkpoint.Slot, slot)
		}
	}
	if data.Source.Slot > data.Target.Slot || data.Target.Slot > data.Head.Slot {
		return ErrVoteOrder
	}
	for _, pair := range []struct {
		ancestor types.Checkpoint
		of       types.Root
		err      error
	}{
		{data.Source, data.Target.Root, ErrVoteBranches},
		{data.Target, data.Head.Root, ErrVoteBranches},
		{c.finalized, data.Head.Root, ErrVoteNotFinalized},
	} {
		if ok, err := c.isAncestor(pair.ancestor, pair.of); err != nil {
			return err
		} else if !ok {
			return pair.err
		}
	}
	if data.Slot < data.Head.Slot {
		return ErrVoteBeforeHead
	}
	// Clocks may differ by an interval. Dividing does not overflow, whatever the slot.
	if uint64(data.Slot) > (c.intervals+1)/types.IntervalsPerSlot {
		return fmt.Errorf("%w: %d", ErrVoteTooEarly, data.Slot)
	}
	return nil
}

// AddVote checks a vote. With keep, it keeps the signature for a proof; fork choice counts only votes
// that a proof is of.
func (c *Chain) AddVote(signed *types.SignedAttestation, keep bool) (err error) {
	defer func() { c.metrics.countVote(err) }()
	if err := c.CheckVote(&signed.Data); err != nil {
		return err
	}
	if err := c.VerifyVote(signed); err != nil {
		return err
	}
	if keep {
		root, err := signed.Data.HashTreeRoot()
		if err != nil {
			return err
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		data := signed.Data // so that the signature does not stay in memory with it
		c.signatures.add(vote{root, &data}, signed.ValidatorIndex, signed.Signature)
	}
	return nil
}

// VerifyVote checks a vote's signature, for which the blocks it names need not be here.
func (c *Chain) VerifyVote(signed *types.SignedAttestation) error {
	if uint64(signed.ValidatorIndex) >= uint64(len(c.network.Validators)) {
		return fmt.Errorf("%w: %d", ErrUnknownVoter, signed.ValidatorIndex)
	}
	root, err := signed.Data.HashTreeRoot()
	if err != nil {
		return err
	}
	signature := xmss.Signature{
		Slot: signed.Data.Slot, Message: root, Signature: signed.Signature,
		Key: c.network.Validators[signed.ValidatorIndex].AttestationPubkey,
	}
	if !signature.Verify() {
		return ErrVoteSignature
	}
	return nil
}

// AddProof checks a proof of votes, and keeps it. The votes count for the head from the slot's end.
func (c *Chain) AddProof(signed *types.SignedAggregatedAttestation) error {
	return c.addProof(signed, true)
}

// AddOwnProof is AddProof of a proof that this node has made, for which it drops the signatures.
func (c *Chain) AddOwnProof(signed *types.SignedAggregatedAttestation) error {
	return c.addProof(signed, false)
}

func (c *Chain) addProof(signed *types.SignedAggregatedAttestation, verify bool) (err error) {
	defer func() { c.metrics.countVote(err) }()
	if err := c.CheckVote(&signed.Data); err != nil {
		return err
	}
	root, claim, err := c.proofClaim(signed)
	if err != nil {
		return err
	}
	if verify {
		if err := verifyProof(claim, signed); err != nil {
			return err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	data := signed.Data // so that the proof does not stay in memory with it
	c.fresh.add(vote{root, &data}, signed.Proof, maxFresh)
	if !verify {
		c.signatures.drop(root, signed.Proof.Participants.Indices())
	}
	return nil
}

// VerifyProof checks a proof of votes, for which the blocks that they name need not be here.
func (c *Chain) VerifyProof(signed *types.SignedAggregatedAttestation) error {
	_, claim, err := c.proofClaim(signed)
	if err != nil {
		return err
	}
	return verifyProof(claim, signed)
}

// proofClaim returns the root of what a proof's voters voted for, and that they signed it.
func (c *Chain) proofClaim(signed *types.SignedAggregatedAttestation) (root types.Root, claim xmss.Claim, err error) {
	if root, err = signed.Data.HashTreeRoot(); err != nil {
		return root, claim, err
	}
	voters := signed.Proof.Participants.Indices()
	if len(voters) == 0 {
		return root, claim, ErrNoVoters
	}
	claim, err = c.claim(root, signed.Data.Slot, voters)
	return root, claim, err
}

func verifyProof(claim xmss.Claim, signed *types.SignedAggregatedAttestation) error {
	if err := (&xmss.Proof{Claims: []xmss.Claim{claim}, Data: signed.Proof.Proof}).Verify(); err != nil {
		return ErrVoteProof
	}
	return nil
}

// claim is that voters signed the data with the given root.
func (c *Chain) claim(root types.Root, slot types.Slot, voters []types.ValidatorIndex) (xmss.Claim, error) {
	claim := xmss.Claim{Slot: slot, Message: root}
	for _, i := range voters {
		if uint64(i) >= uint64(len(c.network.Validators)) {
			return claim, fmt.Errorf("%w: %d", ErrUnknownVoter, i)
		}
		claim.Keys = append(claim.Keys, c.network.Validators[i].AttestationPubkey)
	}
	return claim, nil
}

// countVotes counts the votes of a block in p.
func countVotes(p *votePool, b *types.Block) error {
	for i := range b.Body.Attestations {
		a := &b.Body.Attestations[i]
		root, err := a.Data.HashTreeRoot()
		if err != nil {
			return err
		}
		p.count(vote{root, &a.Data}, a.AggregationBits.Indices())
	}
	return nil
}

// lookback is how many blocks the target may be behind the head, to get to one that is safe.
const lookback = 3

// Vote returns what a validator votes for at slot.
func (c *Chain) Vote(slot types.Slot) (*types.AttestationData, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	head := c.blocks[c.head]
	// The source is the head's own, not the latest justified: that one can be on another branch, where no
	// target of this one would count.
	data := &types.AttestationData{
		Slot:   slot,
		Head:   types.Checkpoint{Root: head.Root, Slot: head.Slot},
		Source: head.Justified,
	}
	safe, _, err := c.slotOf(c.safe)
	if err != nil {
		return nil, err
	}
	target := head
	for i := 0; i < lookback && target.Slot > safe && c.blocks[target.Parent] != nil; i++ {
		target = c.blocks[target.Parent]
	}
	for target.Slot > c.finalized.Slot && !transition.IsJustifiable(target.Slot, c.finalized.Slot) && c.blocks[target.Parent] != nil {
		target = c.blocks[target.Parent]
	}
	data.Target = types.Checkpoint{Root: target.Root, Slot: target.Slot}
	// A vote whose target is before its source counts for nothing.
	if target.Slot < data.Source.Slot {
		data.Target = data.Source
	}
	return data, nil
}
