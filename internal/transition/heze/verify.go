package heze

import (
	"fmt"

	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// reader returns a processor that only verifies signatures, so it leaves out what processing a block needs.
func reader(c *types.Config, s *heze.BeaconState, verify SignatureVerifier) *BlockProcessor {
	return &BlockProcessor{config: c, state: s, verify: verify}
}

// VerifyProposer checks a block's proposer and signature against its parent's post state, which may be of the fork before.
// The transition checks both again, but only after running every slot between the two blocks, which this spares for
// a block that its proposer did not sign. It takes the root of the block, as one of Gloas has another than Heze sees.
func VerifyProposer(c *types.Config, parent *heze.BeaconState, slot types.Slot, proposer types.ValidatorIndex, root types.Root,
	signature types.BLSSignature, verify SignatureVerifier) error {
	if want, ok := ProposerAt(c, parent, slot); ok && proposer != want {
		return fmt.Errorf("block proposer %d, want %d", proposer, want)
	}
	if uint64(proposer) >= uint64(len(parent.Validators)) {
		return fmt.Errorf("unknown proposer %d", proposer)
	}
	message := signingRoot(root, transition.ComputeDomain(domainBeaconProposer, c.ComputeForkVersion(computeEpochAtSlot(c, slot)),
		parent.GenesisValidatorsRoot))
	if err := verify([]types.BLSPubkey{parent.Validators[proposer].Pubkey}, message, signature); err != nil {
		return fmt.Errorf("block signature: %w", err)
	}
	return nil
}

// ProposerAt returns the proposer of a slot in the state's epoch or the next, or false for another.
func ProposerAt(c *types.Config, s *heze.BeaconState, slot types.Slot) (types.ValidatorIndex, bool) {
	first := computeStartSlotAtEpoch(c, getCurrentEpoch(c, s))
	if slot < first || uint64(slot-first) >= uint64(len(s.ProposerLookahead)) {
		return 0, false
	}
	return s.ProposerLookahead[slot-first], true
}

// OfSlot returns get_beacon_committee for each committee of a slot of the epoch, in order. They must not be changed.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_beacon_committee
func (cs *Committees) OfSlot(slot types.Slot) [][]types.ValidatorIndex {
	all := make([][]types.ValidatorIndex, cs.perSlot)
	for i := range all {
		all[i] = cs.get(slot, uint64(i))
	}
	return all
}

// VerifyIndexedAttestation is is_valid_indexed_attestation.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#is_valid_indexed_attestation
func VerifyIndexedAttestation(c *types.Config, s *heze.BeaconState, attestation *heze.IndexedAttestation, verify SignatureVerifier) error {
	if err := checkAttestingIndices(s, attestation.AttestingIndices); err != nil {
		return err
	}
	return reader(c, s, verify).verifyAll(attestation.AttestingIndices, &attestation.Data, domainBeaconAttester,
		attestation.Data.Target.Epoch, attestation.Signature)
}

// PTC returns the payload timeliness committee of a slot in the epoch of the state, the one before or the next, or false
// for another slot. The selection draws with replacement, so a validator may be in it more than once.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-get_ptc
func PTC(c *types.Config, s *heze.BeaconState, slot types.Slot) ([]types.ValidatorIndex, bool) {
	epoch, current := computeEpochAtSlot(c, slot), getCurrentEpoch(c, s)
	if epoch < c.ForkEpoch(types.Gloas) || epoch+1 < current || epoch > current+1 {
		return nil, false
	}
	return s.PTCWindow[uint64(epoch+1-current)*c.SlotsPerEpoch+uint64(slot)%c.SlotsPerEpoch], true
}

// VerifyPayloadAttestationMessage verifies the signature of a payload vote.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/fork-choice.md#new-on_payload_attestation_message
func VerifyPayloadAttestationMessage(c *types.Config, s *heze.BeaconState, message *heze.PayloadAttestationMessage, verify SignatureVerifier) error {
	return reader(c, s, verify).verifyAll([]types.ValidatorIndex{message.ValidatorIndex}, &message.Data, domainPTCAttester,
		computeEpochAtSlot(c, message.Data.Slot), message.Signature)
}

// VerifyExecutionPayloadEnvelope checks an envelope against the post state of its block, and leaves the payload itself to
// the execution engine. It takes the roots of the envelope and of its requests, as those of Gloas are not what Heze sees.
// It verifies no signature if verify is nil.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/fork-choice.md#new-verify_execution_payload_envelope
func VerifyExecutionPayloadEnvelope(c *types.Config, s *heze.BeaconState, envelope *izar.ExecutionPayloadEnvelope, root, requestsRoot types.Root,
	signature types.BLSSignature, verify SignatureVerifier) error {
	if err := transition.CheckEnvelope(c, envelope, requestsRoot, transition.EnvelopeState{
		GenesisTime: s.GenesisTime, Slot: s.Slot, ParentRoot: s.LatestBlockHeader.ParentRoot, ParentHash: s.LatestBlockHash,
		Bid: &s.LatestExecutionPayloadBid, Withdrawals: s.PayloadExpectedWithdrawals,
	}); err != nil {
		return err
	}
	if verify == nil {
		return nil
	}
	var key types.BLSPubkey
	switch index := envelope.BuilderIndex; {
	case index == builderIndexSelfBuild:
		key = s.Validators[s.LatestBlockHeader.ProposerIndex].Pubkey
	case uint64(index) < uint64(len(s.Builders)):
		key = s.Builders[index].Pubkey
	default:
		return fmt.Errorf("unknown builder %d", index)
	}
	return verify([]types.BLSPubkey{key}, signingRoot(root, getDomain(s, domainBeaconBuilder, getCurrentEpoch(c, s))), signature)
}

// VerifyBackfilledEnvelope verifies the signature of the envelope of a block from before the node's first state, given its
// root, if a later state has the signer's key.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/p2p-interface.md#executionpayloadenvelopesbyrange-v1
func VerifyBackfilledEnvelope(c *types.Config, s *heze.BeaconState, slot types.Slot, proposer types.ValidatorIndex, builder types.BuilderIndex,
	root types.Root, signature types.BLSSignature, verify SignatureVerifier) error {
	epoch := computeEpochAtSlot(c, slot)
	var key types.BLSPubkey
	switch {
	case builder == builderIndexSelfBuild:
		if uint64(proposer) >= uint64(len(s.Validators)) {
			return fmt.Errorf("unknown proposer %d", proposer)
		}
		key = s.Validators[proposer].Pubkey
	case uint64(builder) < uint64(len(s.Builders)) && s.Builders[builder].DepositEpoch < epoch:
		key = s.Builders[builder].Pubkey
	default:
		return nil
	}
	return verify([]types.BLSPubkey{key}, signingRoot(root, domainAt(c, s, domainBeaconBuilder, epoch)), signature)
}
