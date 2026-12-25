package gloas

import (
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

type ExecutionRequests struct {
	Deposits        []izar.DepositRequest        `ssz-index:"0" ssz-type:"progressive-list"`
	Withdrawals     []izar.WithdrawalRequest     `ssz-index:"1" ssz-type:"progressive-list" ssz-max:"16" dynssz-max:"MAX_WITHDRAWAL_REQUESTS_PER_PAYLOAD"`
	Consolidations  []izar.ConsolidationRequest  `ssz-index:"2" ssz-type:"progressive-list" ssz-max:"2" dynssz-max:"MAX_CONSOLIDATION_REQUESTS_PER_PAYLOAD"`
	BuilderDeposits []izar.BuilderDepositRequest `ssz-index:"3" ssz-type:"progressive-list" ssz-max:"64" dynssz-max:"MAX_BUILDER_DEPOSIT_REQUESTS_PER_PAYLOAD"`
	BuilderExits    []izar.BuilderExitRequest    `ssz-index:"4" ssz-type:"progressive-list" ssz-max:"16" dynssz-max:"MAX_BUILDER_EXIT_REQUESTS_PER_PAYLOAD"`
}

type ExecutionPayloadEnvelope struct {
	Payload               izar.ExecutionPayload `ssz-index:"0"`
	ExecutionRequests     ExecutionRequests     `ssz-index:"1"`
	BuilderIndex          types.BuilderIndex    `ssz-index:"2"`
	BeaconBlockRoot       types.Root            `ssz-index:"3"`
	ParentBeaconBlockRoot types.Root            `ssz-index:"4"`
}

type SignedExecutionPayloadEnvelope struct {
	Message   ExecutionPayloadEnvelope
	Signature types.BLSSignature
}

type NewPayloadRequest struct {
	ExecutionPayload      izar.ExecutionPayload `ssz-index:"0"`
	VersionedHashes       []types.VersionedHash `ssz-index:"1" ssz-max:"4096" dynssz-max:"MAX_BLOB_COMMITMENTS_PER_BLOCK"`
	ParentBeaconBlockRoot types.Root            `ssz-index:"2"`
	ExecutionRequests     ExecutionRequests     `ssz-index:"3"`
}

type DepositData struct {
	Pubkey                types.BLSPubkey
	WithdrawalCredentials [32]byte
	Amount                types.Gwei
	Signature             types.BLSSignature
}

type Deposit struct {
	Proof [][32]byte `ssz-size:"33"`
	Data  DepositData
}

// BeaconBlockBody still has a list of deposits, but one with a limit of 0, which CheckLimits checks.
type BeaconBlockBody struct {
	RandaoReveal              types.BLSSignature                `ssz-index:"0"`
	Eth1Data                  Eth1Data                          `ssz-index:"1"`
	Graffiti                  [32]byte                          `ssz-index:"2"`
	ProposerSlashings         []heze.ProposerSlashing           `ssz-index:"3" ssz-type:"progressive-list" ssz-max:"16" dynssz-max:"MAX_PROPOSER_SLASHINGS"`
	AttesterSlashings         []heze.AttesterSlashing           `ssz-index:"4" ssz-type:"progressive-list" ssz-max:"1" dynssz-max:"MAX_ATTESTER_SLASHINGS_ELECTRA"`
	Attestations              []heze.Attestation                `ssz-index:"5" ssz-type:"progressive-list" ssz-max:"8" dynssz-max:"MAX_ATTESTATIONS_ELECTRA"`
	Deposits                  []Deposit                         `ssz-index:"6" ssz-type:"progressive-list"`
	VoluntaryExits            []heze.SignedVoluntaryExit        `ssz-index:"7" ssz-type:"progressive-list" ssz-max:"16" dynssz-max:"MAX_VOLUNTARY_EXITS"`
	SyncAggregate             heze.SyncAggregate                `ssz-index:"8"`
	BLSToExecutionChanges     []heze.SignedBLSToExecutionChange `ssz-index:"9" ssz-type:"progressive-list" ssz-max:"16" dynssz-max:"MAX_BLS_TO_EXECUTION_CHANGES"`
	SignedExecutionPayloadBid heze.SignedExecutionPayloadBid    `ssz-index:"10"`
	PayloadAttestations       []heze.PayloadAttestation         `ssz-index:"11" ssz-type:"progressive-list" ssz-max:"4" dynssz-max:"MAX_PAYLOAD_ATTESTATIONS"`
	ParentExecutionRequests   ExecutionRequests                 `ssz-index:"12"`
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
