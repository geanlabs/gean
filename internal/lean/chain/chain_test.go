package chain

import (
	"errors"
	"sync"
	"testing"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/lean/genesis"
	"github.com/geanlabs/gean/internal/lean/store"
	"github.com/geanlabs/gean/internal/lean/transition"
	"github.com/geanlabs/gean/internal/lean/types"
	"github.com/geanlabs/gean/internal/lean/xmss"
)

const validators = 4

func newNetwork() *genesis.Config {
	network := &genesis.Config{GenesisTime: 1000, SlotMs: types.DefaultSlotMs}
	for i := range byte(validators) {
		network.Validators = append(network.Validators, types.Validator{
			AttestationPubkey: types.Pubkey{i, 1}, ProposalPubkey: types.Pubkey{i, 2}, Index: types.ValidatorIndex(i),
		})
	}
	return network
}

func open(t *testing.T, network *genesis.Config, db storage.Backend) *Chain {
	t.Helper()
	c, err := Open(network, store.New(db), nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// build makes a block at slot with votes of voters for each of votes.
func build(t *testing.T, c *Chain, parent types.Root, slot types.Slot, votes []types.AttestationData, voters ...int) *types.SignedBlock {
	t.Helper()
	state, err := c.State(parent)
	if err != nil {
		t.Fatal(err)
	}
	state = state.Copy()
	b := types.Block{Slot: slot, ProposerIndex: transition.Proposer(slot, validators), ParentRoot: parent}
	for _, data := range votes {
		bits := types.NewBitlist(validators)
		for _, i := range voters {
			bits.Set(i)
		}
		b.Body.Attestations = append(b.Body.Attestations, types.AggregatedAttestation{AggregationBits: bits, Data: data})
	}
	if err := transition.ApplyBlock(state, &b); err != nil {
		t.Fatal(err)
	}
	if b.StateRoot, err = state.HashTreeRoot(); err != nil {
		t.Fatal(err)
	}
	return &types.SignedBlock{Block: b}
}

func rootOf(t *testing.T, b *types.SignedBlock) types.Root {
	t.Helper()
	root, err := b.Block.HashTreeRoot()
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// extend adds a block to the head for every slot up to last, with the votes of all for the one before.
func extend(t *testing.T, c *Chain, last types.Slot) {
	t.Helper()
	for slot := c.Status().Head.Slot + 1; slot <= last; slot++ {
		var votes []types.AttestationData
		if slot > 1 {
			vote, err := c.Vote(slot - 1)
			must(t, err)
			votes = append(votes, *vote)
		}
		must(t, c.Tick(uint64(slot)*types.IntervalsPerSlot))
		b := build(t, c, c.Status().Head.Root, slot, votes, 0, 1, 2, 3)
		must(t, c.AddOwnBlock(b))
		// Votes of blocks alone do not move the safe block, so these do as if they came as proofs.
		c.safe = c.head
	}
}

func TestLongChain(t *testing.T) {
	network, db := newNetwork(), storage.NewInMemoryBackend()
	c := open(t, network, db)
	genesisRoot := c.Status().Head.Root
	const last = 2*settleSlots + 40
	extend(t, c, last/2)
	early := c.Status()
	voted := c.blocks[c.blocks[early.Head.Root].Parent] // the last block with votes
	side := build(t, c, voted.Parent, early.Head.Slot+1, nil)
	must(t, c.AddOwnBlock(side))
	extend(t, c, last)

	status := c.Status()
	if status.Head.Slot != last || status.Finalized.Slot < last-5 {
		t.Fatalf("status %+v", status)
	}
	if n := len(c.Tree()); n > settleSlots+10 {
		t.Errorf("%d blocks in memory", n)
	}
	if _, ok, err := c.store.Slot(rootOf(t, side)); ok || err != nil {
		t.Errorf("the block that finality left behind is still there: %v", err)
	}
	if err := c.AddOwnBlock(side); !errors.Is(err, ErrUnknownParent) {
		t.Errorf("adding it again: %v", err)
	}
	// The whole chain is there, and all states since the first block of the tree can be made.
	at := status.Head.Root
	for n := 0; at != genesisRoot; n++ {
		b, err := c.store.Block(at)
		if err != nil || b == nil {
			t.Fatalf("block %d before the head: %v", n, err)
		}
		if n%37 == 0 && c.blocks[at] != nil {
			c.states = nil
			state, err := c.State(at)
			must(t, err)
			if root, err := state.HashTreeRoot(); err != nil || root != b.StateRoot {
				t.Errorf("state of slot %d is %x, not %x", b.Slot, root, b.StateRoot)
			}
		}
		at = b.ParentRoot
	}
	// An old block can be the source and target of a vote, a wrong one cannot.
	old, ok, err := c.store.Finalized(20)
	if err != nil || !ok {
		t.Fatal("no finalized block at slot 20", err)
	}
	vote := types.AttestationData{Slot: last, Head: status.Head, Target: status.Head, Source: types.Checkpoint{Root: old, Slot: 20}}
	must(t, c.CheckVote(&vote))
	vote.Source.Slot = 21
	if err := c.CheckVote(&vote); !errors.Is(err, ErrWrongSlot) {
		t.Errorf("vote with a wrong slot: %v", err)
	}

	again := open(t, network, db)
	if got := again.Status(); got.Head != status.Head || got.Justified != status.Justified || got.Finalized != status.Finalized {
		t.Errorf("opened again: %+v, was %+v", got, status)
	}
	extend(t, again, last+3)

	network.GenesisTime++
	if _, err := Open(network, store.New(db), nil); err == nil {
		t.Error("opened the chain of another network")
	}
}

// A chain can start from any trusted state.
func TestStartFromState(t *testing.T) {
	network := newNetwork()
	c := open(t, network, storage.NewInMemoryBackend())
	extend(t, c, 50)
	finalized := c.Status().Finalized
	state, err := c.State(finalized.Root)
	must(t, err)

	db := storage.NewInMemoryBackend()
	other, err := Open(network, store.New(db), state)
	must(t, err)
	if got := other.Status(); got.Head != finalized || got.Justified != finalized || got.Finalized != finalized {
		t.Fatalf("started at %+v, not %+v", got, finalized)
	}
	must(t, other.Tick(50*types.IntervalsPerSlot))
	for _, b := range c.Tree() {
		if b.Slot > finalized.Slot {
			block, err := c.store.SignedBlock(b.Root)
			must(t, err)
			must(t, other.AddOwnBlock(block))
		}
	}
	if got, want := other.Status().Head, c.Status().Head; got != want {
		t.Errorf("head %+v, want %+v", got, want)
	}
	extend(t, other, 60)
	if got := other.Status(); got.Finalized.Slot < 55 {
		t.Errorf("status %+v", got)
	}
	if got := open(t, network, db).Status(); got.Head != other.Status().Head {
		t.Errorf("opened again: %+v", got)
	}
	network.Validators = network.Validators[1:]
	if _, err := Open(network, store.New(storage.NewInMemoryBackend()), state); err == nil {
		t.Error("started from a state of other validators")
	}
}

func TestSignatures(t *testing.T) {
	network := newNetwork()
	var attest, propose []*xmss.Key
	for i := range byte(validators) {
		for _, keys := range []*[]*xmss.Key{&attest, &propose} {
			key, err := xmss.NewKey([32]byte{i, byte(len(attest) - len(propose) + 1)}, 0, 7)
			must(t, err)
			*keys = append(*keys, key)
		}
		network.Validators[i].AttestationPubkey = attest[i].Public()
		network.Validators[i].ProposalPubkey = propose[i].Public()
	}
	c := open(t, network, storage.NewInMemoryBackend())
	extend(t, c, 1)
	must(t, c.Tick(6))
	data, err := c.Vote(1)
	must(t, err)
	root, err := data.HashTreeRoot()
	must(t, err)

	var signatures []xmss.Signature
	voters := types.NewBitlist(validators)
	for i, key := range attest[:3] {
		signature, err := key.Sign(1, root)
		must(t, err)
		vote := &types.SignedAttestation{ValidatorIndex: types.ValidatorIndex(i), Data: *data, Signature: signature}
		must(t, c.AddVote(vote, true))
		vote.ValidatorIndex++
		if err := c.AddVote(vote, true); !errors.Is(err, ErrVoteSignature) {
			t.Errorf("vote of another validator: %v", err)
		}
		vote.ValidatorIndex = 1 << 63
		if err := c.AddVote(vote, true); !errors.Is(err, ErrUnknownVoter) {
			t.Errorf("vote of no validator: %v", err)
		}
		signatures = append(signatures, xmss.Signature{Slot: 1, Message: root, Signature: signature, Key: key.Public()})
		voters.Set(i)
	}
	if c.signatures.total != 3 || len(c.signatures.votes) != 1 {
		t.Errorf("kept %d signatures of %d votes", c.signatures.total, len(c.signatures.votes))
	}

	proof, err := xmss.Prove(signatures, nil, nil)
	must(t, err)
	signed := &types.SignedAggregatedAttestation{Data: *data, Proof: types.SingleMessageAggregate{Participants: voters, Proof: proof}}
	must(t, c.AddProof(signed))
	more := *signed
	more.Proof.Participants = types.NewBitlist(validators)
	for i := range validators {
		more.Proof.Participants.Set(i)
	}
	if err := c.AddProof(&more); !errors.Is(err, ErrVoteProof) {
		t.Errorf("proof that names one voter too many: %v", err)
	}
	more.Proof.Participants = types.NewBitlist(validators)
	if err := c.AddProof(&more); !errors.Is(err, ErrNoVoters) {
		t.Errorf("proof of no voters: %v", err)
	}
	must(t, c.Tick(9))
	if status := c.Status(); status.Safe != status.Head || c.Tree()[1].Weight != 3 {
		t.Errorf("after the votes: %+v", status)
	}

	must(t, c.Tick(10))
	b := build(t, c, c.head, 2, []types.AttestationData{*data}, 0, 1, 2)
	blockRoot := rootOf(t, b)
	signature, err := propose[2].Sign(2, blockRoot)
	must(t, err)
	claim, err := c.claim(root, 1, voters.Indices())
	must(t, err)
	all, err := xmss.Prove([]xmss.Signature{{Slot: 2, Message: blockRoot, Signature: signature, Key: propose[2].Public()}},
		[]xmss.Proof{{Claims: []xmss.Claim{claim}, Data: proof}}, nil)
	must(t, err)
	b.Proof.Proof = proof
	if err := c.AddBlock(b); !errors.Is(err, ErrBlockProof) {
		t.Errorf("block without the proposer's signature: %v", err)
	}
	b.Proof.Proof = all
	must(t, c.AddBlock(b))
	if err := c.AddBlock(b); !errors.Is(err, ErrKnownBlock) {
		t.Errorf("the block again: %v", err)
	}
	if status := c.Status(); status.Head.Root != blockRoot || status.Justified.Slot != 1 {
		t.Errorf("after the block: %+v", status)
	}
	got, err := c.store.SignedBlock(blockRoot)
	if err != nil || len(got.Proof.Proof) != len(all) {
		t.Errorf("block from the store: %v", err)
	}
}

func TestRefusedBlocks(t *testing.T) {
	c := open(t, newNetwork(), storage.NewInMemoryBackend())
	extend(t, c, 3)
	head := c.Status().Head.Root
	vote, err := c.Vote(3)
	must(t, err)
	unknown := build(t, c, head, 4, nil)
	unknown.Block.ParentRoot = types.Root{1}
	badState := build(t, c, head, 4, nil)
	badState.Block.StateRoot = types.Root{1}
	for name, test := range map[string]struct {
		block *types.SignedBlock
		want  error
	}{
		"unknown parent": {unknown, ErrUnknownParent},
		"too early":      {build(t, c, head, 5, nil), ErrBlockTooEarly},
		"repeated votes": {build(t, c, head, 4, []types.AttestationData{*vote, *vote}, 1), ErrRepeatedVotes},
		"wrong state":    {badState, transition.ErrWrongStateRoot},
	} {
		if err := c.AddOwnBlock(test.block); !errors.Is(err, test.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := c.Status().Head.Root; got != head {
		t.Error("the head has changed")
	}
	must(t, c.AddOwnBlock(build(t, c, head, 4, nil)))
}

func TestPools(t *testing.T) {
	bits := func(voters ...int) types.SingleMessageAggregate {
		b := types.NewBitlist(validators)
		for _, i := range voters {
			b.Set(i)
		}
		return types.SingleMessageAggregate{Participants: b}
	}
	a := vote{types.Root{1}, &types.AttestationData{Slot: 1, Head: types.Checkpoint{Root: types.Root{0xa}}}}
	b := vote{types.Root{2}, &types.AttestationData{Slot: 1, Head: types.Checkpoint{Root: types.Root{0xb}}}}
	var p votePool
	p.add(b, bits(0), 10)
	p.add(a, bits(0, 1), 10)
	if heads := p.heads(); len(heads) != 2 || heads[0] != (types.Root{0xb}) || heads[1] != (types.Root{0xa}) {
		t.Errorf("heads %x", heads)
	}
	before := p.votes[1].Proofs
	p.add(a, bits(1), 10)
	p.add(a, bits(2, 3), 10)
	p.add(a, bits(1, 2, 3), 10)
	if len(p.votes[1].Proofs) != 2 || len(before) != 1 || before[0].Participants.Count() != 2 {
		t.Errorf("proofs %+v, before %+v", p.votes[1].Proofs, before)
	}
	p.add(vote{types.Root{3}, a.data}, bits(0), 3)
	if len(p.votes) != 2 || p.votes[0].Root != a.root {
		t.Errorf("over the limit: %+v", p.votes)
	}

	var s signaturePool
	for i := range maxSignatures + 1 {
		s.add(vote{types.Root{byte(i), byte(i >> 8), 1}, a.data}, 0, types.Signature{})
	}
	if s.total != maxSignatures || len(s.votes) != maxSignatures {
		t.Errorf("%d signatures of %d votes", s.total, len(s.votes))
	}
}

func TestConcurrentUse(t *testing.T) {
	c := open(t, newNetwork(), storage.NewInMemoryBackend())
	var wg sync.WaitGroup
	done := make(chan struct{})
	for range 3 {
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				status := c.Status()
				if _, err := c.State(status.Head.Root); err != nil {
					t.Error(err)
				}
				c.Tree()
				if vote, err := c.Vote(status.Head.Slot); err != nil {
					t.Error(err)
				} else if err := c.CheckVote(vote); err != nil && !errors.Is(err, ErrVoteBeforeHead) {
					t.Error(err)
				}
			}
		})
	}
	for slot := types.Slot(1); slot < 60; slot++ {
		must(t, c.Tick(uint64(slot)*types.IntervalsPerSlot))
		must(t, c.AddOwnBlock(build(t, c, c.Status().Head.Root, slot, nil)))
	}
	close(done)
	wg.Wait()
}

func TestTickAndVote(t *testing.T) {
	c := open(t, newNetwork(), storage.NewInMemoryBackend())
	extend(t, c, 10)
	data, err := c.Vote(10)
	must(t, err)
	voters := types.NewBitlist(validators)
	voters.Set(0)
	proof := &types.SignedAggregatedAttestation{Data: *data, Proof: types.SingleMessageAggregate{Participants: voters}}

	must(t, c.AddOwnProof(proof))
	must(t, c.Tick(53))
	if len(c.Fresh()) != 1 || len(c.Known()) != 0 {
		t.Error("took votes before interval 4")
	}
	must(t, c.Tick(54))
	if len(c.Fresh()) != 0 || len(c.Known()) != 1 {
		t.Error("did not take votes at interval 4")
	}
	voters = types.NewBitlist(validators)
	voters.Set(1)
	proof.Proof.Participants = voters
	must(t, c.AddOwnProof(proof))
	must(t, c.AcceptVotes())
	if known := c.Known(); len(c.Fresh()) != 0 || len(known) != 1 || len(known[0].Proofs) != 2 {
		t.Error("did not take votes to propose")
	}
	if c.known.latest[1].data == &proof.Data {
		t.Error("the latest vote keeps the proof that it came with")
	}

	// The safe block is so far back that the target would be before the source.
	c.safe = c.tree.Blocks()[0].Root
	vote, err := c.Vote(11)
	must(t, err)
	if vote.Source.Slot != 9 || vote.Target != vote.Source || vote.Head.Slot != 10 {
		t.Errorf("vote %+v", vote)
	}

	// Making a state leaves the one that it is made from as it was.
	parent := c.blocks[c.head].Parent
	before, err := c.State(parent)
	must(t, err)
	root, err := before.HashTreeRoot()
	must(t, err)
	c.states = nil
	c.states.add(parent, before)
	if _, err := c.State(c.head); err != nil {
		t.Fatal(err)
	}
	if after, err := before.HashTreeRoot(); err != nil || after != root {
		t.Error("the parent's state has changed")
	}
}
