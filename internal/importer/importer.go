// Package importer takes blocks, payloads and votes into the chain: it verifies each against the
// state it depends on, and hands what passes to fork choice.
package importer

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/forkchoice"
	"github.com/geanlabs/gean/internal/state"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// Importer holds the chain since finality. It is not safe for concurrent use.
type Importer struct {
	config *types.Config
	verify transition.SignatureVerifier
	hasher *state.Hasher

	forkChoice *forkchoice.Store
	// states holds the post state of every block fork choice holds.
	states map[types.Root]*izar.BeaconState
	// checkpointStates holds states advanced to a checkpoint's epoch.
	checkpointStates map[izar.Checkpoint]*izar.BeaconState
	// requests holds the execution requests of the payloads of those blocks, as far as they are known.
	requests map[types.Root]*izar.ExecutionRequests
	// invalid holds the slots of blocks that failed the state transition, until finality passes them.
	invalid map[types.Root]types.Slot
}

// ErrInvalidBlock is why a block on one that failed the state transition is refused.
var ErrInvalidBlock = errors.New("invalid block")

// New returns an importer that starts from an anchor block and its post state.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-get_forkchoice_store
func New(c *types.Config, block *izar.BeaconBlock, anchor *izar.BeaconState,
	verify transition.SignatureVerifier) (*Importer, error) {
	stateRoot, err := c.SSZ().HashTreeRoot(anchor)
	if err != nil {
		return nil, err
	}
	if block.StateRoot != stateRoot {
		return nil, fmt.Errorf("anchor state root %x, but its block has %x", stateRoot, block.StateRoot)
	}
	root, err := c.SSZ().HashTreeRoot(block)
	if err != nil {
		return nil, err
	}
	i := &Importer{
		config:           c,
		verify:           verify,
		hasher:           state.NewHasher(c),
		states:           map[types.Root]*izar.BeaconState{root: anchor},
		checkpointStates: map[izar.Checkpoint]*izar.BeaconState{},
		requests:         map[types.Root]*izar.ExecutionRequests{},
		invalid:          map[types.Root]types.Slot{},
	}
	i.forkChoice, err = forkchoice.New(c, root, block, anchor, i.checkpointState)
	if err != nil {
		return nil, err
	}
	return i, nil
}

// ForkChoice returns the store the importer feeds, for reading.
func (i *Importer) ForkChoice() *forkchoice.Store { return i.forkChoice }

// State returns the post state of an imported block, or nil. It never changes, so any goroutine may
// read it.
func (i *Importer) State(block types.Root) *izar.BeaconState { return i.states[block] }

// EpochState returns the post state of an imported block, advanced to epoch if it is of an earlier
// one. The caller makes sure that few blocks are asked for, as advancing one is slow.
func (i *Importer) EpochState(block types.Root, epoch types.Epoch) (*izar.BeaconState, error) {
	if s := i.states[block]; s != nil && transition.ComputeEpochAtSlot(i.config, s.Slot) >= epoch {
		return s, nil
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
	s, ok := i.states[checkpoint.Root]
	if !ok {
		return nil, fmt.Errorf("no state for checkpoint block %x", checkpoint.Root)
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
	i.prune()
	return nil
}

// OnBlock imports a block, then the votes and slashings it carries.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-on_block
func (i *Importer) OnBlock(signed *izar.SignedBeaconBlock) error {
	block := &signed.Message
	root, err := i.config.SSZ().HashTreeRoot(block)
	if err != nil {
		return err
	}
	if i.Invalid(root) || i.Invalid(block.ParentRoot) {
		return fmt.Errorf("%w %x or its parent", ErrInvalidBlock, root)
	}
	// This also refuses a block from the future, which the transition would run every slot up to.
	if err := i.forkChoice.CheckBlock(root, block); err != nil {
		if errors.Is(err, forkchoice.ErrKnownBlock) {
			return nil
		}
		return err
	}
	parent := i.states[block.ParentRoot]
	if block.Slot <= parent.Slot {
		return fmt.Errorf("block of slot %d on a block of slot %d", block.Slot, parent.Slot)
	}
	if err := transition.VerifyProposer(i.config, parent, signed, i.verify); err != nil {
		return err
	}
	post := state.Copy(parent)
	if err := transition.StateTransition(i.config, i.hasher, post, signed, i.verify); err != nil {
		// The root does not cover the block's own signature, but that is verified above.
		i.invalid[root] = block.Slot
		return err
	}
	i.states[root] = post
	if err := i.forkChoice.AddBlock(root, block, post); err != nil {
		if !i.forkChoice.Contains(root) {
			delete(i.states, root)
		}
		return err
	}
	// The block is valid whether or not fork choice can use all it carries: it may hold votes for
	// blocks this node has not seen.
	for a := range block.Body.Attestations {
		_ = i.onBlockAttestation(root, &block.Body.Attestations[a])
	}
	for a := range block.Body.AttesterSlashings {
		_ = i.OnAttesterSlashing(&block.Body.AttesterSlashings[a])
	}
	i.prune()
	return nil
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
	verify := i.verify
	if own == target.Root {
		verify = nil
	}
	return i.onAttestation(attestation, true, verify)
}

// OnAttestation counts the votes of an attestation from the network.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/fork-choice.md#on_attestation
func (i *Importer) OnAttestation(attestation *izar.Attestation) error {
	return i.onAttestation(attestation, false, i.verify)
}

// committeeState returns a state that has the committees of an attestation's target epoch, which are
// settled when the epoch before it starts. The attested block's own state serves unless the block is
// older than that, so an attestation, whose signatures are yet to be checked, rarely has a state
// advanced for it, and never for a block that no chain has as its checkpoint.
func (i *Importer) committeeState(data *izar.AttestationData) (*izar.BeaconState, error) {
	s, ok := i.states[data.BeaconBlockRoot]
	if !ok {
		return nil, fmt.Errorf("no state for attested block %x", data.BeaconBlockRoot)
	}
	if transition.ComputeEpochAtSlot(i.config, s.Slot)+1 >= data.Target.Epoch {
		return s, nil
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
	justified, err := i.checkpointState(i.forkChoice.Justified())
	if err != nil {
		return err
	}
	for _, indexed := range []*izar.IndexedAttestation{first, second} {
		if err := i.verifyIndexedAttestation(justified, indexed, i.verify); err != nil {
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
	s, ok := i.states[root]
	if !ok {
		return nil, fmt.Errorf("envelope: %w %x", forkchoice.ErrUnknownBlock, root)
	}
	if i.forkChoice.PayloadVerified(root) {
		return nil, nil
	}
	if err := transition.VerifyExecutionPayloadEnvelope(i.config, s, signed, i.verify); err != nil {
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
func (i *Importer) OnPayloadStatus(root types.Root, status execution.PayloadStatus) error {
	if status.Validity != execution.Invalid {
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
	data := &message.Data
	s, ok := i.states[data.BeaconBlockRoot]
	if !ok {
		return fmt.Errorf("payload attestation: %w %x", forkchoice.ErrUnknownBlock, data.BeaconBlockRoot)
	}
	// A vote of another slot is for a block its committee does not judge.
	if data.Slot != s.Slot {
		return nil
	}
	seats := transition.PTCSeats(i.config, s, message.ValidatorIndex)
	if len(seats) == 0 {
		return fmt.Errorf("validator %d is not in the payload timeliness committee", message.ValidatorIndex)
	}
	if current := i.forkChoice.CurrentSlot(); data.Slot != current {
		return fmt.Errorf("payload attestation of slot %d at slot %d", data.Slot, current)
	}
	if err := transition.VerifyPayloadAttestationMessage(i.config, s, message, i.verify); err != nil {
		return err
	}
	return i.forkChoice.OnPayloadVote(data, seats)
}

// prune drops what finality has settled.
func (i *Importer) prune() {
	for _, root := range i.forkChoice.Prune() {
		delete(i.states, root)
		delete(i.requests, root)
	}
	finalized := transition.ComputeStartSlotAtEpoch(i.config, i.forkChoice.Finalized().Epoch)
	maps.DeleteFunc(i.invalid, func(_ types.Root, slot types.Slot) bool { return slot <= finalized })
	// Votes no longer come for a target before the previous epoch.
	epoch := transition.ComputeEpochAtSlot(i.config, i.forkChoice.CurrentSlot())
	for checkpoint := range i.checkpointStates {
		if checkpoint.Epoch+1 < epoch && checkpoint != i.forkChoice.Justified() {
			delete(i.checkpointStates, checkpoint)
		}
	}
}
