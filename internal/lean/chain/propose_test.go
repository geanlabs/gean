package chain

import (
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/lean/transition"
	"github.com/geanlabs/gean/internal/lean/types"
	"github.com/geanlabs/gean/internal/lean/xmss"
)

// know gives c a proof, without any bytes, that voters voted for data, as one that counts.
func know(t *testing.T, c *Chain, data types.AttestationData, voters ...types.ValidatorIndex) types.Root {
	t.Helper()
	root, err := data.HashTreeRoot()
	must(t, err)
	c.known.add(vote{root, &data}, types.SingleMessageAggregate{Participants: types.BitlistOf(voters...)}, maxKnown)
	return root
}

// at returns the checkpoint of the head's chain at slot.
func at(t *testing.T, c *Chain, slot types.Slot) types.Checkpoint {
	t.Helper()
	for b := c.blocks[c.head]; b != nil; b = c.blocks[b.Parent] {
		if b.Slot == slot {
			return types.Checkpoint{Root: b.Root, Slot: slot}
		}
	}
	t.Fatalf("no block at slot %d", slot)
	return types.Checkpoint{}
}

// newChain returns a chain with an empty block at every slot up to last.
func newChain(t *testing.T, last types.Slot) *Chain {
	t.Helper()
	c := open(t, newNetwork(), storage.NewInMemoryBackend())
	for slot := types.Slot(1); slot <= last; slot++ {
		must(t, c.Tick(uint64(slot)*types.IntervalsPerSlot, false))
		must(t, c.AddOwnBlock(build(t, c, c.head, slot, nil)))
	}
	return c
}

type picked struct {
	target types.Slot
	voters []types.ValidatorIndex
}

func propose(t *testing.T, c *Chain, maxProofs int) (*Proposal, []picked) {
	t.Helper()
	p, err := c.Propose(c.Status().Head.Slot+1, maxProofs)
	must(t, err)
	var votes []picked
	for _, a := range p.Block.Body.Attestations {
		votes = append(votes, picked{a.Data.Target.Slot, a.AggregationBits.Indices()})
	}
	return p, votes
}

func TestPropose(t *testing.T) {
	type (
		ids  = []types.ValidatorIndex
		vote struct {
			source, target, head types.Slot
			voters               ids
		}
	)
	for name, test := range map[string]struct {
		votes     []vote
		maxProofs int
		want      []picked
		finalized types.Slot
	}{
		"nothing": {maxProofs: 3},
		"a justified target opens the way to finality": {
			votes:     []vote{{1, 2, 2, ids{0, 1, 2}}, {0, 1, 1, ids{0, 1, 2}}, {0, 3, 3, ids{3}}},
			maxProofs: 2, want: []picked{{1, ids{0, 1, 2}}, {2, ids{0, 1, 2}}}, finalized: 1,
		},
		"two proofs justify together": {
			votes:     []vote{{0, 2, 4, ids{0, 1}}, {0, 2, 4, ids{1, 2}}, {0, 1, 1, ids{0, 1}}},
			maxProofs: 2, want: []picked{{2, ids{0, 1, 2}}},
		},
		"without room for both, neither does": {
			votes:     []vote{{0, 2, 4, ids{0, 1}}, {0, 2, 4, ids{1, 2}}, {0, 1, 1, ids{3}}},
			maxProofs: 1, want: []picked{{2, ids{0, 1}}},
		},
		"a third proof is not needed, so another vote gets its place": {
			votes:     []vote{{0, 2, 2, ids{0, 1, 2}}, {0, 2, 2, ids{2, 3}}, {0, 1, 1, ids{0, 1}}},
			maxProofs: 2, want: []picked{{2, ids{0, 1, 2}}, {1, ids{0, 1}}},
		},
		"votes for a justified target still count for the head": {
			votes:     []vote{{0, 1, 4, ids{0, 1, 2}}, {0, 0, 4, ids{3}}, {1, 1, 1, ids{3}}},
			maxProofs: 3, want: []picked{{1, ids{0, 1, 2}}, {0, ids{3}}},
		},
		"source not justified": {votes: []vote{{1, 2, 2, ids{0, 1, 2}}}, maxProofs: 3},
	} {
		c := newChain(t, 4)
		for _, v := range test.votes {
			know(t, c, types.AttestationData{Slot: 4, Source: at(t, c, v.source), Target: at(t, c, v.target), Head: at(t, c, v.head)}, v.voters...)
		}
		p, got := propose(t, c, test.maxProofs)
		if !slices.EqualFunc(got, test.want, func(a, b picked) bool { return a.target == b.target && slices.Equal(a.voters, b.voters) }) {
			t.Errorf("%s: %v, want %v", name, got, test.want)
		}
		must(t, c.AddOwnBlock(&types.SignedBlock{Block: p.Block}))
		if status := c.Status(); status.Head.Root != p.Root || status.Finalized.Slot != test.finalized {
			t.Errorf("%s: %+v", name, status)
		}
	}
}

// TestProposeAgainstAll compares blocks with the best of all blocks that the same proofs can make.
func TestProposeAgainstAll(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // a test
	const rounds, maxProofs = 300, 3
	worse := 0
	base := newChain(t, 5)
	for range rounds {
		base.known = votePool{}
		for range 2 + random.IntN(5) {
			source := types.Slot(random.IntN(3))                          //nolint:gosec // small
			target := source + 1 + types.Slot(random.IntN(int(5-source))) //nolint:gosec // small
			head := target + types.Slot(random.IntN(int(6-target)))       //nolint:gosec // small
			voters := []types.ValidatorIndex{}
			for i := range types.ValidatorIndex(validators) {
				if random.IntN(3) > 0 {
					voters = append(voters, i)
				}
			}
			if len(voters) > 0 {
				know(t, base, types.AttestationData{Slot: 5, Source: at(t, base, source), Target: at(t, base, target), Head: at(t, base, head)}, voters...)
			}
		}
		p, _ := propose(t, base, maxProofs)
		if len(p.votes) > maxProofs {
			t.Fatalf("%d proofs", len(p.votes))
		}
		got := after(t, base, p.Block.Body.Attestations)
		best := got
		var try func(done []types.AggregatedAttestation, left int)
		try = func(done []types.AggregatedAttestation, left int) {
			if progress := after(t, base, done); slices.Compare(progress, best) > 0 {
				best = progress
			}
			if left == 0 {
				return
			}
			for _, v := range base.known.votes {
				for _, proof := range v.Proofs {
					next := slices.Clone(done)
					i := slices.IndexFunc(next, func(a types.AggregatedAttestation) bool { return a.Data == v.Data })
					if i < 0 {
						next = append(next, types.AggregatedAttestation{Data: v.Data, AggregationBits: proof.Participants})
					} else {
						next[i].AggregationBits = types.BitlistOf(append(next[i].AggregationBits.Indices(), proof.Participants.Indices()...)...)
					}
					try(next, left-1)
				}
			}
		}
		try(nil, maxProofs)
		if slices.Compare(got, best) < 0 {
			worse++
		}
	}
	t.Logf("%d of %d blocks do less for finality than the best", worse, rounds)
	if worse > rounds/20 {
		t.Errorf("%d of %d blocks do less for finality than the best", worse, rounds)
	}
}

// after returns the finalized and the justified slot after a block with votes.
func after(t *testing.T, c *Chain, votes []types.AggregatedAttestation) []types.Slot {
	t.Helper()
	state, err := c.State(c.head)
	must(t, err)
	state = state.Copy()
	slot := c.blocks[c.head].Slot + 1
	b := &types.Block{Slot: slot, ProposerIndex: transition.Proposer(slot, validators), ParentRoot: c.head}
	b.Body.Attestations = votes
	must(t, transition.ApplyBlock(state, b))
	return []types.Slot{state.LatestFinalized.Slot, state.LatestJustified.Slot}
}

func TestJobs(t *testing.T) {
	c := newChain(t, 4)
	for len(c.network.Validators) < 16 { // the state has four, which only matters for what votes are worth
		c.network.Validators = append(c.network.Validators, types.Validator{})
	}
	data := &types.AttestationData{Slot: 4, Source: at(t, c, 0), Target: at(t, c, 4), Head: at(t, c, 4)}
	root, err := data.HashTreeRoot()
	must(t, err)
	v := vote{root, data}
	proof := func(voters ...types.ValidatorIndex) {
		c.fresh.add(v, types.SingleMessageAggregate{Participants: types.BitlistOf(voters...)}, maxFresh)
	}
	job := func(slot types.Slot, subnets Subnets) string {
		t.Helper()
		var signatures map[types.ValidatorIndex]types.Signature
		if len(c.signatures.votes) > 0 {
			signatures = c.signatures.votes[0].By
		}
		job, err := c.job(slot, v, signatures, subnets)
		must(t, err)
		if job == nil {
			return "none"
		}
		out := ""
		for _, s := range job.Signatures {
			i := slices.IndexFunc(c.network.Validators, func(v types.Validator) bool { return v.AttestationPubkey == s.Key })
			out += string(rune('a' + i))
		}
		for _, p := range job.Proofs {
			out += "+"
			for range p.Claims[0].Keys {
				out += "p"
			}
		}
		return out + "=" + string(rune('0'+job.Voters.Count()))
	}
	expect := func(what, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s: %s, want %s", what, got, want)
		}
	}
	one := Subnets{Count: 1}
	c.signatures.add(v, 0, types.Signature{})
	expect("one signature", job(4, one), "none")
	c.signatures.add(v, 1, types.Signature{})
	expect("two signatures", job(4, one), "ab=2")
	proof(1, 2, 3)
	expect("a proof with one of the signers", job(4, one), "a+ppp=4")
	c.signatures.drop(root, []types.ValidatorIndex{0, 1})
	if len(c.signatures.votes) != 0 || c.signatures.total != 0 {
		t.Error("signatures are left")
	}
	expect("one proof alone", job(4, one), "none")

	// Eight aggregators for eight subnets of two validators, each with a proof of its own.
	c.fresh = votePool{}
	for i := range types.ValidatorIndex(8) {
		proof(i, i+8)
	}
	own := func(n uint64, spare bool) Subnets { return Subnets{Count: 8, Own: n, Spare: spare} }
	for n := range uint64(8) {
		expect("own proof and the next", job(4, own(n, false)), "+pp+pp=4")
		want := "none"
		if n%2 == 0 {
			want = "+pp+pp=4"
		}
		expect("every other one works", job(4, own(n, true)), want)
	}
	expect("the others work in the next slot", job(5, own(1, true)), "+pp+pp=4")
	c.fresh = votePool{}
	proof(0, 8)
	proof(4, 12)
	expect("nothing near, so what is further away", job(4, own(0, false)), "+pp+pp=4")
	expect("unless work is spared", job(4, own(0, true)), "none")
}

// TestTwoNodes has one node prove votes and propose, and another check it all.
func TestTwoNodes(t *testing.T) {
	network := newNetwork()
	var attest, proposal []*xmss.Key
	for i := range byte(validators) {
		a, err := xmss.NewKey([32]byte{i, 1}, 0, 7)
		must(t, err)
		p, err := xmss.NewKey([32]byte{i, 2}, 0, 7)
		must(t, err)
		attest, proposal = append(attest, a), append(proposal, p)
		network.Validators[i].AttestationPubkey, network.Validators[i].ProposalPubkey = a.Public(), p.Public()
	}
	one, two := open(t, network, storage.NewInMemoryBackend()), open(t, network, storage.NewInMemoryBackend())
	for _, c := range []*Chain{one, two} {
		extend(t, c, 1)
		must(t, c.Tick(6, false))
	}
	data, err := one.Vote(1)
	must(t, err)
	root, err := data.HashTreeRoot()
	must(t, err)
	prove := func(voters ...types.ValidatorIndex) {
		for _, i := range voters {
			signature, err := attest[i].Sign(1, root)
			must(t, err)
			must(t, one.AddVote(&types.SignedAttestation{ValidatorIndex: i, Data: *data, Signature: signature}, true))
		}
		if n := one.Signers(1); n != len(voters) {
			t.Errorf("%d signers, not %d", n, len(voters))
		}
		jobs, err := one.Jobs(1, 2, Subnets{Count: 1})
		must(t, err)
		if len(jobs) != 1 {
			t.Fatalf("%d jobs", len(jobs))
		}
		proof, err := jobs[0].Run()
		must(t, err)
		must(t, one.AddOwnProof(proof))
		must(t, two.AddProof(proof))
		if one.Signers(1) != 0 {
			t.Error("the signatures are still there")
		}
	}
	prove(0, 1)
	// The known pool then has two proofs of one vote, neither of which has all voters.
	must(t, one.Tick(9, false))
	fresh := one.known
	one.known = votePool{}
	prove(2, 3)
	one.fresh.take(&fresh)
	must(t, one.Tick(10, true))
	p, err := one.Propose(2, 3)
	must(t, err)
	if votes := p.Block.Body.Attestations; len(p.votes) != 2 || len(votes) != 1 || votes[0].AggregationBits.Count() != 4 {
		t.Fatalf("%d proofs, votes %+v", len(p.votes), votes)
	}
	if _, err := p.Finish(types.Signature{}); err == nil {
		t.Error("finished a block with a bad signature")
	}
	signature, err := proposal[2].Sign(2, p.Root)
	must(t, err)
	b, err := p.Finish(signature)
	must(t, err)
	must(t, one.AddOwnBlock(b))
	must(t, two.Tick(10, false))
	must(t, two.AddBlock(b))
	if status := two.Status(); status.Head.Root != p.Root || status.Justified.Slot != 1 {
		t.Errorf("%+v", status)
	}
}
