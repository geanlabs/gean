// Package transition is lean Ethereum's state transition: what a block does to a state, and how
// votes justify and finalize blocks under the 3SF-mini rules.
package transition

import (
	"errors"
	"fmt"

	"github.com/geanlabs/gean/internal/lean/types"
)

// Why a block is refused.
var (
	ErrSlotNotInFuture = errors.New("slot is not after the state's")
	ErrSlotMismatch    = errors.New("block is not at the state's slot")
	ErrOlderThanParent = errors.New("block is not after its parent")
	ErrWrongProposer   = errors.New("wrong proposer")
	ErrWrongParent     = errors.New("wrong parent root")
	ErrWrongStateRoot  = errors.New("wrong state root")
	ErrNoValidators    = errors.New("state has no validators")
	ErrHistoryFull     = errors.New("slot is past what the state's history can hold")
	ErrTooManyVotes    = errors.New("too many distinct attestation data")
	ErrVotesMisaligned = errors.New("state's votes do not match its targets and validators")
	ErrZeroTarget      = errors.New("state has votes for the zero root")
	ErrSlotNotTracked  = errors.New("attestation names a slot that is not in the block's past")
	ErrNoVoters        = errors.New("attestation has no voters")
	ErrUnknownVoter    = errors.New("attestation has a voter who is not a validator")
)

// StateTransition applies block to state, and checks that it leads to the state root the block
// names. The caller checks the block's signatures. A failure leaves state partly changed.
func StateTransition(state *types.State, block *types.Block) error {
	if err := ApplyBlock(state, block); err != nil {
		return err
	}
	root, err := state.HashTreeRoot()
	if err != nil {
		return err
	}
	if block.StateRoot != root {
		return fmt.Errorf("%w: block has %x, not %x", ErrWrongStateRoot, block.StateRoot, root)
	}
	return nil
}

// ApplyBlock is StateTransition without the check of the state root, which a block that is still
// being built does not have.
func ApplyBlock(state *types.State, block *types.Block) error {
	if err := ProcessSlots(state, block.Slot); err != nil {
		return err
	}
	return ProcessBlock(state, block)
}

// ProcessBlock applies block to a state that is at its slot already.
func ProcessBlock(state *types.State, block *types.Block) error {
	if err := processHeader(state, block); err != nil {
		return err
	}
	return processAttestations(state, block.Body.Attestations)
}

// ProcessSlots moves state on to slot. An empty slot changes nothing but the slot number, except
// that the first one after a block fills in the state root of the block's header.
func ProcessSlots(state *types.State, slot types.Slot) error {
	if slot <= state.Slot {
		return fmt.Errorf("%w: %d, state is at %d", ErrSlotNotInFuture, slot, state.Slot)
	}
	if state.LatestBlockHeader.StateRoot == (types.Root{}) {
		root, err := state.HashTreeRoot()
		if err != nil {
			return err
		}
		state.LatestBlockHeader.StateRoot = root
	}
	state.Slot = slot
	return nil
}

// Proposer is whose turn it is to propose at slot, out of validators, which must not be 0.
func Proposer(slot types.Slot, validators int) types.ValidatorIndex {
	return types.ValidatorIndex(uint64(slot) % uint64(validators)) //nolint:gosec // a count is not negative
}

func processHeader(state *types.State, block *types.Block) error {
	parent := &state.LatestBlockHeader
	if block.Slot != state.Slot {
		return fmt.Errorf("%w: %d, not %d", ErrSlotMismatch, block.Slot, state.Slot)
	}
	if block.Slot <= parent.Slot {
		return fmt.Errorf("%w: %d, parent is at %d", ErrOlderThanParent, block.Slot, parent.Slot)
	}
	if len(state.Validators) == 0 {
		return ErrNoValidators
	}
	if want := Proposer(block.Slot, len(state.Validators)); block.ProposerIndex != want {
		return fmt.Errorf("%w: %d, not %d", ErrWrongProposer, block.ProposerIndex, want)
	}
	parentRoot, err := parent.HashTreeRoot()
	if err != nil {
		return err
	}
	if block.ParentRoot != parentRoot {
		return fmt.Errorf("%w: %x, not %x", ErrWrongParent, block.ParentRoot, parentRoot)
	}
	// The hash also checks the size of the body.
	bodyRoot, err := block.Body.HashTreeRoot()
	if err != nil {
		return err
	}

	// The first block makes its parent, the genesis block, the first checkpoint.
	if parent.Slot == 0 {
		state.LatestJustified = types.Checkpoint{Root: parentRoot}
		state.LatestFinalized = types.Checkpoint{Root: parentRoot}
	}

	// Both lists grow by a slot number that the block picks, so check it before making room.
	finalized := state.LatestFinalized.Slot
	added := uint64(block.Slot - parent.Slot)
	if added > uint64(types.HistoricalRootsLimit-len(state.HistoricalBlockHashes)) || //nolint:gosec // decoding checks the length
		block.Slot > finalized && block.Slot-finalized > types.HistoricalRootsLimit {
		return fmt.Errorf("%w: %d, parent is at %d", ErrHistoryFull, block.Slot, parent.Slot)
	}
	state.HistoricalBlockHashes = append(state.HistoricalBlockHashes, parentRoot)
	state.HistoricalBlockHashes = append(state.HistoricalBlockHashes, make([]types.Root, added-1)...)
	if block.Slot > finalized {
		if tracked := int(block.Slot - finalized - 1); tracked > state.JustifiedSlots.Len() { //nolint:gosec // below the limit
			state.JustifiedSlots = state.JustifiedSlots.Resize(0, tracked)
		}
	}

	// The state root stays empty until the next slot: this block is still changing the state.
	state.LatestBlockHeader = types.BlockHeader{
		Slot:          block.Slot,
		ProposerIndex: block.ProposerIndex,
		ParentRoot:    block.ParentRoot,
		BodyRoot:      bodyRoot,
	}
	return nil
}
