package izar

import "github.com/geanlabs/gean/internal/types"

type Checkpoint struct {
	Epoch types.Epoch
	Root  types.Root
}

type AttestationData struct {
	Slot            types.Slot
	Index           types.CommitteeIndex
	BeaconBlockRoot types.Root
	Source          Checkpoint
	Target          Checkpoint
}

// Attestation holds one signature per attester, in the order of their validator indices.
type Attestation struct {
	AggregationBits []byte          `ssz-index:"0" ssz-type:"progressive-bitlist" ssz-max:"131072" dynssz-max:"MAX_VALIDATORS_PER_COMMITTEE*MAX_COMMITTEES_PER_SLOT"`
	Data            AttestationData `ssz-index:"1"`
	Signature       []XMSSSignature `ssz-index:"2" ssz-type:"progressive-list" ssz-max:"131072" dynssz-max:"MAX_VALIDATORS_PER_COMMITTEE*MAX_COMMITTEES_PER_SLOT"`
	CommitteeBits   []byte          `ssz-index:"3" ssz-type:"bitvector" ssz-bitsize:"64" dynssz-bitsize:"MAX_COMMITTEES_PER_SLOT"`
}

type SingleAttestation struct {
	CommitteeIndex types.CommitteeIndex
	AttesterIndex  types.ValidatorIndex
	Data           AttestationData
	Signature      XMSSSignature
}

// IndexedAttestation holds one signature per attesting index, in the same order.
type IndexedAttestation struct {
	AttestingIndices []types.ValidatorIndex `ssz-index:"0" ssz-type:"progressive-list" ssz-max:"131072" dynssz-max:"MAX_VALIDATORS_PER_COMMITTEE*MAX_COMMITTEES_PER_SLOT"`
	Data             AttestationData        `ssz-index:"1"`
	Signature        []XMSSSignature        `ssz-index:"2" ssz-type:"progressive-list" ssz-max:"131072" dynssz-max:"MAX_VALIDATORS_PER_COMMITTEE*MAX_COMMITTEES_PER_SLOT"`
}

type AttesterSlashing struct {
	Attestation1 IndexedAttestation
	Attestation2 IndexedAttestation
}

type BeaconBlockHeader struct {
	Slot          types.Slot
	ProposerIndex types.ValidatorIndex
	ParentRoot    types.Root
	StateRoot     types.Root
	BodyRoot      types.Root
}

type SignedBeaconBlockHeader struct {
	Message   BeaconBlockHeader
	Signature XMSSSignature
}

type ProposerSlashing struct {
	SignedHeader1 SignedBeaconBlockHeader
	SignedHeader2 SignedBeaconBlockHeader
}

// BeaconBlockBody's gaps are the removed Eth1 data (1), deposits, voluntary exits, sync aggregate,
// BLS to execution changes (6 to 9) and payload attestations (11).
type BeaconBlockBody struct {
	RandaoReveal              VRFProof                  `ssz-index:"0"`
	Graffiti                  [32]byte                  `ssz-index:"2"`
	ProposerSlashings         []ProposerSlashing        `ssz-index:"3" ssz-type:"progressive-list" ssz-max:"16" dynssz-max:"MAX_PROPOSER_SLASHINGS"`
	AttesterSlashings         []AttesterSlashing        `ssz-index:"4" ssz-type:"progressive-list" ssz-max:"64" dynssz-max:"MAX_ATTESTER_SLASHINGS_IZAR"`
	Attestations              []Attestation             `ssz-index:"5" ssz-type:"progressive-list" ssz-max:"16" dynssz-max:"MAX_ATTESTATIONS_IZAR"`
	SignedExecutionPayloadBid SignedExecutionPayloadBid `ssz-index:"10"`
	ParentExecutionRequests   ExecutionRequests         `ssz-index:"12"`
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
	Signature XMSSSignature
}

type PayloadAttestationData struct {
	BeaconBlockRoot   types.Root
	Slot              types.Slot
	PayloadPresent    bool
	BlobDataAvailable bool
}

type PayloadAttestationMessage struct {
	ValidatorIndex types.ValidatorIndex
	Data           PayloadAttestationData
	Signature      XMSSSignature
}

type Fork struct {
	PreviousVersion types.Version
	CurrentVersion  types.Version
	Epoch           types.Epoch
}

type ForkData struct {
	CurrentVersion        types.Version
	GenesisValidatorsRoot types.Root
}

type SigningData struct {
	ObjectRoot types.Root
	Domain     types.Domain
}
