package forkchoice

import (
	"errors"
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
		justified:    izar.Checkpoint{Root: genesis},
		finalized:    izar.Checkpoint{Root: genesis},
		timeMs:       uint64(slot) * slotMs,
		votersTotal:  8 * unit,
		messages:     make([]message, 8),
		equivocating: map[types.ValidatorIndex]bool{},
		blocks: []block{
			{root: genesis, parent: -1},
			{root: parent, slot: 1, proposer: 1},
			{root: other, slot: 1, proposer: 2},
			{root: child, slot: 2, proposer: 3, parent: 1},
		},
		indices: map[types.Root]int{genesis: 0, parent: 1, other: 2, child: 3},
	}
	for i := range types.ValidatorIndex(8) {
		s.voters = append(s.voters, voter{index: i, balance: unit})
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
			s.voters[1].slashed, s.voters[2].slashed = true, true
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
		{"parent of an earlier slot, early equivocation", func(_ *testing.T, s *Store) {
			s.blocks[2].proposer, s.blocks[2].ptcTimely = 1, true
			s.blocks[3].slot = 3
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(2)
			tc.setup(t, s)
			if got := s.shouldApplyProposerBoost(s.attestationScores(), s.indices[child]); got != tc.want {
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
			b.payload, b.timeliness, b.dataAvailable = valid, tc.timeliness, tc.dataAvailable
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
	if got := s.attestationScores()[s.indices[parent]][Pending]; got != unit {
		t.Errorf("finalized block weighs %d, want the one vote on its branch, %d", got, unit)
	}
	// The voter whose block is gone can still vote again.
	s.vote(t, 3, child, 0)
	if got := s.attestationScores()[s.indices[child]][Pending]; got != 2*unit {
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
	if s.shouldApplyProposerBoost(s.attestationScores(), s.indices[child]) {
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
	s.blocks[3].slot = 17
	if !s.CouldBeCheckpoint(izar.Checkpoint{Epoch: 2, Root: parent}) {
		t.Error("the last block before the epoch is its checkpoint")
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

func TestTickThatFailsIsRetried(t *testing.T) {
	s := newStore(7)
	s.unrealizedJustified = izar.Checkpoint{Epoch: 1, Root: child}
	fail := errors.New("no state")
	s.checkpointState = func(izar.Checkpoint) (*izar.BeaconState, error) {
		return &izar.BeaconState{Slot: 8, AttestingSets: []izar.AttestingSet{{Epoch: 1}}}, fail
	}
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
		{root: genesis, parent: -1, payload: valid, blockHash: hash(genesis), parentHash: types.Hash32{0xff}},
		{root: parent, slot: 1, parentStatus: Full, payload: state, blockHash: hash(parent), parentHash: hash(genesis)},
		{root: child, slot: 2, parent: 1, parentStatus: Full, payload: state, blockHash: hash(child), parentHash: hash(parent)},
		{root: tip, slot: 3, parent: 2, parentStatus: Full, payload: state, blockHash: hash(tip), parentHash: hash(child)},
		{root: other, slot: 3, parent: 1, payload: unverified, blockHash: hash(other), parentHash: hash(genesis)},
	}
	s.indices = map[types.Root]int{genesis: 0, parent: 1, child: 2, tip: 3, other: 4}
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
			if got := s.blocks[s.indices[root]].payload == invalid; got != want {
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
		b := &izar.BeaconBlock{Slot: 5, ParentRoot: tip}
		b.Body.SignedExecutionPayloadBid.Message.ParentBlockHash = types.Hash32(tip)
		if err := s.CheckBlock(types.Root{6}, b); !errors.Is(err, ErrInvalidPayload) {
			t.Errorf("%s: block on the payload: %v", tt.name, err)
		}
		b.Body.SignedExecutionPayloadBid.Message.ParentBlockHash = types.Hash32(child)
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
	w := s.attestationScores()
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
}
