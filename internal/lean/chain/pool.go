package chain

import (
	"bytes"
	"slices"

	"github.com/geanlabs/gean/internal/lean/types"
)

// The most that the pools hold, for when finality stops and does not empty them.
const (
	maxSignatures = 8192 // 10 MB
	maxFresh      = 64   // proofs, each of up to half a megabyte
	maxKnown      = 512
)

// vote is the data that a validator voted for, with its root.
type vote struct {
	root types.Root
	data *types.AttestationData
}

// replaces reports whether v is a later vote than old. Of two at one slot it is the one with the higher
// root, so that all nodes take the same one, whichever came first.
func (v vote) replaces(old vote) bool {
	if old.data == nil || v.data.Slot != old.data.Slot {
		return old.data == nil || v.data.Slot > old.data.Slot
	}
	return bytes.Compare(v.root[:], old.root[:]) > 0
}

// Votes are the proofs there are that validators voted for Data.
type Votes struct {
	Root   types.Root // of Data
	Data   types.AttestationData
	Proofs []types.SingleMessageAggregate
}

// votePool has each validator's latest vote, and the proofs of votes, oldest first.
type votePool struct {
	latest []vote // by validator
	votes  []Votes
}

func (p *votePool) count(v vote, voters []types.ValidatorIndex) {
	for _, i := range voters {
		if n := int(i) + 1; n > len(p.latest) { //nolint:gosec // the caller has checked that i is a validator
			p.latest = append(p.latest, make([]vote, n-len(p.latest))...)
		}
		if v.replaces(p.latest[i]) {
			p.latest[i] = v
		}
	}
}

// heads returns the block that each validator's latest vote names as the head.
func (p *votePool) heads() []types.Root {
	heads := make([]types.Root, 0, len(p.latest))
	for _, v := range p.latest {
		if v.data != nil {
			heads = append(heads, v.data.Head.Root)
		}
	}
	return heads
}

// of returns the latest vote of a validator, or one without data.
func (p *votePool) of(i types.ValidatorIndex) vote {
	if uint64(i) >= uint64(len(p.latest)) {
		return vote{}
	}
	return p.latest[i]
}

// proofs returns the proofs of the vote with the given root.
func (p *votePool) proofs(root types.Root) []types.SingleMessageAggregate {
	for i := range p.votes {
		if p.votes[i].Root == root {
			return p.votes[i].Proofs
		}
	}
	return nil
}

// add keeps proof, unless another one has all its voters. It drops those whose voters proof has. When there
// are more than limit the oldest votes go, but one vote has no more than half of the room, so that many
// proofs of it do not push out the others.
func (p *votePool) add(v vote, proof types.SingleMessageAggregate, limit int) {
	p.count(v, proof.Participants.Indices())
	i := 0
	for i < len(p.votes) && p.votes[i].Root != v.root {
		i++
	}
	if i == len(p.votes) {
		p.votes = append(p.votes, Votes{Root: v.root, Data: *v.data})
	}
	// A new list, as Votes that were returned share the old one.
	proofs := []types.SingleMessageAggregate{}
	for _, other := range p.votes[i].Proofs {
		if proof.Participants.IsSubsetOf(other.Participants) {
			return
		}
		if !other.Participants.IsSubsetOf(proof.Participants) {
			proofs = append(proofs, other)
		}
	}
	proofs = append(proofs, proof)
	if len(proofs) > limit/2 {
		smallest := 0
		for n := range proofs {
			if proofs[n].Participants.Count() < proofs[smallest].Participants.Count() {
				smallest = n
			}
		}
		proofs = slices.Delete(proofs, smallest, smallest+1)
	}
	p.votes[i].Proofs = proofs

	total := 0
	for _, v := range p.votes {
		total += len(v.Proofs)
	}
	for ; total > limit; p.votes = p.votes[1:] {
		total -= len(p.votes[0].Proofs)
	}
}

// take moves all of other into p.
func (p *votePool) take(other *votePool) {
	for i, v := range other.latest {
		if v.data != nil {
			p.count(v, []types.ValidatorIndex{types.ValidatorIndex(i)}) //nolint:gosec // an index
		}
	}
	for i := range other.votes {
		v := &other.votes[i]
		for _, proof := range v.Proofs {
			p.add(vote{v.Root, &v.Data}, proof, maxKnown)
		}
	}
	*other = votePool{}
}

func (p *votePool) prune(old func(*types.AttestationData) bool) {
	kept := p.votes[:0:0]
	for _, v := range p.votes {
		if !old(&v.Data) {
			kept = append(kept, v)
		}
	}
	p.votes = kept
}

// Signatures are signatures of Data that no proof stands for yet.
type Signatures struct {
	Root types.Root // of Data
	Data types.AttestationData
	By   map[types.ValidatorIndex]types.Signature
}

// signaturePool has signatures for this node to make proofs from, the oldest data first.
type signaturePool struct {
	votes []*Signatures
	total int
}

func (p *signaturePool) add(v vote, by types.ValidatorIndex, signature types.Signature) {
	var s *Signatures
	for _, other := range p.votes {
		if other.Root == v.root {
			s = other
		}
	}
	if s == nil {
		s = &Signatures{Root: v.root, Data: *v.data, By: make(map[types.ValidatorIndex]types.Signature)}
		p.votes = append(p.votes, s)
	}
	p.total -= len(s.By)
	s.By[by] = signature
	p.total += len(s.By)
	for ; p.total > maxSignatures; p.votes = p.votes[1:] {
		p.total -= len(p.votes[0].By)
	}
}

// drop drops the signatures of the vote with the given root by voters, for whom there is a proof.
func (p *signaturePool) drop(root types.Root, voters []types.ValidatorIndex) {
	for i, s := range p.votes {
		if s.Root != root {
			continue
		}
		p.total -= len(s.By)
		for _, voter := range voters {
			delete(s.By, voter)
		}
		p.total += len(s.By)
		if len(s.By) == 0 {
			p.votes = slices.Delete(p.votes, i, i+1)
		}
		return
	}
}

func (p *signaturePool) prune(old func(*types.AttestationData) bool) {
	kept := p.votes[:0:0]
	p.total = 0
	for _, s := range p.votes {
		if !old(&s.Data) {
			kept = append(kept, s)
			p.total += len(s.By)
		}
	}
	p.votes = kept
}
