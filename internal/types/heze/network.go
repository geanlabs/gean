package heze

import (
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// AggregateAndProof's proof shows that the aggregator was chosen to aggregate.
type AggregateAndProof struct {
	AggregatorIndex types.ValidatorIndex
	Aggregate       Attestation
	SelectionProof  types.BLSSignature
}

type SignedAggregateAndProof struct {
	Message   AggregateAndProof
	Signature types.BLSSignature
}

type SyncCommitteeMessage struct {
	Slot            types.Slot
	BeaconBlockRoot types.Root
	ValidatorIndex  types.ValidatorIndex
	Signature       types.BLSSignature
}

// SyncCommitteeContribution has the messages of one of the four parts of the sync committee.
type SyncCommitteeContribution struct {
	Slot              types.Slot
	BeaconBlockRoot   types.Root
	SubcommitteeIndex uint64
	AggregationBits   []byte `ssz-type:"bitvector" ssz-bitsize:"128" dynssz-bitsize:"SYNC_COMMITTEE_SIZE/4"`
	Signature         types.BLSSignature
}

type ContributionAndProof struct {
	AggregatorIndex types.ValidatorIndex
	Contribution    SyncCommitteeContribution
	SelectionProof  types.BLSSignature
}

type SignedContributionAndProof struct {
	Message   ContributionAndProof
	Signature types.BLSSignature
}

type SignedProposerPreferences struct {
	Message   izar.ProposerPreferences
	Signature types.BLSSignature
}
