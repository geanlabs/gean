package heze

import (
	"crypto/sha256"
	"encoding/binary"

	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
)

const (
	// SyncCommitteeSubnetCount is how many parts the sync committee has, each with its own subnet.
	SyncCommitteeSubnetCount = 4

	targetAggregatorsPerCommittee        = 16
	targetAggregatorsPerSyncSubcommittee = 16
)

var (
	domainSelectionProof              = [4]byte{0x05, 0x00, 0x00, 0x00}
	domainAggregateAndProof           = [4]byte{0x06, 0x00, 0x00, 0x00}
	domainSyncCommitteeSelectionProof = [4]byte{0x08, 0x00, 0x00, 0x00}
	domainContributionAndProof        = [4]byte{0x09, 0x00, 0x00, 0x00}
	domainProposerPreferences         = [4]byte{0x0d, 0x00, 0x00, 0x00}
)

// SyncAggregatorSelection is what a member of the sync committee signs to show that it was chosen to aggregate.
type SyncAggregatorSelection struct {
	Slot              types.Slot
	SubcommitteeIndex uint64
}

// domainAt returns the domain of what is signed in epoch. The state may be of the fork before, as that of the head is
// while nobody has proposed yet.
func domainAt(c *types.Config, s *heze.BeaconState, domainType [4]byte, epoch types.Epoch) types.Domain {
	return transition.ComputeDomain(domainType, c.ComputeForkVersion(epoch), s.GenesisValidatorsRoot)
}

// selects reports whether a proof is one of about one in modulo.
func selects(proof types.BLSSignature, modulo uint64) bool {
	hash := sha256.Sum256(proof[:])
	return binary.LittleEndian.Uint64(hash[:])%max(modulo, 1) == 0
}

// IsAggregator reports whether the proof selects a member of a committee of size to aggregate.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/validator.md#aggregation-selection
func IsAggregator(size uint64, proof types.BLSSignature) bool {
	return selects(proof, size/targetAggregatorsPerCommittee)
}

// IsSyncCommitteeAggregator reports whether the proof selects a member of a part of the sync committee to aggregate.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/altair/validator.md#aggregation-selection
func IsSyncCommitteeAggregator(c *types.Config, proof types.BLSSignature) bool {
	return selects(proof, c.SyncCommitteeSize/SyncCommitteeSubnetCount/targetAggregatorsPerSyncSubcommittee)
}

// VerifyAggregator verifies the signatures of an aggregator that the state has: of the proof that it was selected, and
// of what it sends, which is object in the containers of its fork. The aggregate's own is left.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/p2p-interface.md#modified-beacon_aggregate_and_proof
func VerifyAggregator(c *types.Config, s *heze.BeaconState, signed *heze.SignedAggregateAndProof, object any, verify SignatureVerifier) error {
	message := &signed.Message
	key, data, p := s.Validators[message.AggregatorIndex].Pubkey, &message.Aggregate.Data, reader(c, s, verify)
	if err := p.verifyOne(key, &data.Slot, domainAt(c, s, domainSelectionProof, data.Target.Epoch), message.SelectionProof); err != nil {
		return err
	}
	return p.verifyOne(key, object, domainAt(c, s, domainAggregateAndProof, data.Target.Epoch), signed.Signature)
}

// SyncSubcommittee returns the keys of a part of the committee that signs for slot, which is the one of the slot after.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/altair/p2p-interface.md#new-get_sync_subcommittee_pubkeys
func SyncSubcommittee(c *types.Config, s *heze.BeaconState, slot types.Slot, index uint64) []types.BLSPubkey {
	committee := s.CurrentSyncCommittee.Pubkeys
	if computeEpochAtSlot(c, slot+1)/types.Epoch(c.EpochsPerSyncCommitteePeriod) != getCurrentEpoch(c, s)/types.Epoch(c.EpochsPerSyncCommitteePeriod) {
		committee = s.NextSyncCommittee.Pubkeys
	}
	size := c.SyncCommitteeSize / SyncCommitteeSubnetCount
	return committee[index*size : (index+1)*size]
}

// VerifySyncCommitteeMessage verifies the signature of a validator that the state has.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/altair/p2p-interface.md#new-sync_committee_subnet_id
func VerifySyncCommitteeMessage(c *types.Config, s *heze.BeaconState, message *heze.SyncCommitteeMessage, verify SignatureVerifier) error {
	domain := domainAt(c, s, domainSyncCommittee, computeEpochAtSlot(c, message.Slot))
	return verify([]types.BLSPubkey{s.Validators[message.ValidatorIndex].Pubkey}, signingRoot(message.BeaconBlockRoot, domain), message.Signature)
}

// VerifyContributionAndProof verifies the signatures of an aggregator that the state has, and that of its contribution.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/altair/p2p-interface.md#new-sync_committee_contribution_and_proof
func VerifyContributionAndProof(c *types.Config, s *heze.BeaconState, signed *heze.SignedContributionAndProof, verify SignatureVerifier) error {
	message := &signed.Message
	contribution, epoch := &message.Contribution, computeEpochAtSlot(c, message.Contribution.Slot)
	key, p := s.Validators[message.AggregatorIndex].Pubkey, reader(c, s, verify)
	selection := &SyncAggregatorSelection{contribution.Slot, contribution.SubcommitteeIndex}
	if err := p.verifyOne(key, selection, domainAt(c, s, domainSyncCommitteeSelectionProof, epoch), message.SelectionProof); err != nil {
		return err
	}
	if err := p.verifyOne(key, message, domainAt(c, s, domainContributionAndProof, epoch), signed.Signature); err != nil {
		return err
	}
	var signers []types.BLSPubkey
	for i, member := range SyncSubcommittee(c, s, contribution.Slot, contribution.SubcommitteeIndex) {
		if transition.Bit(contribution.AggregationBits, uint64(i)) {
			signers = append(signers, member)
		}
	}
	return verify(signers, signingRoot(contribution.BeaconBlockRoot, domainAt(c, s, domainSyncCommittee, epoch)), contribution.Signature)
}

// VerifyProposerPreferencesSignature verifies the signature of the preferences of a validator that the state has.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/p2p-interface.md#new-proposer_preferences
func VerifyProposerPreferencesSignature(c *types.Config, s *heze.BeaconState, signed *heze.SignedProposerPreferences, verify SignatureVerifier) error {
	domain := domainAt(c, s, domainProposerPreferences, computeEpochAtSlot(c, signed.Message.ProposalSlot))
	return reader(c, s, verify).verifyOne(s.Validators[signed.Message.ValidatorIndex].Pubkey, &signed.Message, domain, signed.Signature)
}
