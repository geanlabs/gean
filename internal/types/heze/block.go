package heze

import (
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// Attestation has the bits of the committees that CommitteeBits names, one committee after the other.
type Attestation struct {
	AggregationBits []byte               `ssz-index:"0" ssz-type:"progressive-bitlist" ssz-max:"131072" dynssz-max:"MAX_VALIDATORS_PER_COMMITTEE*MAX_COMMITTEES_PER_SLOT"`
	Data            izar.AttestationData `ssz-index:"1"`
	Signature       types.BLSSignature   `ssz-index:"2"`
	CommitteeBits   []byte               `ssz-index:"3" ssz-type:"bitvector" ssz-bitsize:"64" dynssz-bitsize:"MAX_COMMITTEES_PER_SLOT"`
}

type SingleAttestation struct {
	CommitteeIndex types.CommitteeIndex
	AttesterIndex  types.ValidatorIndex
	Data           izar.AttestationData
	Signature      types.BLSSignature
}

type IndexedAttestation struct {
	AttestingIndices []types.ValidatorIndex `ssz-index:"0" ssz-type:"progressive-list" ssz-max:"131072" dynssz-max:"MAX_VALIDATORS_PER_COMMITTEE*MAX_COMMITTEES_PER_SLOT"`
	Data             izar.AttestationData   `ssz-index:"1"`
	Signature        types.BLSSignature     `ssz-index:"2"`
}

type AttesterSlashing struct {
	Attestation1 IndexedAttestation
	Attestation2 IndexedAttestation
}

type SignedBeaconBlockHeader struct {
	Message   izar.BeaconBlockHeader
	Signature types.BLSSignature
}

type ProposerSlashing struct {
	SignedHeader1 SignedBeaconBlockHeader
	SignedHeader2 SignedBeaconBlockHeader
}

type VoluntaryExit struct {
	Epoch          types.Epoch
	ValidatorIndex types.ValidatorIndex
}

type SignedVoluntaryExit struct {
	Message   VoluntaryExit
	Signature types.BLSSignature
}

type BLSToExecutionChange struct {
	ValidatorIndex     types.ValidatorIndex
	FromBLSPubkey      types.BLSPubkey
	ToExecutionAddress types.ExecutionAddress
}

type SignedBLSToExecutionChange struct {
	Message   BLSToExecutionChange
	Signature types.BLSSignature
}

type SyncAggregate struct {
	SyncCommitteeBits      []byte `ssz-type:"bitvector" ssz-bitsize:"512" dynssz-bitsize:"SYNC_COMMITTEE_SIZE"`
	SyncCommitteeSignature types.BLSSignature
}

type PayloadAttestation struct {
	AggregationBits []byte                      `ssz-index:"0" ssz-type:"bitvector" ssz-bitsize:"512" dynssz-bitsize:"PTC_SIZE"`
	Data            izar.PayloadAttestationData `ssz-index:"1"`
	Signature       types.BLSSignature          `ssz-index:"2"`
}

type IndexedPayloadAttestation struct {
	AttestingIndices []types.ValidatorIndex      `ssz-index:"0" ssz-max:"512" dynssz-max:"PTC_SIZE"`
	Data             izar.PayloadAttestationData `ssz-index:"1"`
	Signature        types.BLSSignature          `ssz-index:"2"`
}

type PayloadAttestationMessage struct {
	ValidatorIndex types.ValidatorIndex
	Data           izar.PayloadAttestationData
	Signature      types.BLSSignature
}

type SignedExecutionPayloadBid struct {
	Message   izar.ExecutionPayloadBid
	Signature types.BLSSignature
}

type SignedExecutionPayloadEnvelope struct {
	Message   izar.ExecutionPayloadEnvelope
	Signature types.BLSSignature
}

// BeaconBlockBody's gaps are the removed Eth1 data (1) and deposits (6).
type BeaconBlockBody struct {
	RandaoReveal              types.BLSSignature           `ssz-index:"0"`
	Graffiti                  [32]byte                     `ssz-index:"2"`
	ProposerSlashings         []ProposerSlashing           `ssz-index:"3" ssz-type:"progressive-list" ssz-max:"16" dynssz-max:"MAX_PROPOSER_SLASHINGS"`
	AttesterSlashings         []AttesterSlashing           `ssz-index:"4" ssz-type:"progressive-list" ssz-max:"1" dynssz-max:"MAX_ATTESTER_SLASHINGS_ELECTRA"`
	Attestations              []Attestation                `ssz-index:"5" ssz-type:"progressive-list" ssz-max:"8" dynssz-max:"MAX_ATTESTATIONS_ELECTRA"`
	VoluntaryExits            []SignedVoluntaryExit        `ssz-index:"7" ssz-type:"progressive-list" ssz-max:"16" dynssz-max:"MAX_VOLUNTARY_EXITS"`
	SyncAggregate             SyncAggregate                `ssz-index:"8"`
	BLSToExecutionChanges     []SignedBLSToExecutionChange `ssz-index:"9" ssz-type:"progressive-list" ssz-max:"16" dynssz-max:"MAX_BLS_TO_EXECUTION_CHANGES"`
	SignedExecutionPayloadBid SignedExecutionPayloadBid    `ssz-index:"10"`
	PayloadAttestations       []PayloadAttestation         `ssz-index:"11" ssz-type:"progressive-list" ssz-max:"4" dynssz-max:"MAX_PAYLOAD_ATTESTATIONS"`
	ParentExecutionRequests   izar.ExecutionRequests       `ssz-index:"12"`
}

type BeaconBlock struct {
	Slot          types.Slot
	ProposerIndex types.ValidatorIndex
	ParentRoot    types.Root
	StateRoot     types.Root
	Body          BeaconBlockBody
}

type SignedBeaconBlock struct {
	Message   BeaconBlock
	Signature types.BLSSignature
}

// DepositMessage is what a deposit's signature is of.
type DepositMessage struct {
	Pubkey                types.BLSPubkey
	WithdrawalCredentials [32]byte
	Amount                types.Gwei
}
