package transition

import (
	"errors"
	"fmt"
	"slices"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// EnvelopeState is what CheckEnvelope reads of the post state of the envelope's block.
type EnvelopeState struct {
	GenesisTime uint64
	Slot        types.Slot
	ParentRoot  types.Root   // of the latest block header
	ParentHash  types.Hash32 // latest_block_hash
	Bid         *izar.ExecutionPayloadBid
	Withdrawals []izar.Withdrawal // payload_expected_withdrawals
}

// CheckEnvelope makes the checks of verify_execution_payload_envelope but for those of the signature and by the
// execution engine. The caller finds the state by the envelope's block root, so this does not hash the state to compare
// the two.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/fork-choice.md#new-verify_execution_payload_envelope
func CheckEnvelope(c *types.Config, envelope *izar.ExecutionPayloadEnvelope, requestsRoot types.Root, s EnvelopeState) error {
	if err := CheckEnvelopeMatchesBlock(envelope, requestsRoot, s.Slot, s.ParentRoot, s.ParentHash, s.Bid); err != nil {
		return err
	}
	switch payload := &envelope.Payload; {
	case payload.Timestamp != s.GenesisTime+uint64(s.Slot)*c.SlotDurationMs/1000:
		return fmt.Errorf("payload timestamp %d is not its slot's", payload.Timestamp)
	case !slices.Equal(payload.Withdrawals, s.Withdrawals):
		return errors.New("payload's withdrawals are not the expected ones")
	}
	return nil
}

// CheckEnvelopeMatchesBlock checks an envelope against what its block commits to. The caller finds the
// block by the envelope's root. The root of the requests differs between Gloas and the later forks.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/fork-choice.md#new-execution_payload_envelope_matches_block
func CheckEnvelopeMatchesBlock(envelope *izar.ExecutionPayloadEnvelope, requestsRoot types.Root, slot types.Slot,
	parentRoot types.Root, parentHash types.Hash32, bid *izar.ExecutionPayloadBid) error {
	payload := &envelope.Payload
	switch {
	case envelope.BuilderIndex != bid.BuilderIndex:
		return fmt.Errorf("envelope of builder %d, want %d", envelope.BuilderIndex, bid.BuilderIndex)
	case payload.GasLimit != bid.GasLimit:
		return fmt.Errorf("payload gas limit %d, want %d", payload.GasLimit, bid.GasLimit)
	case payload.SlotNumber != uint64(slot):
		return fmt.Errorf("payload slot %d, want %d", payload.SlotNumber, slot)
	case envelope.ParentBeaconBlockRoot != parentRoot:
		return errors.New("envelope's parent beacon block root is not the block's")
	case payload.PrevRandao != bid.PrevRandao:
		return errors.New("payload's prev_randao is not the bid's")
	case payload.BlockHash != bid.BlockHash:
		return fmt.Errorf("payload block hash %x, want %x", payload.BlockHash, bid.BlockHash)
	case payload.ParentHash != parentHash:
		return fmt.Errorf("payload parent hash %x, want %x", payload.ParentHash, parentHash)
	case requestsRoot != bid.ExecutionRequestsRoot:
		return errors.New("envelope's execution requests are not the ones the bid commits to")
	}
	return nil
}
