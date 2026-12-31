// Package forkchoice picks the head: LMD-GHOST over blocks and their payloads. It holds the spec's
// Store apart from the states, which its caller keeps and which differ by fork.
//
// A block is up to three nodes. Its pending node stands for the block whatever becomes of its
// payload; under it, the empty node stands for the chain that goes on without the payload, and the
// full node, once the payload is verified, for the chain that builds on it.
//
// Weights are counted afresh when something changed since the last head: one pass over the votes and one over the
// blocks since finality, which is simpler to get right than keeping them up to date.
package forkchoice

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/geanlabs/gean/internal/core/logger"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// Why a block, attestation or payload vote is not taken. A caller may keep one that is early, or
// that names an unknown block or payload, and try it again.
var (
	ErrKnownBlock     = errors.New("block is already known")
	ErrUnknownBlock   = errors.New("unknown block")
	ErrUnknownPayload = errors.New("payload is not verified")
	ErrInvalidPayload = errors.New("payload is invalid")
	ErrEarly          = errors.New("too early")
)

// PayloadStatus is the spec's PayloadStatus.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#new-payloadstatus
type PayloadStatus uint8

const (
	Empty PayloadStatus = iota
	Full
	Pending
)

// payloadState is how far the execution client has judged an imported payload.
type payloadState uint8

const (
	optimistic payloadState = iota + 1 // it could not judge the payload yet
	valid
	invalid
)

// Node is a block together with what its chain makes of its payload.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#modified-forkchoicenode
type Node struct {
	Root   types.Root
	Status PayloadStatus
}

// PayloadVote is one payload timeliness committee seat's vote.
type PayloadVote int8

const (
	NotVoted PayloadVote = iota
	VotedYes
	VotedNo
)

// block is what fork choice keeps of a block and its post state.
type block struct {
	root          types.Root
	slot          types.Slot
	proposer      types.ValidatorIndex
	parent        int           // index in Store.blocks, or -1 for the oldest block
	parentStatus  PayloadStatus // whether the block builds on its parent's payload
	parentHash    types.Hash32  // the payload it builds on
	blockHash     types.Hash32
	justified     izar.Checkpoint
	finalized     izar.Checkpoint
	unrealized    izar.Checkpoint        // justified, had the block's epoch ended with it
	committee     []types.ValidatorIndex // the attesters of the block's slot
	attestTimely  bool                   // arrived before the attestation deadline of its slot
	ptcTimely     bool                   // arrived before the payload attestation deadline of its slot
	hasPayload    bool                   // its payload is in it, as in Fulu, so it has no empty node
	imported      bool                   // its payload arrived and was checked, whatever became of it since
	timeliness    []PayloadVote          // by payload timeliness committee seat
	dataAvailable []PayloadVote
}

// prunedBlock is what fork choice keeps of a block off the finalized chain that is no older than the
// finalized one: enough to tell that the proposer of a block it still holds proposed another.
type prunedBlock struct {
	slot      types.Slot
	proposer  types.ValidatorIndex
	ptcTimely bool
}

// message is a validator's latest message. A zero message is none.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#modified-latestmessage
type message struct {
	voted          bool
	equivocating   bool // the validator cast slashable votes, so none of its votes count
	payloadPresent bool
	slot           types.Slot
	block          int // index in Store.blocks, or -1 for a block since pruned
}

// Block is what fork choice reads of a block of any fork.
type Block struct {
	Slot       types.Slot
	Proposer   types.ValidatorIndex
	ParentRoot types.Root
	// ParentHash is the payload that the block builds on, and BlockHash its own.
	ParentHash, BlockHash types.Hash32
	// HasPayload is whether the payload is in the block, as in Fulu. From Gloas on it comes by itself.
	HasPayload           bool
	HasAttesterSlashings bool
}

// PostState is what fork choice reads of a block's post state.
type PostState struct {
	Justified, Finalized izar.Checkpoint
	// UnrealizedJustified and UnrealizedFinalized are what these would be, had the block's epoch ended with it.
	UnrealizedJustified, UnrealizedFinalized izar.Checkpoint
	// Committee has every attester of the block's slot.
	Committee []types.ValidatorIndex
	// PTCSize is how many seats the payload timeliness committee has. Fulu has none.
	PTCSize uint64
}

// Voter is a validator whose balance fork choice may need. From Izar on these are the core alone. Before it they are all
// validators, those included that are slashed or not active, as an equivocation of theirs still has weight.
type Voter struct {
	Index   types.ValidatorIndex
	Balance types.Gwei
	// Active is whether it is active, as all of the core are.
	Active bool
	// Counts is whether its votes count: it is active, and not slashed.
	Counts bool
}

// Store is fork choice's view of the chain. It is not safe for concurrent use.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#modified-store
type Store struct {
	config *types.Config
	// votersAt returns the voters of the state at a checkpoint, sorted by index. Fork choice asks
	// for them only when that checkpoint becomes the justified one, or when Izar changes them.
	votersAt func(izar.Checkpoint) ([]Voter, error)

	genesisTimeMs uint64
	timeMs        uint64

	justified           izar.Checkpoint
	finalized           izar.Checkpoint
	unrealizedJustified izar.Checkpoint
	unrealizedFinalized izar.Checkpoint

	voters      []Voter // sorted by index
	votersTotal types.Gwei
	// late is the checkpoint that voters have yet to be read of, or nil. See loadVoters.
	late *izar.Checkpoint
	// lateFailed is set if that failed, and voted once there was a vote.
	lateFailed, voted bool
	proposerBoost     types.Root

	// blocks holds a block after its parent, so one pass from the last to the first adds up
	// subtrees.
	blocks   []block
	indices  map[types.Root]int
	pruned   []prunedBlock
	messages []message // by validator
	// payloads holds what is known of the payloads that blocks have or build on. It goes by hash, as
	// two blocks may commit to the same payload.
	payloads map[types.Hash32]payloadState
	// head is the last one computed, or nil if something changed since that it depends on.
	head *Node
}

// New returns the store that starts from an anchor block and its post state, which is of stateSlot. The post state's
// unrealized checkpoints are not read.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-get_forkchoice_store
func New(c *types.Config, genesisTime uint64, stateSlot types.Slot, anchorRoot types.Root, anchor Block, post PostState,
	votersAt func(izar.Checkpoint) ([]Voter, error)) (*Store, error) {
	checkpoint := izar.Checkpoint{Epoch: transition.ComputeEpochAtSlot(c, stateSlot), Root: anchorRoot}
	s := &Store{
		config:              c,
		votersAt:            votersAt,
		genesisTimeMs:       genesisTime * 1000,
		justified:           checkpoint,
		finalized:           checkpoint,
		unrealizedJustified: checkpoint,
		unrealizedFinalized: checkpoint,
		indices:             map[types.Root]int{anchorRoot: 0},
		payloads:            map[types.Hash32]payloadState{},
	}
	post.UnrealizedJustified = checkpoint
	b := newBlock(anchorRoot, &anchor, &post)
	b.parent, b.attestTimely, b.ptcTimely = -1, true, true
	s.blocks = []block{b}
	s.timeMs = s.slotStartMs(stateSlot)
	return s, s.loadVoters(checkpoint, checkpoint.Epoch)
}

func newBlock(root types.Root, b *Block, post *PostState) block {
	return block{
		root: root, slot: b.Slot, proposer: b.Proposer, parentHash: b.ParentHash, blockHash: b.BlockHash,
		hasPayload: b.HasPayload, imported: b.HasPayload,
		justified: post.Justified, finalized: post.Finalized, unrealized: post.UnrealizedJustified, committee: post.Committee,
		timeliness: make([]PayloadVote, post.PTCSize), dataAvailable: make([]PayloadVote, post.PTCSize),
	}
}

// stateCheckpoint returns the checkpoint whose state stands for the justified one in epoch. From Izar on that state is one
// of Izar, even if the checkpoint is from before it.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-get_checkpoint_state
func (s *Store) stateCheckpoint(justified izar.Checkpoint, epoch types.Epoch) izar.Checkpoint {
	if fork := s.config.ForkEpoch(types.Izar); epoch >= fork {
		justified.Epoch = max(justified.Epoch, fork)
	}
	return justified
}

// JustifiedState returns the checkpoint whose state stands for the justified one now.
func (s *Store) JustifiedState() izar.Checkpoint {
	return s.stateCheckpoint(s.justified, s.currentEpoch())
}

// loadVoters takes the voters of epoch from the justified state. In Izar, that of a checkpoint from before it has to be
// advanced to the fork. That takes long for a node that syncs from far before, and cannot be done until enough validators
// have registered a key. So it waits for something to weigh: until then the voters make no difference.
func (s *Store) loadVoters(justified izar.Checkpoint, epoch types.Epoch) error {
	s.late, s.lateFailed = nil, false
	at := s.stateCheckpoint(justified, epoch)
	if at == justified {
		return s.readVoters(at)
	}
	s.late = &at
	if s.voted || s.proposerBoost != (types.Root{}) {
		s.readLateVoters()
	}
	return nil
}

// readLateVoters reads the voters that loadVoters put off. If it fails, those from before stay until the next epoch: the
// spec has no answer then, and to stop would be worse.
func (s *Store) readLateVoters() {
	if s.late == nil {
		return
	}
	at := *s.late
	s.late = nil
	if err := s.readVoters(at); err != nil {
		s.lateFailed = true
		logger.Warn(logger.Chain, "fork choice keeps the voters from before Izar: %v", err)
	}
}

func (s *Store) readVoters(at izar.Checkpoint) error {
	voters, err := s.votersAt(at)
	if err != nil {
		return fmt.Errorf("justified state: %w", err)
	}
	total := types.Gwei(0)
	for i := range voters {
		if voters[i].Counts {
			total += voters[i].Balance
		}
	}
	s.voters, s.votersTotal, s.head = voters, max(total, s.config.EffectiveBalanceIncrement), nil
	return nil
}

// Justified returns the justified checkpoint.
func (s *Store) Justified() izar.Checkpoint { return s.justified }

// Finalized returns the finalized checkpoint.
func (s *Store) Finalized() izar.Checkpoint { return s.finalized }

// ProposerBoostRoot returns the block that holds the proposer boost, or the zero root.
func (s *Store) ProposerBoostRoot() types.Root { return s.proposerBoost }

// TimeMs returns the Unix time of the last tick in milliseconds.
func (s *Store) TimeMs() uint64 { return s.timeMs }

// Contains reports whether fork choice holds the block.
func (s *Store) Contains(root types.Root) bool {
	_, ok := s.indices[root]
	return ok
}

// Slot returns the slot of a block that fork choice holds.
func (s *Store) Slot(root types.Root) (types.Slot, bool) {
	i, ok := s.indices[root]
	if !ok {
		return 0, false
	}
	return s.blocks[i].slot, true
}

// PayloadVerified reports whether the block's payload is verified.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#new-is_payload_verified
func (s *Store) PayloadVerified(root types.Root) bool {
	i, ok := s.indices[root]
	return ok && s.hasFull(i)
}

// PayloadVotes returns the block's payload timeliness and data availability votes by seat.
func (s *Store) PayloadVotes(root types.Root) (timeliness, dataAvailable []PayloadVote) {
	i, ok := s.indices[root]
	if !ok {
		return nil, nil
	}
	return slices.Clone(s.blocks[i].timeliness), slices.Clone(s.blocks[i].dataAvailable)
}

func (s *Store) slotStartMs(slot types.Slot) uint64 {
	return s.genesisTimeMs + uint64(slot)*s.config.SlotDurationMs
}

// CurrentSlot returns the slot of the last tick.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/fork-choice.md#get_current_slot
func (s *Store) CurrentSlot() types.Slot {
	return types.Slot((s.timeMs - s.genesisTimeMs) / s.config.SlotDurationMs)
}

func (s *Store) currentEpoch() types.Epoch {
	return transition.ComputeEpochAtSlot(s.config, s.CurrentSlot())
}

// inIzar reports whether Izar's rules hold now.
func (s *Store) inIzar() bool { return s.currentEpoch() >= s.config.ForkEpoch(types.Izar) }

// OnTick moves the store's time forward, through the start of every slot it passes. A time before
// the last tick's changes nothing.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/fork-choice.md#on_tick
func (s *Store) OnTick(timeMs uint64) error {
	for timeMs > s.timeMs {
		next := s.CurrentSlot() + 1
		start := s.slotStartMs(next)
		if timeMs < start {
			s.timeMs = timeMs
			return nil
		}
		// This comes first, so that a tick that fails is tried again whole.
		if uint64(next)%s.config.SlotsPerEpoch == 0 {
			epoch := transition.ComputeEpochAtSlot(s.config, next)
			if err := s.updateCheckpoints(s.unrealizedJustified, s.unrealizedFinalized, epoch); err != nil {
				return err
			}
			if epoch == s.config.ForkEpoch(types.Izar) || s.lateFailed {
				if err := s.loadVoters(s.justified, epoch); err != nil {
					return err
				}
			}
		}
		s.timeMs = start
		s.proposerBoost, s.head = types.Root{}, nil
	}
	return nil
}

// updateCheckpoints is called in epoch, or for its start.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/fork-choice.md#update_checkpoints
func (s *Store) updateCheckpoints(justified, finalized izar.Checkpoint, epoch types.Epoch) error {
	if justified.Epoch > s.justified.Epoch {
		if err := s.loadVoters(justified, epoch); err != nil {
			return err
		}
		s.justified, s.head = justified, nil
	}
	if finalized.Epoch > s.finalized.Epoch {
		s.finalized, s.head = finalized, nil
	}
	return nil
}

// ancestor returns the node that block i's chain has at slot: the block itself if it is no later,
// with the status given for it.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#modified-get_ancestor
func (s *Store) ancestor(i int, status PayloadStatus, slot types.Slot) (int, PayloadStatus) {
	for s.blocks[i].slot > slot && s.blocks[i].parent >= 0 {
		i, status = s.blocks[i].parent, s.blocks[i].parentStatus
	}
	return i, status
}

// descends reports whether block i is block of, or has it in its chain.
func (s *Store) descends(i, of int) bool {
	at, _ := s.ancestor(i, Pending, s.blocks[of].slot)
	return at == of
}

// checkpointBlock returns the block of i's chain at the start of epoch.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#modified-get_checkpoint_block
func (s *Store) checkpointBlock(i int, epoch types.Epoch) types.Root {
	at, _ := s.ancestor(i, Pending, transition.ComputeStartSlotAtEpoch(s.config, epoch))
	return s.blocks[at].root
}

// CheckpointRoot returns the root that a vote for the block has as its target in epoch.
func (s *Store) CheckpointRoot(root types.Root, epoch types.Epoch) (types.Root, error) {
	i, ok := s.indices[root]
	if !ok {
		return types.Root{}, fmt.Errorf("%w %x", ErrUnknownBlock, root)
	}
	return s.checkpointBlock(i, epoch), nil
}

// CouldBeCheckpoint reports whether a chain that fork choice holds, or one that builds on its tips,
// has the checkpoint's block at the start of its epoch, or had it until the block of the epoch's first slot came. A vote
// of that slot may be from before it did.
func (s *Store) CouldBeCheckpoint(checkpoint izar.Checkpoint) bool {
	at, ok := s.indices[checkpoint.Root]
	start := transition.ComputeStartSlotAtEpoch(s.config, checkpoint.Epoch)
	if !ok || s.blocks[at].slot > start {
		return false
	}
	leaf := true
	for i := at + 1; i < len(s.blocks); i++ {
		if s.blocks[i].parent != at {
			continue
		}
		if s.blocks[i].slot >= start {
			return true
		}
		leaf = false
	}
	return leaf || s.blocks[at].slot == start
}

// parentStatus returns whether b builds on its parent's payload. The spec does not say what that is for the first block of
// Gloas. Its parent has the payload in it, so there is no other choice.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#new-get_parent_payload_status
func parentStatus(parent *block, b *Block) PayloadStatus {
	if parent.hasPayload || b.ParentHash == parent.blockHash {
		return Full
	}
	return Empty
}

// CheckBlock makes on_block's checks that come before the state transition.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-on_block
func (s *Store) CheckBlock(root types.Root, b *Block) error {
	if s.Contains(root) {
		return ErrKnownBlock
	}
	parent, ok := s.indices[b.ParentRoot]
	if !ok {
		return fmt.Errorf("parent: %w %x", ErrUnknownBlock, b.ParentRoot)
	}
	if s.payloads[b.ParentHash] == invalid {
		return fmt.Errorf("parent's %w", ErrInvalidPayload)
	}
	if parentStatus(&s.blocks[parent], b) == Full && !s.blocks[parent].imported {
		return fmt.Errorf("parent's %w", ErrUnknownPayload)
	}
	if current := s.CurrentSlot(); b.Slot > current {
		return fmt.Errorf("%w: block of slot %d at slot %d", ErrEarly, b.Slot, current)
	}
	// It goes by the block's fork, not by the time.
	if epoch := transition.ComputeEpochAtSlot(s.config, b.Slot); b.HasAttesterSlashings &&
		epoch >= s.config.AttesterSlashingsDisabledEpoch && epoch < s.config.ForkEpoch(types.Izar) {
		return fmt.Errorf("block of slot %d has attester slashings, which are disabled", b.Slot)
	}
	if b.Slot <= transition.ComputeStartSlotAtEpoch(s.config, s.finalized.Epoch) {
		return fmt.Errorf("block slot %d is finalized", b.Slot)
	}
	if s.checkpointBlock(parent, s.finalized.Epoch) != s.finalized.Root {
		return errors.New("block does not descend from the finalized block")
	}
	return nil
}

// AddBlock adds a block that CheckBlock accepted, with its post state. The votes that the block carries come after it. A
// payload that is in the block counts as one that the execution client could not judge yet, until ValidatePayload.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-on_block
func (s *Store) AddBlock(root types.Root, b *Block, post *PostState) error {
	if err := s.CheckBlock(root, b); err != nil {
		return err
	}
	head := s.Head()
	// The checkpoints come before the block, so that a block that fails here is not held. Nothing
	// below reads them.
	if err := s.updateCheckpoints(post.Justified, post.Finalized, s.currentEpoch()); err != nil {
		return err
	}
	if err := s.pullUp(b.Slot, post); err != nil {
		return err
	}

	parent := s.indices[b.ParentRoot]
	added := newBlock(root, b, post)
	added.parent, added.parentStatus = parent, parentStatus(&s.blocks[parent], b)
	added.attestTimely, added.ptcTimely = s.blockTimeliness(b.Slot)
	if b.HasPayload && s.payloads[b.BlockHash] == 0 {
		s.payloads[b.BlockHash] = optimistic
	}
	index := len(s.blocks)
	s.blocks = append(s.blocks, added)
	s.indices[root] = index
	s.head = nil
	s.updateProposerBoost(s.indices[head.Root], index)
	return nil
}

// pullUp takes the checkpoints a block would justify and finalize if its epoch ended with it: at
// once for a block of an earlier epoch, and for others when the epoch ends.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/fork-choice.md#compute_pulled_up_tip
func (s *Store) pullUp(slot types.Slot, post *PostState) error {
	justified, finalized := post.UnrealizedJustified, post.UnrealizedFinalized
	if justified.Epoch > s.unrealizedJustified.Epoch {
		s.unrealizedJustified = justified
	}
	if finalized.Epoch > s.unrealizedFinalized.Epoch {
		s.unrealizedFinalized = finalized
	}
	if epoch := s.currentEpoch(); transition.ComputeEpochAtSlot(s.config, slot) < epoch {
		return s.updateCheckpoints(justified, finalized, epoch)
	}
	return nil
}

// dueMs returns a deadline given in basis points of a slot, in milliseconds from the slot's start.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/fork-choice.md#get_slot_component_duration_ms
func (s *Store) dueMs(basisPoints uint64) uint64 {
	const all = 10_000
	return (basisPoints*s.config.SlotDurationMs + all/2) / all
}

// AttestationDueMs returns when in a slot its attestations are due.
func (s *Store) AttestationDueMs(slot types.Slot) uint64 {
	if s.beforeGloas(slot) {
		return s.dueMs(s.config.AttestationDueBPS)
	}
	return s.dueMs(s.config.AttestationDueBPSGloas)
}

func (s *Store) timeIntoSlotMs() uint64 { return s.timeMs - s.slotStartMs(s.CurrentSlot()) }

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#modified-record_block_timeliness
func (s *Store) blockTimeliness(slot types.Slot) (attestation, ptc bool) {
	into, current := s.timeIntoSlotMs(), s.CurrentSlot() == slot
	if s.beforeGloas(slot) {
		// Fulu has this deadline only. A block of Gloas on one of Fulu asks for the other.
		timely := current && into < s.dueMs(s.config.AttestationDueBPS)
		return timely, timely
	}
	return current && into < s.dueMs(s.config.AttestationDueBPSGloas),
		current && into < s.dueMs(s.config.PayloadAttestationDueBPS)
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#modified-update_proposer_boost_root
func (s *Store) updateProposerBoost(head, index int) {
	if s.proposerBoost != (types.Root{}) || !s.blocks[index].attestTimely {
		return
	}
	slot := transition.ComputeShufflingDependentSlot(s.config, s.currentEpoch())
	headDependent, _ := s.ancestor(head, Pending, slot)
	blockDependent, _ := s.ancestor(index, Pending, slot)
	if headDependent == blockDependent {
		s.proposerBoost = s.blocks[index].root
		s.readLateVoters()
	}
}

// OnPayload records that the block's payload is verified and its data available. A payload that is
// not validated is one the execution client could not judge yet.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#new-on_execution_payload_envelope
func (s *Store) OnPayload(root types.Root, validated bool) error {
	i, ok := s.indices[root]
	if !ok {
		return fmt.Errorf("%w %x", ErrUnknownBlock, root)
	}
	b := &s.blocks[i]
	if s.payloads[b.blockHash] == invalid || s.restsOnInvalid(i) {
		return ErrInvalidPayload
	}
	b.imported, s.head = true, nil
	if validated {
		s.validate(b.blockHash)
	} else if s.payloads[b.blockHash] != valid {
		s.payloads[b.blockHash] = optimistic
	}
	return nil
}

// beforeGloas reports whether a slot is of Fulu.
func (s *Store) beforeGloas(slot types.Slot) bool {
	return s.config.ForkAt(transition.ComputeEpochAtSlot(s.config, slot)) < types.Gloas
}

// hasFull reports whether block i's payload is imported and not known to be invalid.
func (s *Store) hasFull(i int) bool {
	return s.blocks[i].imported && s.payloads[s.blocks[i].blockHash] != invalid
}

// restsOnInvalid reports whether block i builds on an invalid payload.
func (s *Store) restsOnInvalid(i int) bool { return s.payloads[s.blocks[i].parentHash] == invalid }

// dead reports whether block i can never be in the chain. A block of Fulu falls with its payload, but a later one does not.
func (s *Store) dead(i int) bool {
	return s.restsOnInvalid(i) || s.blocks[i].hasPayload && s.payloads[s.blocks[i].blockHash] == invalid
}

// payloadParent returns the hash of the payload that another builds on. Only an imported payload has
// one: before that its hash is only what a bid claims, and a bid may claim another chain's payload.
func (s *Store) payloadParent(hash types.Hash32) (types.Hash32, bool) {
	for i := range s.blocks {
		if s.blocks[i].imported && s.blocks[i].blockHash == hash {
			return s.blocks[i].parentHash, true
		}
	}
	return types.Hash32{}, false
}

// validate marks a payload valid, and with it every payload it builds on.
func (s *Store) validate(hash types.Hash32) {
	s.head = nil
	s.payloads[hash] = valid
	for {
		parent, ok := s.payloadParent(hash)
		if !ok || s.payloads[parent] != optimistic {
			return
		}
		s.payloads[parent] = valid
		hash = parent
	}
}

// ValidatePayload records that the execution client has judged an imported payload valid.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/optimistic-sync.md#how-to-optimistically-import-payloads
func (s *Store) ValidatePayload(hash types.Hash32) {
	if s.payloads[hash] == optimistic {
		s.validate(hash)
	}
}

// OnInvalidPayload records that the execution client judged a block's payload invalid on its arrival,
// and named its last valid ancestor.
func (s *Store) OnInvalidPayload(root types.Root, latestValid types.Hash32) error {
	i, ok := s.indices[root]
	if !ok {
		return fmt.Errorf("%w %x", ErrUnknownBlock, root)
	}
	s.blocks[i].imported, s.head = true, nil
	return s.InvalidatePayload(s.blocks[i].blockHash, &latestValid)
}

// InvalidatePayload records that the execution client has judged an imported payload invalid. Given its last
// valid ancestor, every payload after that one is invalid too; the zero hash means it has none.
// Whatever builds on an invalid payload can no longer become the head. It returns an error if the
// client judged one of those payloads valid before, which then stays so.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/optimistic-sync.md#how-to-apply-latestvalidhash-when-payload-status-is-invalid
func (s *Store) InvalidatePayload(hash types.Hash32, latestValid *types.Hash32) error {
	bad := []types.Hash32{hash}
	if latestValid != nil {
		if after, found := s.payloadsAfter(hash, *latestValid); found {
			bad = after
		}
	}
	return s.invalidate(bad)
}

// RefusePayload is InvalidatePayload for the payload of a block that was not imported for it. It takes the payload that
// this one builds on, which may be the last valid one.
func (s *Store) RefusePayload(hash, parent, latestValid types.Hash32) error {
	var bad []types.Hash32
	// Another block may have the same payload.
	if s.payloads[hash] != 0 {
		bad = append(bad, hash)
	}
	// Without a state, the parent is the one that the store started from, which counts as valid.
	if parent != latestValid && s.payloads[parent] != 0 {
		if after, found := s.payloadsAfter(parent, latestValid); found {
			bad = append(bad, after...)
		}
	}
	return s.invalidate(bad)
}

// payloadsAfter returns a payload and those before it, back to the one after latestValid, or false if that is none of them.
func (s *Store) payloadsAfter(hash, latestValid types.Hash32) (after []types.Hash32, found bool) {
	for {
		after = append(after, hash)
		parent, ok := s.payloadParent(hash)
		if ok && parent == latestValid {
			return after, true
		}
		// Without a state, the payload is from before the first one that fork choice knows of.
		if !ok || s.payloads[parent] == 0 {
			return after, latestValid == types.Hash32{}
		}
		hash = parent
	}
}

func (s *Store) invalidate(bad []types.Hash32) error {
	s.head = nil
	var err error
	for _, hash := range bad {
		if s.payloads[hash] == valid {
			err = fmt.Errorf("payload %x was judged valid before", hash)
			continue
		}
		s.payloads[hash] = invalid
	}
	for i := range s.blocks {
		if b := &s.blocks[i]; b.imported && s.restsOnInvalid(i) && s.payloads[b.blockHash] != valid {
			s.payloads[b.blockHash] = invalid
		}
	}
	return err
}

// Optimistic reports whether the node rests on a payload that the execution client has not judged
// valid. If invalid payloads leave no node that could become the head, this holds for the head.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/optimistic-sync.md#modified-is_optimistic
func (s *Store) Optimistic(n Node) bool {
	i, ok := s.indices[n.Root]
	if !ok {
		return false
	}
	state := s.payloads[s.executionHash(i, n.Status)]
	return state == optimistic || state == invalid || n.Root == s.justified.Root && s.blockedByInvalid(i)
}

// blockedByInvalid reports whether the justified block i leads to no viable leaf while some payload
// is invalid.
func (s *Store) blockedByInvalid(i int) bool {
	for _, state := range s.payloads {
		if state == invalid {
			return !s.viable()[i][Pending]
		}
	}
	return false
}

func (s *Store) executionHash(i int, status PayloadStatus) types.Hash32 {
	if status == Full || s.blocks[i].hasPayload {
		return s.blocks[i].blockHash
	}
	return s.blocks[i].parentHash
}

// ExecutionHash returns the last payload in the node's chain, or false if that is invalid.
func (s *Store) ExecutionHash(n Node) (types.Hash32, bool) {
	i, ok := s.indices[n.Root]
	if !ok {
		return types.Hash32{}, false
	}
	hash := s.executionHash(i, n.Status)
	return hash, s.payloads[hash] != invalid
}

// OnPayloadVote records a payload timeliness committee member's vote, already verified, at each
// seat it holds in the committee of the block's slot. A vote of another slot changes nothing.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-on_payload_attestation_message
func (s *Store) OnPayloadVote(data *izar.PayloadAttestationData, seats []int) error {
	i, ok := s.indices[data.BeaconBlockRoot]
	if !ok {
		return fmt.Errorf("%w %x", ErrUnknownBlock, data.BeaconBlockRoot)
	}
	if data.Slot != s.blocks[i].slot {
		return nil
	}
	s.head = nil
	for _, seat := range seats {
		if seat >= len(s.blocks[i].timeliness) {
			return fmt.Errorf("seat %d of a payload timeliness committee of %d", seat, len(s.blocks[i].timeliness))
		}
		s.blocks[i].timeliness[seat] = payloadVote(data.PayloadPresent)
		s.blocks[i].dataAvailable[seat] = payloadVote(data.BlobDataAvailable)
	}
	return nil
}

func payloadVote(yes bool) PayloadVote {
	if yes {
		return VotedYes
	}
	return VotedNo
}

// CheckAttestation makes on_attestation's checks that need no state.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-validate_on_attestation
func (s *Store) CheckAttestation(data *izar.AttestationData, fromBlock bool) error {
	target, current := data.Target, s.CurrentSlot()
	if s.inIzar() && target.Epoch < s.config.ForkEpoch(types.Izar) {
		return fmt.Errorf("attestation target epoch %d is from before Izar", target.Epoch)
	}
	if !fromBlock {
		epoch := s.currentEpoch()
		if target.Epoch > epoch {
			return fmt.Errorf("%w: attestation target epoch %d in epoch %d", ErrEarly, target.Epoch, epoch)
		}
		if target.Epoch+1 < epoch {
			return fmt.Errorf("attestation target epoch %d is before the previous epoch of %d", target.Epoch, epoch)
		}
	}
	if target.Epoch != transition.ComputeEpochAtSlot(s.config, data.Slot) {
		return fmt.Errorf("attestation of slot %d has target epoch %d", data.Slot, target.Epoch)
	}
	targetIndex, ok := s.indices[target.Root]
	if !ok {
		return fmt.Errorf("attestation target: %w %x", ErrUnknownBlock, target.Root)
	}
	// Pruning leaves the oldest block with no ancestor to be the target in its place.
	if slot := s.blocks[targetIndex].slot; slot > transition.ComputeStartSlotAtEpoch(s.config, target.Epoch) {
		return fmt.Errorf("attestation target of epoch %d has slot %d", target.Epoch, slot)
	}
	i, ok := s.indices[data.BeaconBlockRoot]
	if !ok {
		return fmt.Errorf("attestation: %w %x", ErrUnknownBlock, data.BeaconBlockRoot)
	}
	b := &s.blocks[i]
	switch {
	case b.slot > data.Slot:
		return fmt.Errorf("attestation of slot %d for a block of slot %d", data.Slot, b.slot)
	case data.Index > 1:
		return fmt.Errorf("attestation index %d", data.Index)
	case b.slot == data.Slot && data.Index != 0:
		return errors.New("attestation of a block's own slot votes on its payload")
	case data.Index == 1 && !s.hasFull(i):
		return fmt.Errorf("attested block's %w", ErrUnknownPayload)
	case target.Root != s.checkpointBlock(i, target.Epoch):
		return errors.New("attestation target is not on the chain of its block")
	case current <= data.Slot:
		return fmt.Errorf("%w: attestation of slot %d at slot %d", ErrEarly, data.Slot, current)
	}
	return nil
}

// OnAttestation counts the votes of an attestation that CheckAttestation accepted and whose
// signatures are verified. In Fulu a validator's first vote of an epoch counts, and later its last one.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#modified-update_latest_messages
func (s *Store) OnAttestation(data *izar.AttestationData, attesters []types.ValidatorIndex) error {
	i, ok := s.indices[data.BeaconBlockRoot]
	if !ok {
		return fmt.Errorf("%w %x", ErrUnknownBlock, data.BeaconBlockRoot)
	}
	s.voted = true
	s.readLateVoters()
	s.head = nil
	later := func(m *message) bool { return data.Slot > m.slot }
	if s.beforeGloas(data.Slot) {
		later = func(m *message) bool { return data.Target.Epoch > transition.ComputeEpochAtSlot(s.config, m.slot) }
	}
	for _, index := range attesters {
		if m := s.message(index); !m.equivocating && (!m.voted || later(m)) {
			*m = message{voted: true, payloadPresent: data.Index == 1, slot: data.Slot, block: i}
		}
	}
	return nil
}

// OnEquivocation stops counting the votes of validators shown to have cast slashable ones.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-on_attester_slashing
func (s *Store) OnEquivocation(indices []types.ValidatorIndex) {
	for _, index := range indices {
		s.message(index).equivocating = true
	}
	s.head = nil
}

// message returns the validator's latest message, which the caller may change.
func (s *Store) message(index types.ValidatorIndex) *message {
	if known := uint64(len(s.messages)); uint64(index) >= known {
		s.messages = append(s.messages, make([]message, uint64(index)+1-known)...)
	}
	return &s.messages[index]
}

// weights holds the attestation score of each block's nodes, by index and status.
type weights [][3]types.Gwei

// attestationScores adds up the votes for every node.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-get_attestation_score
func (s *Store) attestationScores(voters []Voter) weights {
	w := make(weights, len(s.blocks))
	for _, v := range voters {
		if !v.Counts || uint64(v.Index) >= uint64(len(s.messages)) {
			continue
		}
		m := &s.messages[v.Index]
		if !m.voted || m.equivocating || m.block < 0 {
			continue
		}
		w[m.block][s.supportedStatus(m)] += v.Balance
	}
	for i := len(s.blocks) - 1; i >= 0; i-- {
		if s.payloads[s.blocks[i].blockHash] == invalid {
			w[i][Full] = 0
			if s.blocks[i].hasPayload {
				w[i][Pending] = 0
			}
		}
		w[i][Pending] += w[i][Empty] + w[i][Full]
		if b := &s.blocks[i]; b.parent >= 0 {
			w[b.parent][b.parentStatus] += w[i][Pending]
		}
	}
	return w
}

// supportedStatus returns which of its block's nodes a vote is for. A vote of the block's own slot
// came before the payload could be judged.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#modified-get_supported_node
func (s *Store) supportedStatus(m *message) PayloadStatus {
	switch {
	case s.blocks[m.block].slot >= m.slot:
		return Pending
	case m.payloadPresent, s.blocks[m.block].hasPayload:
		return Full
	default:
		return Empty
	}
}

// addProposerBoost adds the proposer's score to the boosted block and every node it builds on.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#modified-get_weight
func (s *Store) addProposerBoost(w weights) {
	i, ok := s.indices[s.proposerBoost]
	if !ok || s.dead(i) || !s.shouldApplyProposerBoost(w, i) {
		return
	}
	score := s.committeeFraction(s.config.ProposerScoreBoost)
	for status := Pending; ; {
		w[i][Pending] += score
		if status != Pending {
			w[i][status] += score
		}
		if s.blocks[i].parent < 0 {
			return
		}
		i, status = s.blocks[i].parent, s.blocks[i].parentStatus
	}
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#new-should_apply_proposer_boost
func (s *Store) shouldApplyProposerBoost(w weights, boosted int) bool {
	b := &s.blocks[boosted]
	if b.parent < 0 || b.hasPayload {
		return true
	}
	parent := &s.blocks[b.parent]
	if parent.slot+1 < b.slot || !s.isHeadWeak(w, b.parent) {
		return true
	}
	for i := range s.blocks {
		if other := &s.blocks[i]; i != b.parent && other.ptcTimely &&
			other.proposer == parent.proposer && other.slot == parent.slot {
			return false
		}
	}
	return !slices.ContainsFunc(s.pruned, func(other prunedBlock) bool {
		return other.ptcTimely && other.proposer == parent.proposer && other.slot == parent.slot
	})
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-calculate_committee_fraction
func (s *Store) committeeFraction(percent uint64) types.Gwei {
	return s.fractionOf(s.votersTotal, percent)
}

func (s *Store) fractionOf(total types.Gwei, percent uint64) types.Gwei {
	return total / types.Gwei(s.config.SlotsPerEpoch) * types.Gwei(percent) / 100
}

// isHeadWeak takes the attestation scores, without proposer boost.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-is_head_weak
func (s *Store) isHeadWeak(w weights, i int) bool {
	weight := w[i][Pending]
	for _, index := range s.blocks[i].committee {
		if uint64(index) < uint64(len(s.messages)) && s.messages[index].equivocating {
			weight += s.voterBalance(index)
		}
	}
	return weight < s.committeeFraction(s.config.ReorgHeadWeightThreshold)
}

// voterBalance returns the balance of a validator, or 0 if it is not among the voters.
func (s *Store) voterBalance(index types.ValidatorIndex) types.Gwei {
	v, _ := findVoter(s.voters, index)
	return v.Balance
}

func findVoter(voters []Voter, index types.ValidatorIndex) (Voter, bool) {
	at, ok := slices.BinarySearchFunc(voters, index, func(v Voter, index types.ValidatorIndex) int {
		return cmp.Compare(v.Index, index)
	})
	if !ok {
		return Voter{}, false
	}
	return voters[at], true
}

// viable returns, by index and status, the nodes that lead to a leaf whose checkpoints agree with
// the store's.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/fork-choice.md#filter_node_tree
func (s *Store) viable() [][3]bool {
	v := make([][3]bool, len(s.blocks))
	hasChild := make([][2]bool, len(s.blocks))
	finalized := s.onFinalized()
	for i := len(s.blocks) - 1; i >= 0; i-- {
		b := &s.blocks[i]
		if s.dead(i) {
			continue
		}
		emptyLeaf, fullLeaf := !b.hasPayload && !hasChild[i][Empty], s.hasFull(i) && !hasChild[i][Full]
		if (emptyLeaf || fullLeaf) && finalized[i] && s.currentVotingSource(i) {
			v[i][Empty] = v[i][Empty] || emptyLeaf
			v[i][Full] = v[i][Full] || fullLeaf
		}
		v[i][Pending] = v[i][Empty] || v[i][Full]
		if b.parent >= 0 {
			hasChild[b.parent][b.parentStatus] = true
			v[b.parent][b.parentStatus] = v[b.parent][b.parentStatus] || v[i][Pending]
		}
	}
	return v
}

// onFinalized returns, by index, whether each block's chain has the finalized checkpoint.
func (s *Store) onFinalized() []bool {
	on := make([]bool, len(s.blocks))
	start := transition.ComputeStartSlotAtEpoch(s.config, s.finalized.Epoch)
	for i := range s.blocks {
		if b := &s.blocks[i]; s.finalized.Epoch == 0 {
			on[i] = true
		} else if b.slot > start && b.parent >= 0 {
			on[i] = on[b.parent]
		} else {
			on[i] = b.root == s.finalized.Root
		}
	}
	return on
}

// currentVotingSource reports whether the block's votes have a source recent enough to count.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/fork-choice.md#filter_node_tree
func (s *Store) currentVotingSource(i int) bool {
	source, epoch := s.votingSource(i), s.currentEpoch()
	return s.justified.Epoch == 0 || source.Epoch == s.justified.Epoch || source.Epoch+2 >= epoch
}

// votingSource returns what votes for block i have as their source.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/fork-choice.md#get_voting_source
func (s *Store) votingSource(i int) izar.Checkpoint {
	if b := &s.blocks[i]; s.currentEpoch() <= transition.ComputeEpochAtSlot(s.config, b.slot) {
		return b.justified
	}
	return s.blocks[i].unrealized
}

// Head returns the head of the chain.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#modified-get_head
func (s *Store) Head() Node {
	if s.head == nil {
		head := s.computeHead()
		s.head = &head
	}
	return *s.head
}

func (s *Store) computeHead() Node {
	at, ok := s.indices[s.justified.Root]
	if !ok {
		return Node{Root: s.justified.Root, Status: Empty}
	}
	viable := s.viable()
	if !viable[at][Pending] {
		if s.blocks[at].hasPayload {
			return Node{Root: s.justified.Root, Status: Full}
		}
		return Node{Root: s.justified.Root, Status: Empty}
	}
	w := s.attestationScores(s.voters)
	s.addProposerBoost(w)

	// bestChild holds the heaviest viable block built on each empty and full node.
	bestChild := make([][2]int, len(s.blocks))
	for i := len(s.blocks) - 1; i > 0; i-- {
		b := &s.blocks[i]
		if b.parent < 0 || !viable[i][Pending] {
			continue
		}
		best := &bestChild[b.parent][b.parentStatus]
		if *best == 0 || s.heavier(w, i, *best) {
			*best = i
		}
	}
	for {
		status := s.payloadStatus(w, viable[at], at)
		next := bestChild[at][status]
		if next == 0 {
			return Node{Root: s.blocks[at].root, Status: status}
		}
		at = next
	}
}

func (s *Store) heavier(w weights, a, b int) bool {
	if w[a][Pending] != w[b][Pending] {
		return w[a][Pending] > w[b][Pending]
	}
	return bytes.Compare(s.blocks[a].root[:], s.blocks[b].root[:]) > 0
}

// payloadStatus chooses between a block's empty and full nodes, at least one of which is viable.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#new-get_payload_status_tiebreaker
func (s *Store) payloadStatus(w weights, viable [3]bool, i int) PayloadStatus {
	switch {
	case !viable[Full]:
		return Empty
	case !viable[Empty]:
		return Full
	}
	// The payload of the previous slot's block has no votes to go by yet.
	if s.blocks[i].slot+1 == s.CurrentSlot() {
		if s.shouldExtendPayload(i) {
			return Full
		}
		return Empty
	}
	if w[i][Empty] > w[i][Full] {
		return Empty
	}
	return Full
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-should_extend_payload
func (s *Store) shouldExtendPayload(i int) bool {
	b := &s.blocks[i]
	if !s.hasFull(i) {
		return false
	}
	// Izar wants a margin, as blocks no longer carry these votes and a member may send several.
	margin := !s.inIzar() || s.hasMargin(b.timeliness) && s.hasMargin(b.dataAvailable)
	if margin && majority(b.timeliness, VotedYes) && majority(b.dataAvailable, VotedYes) {
		return true
	}
	boosted, ok := s.indices[s.proposerBoost]
	return !ok || s.blocks[boosted].parent != i || s.blocks[boosted].parentStatus == Full
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#new-has_payload_vote_margin
func (s *Store) hasMargin(votes []PayloadVote) bool {
	margin := count(votes, VotedYes) - count(votes, VotedNo)
	return margin > 0 && uint64(margin) > uint64(len(votes))*s.config.ProposerScoreBoost/100
}

// majority reports whether more than half of the committee, silent members included, voted so.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#new-payload_timeliness
func majority(votes []PayloadVote, vote PayloadVote) bool {
	return count(votes, vote) > len(votes)/2
}

func count(votes []PayloadVote, vote PayloadVote) int {
	n := 0
	for _, v := range votes {
		if v == vote {
			n++
		}
	}
	return n
}

// ShouldBuildOnFull reports whether a proposer of slot builds on the payload of the head.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#new-should_build_on_full
func (s *Store) ShouldBuildOnFull(head Node, slot types.Slot) bool {
	i, ok := s.indices[head.Root]
	if !ok || head.Status != Full {
		return false
	}
	b := &s.blocks[i]
	return b.slot+1 != slot || !majority(b.timeliness, VotedNo) && !majority(b.dataAvailable, VotedNo)
}

// ProposerHead returns the node a proposer of slot builds on: the head, or its parent when the head
// came late and drew few votes.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#modified-get_proposer_head
func (s *Store) ProposerHead(head Node, slot types.Slot) Node {
	i, ok := s.indices[head.Root]
	if !ok || s.blocks[i].parent < 0 || s.proposerBoost == head.Root {
		return head
	}
	b := &s.blocks[i]
	parent := &s.blocks[b.parent]
	w := s.attestationScores(s.voters)
	if b.slot+1 != slot || !s.isHeadWeak(w, i) {
		return head
	}
	parentNode := Node{Root: parent.root, Status: b.parentStatus}
	if s.isProposerEquivocation(i) {
		return parentNode
	}
	finalizing := uint64(transition.ComputeEpochAtSlot(s.config, slot)-s.finalized.Epoch) <=
		s.config.ReorgMaxEpochsSinceFinalization
	onTime := s.timeIntoSlotMs() <= s.dueMs(s.config.ProposerReorgCutoffBPS)
	parentStrong := w[b.parent][Pending] > s.committeeFraction(s.config.ReorgParentWeightThreshold)
	if !b.attestTimely && b.unrealized == parent.unrealized && finalizing && onTime &&
		parent.slot+1 == b.slot && parentStrong {
		return parentNode
	}
	return head
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/fork-choice.md#is_proposer_equivocation
func (s *Store) isProposerEquivocation(i int) bool {
	for j := range s.blocks {
		if j != i && s.blocks[j].slot == s.blocks[i].slot && s.blocks[j].proposer == s.blocks[i].proposer {
			return true
		}
	}
	return slices.ContainsFunc(s.pruned, func(other prunedBlock) bool {
		return other.slot == s.blocks[i].slot && other.proposer == s.blocks[i].proposer
	})
}

// Leaf is a node with nothing built on it that could become the head, with its weight.
type Leaf struct {
	Node
	Weight types.Gwei
}

// ViableLeaves returns the leaves under the justified block that could become the head.
func (s *Store) ViableLeaves() []Leaf {
	at, ok := s.indices[s.justified.Root]
	if !ok {
		return nil
	}
	viable, w := s.viable(), s.attestationScores(s.voters)
	s.addProposerBoost(w)
	hasChild := make([][2]bool, len(s.blocks))
	for i := range s.blocks {
		if b := &s.blocks[i]; b.parent >= 0 && !s.dead(i) {
			hasChild[b.parent][b.parentStatus] = true
		}
	}
	var leaves []Leaf
	for i := range s.blocks {
		if from, _ := s.ancestor(i, Pending, s.blocks[at].slot); from != at {
			continue
		}
		for _, status := range []PayloadStatus{Empty, Full} {
			if !viable[i][status] || hasChild[i][status] {
				continue
			}
			weight := w[i][status]
			if b := &s.blocks[i]; b.hasPayload {
				weight = w[i][Pending]
			} else if b.slot+1 == s.CurrentSlot() {
				weight = 0
			}
			leaves = append(leaves, Leaf{Node{s.blocks[i].root, status}, weight})
		}
	}
	return leaves
}

// TreeNode is a node that fork choice keeps, with what it knows of it.
type TreeNode struct {
	Node
	Slot types.Slot
	// Parent is the node that this one builds on, or nil if that is no longer kept.
	Parent               *Node
	Justified, Finalized izar.Checkpoint
	Weight               types.Gwei
	// ExecutionHash is the last payload of the node's chain.
	ExecutionHash       types.Hash32
	Optimistic, Invalid bool
	// Voted, Present and DataAvailable count the payload timeliness committee seats of the block that
	// voted, that saw the payload in time and that saw its blobs.
	Voted, Present, DataAvailable int
}

// Tree returns every node, each after the one it builds on: a block's pending node, its empty one unless its payload is in
// it, and its full one once its payload is here.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#modified-get_node_children
func (s *Store) Tree() []TreeNode {
	w := s.attestationScores(s.voters)
	s.addProposerBoost(w)
	var nodes []TreeNode
	for i := range s.blocks {
		b := &s.blocks[i]
		statuses := []PayloadStatus{Pending, Empty, Full}
		if b.hasPayload {
			statuses = []PayloadStatus{Pending, Full}
		} else if !b.imported {
			statuses = statuses[:2]
		}
		for _, status := range statuses {
			n := TreeNode{
				Node: Node{b.root, status}, Slot: b.slot, Justified: b.justified, Finalized: b.finalized,
				Weight: w[i][status], ExecutionHash: s.executionHash(i, status),
				Voted:   len(b.timeliness) - count(b.timeliness, NotVoted),
				Present: count(b.timeliness, VotedYes), DataAvailable: count(b.dataAvailable, VotedYes),
			}
			switch {
			case status != Pending:
				n.Parent = &Node{b.root, Pending}
			case b.parent >= 0:
				n.Parent = &Node{s.blocks[b.parent].root, b.parentStatus}
			}
			state := s.payloads[n.ExecutionHash]
			n.Optimistic, n.Invalid = state == optimistic, state == invalid
			nodes = append(nodes, n)
		}
	}
	return nodes
}

// Prune drops every block that does not descend from the finalized block, and returns their roots.
func (s *Store) Prune() []types.Root {
	root, ok := s.indices[s.finalized.Root]
	if !ok || root == 0 {
		return nil
	}
	moved := make([]int, len(s.blocks))
	var kept []block
	var dropped []types.Root
	oldest := s.blocks[root].slot
	s.pruned = slices.DeleteFunc(s.pruned, func(b prunedBlock) bool { return b.slot < oldest })
	for i := range s.blocks {
		b := s.blocks[i]
		switch {
		case i == root:
			b.parent = -1
		case b.parent >= 0 && moved[b.parent] >= 0 && i > root:
			b.parent = moved[b.parent]
		default:
			moved[i] = -1
			delete(s.indices, b.root)
			dropped = append(dropped, b.root)
			if b.slot >= oldest {
				s.pruned = append(s.pruned, prunedBlock{b.slot, b.proposer, b.ptcTimely})
			}
			continue
		}
		moved[i] = len(kept)
		s.indices[b.root] = len(kept)
		kept = append(kept, b)
	}
	s.blocks, s.head = kept, nil
	known := map[types.Hash32]bool{}
	for i := range kept {
		known[kept[i].blockHash], known[kept[i].parentHash] = true, true
	}
	maps.DeleteFunc(s.payloads, func(hash types.Hash32, _ payloadState) bool { return !known[hash] })
	for i := range s.messages {
		if m := &s.messages[i]; m.voted && m.block >= 0 {
			m.block = moved[m.block]
		}
	}
	return dropped
}
