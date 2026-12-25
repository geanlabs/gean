// Package importer takes blocks, payloads and votes into the chain: it verifies each against the
// state it depends on, and hands what passes to the store on disk and to fork choice.
package importer

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/forkchoice"
	"github.com/geanlabs/gean/internal/state"
	"github.com/geanlabs/gean/internal/store"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// Importer holds the chain since finality. It is not safe for concurrent use.
type Importer struct {
	// Voted is told of the validators whose votes are in a block that is imported, unless it is nil.
	Voted func(voters []types.ValidatorIndex, slot types.Slot)

	config *types.Config
	verify *verifier
	hasher *state.Hasher
	store  *store.Store

	forkChoice *forkchoice.Store
	// states holds the post states of blocks of the last epochs. Those of the others that fork choice
	// holds are rebuilt from what is stored.
	states map[types.Root]*izar.BeaconState
	// newest is the highest slot of a block imported.
	newest types.Slot
	// finalized is the finalized block that the store knows of.
	finalized types.Root
	// replaying is set while blocks come from the store.
	replaying bool
	// checkpointStates holds states advanced to a checkpoint's epoch.
	checkpointStates map[izar.Checkpoint]*izar.BeaconState
	// requests holds the execution requests of the payloads of those blocks, as far as they are known.
	requests map[types.Root]*izar.ExecutionRequests
	// invalid holds the slots of blocks that failed the state transition, until finality passes them.
	invalid map[types.Root]types.Slot
}

// ErrInvalidBlock is why a block on one that failed the state transition is refused.
var ErrInvalidBlock = errors.New("invalid block")

// recentEpochs is how many epochs before the newest block states are held for.
const recentEpochs = 2

// New starts the chain of an empty store at an anchor block and its post state, and returns its
// importer.
func New(c *types.Config, st *store.Store, signed *izar.SignedBeaconBlock, anchor *izar.BeaconState,
	verify transition.SignatureVerifier) (*Importer, error) {
	stateRoot, err := c.SSZ().HashTreeRoot(anchor)
	if err != nil {
		return nil, err
	}
	if signed.Message.StateRoot != stateRoot {
		return nil, fmt.Errorf("anchor state root %x, but its block has %x", stateRoot, signed.Message.StateRoot)
	}
	root, err := c.SSZ().HashTreeRoot(&signed.Message)
	if err != nil {
		return nil, err
	}
	if err := st.Init(root, signed, anchor); err != nil {
		return nil, err
	}
	return start(c, st, root, &signed.Message, anchor, verify)
}

// Open returns the importer of the chain in a store, or store.ErrEmpty. It starts from the finalized
// block, and Replay imports the rest.
func Open(c *types.Config, st *store.Store, verify transition.SignatureVerifier) (*Importer, error) {
	slot, root, err := st.Finalized()
	if err != nil {
		return nil, err
	}
	block, err := st.Block(root)
	if err != nil {
		return nil, err
	}
	anchor, err := st.State(slot, root)
	if err != nil {
		return nil, err
	}
	if block == nil || anchor == nil {
		return nil, fmt.Errorf("the store lacks the finalized block %x or its state", root)
	}
	return start(c, st, root, &block.Message, anchor, verify)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-get_forkchoice_store
func start(c *types.Config, st *store.Store, root types.Root, block *izar.BeaconBlock, anchor *izar.BeaconState,
	verify transition.SignatureVerifier) (*Importer, error) {
	i := &Importer{
		store:            st,
		newest:           block.Slot,
		finalized:        root,
		config:           c,
		verify:           newVerifier(verify),
		hasher:           state.NewHasher(c),
		states:           map[types.Root]*izar.BeaconState{root: anchor},
		checkpointStates: map[izar.Checkpoint]*izar.BeaconState{},
		requests:         map[types.Root]*izar.ExecutionRequests{},
		invalid:          map[types.Root]types.Slot{},
	}
	post, err := settled(c, anchor, block.Slot)
	if err != nil {
		return nil, err
	}
	i.forkChoice, err = forkchoice.New(c, anchor.GenesisTime, anchor.Slot, root, *forkChoiceBlock(block), *post, i.votersAt)
	if err != nil {
		return nil, err
	}
	return i, nil
}

// ForkChoice returns the store the importer feeds, for reading.
func (i *Importer) ForkChoice() *forkchoice.Store { return i.forkChoice }

// RecentState returns the post state of an imported block of the last epochs, or nil. It never changes,
// so any goroutine may read it. The same goes for the states below.
func (i *Importer) RecentState(block types.Root) *izar.BeaconState { return i.states[block] }

// State returns the post state of any block that fork choice holds. The caller makes sure that few
// blocks are asked for, as rebuilding a state is slow.
func (i *Importer) State(block types.Root) (*izar.BeaconState, error) {
	if s := i.states[block]; s != nil {
		return s, nil
	}
	if !i.forkChoice.Contains(block) {
		return nil, fmt.Errorf("state: %w %x", forkchoice.ErrUnknownBlock, block)
	}
	s, err := Rebuild(i.config, i.store, i.hasher, block, i.RecentState)
	if err != nil {
		return nil, err
	}
	i.states[block] = s
	return s, nil
}

// Rebuild returns the post state of a stored block that is the finalized one or comes after it. It
// starts from the nearest state that is stored or that held returns. Any goroutine may call it.
func Rebuild(c *types.Config, st *store.Store, h *state.Hasher, block types.Root,
	held func(types.Root) *izar.BeaconState) (*izar.BeaconState, error) {
	finalized, _, err := st.Finalized()
	if err != nil {
		return nil, err
	}
	var after []*izar.SignedBeaconBlock
	root := block
	s := held(root)
	for s == nil {
		signed, err := st.Block(root)
		if err != nil {
			return nil, err
		}
		if signed == nil || signed.Message.Slot < finalized {
			return nil, fmt.Errorf("the store has no state for block %x", block)
		}
		if s, err = st.State(signed.Message.Slot, root); err != nil {
			return nil, err
		}
		if s != nil {
			break
		}
		after = append(after, signed)
		root = signed.Message.ParentRoot
		s = held(root)
	}
	for _, signed := range slices.Backward(after) {
		s = state.Copy(s)
		if err := transition.StateTransition(c, h, s, signed, verified); err != nil {
			return nil, fmt.Errorf("rebuild the state of %x: %w", block, err)
		}
	}
	return s, nil
}

// verified takes the signatures of what was verified before it was stored.
func verified(xmss.PublicKey, xmss.Message, xmss.Signature) error { return nil }

// EpochState returns the post state of an imported block, advanced to epoch if it is of an earlier
// one. The caller makes sure that few blocks are asked for, as advancing one is slow.
func (i *Importer) EpochState(block types.Root, epoch types.Epoch) (*izar.BeaconState, error) {
	if slot, ok := i.forkChoice.Slot(block); ok && transition.ComputeEpochAtSlot(i.config, slot) >= epoch {
		return i.State(block)
	}
	return i.checkpointState(izar.Checkpoint{Epoch: epoch, Root: block})
}

// ExecutionRequests returns the requests in the payload of an imported block, or nil if no payload
// of it passed CheckExecutionPayloadEnvelope.
func (i *Importer) ExecutionRequests(block types.Root) *izar.ExecutionRequests {
	return i.requests[block]
}

// Invalid reports whether the block failed the state transition.
func (i *Importer) Invalid(block types.Root) bool {
	_, ok := i.invalid[block]
	return ok
}

// checkpointState returns the state of a checkpoint's block advanced to its epoch.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/fork-choice.md#store_target_checkpoint_state
func (i *Importer) checkpointState(checkpoint izar.Checkpoint) (*izar.BeaconState, error) {
	if s, ok := i.checkpointStates[checkpoint]; ok {
		return s, nil
	}
	s, err := i.State(checkpoint.Root)
	if err != nil {
		return nil, err
	}
	if start := transition.ComputeStartSlotAtEpoch(i.config, checkpoint.Epoch); s.Slot < start {
		s = state.Copy(s)
		if err := transition.ProcessSlots(i.config, i.hasher, s, start); err != nil {
			return nil, err
		}
	}
	i.checkpointStates[checkpoint] = s
	return s, nil
}

// OnTick moves the chain's time forward, to a Unix time in milliseconds.
func (i *Importer) OnTick(timeMs uint64) error {
	if err := i.forkChoice.OnTick(timeMs); err != nil {
		return err
	}
	return i.prune()
}

// Replay imports what the store has after the finalized block. The chain's time has to be set, as a
// block from the future is refused. The execution client has yet to judge the payloads again.
func (i *Importer) Replay() error {
	slot, _, err := i.store.Finalized()
	if err != nil {
		return err
	}
	i.replaying = true
	defer func() { i.replaying = false }()
	for entry, err := range i.store.Chain(slot) {
		if err != nil {
			return err
		}
		// What fails here is a fork that finality has settled since, or damaged. Peers have the rest.
		if err := i.replay(entry.Root); err != nil {
			logger.Warn(logger.Chain, "stored block %x of slot %d: %v", entry.Root, entry.Slot, err)
		}
	}
	return nil
}

func (i *Importer) replay(root types.Root) error {
	if !i.forkChoice.Contains(root) {
		signed, err := i.store.Block(root)
		if err != nil {
			return err
		}
		if signed == nil {
			return errors.New("not stored")
		}
		if err := i.OnBlock(signed); err != nil {
			return err
		}
	}
	envelope, err := i.store.Envelope(root)
	if err != nil || envelope == nil {
		return err
	}
	if _, err := i.CheckExecutionPayloadEnvelope(envelope); err != nil {
		return err
	}
	return i.OnPayloadStatus(envelope, execution.PayloadStatus{Validity: execution.Unknown})
}

// verifier returns what checks the signatures of what is being imported.
func (i *Importer) verifier() *verifier {
	if i.replaying {
		return nil // They were good before.
	}
	return i.verify
}

// Verification is how checking the signatures of a block's attestations went.
type Verification struct {
	// Started and Finished are zero if it did not come to that.
	Started, Finished time.Time
	// Fresh is how many signatures were verified, and Known how many had been before. That is not all if one is bad.
	Fresh, Known int
	Err          error
}

// PendingBlock is a block on its way into the chain.
type PendingBlock struct {
	Root   types.Root
	Signed *izar.SignedBeaconBlock
	// Verification is of its attestations, once Transition returned.
	Verification Verification

	config       *types.Config
	hasher       *state.Hasher
	verify       *verifier
	parent, post *izar.BeaconState
	// invalid is set if the block can never be imported, whoever sends it.
	invalid bool
}

// OnBlock imports a block, then the votes and slashings it carries.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-on_block
func (i *Importer) OnBlock(signed *izar.SignedBeaconBlock) error {
	pending, err := i.CheckBlock(signed)
	if err != nil || pending == nil {
		return err
	}
	return i.AddBlock(pending, pending.Transition())
}

// CheckBlock makes the checks of a block that come before its state transition. It returns nil if the
// block is already imported.
func (i *Importer) CheckBlock(signed *izar.SignedBeaconBlock) (*PendingBlock, error) {
	block := &signed.Message
	root, err := i.config.SSZ().HashTreeRoot(block)
	if err != nil {
		return nil, err
	}
	if i.Invalid(root) || i.Invalid(block.ParentRoot) {
		return nil, fmt.Errorf("%w %x or its parent", ErrInvalidBlock, root)
	}
	// This also refuses a block from the future, which the transition would run every slot up to.
	if err := i.forkChoice.CheckBlock(root, forkChoiceBlock(block)); err != nil {
		if errors.Is(err, forkchoice.ErrKnownBlock) {
			return nil, nil
		}
		return nil, err
	}
	parent, err := i.State(block.ParentRoot)
	if err != nil {
		return nil, err
	}
	if block.Slot <= parent.Slot {
		return nil, fmt.Errorf("block of slot %d on a block of slot %d", block.Slot, parent.Slot)
	}
	return &PendingBlock{
		Root: root, Signed: signed, config: i.config, hasher: i.hasher, verify: i.verifier(), parent: parent,
	}, nil
}

// Transition verifies the block and computes its post state. It takes long, and any goroutine may call
// it. Its error goes to AddBlock.
func (p *PendingBlock) Transition() error {
	if err := transition.VerifyProposer(p.config, p.parent, p.Signed, p.verify.Verify); err != nil {
		return err
	}
	post := state.Copy(p.parent)
	if err := p.apply(post); err != nil {
		// The root does not cover the block's own signature, but that is verified above.
		p.invalid = true
		return err
	}
	p.post = post
	return nil
}

// apply applies the block to its parent's state, and then verifies the signatures, as all have to be good.
func (p *PendingBlock) apply(post *izar.BeaconState) error {
	var s signatures
	if err := transition.StateTransition(p.config, p.hasher, post, p.Signed, s.add); err != nil {
		return err
	}
	// Those of the attestations are the last.
	first := len(s)
	for i := range p.Signed.Message.Body.Attestations {
		first -= len(p.Signed.Message.Body.Attestations[i].Signature)
	}
	if _, _, err := s[:first].verify(p.verify); err != nil {
		return err
	}
	v := &p.Verification
	v.Started = time.Now()
	v.Fresh, v.Known, v.Err = s[first:].verify(p.verify)
	v.Finished = time.Now()
	return v.Err
}

// AddBlock imports a block whose Transition returned err, and returns err if there is one.
func (i *Importer) AddBlock(p *PendingBlock, err error) error {
	root, block := p.Root, &p.Signed.Message
	if err != nil {
		if p.invalid {
			i.invalid[root] = block.Slot
		}
		return err
	}
	// The chain may have moved on during the transition.
	if err := i.forkChoice.CheckBlock(root, forkChoiceBlock(block)); err != nil {
		if errors.Is(err, forkchoice.ErrKnownBlock) {
			return nil
		}
		return err
	}
	forkChoicePost, err := postState(i.config, p.post, block.Slot)
	if err != nil {
		return err
	}
	// The block is stored first, as those on it cannot be replayed without it. The first state of an
	// epoch on each branch is what the others are rebuilt from.
	if !i.replaying {
		var snapshot *izar.BeaconState
		if transition.ComputeEpochAtSlot(i.config, block.Slot) > transition.ComputeEpochAtSlot(i.config, p.parent.Slot) {
			snapshot = p.post
		}
		if err := i.store.PutBlock(root, p.Signed, snapshot); err != nil {
			return err
		}
	}
	i.states[root] = p.post
	if err := i.forkChoice.AddBlock(root, forkChoiceBlock(block), forkChoicePost); err != nil {
		delete(i.states, root)
		return err
	}
	i.newest = max(i.newest, block.Slot)
	// The block is valid whether or not fork choice can use all it carries: it may hold votes for
	// blocks this node has not seen.
	for a := range block.Body.Attestations {
		_ = i.onBlockAttestation(root, &block.Body.Attestations[a])
	}
	for a := range block.Body.AttesterSlashings {
		_ = i.OnAttesterSlashing(&block.Body.AttesterSlashings[a])
	}
	return i.prune()
}

// onBlockAttestation counts the votes of an attestation in an imported block. The transition has
// verified its signatures against the block's own chain, which settles them if the target is on it.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/fork-choice.md#on_attestation
func (i *Importer) onBlockAttestation(block types.Root, attestation *izar.Attestation) error {
	target := attestation.Data.Target
	own, err := i.forkChoice.CheckpointRoot(block, target.Epoch)
	if err != nil {
		return err
	}
	verify := i.verifier().Verify
	if own == target.Root {
		verify = nil
	}
	return i.onAttestation(attestation, true, verify)
}

// OnAttestation counts the votes of an attestation from the network.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/fork-choice.md#on_attestation
func (i *Importer) OnAttestation(attestation *izar.Attestation) error {
	return i.onAttestation(attestation, false, i.Verify)
}

// OnVotes counts votes for data whose signatures are verified. Only those of validators in the slot's
// committees on the chain of the target count.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/fork-choice.md#on_attestation
func (i *Importer) OnVotes(data *izar.AttestationData, voters []types.ValidatorIndex) error {
	if err := i.forkChoice.CheckAttestation(data, false); err != nil {
		return err
	}
	s, err := i.committeeState(data)
	if err != nil {
		return err
	}
	committees, err := transition.GetBeaconCommittees(i.config, s, data.Slot)
	if err != nil {
		return err
	}
	members := map[types.ValidatorIndex]bool{}
	for _, committee := range committees {
		for _, member := range committee {
			members[member] = true
		}
	}
	voters = slices.DeleteFunc(slices.Clone(voters), func(v types.ValidatorIndex) bool { return !members[v] })
	return i.forkChoice.OnAttestation(data, voters)
}

// committeeState returns a state that has the committees of an attestation's target epoch, which are
// settled when the epoch before it starts. The attested block's own state serves unless the block is
// older than that, so an attestation, whose signatures are yet to be checked, rarely has a state
// advanced for it, and never for a block that no chain has as its checkpoint.
func (i *Importer) committeeState(data *izar.AttestationData) (*izar.BeaconState, error) {
	slot, _ := i.forkChoice.Slot(data.BeaconBlockRoot)
	if transition.ComputeEpochAtSlot(i.config, slot)+1 >= data.Target.Epoch {
		return i.State(data.BeaconBlockRoot)
	}
	if !i.forkChoice.CouldBeCheckpoint(data.Target) {
		return nil, fmt.Errorf("attestation target %x is no chain's checkpoint of epoch %d", data.Target.Root, data.Target.Epoch)
	}
	return i.checkpointState(data.Target)
}

// onAttestation skips the signatures if verify is nil.
func (i *Importer) onAttestation(attestation *izar.Attestation, fromBlock bool, verify transition.SignatureVerifier) error {
	if err := i.forkChoice.CheckAttestation(&attestation.Data, fromBlock); err != nil {
		return err
	}
	if len(attestation.Signature) == 0 {
		return errors.New("attestation has no signature")
	}
	s, err := i.committeeState(&attestation.Data)
	if err != nil {
		return err
	}
	attesters, err := transition.GetAttestingIndices(i.config, s, attestation)
	if err != nil {
		return err
	}
	indexed := &izar.IndexedAttestation{
		AttestingIndices: attesters, Data: attestation.Data, Signature: attestation.Signature,
	}
	if err := i.verifyIndexedAttestation(s, indexed, verify); err != nil {
		return err
	}
	if fromBlock && i.Voted != nil {
		i.Voted(attesters, attestation.Data.Slot)
	}
	return i.forkChoice.OnAttestation(&attestation.Data, attesters)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-is_valid_indexed_attestation
func (i *Importer) verifyIndexedAttestation(s *izar.BeaconState, indexed *izar.IndexedAttestation,
	verify transition.SignatureVerifier) error {
	if err := transition.CheckIndexedAttestation(s, indexed); err != nil {
		return err
	}
	if verify == nil {
		return nil
	}
	return transition.VerifyAttestationSignatures(i.config, s, indexed, verify)
}

// OnAttesterSlashing stops counting the votes of the validators a slashing shows to have equivocated.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-on_attester_slashing
func (i *Importer) OnAttesterSlashing(slashing *izar.AttesterSlashing) error {
	first, second := &slashing.Attestation1, &slashing.Attestation2
	if !transition.IsSlashableAttestationData(&first.Data, &second.Data) {
		return errors.New("attester slashing's votes do not conflict")
	}
	justified, err := i.checkpointState(i.forkChoice.JustifiedState())
	if err != nil {
		return err
	}
	for _, indexed := range []*izar.IndexedAttestation{first, second} {
		if err := i.verifyIndexedAttestation(justified, indexed, i.verifier().Verify); err != nil {
			return err
		}
	}
	var both []types.ValidatorIndex
	for _, index := range first.AttestingIndices {
		if _, ok := slices.BinarySearch(second.AttestingIndices, index); ok {
			both = append(both, index)
		}
	}
	i.forkChoice.OnEquivocation(both)
	return nil
}

// CheckExecutionPayloadEnvelope makes the consensus checks of an imported block's payload, and returns
// what the execution client is to judge, or nil if the payload is already imported. Its answer goes
// to OnPayloadStatus: waiting for it here would hold up everything else.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/fork-choice.md#new-on_execution_payload_envelope
func (i *Importer) CheckExecutionPayloadEnvelope(signed *izar.SignedExecutionPayloadEnvelope) (*izar.NewPayloadRequest, error) {
	root := signed.Message.BeaconBlockRoot
	if i.forkChoice.PayloadVerified(root) {
		return nil, nil
	}
	s, err := i.State(root)
	if err != nil {
		return nil, err
	}
	if err := transition.VerifyExecutionPayloadEnvelope(i.config, s, signed, i.verifier().Verify); err != nil {
		return nil, err
	}
	i.requests[root] = &signed.Message.ExecutionRequests
	commitments := s.LatestExecutionPayloadBid.BlobKZGCommitments
	hashes := make([]types.VersionedHash, len(commitments))
	for n, commitment := range commitments {
		hashes[n] = execution.VersionedHash(commitment)
	}
	return &izar.NewPayloadRequest{
		ExecutionPayload:      signed.Message.Payload,
		VersionedHashes:       hashes,
		ParentBeaconBlockRoot: signed.Message.ParentBeaconBlockRoot,
		ExecutionRequests:     signed.Message.ExecutionRequests,
	}, nil
}

// OnPayloadStatus imports a payload that passed CheckExecutionPayloadEnvelope and whose blob data is
// available, unless the execution client judged it invalid.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/optimistic-sync.md#how-to-optimistically-import-payloads
func (i *Importer) OnPayloadStatus(signed *izar.SignedExecutionPayloadEnvelope, status execution.PayloadStatus) error {
	root := signed.Message.BeaconBlockRoot
	if status.Validity != execution.Invalid {
		if slot, ok := i.forkChoice.Slot(root); ok && !i.replaying {
			if err := i.store.PutEnvelope(slot, signed); err != nil {
				return err
			}
		}
		return i.forkChoice.OnPayload(root, status.Validity == execution.Valid)
	}
	// Without a last valid ancestor the fault may be in what this block's bid commits to rather than
	// in the payload, which another block may commit to as well.
	if status.LatestValidHash != nil {
		if err := i.forkChoice.OnInvalidPayload(root, *status.LatestValidHash); err != nil {
			return err
		}
	}
	return fmt.Errorf("%w: %s", forkchoice.ErrInvalidPayload, status.Reason)
}

// OnPayloadAttestationMessage counts a payload timeliness committee member's vote.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-on_payload_attestation_message
func (i *Importer) OnPayloadAttestationMessage(message *izar.PayloadAttestationMessage) error {
	return i.onPayloadVote(message, i.Verify)
}

// OnPayloadVote is OnPayloadAttestationMessage for a message whose signature is verified.
func (i *Importer) OnPayloadVote(message *izar.PayloadAttestationMessage) error {
	return i.onPayloadVote(message, verified)
}

func (i *Importer) onPayloadVote(message *izar.PayloadAttestationMessage, verify transition.SignatureVerifier) error {
	data := &message.Data
	slot, ok := i.forkChoice.Slot(data.BeaconBlockRoot)
	if !ok {
		return fmt.Errorf("payload attestation: %w %x", forkchoice.ErrUnknownBlock, data.BeaconBlockRoot)
	}
	// A vote of another slot is for a block its committee does not judge.
	if data.Slot != slot {
		return nil
	}
	s, err := i.State(data.BeaconBlockRoot)
	if err != nil {
		return err
	}
	seats := transition.PTCSeats(i.config, s, message.ValidatorIndex)
	if len(seats) == 0 {
		return fmt.Errorf("validator %d is not in the payload timeliness committee", message.ValidatorIndex)
	}
	if current := i.forkChoice.CurrentSlot(); data.Slot != current {
		return fmt.Errorf("payload attestation of slot %d at slot %d", data.Slot, current)
	}
	if err := transition.VerifyPayloadAttestationMessage(i.config, s, message, verify); err != nil {
		return err
	}
	return i.forkChoice.OnPayloadVote(data, seats)
}

// prune drops what finality has settled, and states that are not recent.
func (i *Importer) prune() error {
	for _, root := range i.forkChoice.Prune() {
		delete(i.states, root)
		delete(i.requests, root)
	}
	if err := i.finalize(); err != nil {
		return err
	}
	maps.DeleteFunc(i.states, func(_ types.Root, s *izar.BeaconState) bool {
		return s.Slot+types.Slot(recentEpochs*i.config.SlotsPerEpoch) < i.newest
	})
	finalized := transition.ComputeStartSlotAtEpoch(i.config, i.forkChoice.Finalized().Epoch)
	maps.DeleteFunc(i.invalid, func(_ types.Root, slot types.Slot) bool { return slot <= finalized })
	// Votes no longer come for a target before the previous epoch.
	epoch := transition.ComputeEpochAtSlot(i.config, i.forkChoice.CurrentSlot())
	for checkpoint := range i.checkpointStates {
		if checkpoint.Epoch+1 < epoch && checkpoint != i.forkChoice.JustifiedState() {
			delete(i.checkpointStates, checkpoint)
		}
	}
	return nil
}

// finalize tells the store of a new finalized block, and deletes what peers no longer ask for.
func (i *Importer) finalize() error {
	root := i.forkChoice.Finalized().Root
	slot, ok := i.forkChoice.Slot(root)
	if !ok || root == i.finalized {
		return nil
	}
	s, err := i.State(root)
	if err != nil {
		return err
	}
	if err := i.store.Finalize(slot, root, s); err != nil {
		return err
	}
	i.finalized = root
	epoch := transition.ComputeEpochAtSlot(i.config, i.forkChoice.CurrentSlot())
	before := func(epochs types.Epoch) types.Slot {
		return transition.ComputeStartSlotAtEpoch(i.config, epoch-min(epoch, epochs))
	}
	return i.store.Expire(before(i.config.MinEpochsForBlockRequests()), before(i.config.MinEpochsForDataColumnSidecarsRequests))
}
