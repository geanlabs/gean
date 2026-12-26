package chain

import (
	"errors"
	"slices"

	"github.com/geanlabs/gean/internal/lean/transition"
	"github.com/geanlabs/gean/internal/lean/types"
	"github.com/geanlabs/gean/internal/lean/xmss"
)

// Proposal is a block that its proposer has yet to sign.
type Proposal struct {
	Block types.Block
	Root  types.Root // of Block, which is what to sign
	votes []xmss.Proof
	key   types.Pubkey
}

// Propose makes a block for slot on the head, with the votes that do the most for the chain. All that came
// count from then on. The
// block's proof takes about as long to make for each of the proofs in it, of which there are at most
// maxProofs.
func (c *Chain) Propose(slot types.Slot, maxProofs int) (*Proposal, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.acceptVotes(); err != nil {
		return nil, err
	}
	o, err := c.outlook()
	if err != nil {
		return nil, err
	}
	proposer := transition.Proposer(slot, len(c.network.Validators))
	p := &Proposal{
		Block: types.Block{Slot: slot, ProposerIndex: proposer, ParentRoot: c.head},
		key:   c.network.Validators[proposer].ProposalPubkey,
	}
	if err := c.pickVotes(o, p, maxProofs); err != nil {
		return nil, err
	}
	state := o.state.Copy()
	if err := transition.ApplyBlock(state, &p.Block); err != nil {
		return nil, err
	}
	if p.Block.StateRoot, err = state.HashTreeRoot(); err != nil {
		return nil, err
	}
	p.Root, err = p.Block.HashTreeRoot()
	return p, err
}

// pickVotes puts the proofs that are worth the most into p, one vote after the other. Each changes what the
// others are worth.
func (c *Chain) pickVotes(o *outlook, p *Proposal, maxProofs int) error {
	picked := make(map[types.Root]types.Bitlist) // who voted, in the block
	place := make(map[types.Root]int)            // of the vote in the block
	for maxProofs > 0 {
		var best struct {
			*Votes
			value
			proofs []types.SingleMessageAggregate
		}
		for i := range c.known.votes {
			v := &c.known.votes[i]
			if place[v.Root] == 0 && len(place) == types.MaxAttestationsData {
				continue
			}
			proofs, worth := o.pickProofs(v, picked[v.Root], maxProofs)
			if best.Votes == nil && worth.tier > 0 || best.Votes != nil && better(v.Root, worth, best.Root, best.value) {
				best.Votes, best.value, best.proofs = v, worth, proofs
			}
		}
		if best.Votes == nil {
			return nil
		}

		o.include(vote{best.Root, &best.Data}, best.value)
		attestations := &p.Block.Body.Attestations
		if place[best.Root] == 0 {
			*attestations = append(*attestations, types.AggregatedAttestation{Data: best.Data})
			place[best.Root] = len(*attestations)
		}
		voters := picked[best.Root].Indices()
		for _, proof := range best.proofs {
			indices := proof.Participants.Indices()
			claim, err := c.claim(best.Root, best.Data.Slot, indices)
			if err != nil {
				return err
			}
			p.votes = append(p.votes, xmss.Proof{Claims: []xmss.Claim{claim}, Data: proof.Proof})
			voters = append(voters, indices...)
		}
		picked[best.Root] = types.BitlistOf(voters...)
		(*attestations)[place[best.Root]-1].AggregationBits = picked[best.Root]
		maxProofs -= len(best.proofs)
	}
	return nil
}

// pickProofs returns the proofs of v, at most limit, that do the most together, and what they are worth.
// It returns no more than that takes: others may do more for another vote. Those of voters are in the block.
func (o *outlook) pickProofs(v *Votes, voters types.Bitlist, limit int) (proofs []types.SingleMessageAggregate, worth value) {
	covered := voters.Indices()
	all := slices.Clone(covered)
	for _, proof := range v.Proofs {
		all = append(all, proof.Participants.Indices()...)
	}
	most := o.value(vote{v.Root, &v.Data}, all)
	matters := func(i types.ValidatorIndex) bool { return most.votes.Get(int(i)) || most.heads.Get(int(i)) } //nolint:gosec // the index of a validator
	left := slices.Clone(v.Proofs)
	var best []types.SingleMessageAggregate
	for len(proofs) < limit {
		i := mostNew(left, types.BitlistOf(covered...), matters)
		if i < 0 {
			break
		}
		proofs = append(proofs, left[i])
		covered = append(covered, left[i].Participants.Indices()...)
		left = slices.Delete(left, i, i+1)
		if with := o.value(vote{v.Root, &v.Data}, covered); with.tier > worth.tier {
			best, worth = slices.Clone(proofs), with
		}
	}
	return best, worth
}

// mostNew returns which of proofs has the most voters who are not in covered and whom counts wants, or -1 if
// none has any. A nil counts wants all.
func mostNew(proofs []types.SingleMessageAggregate, covered types.Bitlist, counts func(types.ValidatorIndex) bool) int {
	best, most := -1, 0
	for i := range proofs {
		n := 0
		for _, voter := range proofs[i].Participants.Indices() {
			if !covered.Get(int(voter)) && (counts == nil || counts(voter)) { //nolint:gosec // the index of a validator
				n++
			}
		}
		if n > most {
			best, most = i, n
		}
	}
	return best
}

// Finish makes the block's proof out of those of its votes and the proposer's signature of Root. It takes a
// second or more.
func (p *Proposal) Finish(signature types.Signature) (*types.SignedBlock, error) {
	signed := xmss.Signature{Slot: p.Block.Slot, Message: p.Root, Signature: signature, Key: p.key}
	if !signed.Verify() {
		return nil, errors.New("the proposer's signature is not valid")
	}
	proof, err := xmss.Prove([]xmss.Signature{signed}, p.votes, nil)
	if err != nil {
		return nil, err
	}
	return &types.SignedBlock{Block: p.Block, Proof: types.MultiMessageAggregate{Proof: proof}}, nil
}
