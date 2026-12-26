package forkchoice

import (
	"bytes"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

const (
	unit   = types.Gwei(100) // each voter's balance
	slotMs = 1000
)

var (
	genesis = types.Root{1}
	parent  = types.Root{2}
	child   = types.Root{3}
	other   = types.Root{4}
)

// newStore returns a store of eight voters at slot, so a slot's committee weighs one voter, with the
// chain genesis <- parent (slot 1) <- child (slot 2), and other (slot 1) beside parent. No block
// builds on a payload.
func newStore(slot types.Slot) *Store {
	s := &Store{
		config: &types.Config{
			SlotsPerEpoch: 8, SlotDurationMs: slotMs, EffectiveBalanceIncrement: 1, ProposerScoreBoost: 40,
			ReorgHeadWeightThreshold: 20, ReorgParentWeightThreshold: 160, ReorgMaxEpochsSinceFinalization: 2,
			ProposerReorgCutoffBPS: 1667, MinSeedLookahead: 1,
		},
		justified:   izar.Checkpoint{Root: genesis},
		finalized:   izar.Checkpoint{Root: genesis},
		timeMs:      uint64(slot) * slotMs,
		votersTotal: 8 * unit,
		messages:    make([]message, 8),
		payloads:    map[types.Hash32]payloadState{},
		blocks: []block{
			{root: genesis, parent: -1},
			{root: parent, slot: 1, proposer: 1},
			{root: other, slot: 1, proposer: 2},
			{root: child, slot: 2, proposer: 3, parent: 1},
		},
		indices: map[types.Root]int{genesis: 0, parent: 1, other: 2, child: 3},
	}
	for i := range types.ValidatorIndex(8) {
		s.voters = append(s.voters, Voter{Index: i, Balance: unit, Counts: true})
	}
	return s
}

func (s *Store) vote(t *testing.T, slot types.Slot, root types.Root, voters ...types.ValidatorIndex) {
	t.Helper()
	if err := s.OnAttestation(&izar.AttestationData{Slot: slot, BeaconBlockRoot: root}, voters); err != nil {
		t.Fatal(err)
	}
}

func TestHeadCountsEachVoterOnce(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *Store)
		want  types.Root
	}{
		{"the heavier branch", func(t *testing.T, s *Store) {
			s.vote(t, 2, child, 0)
			s.vote(t, 1, other, 1, 2)
		}, other},
		{"a later vote replaces an earlier one", func(t *testing.T, s *Store) {
			s.vote(t, 1, other, 0, 1)
			s.vote(t, 2, child, 0, 1)
		}, child},
		{"a second vote of one slot does not", func(t *testing.T, s *Store) {
			s.vote(t, 2, child, 0)
			s.vote(t, 2, other, 0)
		}, child},
		{"a slashed voter does not count", func(t *testing.T, s *Store) {
			s.vote(t, 2, child, 0)
			s.vote(t, 1, other, 1, 2)
			s.voters[1].Counts, s.voters[2].Counts = false, false
		}, child},
		{"an equivocating voter does not count", func(t *testing.T, s *Store) {
			s.vote(t, 2, child, 0)
			s.vote(t, 1, other, 1, 2)
			s.OnEquivocation([]types.ValidatorIndex{1, 2})
		}, child},
		{"a validator outside the core does not count", func(t *testing.T, s *Store) {
			s.vote(t, 2, child, 0)
			s.vote(t, 1, other, 8, 9)
		}, child},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(5)
			tc.setup(t, s)
			if got := s.Head(); got != (Node{tc.want, Empty}) {
				t.Errorf("head %x status %d, want %x", got.Root[:1], got.Status, tc.want[:1])
			}
		})
	}
}

// The reference tests give an equivocating block both kinds of timeliness, so they cannot tell which
// one the rule reads, and no weak head of theirs has equivocating voters.
func TestShouldApplyProposerBoost(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *Store)
		want  bool
	}{
		{"weak parent, no equivocation", func(*testing.T, *Store) {}, true},
		{"weak parent, early equivocation", func(_ *testing.T, s *Store) {
			s.blocks[2].proposer, s.blocks[2].ptcTimely = 1, true
		}, false},
		{"weak parent, equivocation after the committee's deadline", func(_ *testing.T, s *Store) {
			s.blocks[2].proposer = 1
		}, true},
		{"strong parent, early equivocation", func(t *testing.T, s *Store) {
			s.blocks[2].proposer, s.blocks[2].ptcTimely = 1, true
			s.vote(t, 1, parent, 0)
		}, true},
		{"parent made strong by equivocating voters", func(t *testing.T, s *Store) {
			s.blocks[2].proposer, s.blocks[2].ptcTimely = 1, true
			s.blocks[1].committee = []types.ValidatorIndex{0}
			s.OnEquivocation([]types.ValidatorIndex{0})
		}, true},
		{"parent made strong by an equivocating validator that is not active", func(t *testing.T, s *Store) {
			s.blocks[2].proposer, s.blocks[2].ptcTimely = 1, true
			s.blocks[1].committee = []types.ValidatorIndex{0}
			s.voters[0].Counts = false
			s.OnEquivocation([]types.ValidatorIndex{0})
		}, true},
		{"parent of an earlier slot, early equivocation", func(_ *testing.T, s *Store) {
			s.blocks[2].proposer, s.blocks[2].ptcTimely = 1, true
			s.blocks[3].slot = 3
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(2)
			tc.setup(t, s)
			if got := s.shouldApplyProposerBoost(s.attestationScores(s.voters), s.indices[child]); got != tc.want {
				t.Errorf("got %t, want %t", got, tc.want)
			}
		})
	}
}

// No reference case at the pin covers get_proposer_head.
func TestProposerHead(t *testing.T) {
	head := Node{child, Empty}
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *Store)
		slot  types.Slot
		want  types.Root
	}{
		{"late and weak head, strong parent", func(*testing.T, *Store) {}, 3, parent},
		{"timely head", func(_ *testing.T, s *Store) { s.blocks[3].attestTimely = true }, 3, child},
		{"head with votes", func(t *testing.T, s *Store) { s.vote(t, 2, child, 7) }, 3, child},
		{"weak parent", func(_ *testing.T, s *Store) { s.messages[1].voted = false }, 3, child},
		{"head two slots back", func(*testing.T, *Store) {}, 4, child},
		{"parent two slots before the head", func(_ *testing.T, s *Store) { s.blocks[1].slot = 0 }, 3, child},
		{"parent would justify less", func(_ *testing.T, s *Store) { s.blocks[3].unrealized.Epoch = 1 }, 3, child},
		{"proposing late", func(_ *testing.T, s *Store) { s.timeMs += 168 }, 3, child},
		{"proposing late on an equivocation", func(_ *testing.T, s *Store) {
			s.timeMs += 168
			s.blocks[2].slot, s.blocks[2].proposer = 2, 3
		}, 3, parent},
		{"head holds the boost", func(_ *testing.T, s *Store) { s.proposerBoost = child }, 3, child},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(3)
			s.vote(t, 1, parent, 0, 1)
			tc.setup(t, s)
			if got := s.ProposerHead(head, tc.slot); got != (Node{tc.want, Empty}) {
				t.Errorf("got %x status %d, want %x", got.Root[:1], got.Status, tc.want[:1])
			}
		})
	}
}

func TestShouldBuildOnFull(t *testing.T) {
	no := []PayloadVote{VotedNo, VotedNo, VotedNo, NotVoted}
	half := []PayloadVote{VotedNo, VotedNo, NotVoted, NotVoted}
	for _, tc := range []struct {
		name                      string
		status                    PayloadStatus
		slot                      types.Slot
		timeliness, dataAvailable []PayloadVote
		want                      bool
	}{
		{"no votes against", Full, 3, half, half, true},
		{"voted late", Full, 3, no, half, false},
		{"voted unavailable", Full, 3, half, no, false},
		{"empty head", Empty, 3, half, half, false},
		{"older full head", Full, 4, no, no, true},
		{"older empty head", Empty, 4, half, half, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(tc.slot)
			b := &s.blocks[s.indices[child]]
			b.imported, b.timeliness, b.dataAvailable = true, tc.timeliness, tc.dataAvailable
			if got := s.ShouldBuildOnFull(Node{child, tc.status}, tc.slot); got != tc.want {
				t.Errorf("got %t, want %t", got, tc.want)
			}
		})
	}
}

func TestPrune(t *testing.T) {
	s := newStore(5)
	s.vote(t, 1, other, 0)
	s.vote(t, 2, child, 1)
	if dropped := s.Prune(); dropped != nil {
		t.Fatalf("dropped %d blocks with nothing finalized", len(dropped))
	}
	s.justified.Root, s.finalized.Root = parent, parent
	if got := s.Prune(); !slices.Equal(got, []types.Root{genesis, other}) {
		t.Fatalf("dropped %x, want genesis and other", got)
	}
	if got := s.Head(); got != (Node{child, Empty}) {
		t.Errorf("head %x, want child", got.Root[:1])
	}
	if got := s.attestationScores(s.voters)[s.indices[parent]][Pending]; got != unit {
		t.Errorf("finalized block weighs %d, want the one vote on its branch, %d", got, unit)
	}
	// The voter whose block is gone can still vote again.
	s.vote(t, 3, child, 0)
	if got := s.attestationScores(s.voters)[s.indices[child]][Pending]; got != 2*unit {
		t.Errorf("child weighs %d, want %d", got, 2*unit)
	}
}

// A proposer's other block counts against it even once finality has dropped that block.
func TestPrunedEquivocation(t *testing.T) {
	twin := types.Root{5}
	s := newStore(2)
	// The weak parent of the boosted child has a twin off the finalized chain.
	s.blocks = []block{
		{root: genesis, parent: -1},
		{root: other, slot: 1, proposer: 2},
		{root: parent, slot: 2, proposer: 1, parent: 1, ptcTimely: true},
		{root: twin, slot: 2, proposer: 1, ptcTimely: true},
		{root: child, slot: 3, proposer: 3, parent: 2},
	}
	s.indices = map[types.Root]int{genesis: 0, other: 1, parent: 2, twin: 3, child: 4}
	s.finalized.Root, s.justified.Root = other, other
	if got := s.Prune(); !slices.Equal(got, []types.Root{genesis, twin}) {
		t.Fatalf("dropped %x, want genesis and the twin", got)
	}
	if s.shouldApplyProposerBoost(s.attestationScores(s.voters), s.indices[child]) {
		t.Error("boosted a block on a weak parent whose proposer equivocated")
	}
	if !s.isProposerEquivocation(s.indices[parent]) {
		t.Error("the twin was forgotten")
	}
	if s.isProposerEquivocation(s.indices[child]) {
		t.Error("child's proposer made one block")
	}
	s.finalized.Root = child
	if s.Prune(); slices.ContainsFunc(s.pruned, func(b prunedBlock) bool { return b.slot < 3 }) {
		t.Error("kept a dropped block older than the finalized one")
	}
}

func TestCouldBeCheckpoint(t *testing.T) {
	s := newStore(20)
	for _, tt := range []struct {
		name  string
		root  types.Root
		epoch types.Epoch
		want  bool
	}{
		{"block at the epoch's start", genesis, 0, true},
		{"block after the epoch's start", parent, 0, false},
		{"tip", child, 2, true},
		{"block whose chain moved on before the epoch", parent, 2, false},
		{"unknown block", types.Root{9}, 2, false},
	} {
		if got := s.CouldBeCheckpoint(izar.Checkpoint{Epoch: tt.epoch, Root: tt.root}); got != tt.want {
			t.Errorf("%s: %t, want %t", tt.name, got, tt.want)
		}
	}
	for _, slot := range []types.Slot{16, 17} {
		s.blocks[3].slot = slot
		if !s.CouldBeCheckpoint(izar.Checkpoint{Epoch: 2, Root: parent}) {
			t.Errorf("the last block before the epoch cannot be its checkpoint with the next in slot %d", slot)
		}
	}
}

// With its ancestors pruned, the oldest block must not pass for the target of an epoch before it.
func TestCheckAttestationTargetAfterItsEpoch(t *testing.T) {
	s := newStore(20)
	s.blocks, s.indices = []block{{root: parent, slot: 3, parent: -1}}, map[types.Root]int{parent: 0}
	data := &izar.AttestationData{Slot: 5, BeaconBlockRoot: parent, Target: izar.Checkpoint{Root: parent}}
	if err := s.CheckAttestation(data, true); err == nil {
		t.Error("took a block of slot 3 as the target of epoch 0")
	}
}

// forkedConfig is newStore's config on a network that starts Izar at epoch.
func forkedConfig(t *testing.T, epoch string) *types.Config {
	t.Helper()
	data, err := os.ReadFile("../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := types.ParseConfig(bytes.Replace(data, []byte("IZAR_FORK_EPOCH: 18446744073709551615"), []byte("IZAR_FORK_EPOCH: "+epoch), 1))
	if err != nil {
		t.Fatal(err)
	}
	c.SlotDurationMs = slotMs
	return c
}

// Izar counts other voters than the forks before it, also if nothing new is justified. A checkpoint from before Izar has
// its voters from the state that Izar starts from.
func TestIzarChangesTheVoters(t *testing.T) {
	s := newStore(14)
	s.config = forkedConfig(t, "2")
	var asked []izar.Checkpoint
	fail := errors.New("no state")
	s.votersAt = func(at izar.Checkpoint) ([]Voter, error) {
		asked = append(asked, at)
		return []Voter{{Index: 1, Balance: unit, Counts: true}}, fail
	}
	// What fails here is no reason to stop the clock. It is tried again an epoch later.
	s.voted = true
	if err := s.OnTick(16 * slotMs); err != nil || s.CurrentSlot() != 16 || len(s.voters) != 8 {
		t.Fatalf("at slot %d with %d voters: %v", s.CurrentSlot(), len(s.voters), err)
	}
	fail = nil
	if err := s.OnTick(24 * slotMs); err != nil {
		t.Fatal(err)
	}
	want := izar.Checkpoint{Epoch: 2, Root: genesis}
	if !slices.Equal(asked, []izar.Checkpoint{want, want}) || len(s.voters) != 1 || s.votersTotal != s.config.EffectiveBalanceIncrement {
		t.Errorf("asked for %v, and has %d voters of %d", asked, len(s.voters), s.votersTotal)
	}
}

// The boost of a block needs the voters too.
func TestBoostReadsLateVoters(t *testing.T) {
	for name, boosted := range map[string]bool{"boost before": true, "boost after": false} {
		s, asked := newStore(16), 0
		s.config = forkedConfig(t, "2")
		s.votersAt = func(izar.Checkpoint) ([]Voter, error) { asked++; return nil, nil }
		if boosted {
			s.proposerBoost = child
		}
		if err := s.loadVoters(s.justified, 2); err != nil || (asked == 1) != boosted {
			t.Fatalf("%s: asked %d times, %v", name, asked, err)
		}
		s.blocks[3].attestTimely = true
		s.updateProposerBoost(3, 3)
		if s.proposerBoost != child || asked != 1 {
			t.Errorf("%s: asked %d times for the voters, with a boost for %x", name, asked, s.proposerBoost)
		}
	}
}

func TestAttestationTargetFromBeforeIzar(t *testing.T) {
	data := &izar.AttestationData{Slot: 9, BeaconBlockRoot: child, Target: izar.Checkpoint{Epoch: 1, Root: child}}
	for slot, want := range map[types.Slot]bool{15: true, 16: false} {
		s := newStore(slot)
		s.config = forkedConfig(t, "2")
		if err := s.CheckAttestation(data, false); (err == nil) != want {
			t.Errorf("at slot %d: %v, want it taken: %t", slot, err, want)
		}
	}
}

// A narrow majority of the payload committee extends a payload that the next proposer left out only before Izar.
func TestPayloadVoteMargin(t *testing.T) {
	for epoch, want := range map[string]bool{"0": false, "1": true} {
		s := newStore(3)
		s.config = forkedConfig(t, epoch)
		b := &s.blocks[3]
		b.imported = true
		b.timeliness = slices.Concat(slices.Repeat([]PayloadVote{VotedYes}, 9), slices.Repeat([]PayloadVote{VotedNo}, 7))
		b.dataAvailable = b.timeliness
		next := types.Root{5}
		s.indices[next] = len(s.blocks)
		s.blocks = append(s.blocks, block{root: next, slot: 3, parent: 3})
		s.proposerBoost = next
		if got := s.shouldExtendPayload(3); got != want {
			t.Errorf("Izar at epoch %s: extends the payload: %t, want %t", epoch, got, want)
		}
	}
}

func TestTickThatFailsIsRetried(t *testing.T) {
	s := newStore(7)
	s.unrealizedJustified = izar.Checkpoint{Epoch: 1, Root: child}
	fail := errors.New("no state")
	s.votersAt = func(izar.Checkpoint) ([]Voter, error) { return nil, fail }
	if err := s.OnTick(8 * slotMs); !errors.Is(err, fail) {
		t.Fatalf("err = %v, want %v", err, fail)
	}
	fail = nil
	if err := s.OnTick(8 * slotMs); err != nil || s.Justified().Epoch != 1 {
		t.Errorf("justified epoch %d, err %v, want epoch 1", s.Justified().Epoch, err)
	}
}

// newPayloadStore returns the chain genesis <- parent <- child <- tip, each block on the payload of
// the one before, and other on parent without its payload. A block's payload has its root as hash.
func newPayloadStore(state payloadState) (s *Store, tip types.Root) {
	tip = types.Root{5}
	s = newStore(8)
	hash := func(root types.Root) types.Hash32 { return types.Hash32(root) }
	s.blocks = []block{
		{root: genesis, parent: -1, imported: true, blockHash: hash(genesis), parentHash: types.Hash32{0xff}},
		{root: parent, slot: 1, parentStatus: Full, imported: true, blockHash: hash(parent), parentHash: hash(genesis)},
		{root: child, slot: 2, parent: 1, parentStatus: Full, imported: true, blockHash: hash(child), parentHash: hash(parent)},
		{root: tip, slot: 3, parent: 2, parentStatus: Full, imported: true, blockHash: hash(tip), parentHash: hash(child)},
		{root: other, slot: 3, parent: 1, blockHash: hash(other), parentHash: hash(genesis)},
	}
	s.indices = map[types.Root]int{genesis: 0, parent: 1, child: 2, tip: 3, other: 4}
	s.payloads = map[types.Hash32]payloadState{
		hash(genesis): valid, hash(parent): state, hash(child): state, hash(tip): state,
	}
	return s, tip
}

func TestValidatePayload(t *testing.T) {
	s, tip := newPayloadStore(optimistic)
	for _, n := range []Node{{tip, Full}, {tip, Empty}, {parent, Full}} {
		if !s.Optimistic(n) {
			t.Errorf("%x is not optimistic", n.Root[:1])
		}
	}
	if s.Optimistic(Node{parent, Empty}) || s.Optimistic(Node{other, Pending}) {
		t.Error("a node on the valid genesis payload is optimistic")
	}
	s.ValidatePayload(types.Hash32(child))
	if s.Optimistic(Node{parent, Full}) || s.Optimistic(Node{child, Full}) {
		t.Error("a valid payload left one it builds on optimistic")
	}
	if !s.Optimistic(Node{tip, Full}) {
		t.Error("a valid payload made one that builds on it valid")
	}
	if hash, ok := s.ExecutionHash(Node{other, Empty}); !ok || hash != types.Hash32(genesis) {
		t.Errorf("other's last payload is %x, want genesis's", hash[:1])
	}
}

func TestInvalidatePayload(t *testing.T) {
	afterGenesis, unknown := types.Hash32(genesis), types.Hash32{0xee}
	for _, tt := range []struct {
		name        string
		latestValid *types.Hash32
		want        []types.Root // whose payloads are invalid, tip's aside
		head        Node
	}{
		{"alone", nil, nil, Node{Root: types.Root{5}, Status: Empty}},
		{"unknown ancestor", &unknown, nil, Node{Root: types.Root{5}, Status: Empty}},
		{"back to genesis", &afterGenesis, []types.Root{parent, child}, Node{Root: other, Status: Empty}},
	} {
		s, tip := newPayloadStore(optimistic)
		s.vote(t, 4, tip, 0, 1, 2)
		s.vote(t, 4, other, 3)
		if err := s.InvalidatePayload(types.Hash32(tip), tt.latestValid); err != nil {
			t.Fatal(err)
		}
		for _, root := range []types.Root{parent, child, tip} {
			want := root == tip || slices.Contains(tt.want, root)
			if got := s.payloads[types.Hash32(root)] == invalid; got != want {
				t.Errorf("%s: payload of %x invalid: %t, want %t", tt.name, root[:1], got, want)
			}
		}
		if got := s.Head(); got != tt.head {
			t.Errorf("%s: head %x/%d, want %x/%d", tt.name, got.Root[:1], got.Status, tt.head.Root[:1], tt.head.Status)
		}
		if err := s.OnPayload(tip, true); !errors.Is(err, ErrInvalidPayload) {
			t.Errorf("%s: importing the payload again: %v", tt.name, err)
		}
		// A block may not build on the payload, nor on a block that does.
		b := &Block{Slot: 5, ParentRoot: tip, ParentHash: types.Hash32(tip)}
		if err := s.CheckBlock(types.Root{6}, b); !errors.Is(err, ErrInvalidPayload) {
			t.Errorf("%s: block on the payload: %v", tt.name, err)
		}
		b.ParentHash = types.Hash32(child)
		if err := s.CheckBlock(types.Root{6}, b); errors.Is(err, ErrInvalidPayload) != (tt.want != nil) {
			t.Errorf("%s: block beside the payload: %v", tt.name, err)
		}
	}
}

func TestInvalidPayloadLosesItsWeight(t *testing.T) {
	s, tip := newPayloadStore(optimistic)
	s.vote(t, 4, tip, 0, 1, 2)
	s.vote(t, 4, other, 3)
	s.proposerBoost = tip
	if err := s.InvalidatePayload(types.Hash32(parent), nil); err != nil {
		t.Fatal(err)
	}
	w := s.attestationScores(s.voters)
	s.addProposerBoost(w)
	if got := w[s.indices[parent]][Pending]; got != unit {
		t.Errorf("parent weighs %d, want only the vote beside its payload, %d", got, unit)
	}
}

func TestValidPayloadStaysValid(t *testing.T) {
	s, tip := newPayloadStore(valid)
	if err := s.InvalidatePayload(types.Hash32(tip), nil); err == nil {
		t.Error("a valid payload became invalid")
	}
	if got := s.Head(); got != (Node{tip, Full}) {
		t.Errorf("head %x/%d, want the tip's payload", got.Root[:1], got.Status)
	}
	// The payloads that were not judged valid are invalid all the same.
	s.payloads[types.Hash32(tip)] = optimistic
	after := types.Hash32(genesis)
	if err := s.InvalidatePayload(types.Hash32(tip), &after); err == nil {
		t.Error("a valid payload became invalid")
	}
	if got := s.Head(); got != (Node{tip, Empty}) {
		t.Errorf("head %x/%d, want the tip without its payload", got.Root[:1], got.Status)
	}
}

// The status belongs to the payload, whichever blocks commit to it and in whatever order verdicts come.
func TestInvalidatePayloadByHash(t *testing.T) {
	afterGenesis, none := types.Hash32(genesis), types.Hash32{}
	twin := types.Root{9}
	for _, tt := range []struct {
		name string
		do   func(s *Store, tip types.Hash32) error
		head Node
	}{
		{"a second verdict that reaches further back", func(s *Store, tip types.Hash32) error {
			if err := s.InvalidatePayload(tip, nil); err != nil {
				return err
			}
			return s.InvalidatePayload(tip, &afterGenesis)
		}, Node{other, Empty}},
		{"a verdict on arrival", func(s *Store, tip types.Hash32) error {
			s.blocks[3].imported = false
			delete(s.payloads, tip)
			return s.OnInvalidPayload(types.Root(tip), afterGenesis)
		}, Node{other, Empty}},
		{"no valid ancestor", func(s *Store, tip types.Hash32) error {
			delete(s.payloads, afterGenesis) // nothing is known of the anchor's payload
			return s.InvalidatePayload(tip, &none)
		}, Node{other, Empty}},
		{"two blocks with one payload", func(s *Store, tip types.Hash32) error {
			s.blocks = append(s.blocks, block{root: twin, slot: 1, parentStatus: Full, imported: true,
				blockHash: types.Hash32(parent), parentHash: afterGenesis})
			s.indices[twin] = 5
			err := s.OnAttestation(&izar.AttestationData{Slot: 4, Index: 1, BeaconBlockRoot: twin},
				[]types.ValidatorIndex{4, 5, 6, 7})
			if err != nil {
				return err
			}
			return s.InvalidatePayload(tip, &afterGenesis)
		}, Node{twin, Empty}},
	} {
		s, tip := newPayloadStore(optimistic)
		s.vote(t, 4, tip, 0, 1, 2)
		if err := tt.do(s, types.Hash32(tip)); err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if got := s.Head(); got != tt.head {
			t.Errorf("%s: head %x/%d, want %x/%d", tt.name, got.Root[:1], got.Status, tt.head.Root[:1], tt.head.Status)
		}
	}
}

// Before a block's payload arrives its hash is only a claim. A block on an invalid payload that claims
// the hash of another chain's must not take that chain down with it.
func TestClaimedPayloadHash(t *testing.T) {
	s, tip := newPayloadStore(optimistic)
	bad, claimant := types.Root{8}, types.Root{9}
	s.blocks = append(s.blocks,
		block{root: bad, slot: 1, parentStatus: Full, imported: true, blockHash: types.Hash32(bad), parentHash: types.Hash32(genesis)},
		block{root: claimant, slot: 2, parent: 5, parentStatus: Full, blockHash: types.Hash32(child), parentHash: types.Hash32(bad)})
	s.indices[bad], s.indices[claimant] = 5, 6
	s.payloads[types.Hash32(bad)] = optimistic
	if err := s.InvalidatePayload(types.Hash32(bad), nil); err != nil {
		t.Fatal(err)
	}
	s.vote(t, 4, tip, 0)
	if head := s.Head(); head != (Node{tip, Empty}) {
		t.Errorf("head %x/%d, want the tip", head.Root[:1], head.Status)
	}
	if err := s.OnPayload(claimant, true); !errors.Is(err, ErrInvalidPayload) {
		t.Errorf("payload of a block on an invalid one: %v", err)
	}
}

func TestOptimisticAfterPruning(t *testing.T) {
	s, _ := newPayloadStore(optimistic)
	s.justified.Root, s.finalized.Root = child, child
	s.Prune()
	if !s.Optimistic(Node{child, Empty}) {
		t.Error("the finalized block's chain is no longer optimistic")
	}
	s.ValidatePayload(types.Hash32(child))
	if s.Optimistic(Node{child, Empty}) {
		t.Error("the finalized block's chain is still optimistic")
	}
}

func TestOptimisticWithNoViableBranch(t *testing.T) {
	s, _ := newPayloadStore(valid)
	s.payloads[types.Hash32(child)], s.payloads[types.Hash32{5}] = optimistic, optimistic
	s.justified.Root = child
	if err := s.InvalidatePayload(types.Hash32(child), nil); err != nil {
		t.Fatal(err)
	}
	if head := s.Head(); head != (Node{child, Empty}) || s.Optimistic(head) {
		t.Errorf("head %x/%d, want the justified block, on a valid payload", head.Root[:1], head.Status)
	}
	s, _ = newPayloadStore(optimistic)
	s.justified.Root = child
	if err := s.InvalidatePayload(types.Hash32(parent), nil); err != nil {
		t.Fatal(err)
	}
	if !s.Optimistic(s.Head()) {
		t.Error("the head is not optimistic with every branch invalid")
	}
	if _, ok := s.ExecutionHash(s.Head()); ok {
		t.Error("the head's last payload is an invalid one")
	}
}

// Every change that the head depends on makes it computed again.
func TestHeadFollowsEveryChange(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name   string
		setup  func(*Store)
		change func(*Store)
	}{
		{"votes", nil, func(s *Store) { s.vote(t, 1, other, 0, 1) }},
		{"equivocation", func(s *Store) { s.vote(t, 1, other, 0, 1); s.vote(t, 2, child, 2) },
			func(s *Store) { s.OnEquivocation([]types.ValidatorIndex{0, 1}) }},
		{"payload", nil, func(s *Store) { check(s.OnPayload(child, true)) }},
		{"payload that is yet to be judged", nil, func(s *Store) { check(s.OnPayload(child, false)) }},
		{"invalid payload", func(s *Store) { check(s.OnPayload(child, false)) },
			func(s *Store) { check(s.InvalidatePayload(s.blocks[3].blockHash, nil)) }},
		{"block", nil, func(s *Store) {
			check(s.AddBlock(types.Root{5}, &Block{Slot: 4, ParentRoot: child, ParentHash: types.Hash32{0xff}}, &PostState{}))
		}},
		{"tick", func(s *Store) { s.vote(t, 1, other, 0); s.proposerBoost = child; s.config.ProposerScoreBoost = 200 },
			func(s *Store) { check(s.OnTick(6 * slotMs)) }},
		{"new voters", func(s *Store) { s.vote(t, 1, other, 0); s.vote(t, 2, child, 1, 2) }, func(s *Store) {
			s.votersAt = func(izar.Checkpoint) ([]Voter, error) { return []Voter{{Index: 0, Balance: unit, Counts: true}}, nil }
			check(s.loadVoters(s.justified, 0))
		}},
		{"payload votes", func(s *Store) {
			s.config = forkedConfig(t, "9")
			check(s.OnPayload(child, true))
			s.blocks[3].slot = 4
			s.blocks[3].timeliness, s.blocks[3].dataAvailable = make([]PayloadVote, 1), make([]PayloadVote, 1)
			s.indices[types.Root{5}] = len(s.blocks)
			s.blocks = append(s.blocks, block{root: types.Root{5}, slot: 5, parent: 3, parentHash: types.Hash32{0xff}})
			s.proposerBoost = types.Root{5}
		}, func(s *Store) {
			check(s.OnPayloadVote(&izar.PayloadAttestationData{BeaconBlockRoot: child, Slot: 4, PayloadPresent: true, BlobDataAvailable: true}, []int{0}))
		}},
	} {
		s := newStore(5)
		for i := range s.blocks {
			s.blocks[i].blockHash = types.Hash32(s.blocks[i].root)
		}
		s.vote(t, 2, child, 7)
		if tt.setup != nil {
			tt.setup(s)
		}
		before := s.Head()
		tt.change(s)
		if got, want := s.Head(), s.computeHead(); got != want || got == before {
			t.Errorf("%s: head %x/%d, want %x/%d; it was %x/%d", tt.name, got.Root[:1], got.Status, want.Root[:1], want.Status, before.Root[:1], before.Status)
		}
	}
}

func TestPayloadVotesOfTheCommittee(t *testing.T) {
	s := newStore(5)
	s.blocks[3].timeliness, s.blocks[3].dataAvailable = make([]PayloadVote, 2), make([]PayloadVote, 2)
	data := &izar.PayloadAttestationData{BeaconBlockRoot: child, Slot: 3, PayloadPresent: true}
	if err := s.OnPayloadVote(data, []int{1}); err != nil || s.blocks[3].timeliness[1] != NotVoted {
		t.Errorf("a vote of another slot counts, or is an error: %v", err)
	}
	data.Slot = 2
	if err := s.OnPayloadVote(data, []int{2}); err == nil {
		t.Error("took a vote of seat 2 of 2")
	}
	if err := s.OnPayloadVote(data, []int{1}); err != nil || s.blocks[3].timeliness[1] != VotedYes {
		t.Errorf("a good vote does not count: %v", err)
	}
}

func TestAttesterSlashingsDisabled(t *testing.T) {
	for _, tt := range []struct {
		slot      types.Slot
		slashings bool
		want      bool
	}{{7, true, true}, {8, true, false}, {8, false, true}, {15, true, false}, {16, true, true}} {
		s := newStore(20)
		s.config = forkedConfig(t, "2")
		s.config.AttesterSlashingsDisabledEpoch = 1
		err := s.CheckBlock(types.Root{5}, &Block{Slot: tt.slot, ParentRoot: child, ParentHash: types.Hash32{1}, HasAttesterSlashings: tt.slashings})
		if (err == nil) != tt.want {
			t.Errorf("block of slot %d, slashings %t: %v, want it taken: %t", tt.slot, tt.slashings, err, tt.want)
		}
	}
}

// The state that stands for a justified checkpoint depends on when it is asked for.
func TestVotersOverTheFork(t *testing.T) {
	c := forkedConfig(t, "3")
	at := func(epoch types.Epoch, root types.Root) izar.Checkpoint {
		return izar.Checkpoint{Epoch: epoch, Root: root}
	}
	var asked []izar.Checkpoint
	expect := func(when string, want ...izar.Checkpoint) {
		t.Helper()
		if !slices.Equal(asked, want) {
			t.Errorf("%s: asked for %v, want %v", when, asked, want)
		}
		asked = nil
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	votersAt := func(checkpoint izar.Checkpoint) ([]Voter, error) { asked = append(asked, checkpoint); return nil, nil }
	s, err := New(c, 0, 0, genesis, Block{}, PostState{PTCSize: 2}, votersAt)
	check(err)
	expect("an anchor before the fork", at(0, genesis))

	// Blocks that build on no payload.
	add := func(root, on types.Root, slot types.Slot, post PostState) {
		t.Helper()
		check(s.AddBlock(root, &Block{Slot: slot, ParentRoot: on, ParentHash: types.Hash32{1}}, &post))
	}
	check(s.OnTick(16 * slotMs))
	add(parent, genesis, 8, PostState{PTCSize: 2, UnrealizedJustified: at(1, genesis)})
	expect("a block of an earlier epoch, before the fork", at(1, genesis))
	add(child, parent, 16, PostState{PTCSize: 2, UnrealizedJustified: at(2, parent)})
	expect("a block of this epoch")
	vote := &izar.AttestationData{Slot: 16, BeaconBlockRoot: child}
	check(s.OnAttestation(vote, []types.ValidatorIndex{0}))
	check(s.OnTick(24 * slotMs))
	expect("the tick into Izar, which also justifies", at(3, parent), at(3, parent))
	if got := s.JustifiedState(); s.Justified() != at(2, parent) || got != at(3, parent) {
		t.Errorf("justified %v with the state of %v", s.Justified(), got)
	}

	add(other, child, 24, PostState{PTCSize: 4, Justified: at(2, parent)})
	expect("a block that justifies nothing new")
	for root, want := range map[types.Root]int{child: 2, other: 4} {
		if votes, _ := s.PayloadVotes(root); len(votes) != want {
			t.Errorf("block %x has %d seats, want %d", root[:1], len(votes), want)
		}
	}

	// A node that imports old blocks after the fork.
	s, err = New(c, 0, 0, genesis, Block{}, PostState{}, votersAt)
	check(err)
	check(s.OnTick(25 * slotMs))
	asked = nil
	add(parent, genesis, 16, PostState{Justified: at(1, genesis), UnrealizedJustified: at(2, genesis)})
	expect("an old block after the fork, with nothing to weigh")
	add(child, parent, 23, PostState{})
	check(s.OnAttestation(vote, []types.ValidatorIndex{0}))
	expect("the first vote", at(3, genesis))
	check(s.OnAttestation(vote, []types.ValidatorIndex{1}))
	expect("the second vote")

	_, err = New(c, 0, 32, genesis, Block{Slot: 32}, PostState{}, votersAt)
	check(err)
	expect("an anchor after the fork", at(4, genesis))
}

func TestVotersThatDoNotCount(t *testing.T) {
	s := newStore(5)
	s.votersAt = func(izar.Checkpoint) ([]Voter, error) {
		return []Voter{{Index: 0, Balance: 3 * unit, Counts: true}, {Index: 1, Balance: 5 * unit}}, nil
	}
	if err := s.loadVoters(s.justified, 0); err != nil || s.votersTotal != 3*unit {
		t.Errorf("total %d, %v, want %d", s.votersTotal, err, 3*unit)
	}
}

func BenchmarkHead(b *testing.B) {
	s := newStore(5)
	s.voters, s.messages = nil, make([]message, 1_000_000)
	for i := range s.messages {
		s.voters = append(s.voters, Voter{Index: types.ValidatorIndex(i), Balance: unit, Counts: true})
		s.messages[i] = message{voted: true, slot: 2, block: i % 4, equivocating: i%1000 == 0}
	}
	for b.Loop() {
		s.head = nil
		s.Head()
	}
}
