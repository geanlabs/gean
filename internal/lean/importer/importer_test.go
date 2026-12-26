package importer

import (
	"errors"
	"slices"
	"testing"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/lean/chain"
	"github.com/geanlabs/gean/internal/lean/leantest"
	"github.com/geanlabs/gean/internal/lean/types"
)

func rootOf(t *testing.T, b *types.SignedBlock) types.Root {
	t.Helper()
	root, err := b.Block.HashTreeRoot()
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func isMissing(err error, root types.Root) bool {
	var missing *chain.Missing
	return errors.As(err, &missing) && missing.Root == root
}

// Blocks, votes and proofs that come before what they need are in the chain once that has come.
func TestWaiting(t *testing.T) {
	t.Parallel()
	n := leantest.New(t, 4, 15)
	one, two := n.Open(t), n.Open(t)
	blocks := n.Extend(t, one, 4)
	leantest.Tick(t, 4, two)
	var wanted []types.Root
	i := New(two, func(types.ValidatorIndex) bool { return true }, func(from peer.ID, root types.Root) {
		if from != "a" {
			t.Errorf("wants a block that %q did not name", from)
		}
		wanted = append(wanted, root)
	})

	vote, other := n.Vote(t, one, 4, 1), n.Vote(t, one, 4, 2)
	for _, v := range []*types.SignedAttestation{vote, other} {
		if err := one.AddVote(v, true); err != nil {
			t.Fatal(err)
		}
	}
	jobs, err := one.Jobs(4, 1, chain.Subnets{Count: 1})
	if err != nil || len(jobs) != 1 {
		t.Fatalf("%d jobs, %v", len(jobs), err)
	}
	proof, err := jobs[0].Run()
	if err != nil {
		t.Fatal(err)
	}

	head := rootOf(t, blocks[3])
	if err := i.Vote("a", vote); !isMissing(err, head) {
		t.Errorf("vote: %v", err)
	}
	if err := i.Proof("a", proof); !isMissing(err, head) {
		t.Errorf("proof: %v", err)
	}
	for _, at := range []int{3, 1, 2} {
		if err := i.Block("a", blocks[at]); !isMissing(err, blocks[at].Block.ParentRoot) {
			t.Errorf("block %d: %v", at, err)
		}
	}
	if want := []types.Root{head, head, rootOf(t, blocks[2]), rootOf(t, blocks[0]), rootOf(t, blocks[1])}; !slices.Equal(wanted, want) {
		t.Errorf("wants %x, not %x", wanted, want)
	}

	// Anyone can make these up, so they do not wait.
	forged := *blocks[3]
	forged.Proof.Proof = blocks[2].Proof.Proof
	if err := i.Block("a", &forged); !errors.Is(err, chain.ErrBlockProof) {
		t.Errorf("forged block: %v", err)
	}
	unsigned := *vote
	unsigned.ValidatorIndex = 3
	if err := i.Vote("a", &unsigned); !errors.Is(err, chain.ErrVoteSignature) {
		t.Errorf("forged vote: %v", err)
	}
	if len(i.blocks.items) != 3 || len(i.votes.items) != 1 || len(i.proofs.items) != 1 {
		t.Errorf("%d blocks, %d votes and %d proofs wait", len(i.blocks.items), len(i.votes.items), len(i.proofs.items))
	}

	if err := i.Block("a", blocks[0]); err != nil {
		t.Fatal(err)
	}
	if got := two.Status().Head.Root; got != head {
		t.Errorf("head %x, not %x", got, head)
	}
	if fresh := two.Fresh(); len(fresh) != 1 || two.Signers(4) != 1 {
		t.Errorf("%d proofs, %d signatures", len(fresh), two.Signers(4))
	}
	if len(i.blocks.items)+len(i.votes.items)+len(i.proofs.items) != 0 {
		t.Error("something still waits")
	}
	if err := i.Block("a", blocks[0]); !errors.Is(err, chain.ErrKnownBlock) {
		t.Errorf("a block again: %v", err)
	}
}

// What is of a slot that is over or far off does not wait.
func TestNotWaiting(t *testing.T) {
	t.Parallel()
	n := leantest.New(t, 4, 15)
	one, two := n.Open(t), n.Open(t)
	blocks := n.Extend(t, one, 3)
	i := New(two, func(types.ValidatorIndex) bool { return false }, func(peer.ID, types.Root) { t.Error("wants a block") })
	if err := i.Block("a", blocks[2]); !isMissing(err, blocks[2].Block.ParentRoot) || len(i.blocks.items) != 0 {
		t.Errorf("%v, %d wait", err, len(i.blocks.items))
	}
}

func TestQueue(t *testing.T) {
	t.Parallel()
	fill := func(keepOld bool) (slots []types.Slot) {
		q := queue{max: 3, keepOld: keepOld}
		for _, slot := range []types.Slot{3, 9, 5, 7, 4} {
			q.add(waiting{slot: slot}, 0)
		}
		for _, w := range q.items {
			slots = append(slots, w.slot)
		}
		q.add(waiting{slot: 8}, 7)
		if want := 1; !keepOld && len(q.items) != want+1 || keepOld && len(q.items) != want {
			t.Errorf("%+v wait after slot 7 was finalized", q.items)
		}
		return slots
	}
	if got := fill(true); !slices.Equal(got, []types.Slot{3, 5, 4}) {
		t.Errorf("kept %v of the oldest", got)
	}
	if got := fill(false); !slices.Equal(got, []types.Slot{9, 5, 7}) {
		t.Errorf("kept %v of the newest", got)
	}
}
