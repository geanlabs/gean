package forkchoice

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// newFuluStore returns a store of a network that has Fulu in epoch 0 and Gloas from epoch 1, which is slot 8, on. It has
// eight voters, and the anchor's payload has hash 1.
func newFuluStore(t *testing.T) *Store {
	t.Helper()
	data, err := os.ReadFile("../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	const never = "_FORK_EPOCH: 18446744073709551615"
	config := strings.NewReplacer("\nGLOAS"+never, "\nGLOAS_FORK_EPOCH: 1", "\nHEZE"+never, "\nHEZE"+never, "\nIZAR"+never, "\nIZAR"+never,
		never, "_FORK_EPOCH: 0").Replace(string(data))
	c, err := types.ParseConfig([]byte(config))
	if err != nil {
		t.Fatal(err)
	}
	var voters []Voter
	for i := range types.ValidatorIndex(8) {
		voters = append(voters, Voter{Index: i, Balance: 32_000_000_000, Active: true, Counts: true})
	}
	anchor := Block{BlockHash: types.Hash32{1}, HasPayload: true}
	s, err := New(c, 0, 0, genesis, anchor, PostState{}, func(izar.Checkpoint) ([]Voter, error) { return voters, nil })
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// add adds a block, whose payload's hash starts with its root's first byte, at a time into its slot.
func (s *Store) add(t *testing.T, root, parent types.Root, slot types.Slot, on types.Hash32, intoMs uint64) {
	t.Helper()
	if at := s.slotStartMs(slot) + intoMs; at > s.timeMs {
		if err := s.OnTick(at); err != nil {
			t.Fatal(err)
		}
	}
	b := &Block{Slot: slot, Proposer: types.ValidatorIndex(slot), ParentRoot: parent, ParentHash: on, BlockHash: types.Hash32{root[0]}, HasPayload: slot < 8}
	post := &PostState{Justified: s.justified, Finalized: s.finalized, UnrealizedJustified: s.justified, UnrealizedFinalized: s.finalized}
	if slot >= 8 {
		post.PTCSize = s.config.PTCSize
	}
	if err := s.AddBlock(root, b, post); err != nil {
		t.Fatalf("block of slot %d: %v", slot, err)
	}
}

func (s *Store) wantHead(t *testing.T, when string, want Node) {
	t.Helper()
	if got := s.Head(); got != want {
		t.Errorf("%s: head %x with status %d, want %x with %d", when, got.Root[:1], got.Status, want.Root[:1], want.Status)
	}
}

// A block of Fulu has no empty node, neither for the first block of Gloas nor for a vote that says so.
func TestHeadOverTheFork(t *testing.T) {
	last, sibling, first := types.Root{7}, types.Root{9}, types.Root{8}
	s := newFuluStore(t)
	s.wantHead(t, "at the anchor", Node{genesis, Full})
	s.add(t, last, genesis, 7, types.Hash32{1}, 5000)
	s.add(t, sibling, genesis, 7, types.Hash32{1}, 5000)
	s.wantHead(t, "with no votes", Node{sibling, Full})
	if err := s.OnTick(s.slotStartMs(9)); err != nil {
		t.Fatal(err)
	}
	// A vote of Gloas for a block of an earlier slot says whether its payload is there.
	target := izar.Checkpoint{Epoch: 1, Root: last}
	for index, voter := range []types.ValidatorIndex{3, 4} {
		data := &izar.AttestationData{Slot: 8, Index: types.CommitteeIndex(index), BeaconBlockRoot: last, Target: target}
		if err := s.CheckAttestation(data, false); err != nil {
			t.Errorf("vote with index %d: %v", index, err)
		}
		if err := s.OnAttestation(data, []types.ValidatorIndex{voter}); err != nil {
			t.Fatal(err)
		}
	}
	if w := s.attestationScores(s.voters)[s.indices[last]]; w[Full] != 64_000_000_000 || w[Empty] != 0 {
		t.Errorf("the last block of Fulu has weights %v", w)
	}
	s.wantHead(t, "with votes", Node{last, Full})

	s.add(t, first, last, 8, types.Hash32{7}, 0)
	s.wantHead(t, "with a block of Gloas", Node{first, Empty})
	if at := s.indices[first]; s.blocks[at].parentStatus != Full {
		t.Error("the first block of Gloas is not on its parent's payload")
	}
	if hash, ok := s.ExecutionHash(s.Head()); !ok || hash != (types.Hash32{7}) {
		t.Errorf("the head's last payload is %x", hash[:1])
	}
	if err := s.OnPayload(first, true); err != nil {
		t.Fatal(err)
	}
	s.wantHead(t, "with its payload", Node{first, Full})
	if s.Optimistic(Node{last, Full}) {
		t.Error("a valid payload does not make those before it valid")
	}
	var statuses []PayloadStatus
	for _, n := range s.Tree() {
		if n.Root == last {
			statuses = append(statuses, n.Status)
		}
	}
	if !slices.Equal(statuses, []PayloadStatus{Pending, Full}) {
		t.Errorf("the last block of Fulu has nodes %v", statuses)
	}
}

// A block of Fulu has until a third of its slot, and one of Gloas until a quarter.
func TestTimelinessOverTheFork(t *testing.T) {
	for _, tt := range []struct {
		slot   types.Slot
		into   uint64
		timely bool
	}{{7, 1999, true}, {7, 2001, false}, {8, 1499, true}, {8, 1501, false}} {
		s, root := newFuluStore(t), types.Root{7}
		s.add(t, root, genesis, tt.slot, types.Hash32{1}, tt.into)
		b := &s.blocks[1]
		if b.attestTimely != tt.timely || (s.proposerBoost == root) != tt.timely {
			t.Errorf("block of slot %d after %d ms: timely %t, boosted %t", tt.slot, tt.into, b.attestTimely, s.proposerBoost == root)
		}
		if b.ptcTimely != (tt.slot >= 8 || tt.timely) {
			t.Errorf("block of slot %d after %d ms: in time for a payload committee: %t", tt.slot, tt.into, b.ptcTimely)
		}
	}
}

// In Fulu an earlier equivocation of the parent's proposer does not take the boost away.
func TestBoostOverTheFork(t *testing.T) {
	for slot, want := range map[types.Slot]bool{3: true, 10: false} {
		s := newFuluStore(t)
		s.add(t, types.Root{2}, genesis, slot-1, types.Hash32{1}, 0)
		s.add(t, types.Root{3}, genesis, slot-1, types.Hash32{1}, 0)
		if slot >= 8 {
			if err := s.OnPayload(types.Root{2}, true); err != nil {
				t.Fatal(err)
			}
		}
		s.add(t, types.Root{4}, types.Root{2}, slot, types.Hash32{2}, 0)
		if got := s.shouldApplyProposerBoost(s.attestationScores(s.voters), s.indices[types.Root{4}]); got != want {
			t.Errorf("block of slot %d has the boost: %t, want %t", slot, got, want)
		}
	}
}

// In Fulu the first vote of an epoch counts, and from Gloas on the last one.
func TestVoteOrderOverTheFork(t *testing.T) {
	a, b := types.Root{2}, types.Root{3}
	for epoch, want := range []types.Root{a, b} {
		s := newFuluStore(t)
		s.add(t, a, genesis, 1, types.Hash32{1}, 5000)
		s.add(t, b, genesis, 1, types.Hash32{1}, 5000)
		if err := s.OnTick(s.slotStartMs(15)); err != nil {
			t.Fatal(err)
		}
		start := types.Slot(epoch * 8)
		for i, root := range []types.Root{a, b} {
			data := &izar.AttestationData{Slot: start + 2 + types.Slot(i), BeaconBlockRoot: root, Target: izar.Checkpoint{Epoch: types.Epoch(epoch)}} //nolint:gosec // 0 or 1
			if err := s.OnAttestation(data, []types.ValidatorIndex{1}); err != nil {
				t.Fatal(err)
			}
		}
		s.wantHead(t, "epoch "+string(rune('0'+epoch)), Node{want, Full})
	}
}

// The verdict on a block of Fulu that is refused for its payload goes for those before it that are not judged yet.
func TestRefusePayload(t *testing.T) {
	a, b := types.Root{2}, types.Root{3}
	for _, tt := range []struct {
		name        string
		parent      types.Hash32
		latestValid types.Hash32
		want        Node
	}{
		{"the parent is valid", types.Hash32{3}, types.Hash32{3}, Node{b, Full}},
		{"one before the parent is", types.Hash32{3}, types.Hash32{2}, Node{a, Full}},
		{"an unknown one is", types.Hash32{3}, types.Hash32{99}, Node{b, Full}},
	} {
		s := newFuluStore(t)
		s.add(t, a, genesis, 1, types.Hash32{1}, 0)
		s.ValidatePayload(types.Hash32{2})
		s.add(t, b, a, 2, types.Hash32{2}, 0)
		if err := s.RefusePayload(types.Hash32{4}, tt.parent, tt.latestValid); err != nil {
			t.Errorf("%s: %v", tt.name, err)
		}
		s.wantHead(t, tt.name, tt.want)
	}
}

// A block of Fulu whose payload is invalid takes nothing with it but what builds on it: its votes go, also for its parent.
func TestInvalidBlockOfFulu(t *testing.T) {
	a, b, sibling := types.Root{2}, types.Root{3}, types.Root{4}
	s := newFuluStore(t)
	s.add(t, a, genesis, 1, types.Hash32{1}, 5000)
	s.add(t, sibling, genesis, 1, types.Hash32{1}, 5000)
	s.add(t, b, a, 2, types.Hash32{2}, 0)
	if err := s.OnTick(s.slotStartMs(4)); err != nil {
		t.Fatal(err)
	}
	for voter, slot := range []types.Slot{2, 3} {
		data := &izar.AttestationData{Slot: slot, BeaconBlockRoot: b}
		if err := s.OnAttestation(data, []types.ValidatorIndex{types.ValidatorIndex(voter)}); err != nil { //nolint:gosec // 0 or 1
			t.Fatal(err)
		}
	}
	s.wantHead(t, "before", Node{b, Full})
	if err := s.InvalidatePayload(types.Hash32{3}, &types.Hash32{2}); err != nil {
		t.Fatal(err)
	}
	if w := s.attestationScores(s.voters); w[s.indices[a]] != [3]types.Gwei{} || w[s.indices[b]] != [3]types.Gwei{} {
		t.Errorf("weights %v", w)
	}
	s.wantHead(t, "after", Node{sibling, Full})
}

// A block of Fulu whose children cannot be the head cannot be it either, as it has no empty node to stop at.
func TestNoHeadBeforeRefusedChildren(t *testing.T) {
	a, b, sibling := types.Root{2}, types.Root{3}, types.Root{4}
	s := newFuluStore(t)
	s.add(t, a, genesis, 1, types.Hash32{1}, 5000)
	s.add(t, sibling, genesis, 1, types.Hash32{1}, 5000)
	s.add(t, b, a, 2, types.Hash32{2}, 5000)
	if err := s.OnTick(s.slotStartMs(32)); err != nil {
		t.Fatal(err)
	}
	if err := s.OnAttestation(&izar.AttestationData{Slot: 2, BeaconBlockRoot: b}, []types.ValidatorIndex{0}); err != nil {
		t.Fatal(err)
	}
	s.wantHead(t, "with votes", Node{b, Full})
	// The votes of the child have too old a source for epoch 4.
	s.justified.Epoch, s.head = 3, nil
	for i := range s.blocks {
		s.blocks[i].unrealized.Epoch = 3
	}
	s.blocks[s.indices[b]].unrealized.Epoch = 1
	s.wantHead(t, "with the child refused", Node{sibling, Full})
}

// The payload that the store started from counts as valid, whatever is said of one after it.
func TestRefusePayloadAfterTheAnchor(t *testing.T) {
	for _, latestValid := range []types.Hash32{{}, {1}, {99}} {
		s := newFuluStore(t)
		if err := s.RefusePayload(types.Hash32{2}, types.Hash32{1}, latestValid); err != nil {
			t.Fatal(err)
		}
		s.add(t, types.Root{3}, genesis, 1, types.Hash32{1}, 0)
		s.wantHead(t, "after a refused block", Node{types.Root{3}, Full})
	}
}

// A payload that is refused in one block is so in another that was imported before it was judged.
func TestRefusePayloadOfAnother(t *testing.T) {
	a := types.Root{2}
	s := newFuluStore(t)
	s.add(t, a, genesis, 1, types.Hash32{1}, 0)
	s.wantHead(t, "not judged", Node{a, Full})
	if err := s.RefusePayload(types.Hash32{2}, types.Hash32{1}, types.Hash32{1}); err != nil {
		t.Fatal(err)
	}
	s.wantHead(t, "refused", Node{genesis, Full})
	// The dead child is no child of the last leaf.
	if leaves := s.ViableLeaves(); len(leaves) != 1 || leaves[0].Node != (Node{genesis, Full}) {
		t.Errorf("leaves %v", leaves)
	}
}

// Without a viable branch, the justified block is the head, and one of Fulu has its payload then too.
func TestNoViableBranchOfFulu(t *testing.T) {
	a := types.Root{2}
	s := newFuluStore(t)
	s.add(t, a, genesis, 1, types.Hash32{1}, 0)
	if err := s.OnTick(s.slotStartMs(40)); err != nil {
		t.Fatal(err)
	}
	s.justified, s.head = izar.Checkpoint{Epoch: 1, Root: a}, nil
	if s.viable()[s.indices[a]][Pending] {
		t.Fatal("the justified block is viable")
	}
	s.wantHead(t, "with nothing viable", Node{a, Full})
}

// Votes of the slot before the current one count for a leaf of Fulu, which has no payload to wait for.
func TestLeafWeightOfFulu(t *testing.T) {
	a := types.Root{2}
	s := newFuluStore(t)
	s.add(t, a, genesis, 1, types.Hash32{1}, 5000)
	if err := s.OnTick(s.slotStartMs(2)); err != nil {
		t.Fatal(err)
	}
	if err := s.OnAttestation(&izar.AttestationData{Slot: 1, BeaconBlockRoot: a}, []types.ValidatorIndex{0}); err != nil {
		t.Fatal(err)
	}
	if leaves := s.ViableLeaves(); len(leaves) != 1 || leaves[0] != (Leaf{Node{a, Full}, 32_000_000_000}) {
		t.Errorf("leaves %v", leaves)
	}
}

// In the first slot of Gloas, two early blocks of the last proposer of Fulu take the boost away, and a late second one does not.
func TestBoostAfterFulu(t *testing.T) {
	for into, want := range map[uint64]bool{0: false, 3000: true} {
		s := newFuluStore(t)
		s.add(t, types.Root{2}, genesis, 7, types.Hash32{1}, 0)
		s.add(t, types.Root{3}, genesis, 7, types.Hash32{1}, into)
		s.add(t, types.Root{4}, types.Root{2}, 8, types.Hash32{2}, 0)
		if got := s.shouldApplyProposerBoost(s.attestationScores(s.voters), s.indices[types.Root{4}]); got != want {
			t.Errorf("with the second block after %d ms: %t, want %t", into, got, want)
		}
	}
}
