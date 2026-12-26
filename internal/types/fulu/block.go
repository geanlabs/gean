package fulu

import (
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// Attestation has the bits of the committees that CommitteeBits names, one committee after the other.
type Attestation struct {
	AggregationBits []byte `ssz-type:"bitlist" ssz-max:"131072" dynssz-max:"MAX_VALIDATORS_PER_COMMITTEE*MAX_COMMITTEES_PER_SLOT"`
	Data            izar.AttestationData
	Signature       types.BLSSignature
	CommitteeBits   []byte `ssz-type:"bitvector" ssz-bitsize:"64" dynssz-bitsize:"MAX_COMMITTEES_PER_SLOT"`
}

type IndexedAttestation struct {
	AttestingIndices []types.ValidatorIndex `ssz-max:"131072" dynssz-max:"MAX_VALIDATORS_PER_COMMITTEE*MAX_COMMITTEES_PER_SLOT"`
	Data             izar.AttestationData
	Signature        types.BLSSignature
}

type AttesterSlashing struct {
	Attestation1 IndexedAttestation
	Attestation2 IndexedAttestation
}

type ExecutionPayload struct {
	ParentHash    types.Hash32
	FeeRecipient  types.ExecutionAddress
	StateRoot     [32]byte
	ReceiptsRoot  [32]byte
	LogsBloom     [256]byte
	PrevRandao    [32]byte
	BlockNumber   uint64
	GasLimit      uint64
	GasUsed       uint64
	Timestamp     uint64
	ExtraData     []byte `ssz-max:"32" dynssz-max:"MAX_EXTRA_DATA_BYTES"`
	BaseFeePerGas types.Uint256
	BlockHash     types.Hash32
	Transactions  [][]byte          `ssz-max:"1048576,1073741824" dynssz-max:"MAX_TRANSACTIONS_PER_PAYLOAD,MAX_BYTES_PER_TRANSACTION"`
	Withdrawals   []izar.Withdrawal `ssz-max:"16" dynssz-max:"MAX_WITHDRAWALS_PER_PAYLOAD"`
	BlobGasUsed   uint64
	ExcessBlobGas uint64
}

type NewPayloadRequest struct {
	ExecutionPayload      ExecutionPayload
	VersionedHashes       []types.VersionedHash `ssz-max:"4096" dynssz-max:"MAX_BLOB_COMMITMENTS_PER_BLOCK"`
	ParentBeaconBlockRoot types.Root
	ExecutionRequests     ExecutionRequests
}

// ExecutionPayloadHeader has the roots of a payload's lists in their place.
type ExecutionPayloadHeader struct {
	ParentHash       types.Hash32
	FeeRecipient     types.ExecutionAddress
	StateRoot        [32]byte
	ReceiptsRoot     [32]byte
	LogsBloom        [256]byte
	PrevRandao       [32]byte
	BlockNumber      uint64
	GasLimit         uint64
	GasUsed          uint64
	Timestamp        uint64
	ExtraData        []byte `ssz-max:"32" dynssz-max:"MAX_EXTRA_DATA_BYTES"`
	BaseFeePerGas    types.Uint256
	BlockHash        types.Hash32
	TransactionsRoot types.Root
	WithdrawalsRoot  types.Root
	BlobGasUsed      uint64
	ExcessBlobGas    uint64
}

type ExecutionRequests struct {
	Deposits       []izar.DepositRequest       `ssz-max:"8192" dynssz-max:"MAX_DEPOSIT_REQUESTS_PER_PAYLOAD"`
	Withdrawals    []izar.WithdrawalRequest    `ssz-max:"16" dynssz-max:"MAX_WITHDRAWAL_REQUESTS_PER_PAYLOAD"`
	Consolidations []izar.ConsolidationRequest `ssz-max:"2" dynssz-max:"MAX_CONSOLIDATION_REQUESTS_PER_PAYLOAD"`
}

type BeaconBlockBody struct {
	RandaoReveal          types.BLSSignature
	Eth1Data              gloas.Eth1Data
	Graffiti              [32]byte
	ProposerSlashings     []heze.ProposerSlashing    `ssz-max:"16" dynssz-max:"MAX_PROPOSER_SLASHINGS"`
	AttesterSlashings     []AttesterSlashing         `ssz-max:"1" dynssz-max:"MAX_ATTESTER_SLASHINGS_ELECTRA"`
	Attestations          []Attestation              `ssz-max:"8" dynssz-max:"MAX_ATTESTATIONS_ELECTRA"`
	Deposits              []gloas.Deposit            `ssz-max:"16" dynssz-max:"MAX_DEPOSITS"`
	VoluntaryExits        []heze.SignedVoluntaryExit `ssz-max:"16" dynssz-max:"MAX_VOLUNTARY_EXITS"`
	SyncAggregate         heze.SyncAggregate
	ExecutionPayload      ExecutionPayload
	BLSToExecutionChanges []heze.SignedBLSToExecutionChange `ssz-max:"16" dynssz-max:"MAX_BLS_TO_EXECUTION_CHANGES"`
	BlobKZGCommitments    []types.KZGCommitment             `ssz-max:"4096" dynssz-max:"MAX_BLOB_COMMITMENTS_PER_BLOCK"`
	ExecutionRequests     ExecutionRequests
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
