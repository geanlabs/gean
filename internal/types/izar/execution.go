package izar

import "github.com/geanlabs/gean/internal/types"

type Withdrawal struct {
	Index          types.WithdrawalIndex
	ValidatorIndex types.ValidatorIndex
	Address        types.ExecutionAddress
	Amount         types.Gwei
}

type ExecutionPayload struct {
	ParentHash      types.Hash32           `ssz-index:"0"`
	FeeRecipient    types.ExecutionAddress `ssz-index:"1"`
	StateRoot       [32]byte               `ssz-index:"2"`
	ReceiptsRoot    [32]byte               `ssz-index:"3"`
	LogsBloom       [256]byte              `ssz-index:"4"`
	PrevRandao      [32]byte               `ssz-index:"5"`
	BlockNumber     uint64                 `ssz-index:"6"`
	GasLimit        uint64                 `ssz-index:"7"`
	GasUsed         uint64                 `ssz-index:"8"`
	Timestamp       uint64                 `ssz-index:"9"`
	ExtraData       []byte                 `ssz-index:"10" ssz-max:"32" dynssz-max:"MAX_EXTRA_DATA_BYTES"`
	BaseFeePerGas   types.Uint256          `ssz-index:"11"`
	BlockHash       types.Hash32           `ssz-index:"12"`
	Transactions    [][]byte               `ssz-index:"13" ssz-type:"progressive-list,progressive-list" ssz-max:"1048576,?" dynssz-max:"MAX_TRANSACTIONS_PER_PAYLOAD,?"`
	Withdrawals     []Withdrawal           `ssz-index:"14" ssz-type:"progressive-list" ssz-max:"16" dynssz-max:"MAX_WITHDRAWALS_PER_PAYLOAD"`
	BlobGasUsed     uint64                 `ssz-index:"15"`
	ExcessBlobGas   uint64                 `ssz-index:"16"`
	BlockAccessList []byte                 `ssz-index:"17" ssz-type:"progressive-list"`
	SlotNumber      uint64                 `ssz-index:"18"`
}

type ExecutionPayloadBid struct {
	ParentBlockHash       types.Hash32           `ssz-index:"0"`
	ParentBlockRoot       types.Root             `ssz-index:"1"`
	BlockHash             types.Hash32           `ssz-index:"2"`
	PrevRandao            [32]byte               `ssz-index:"3"`
	FeeRecipient          types.ExecutionAddress `ssz-index:"4"`
	GasLimit              uint64                 `ssz-index:"5"`
	BuilderIndex          types.BuilderIndex     `ssz-index:"6"`
	Slot                  types.Slot             `ssz-index:"7"`
	Value                 types.Gwei             `ssz-index:"8"`
	ExecutionPayment      types.Gwei             `ssz-index:"9"`
	BlobKZGCommitments    []types.KZGCommitment  `ssz-index:"10" ssz-type:"progressive-list" ssz-max:"4096" dynssz-max:"MAX_BLOB_COMMITMENTS_PER_BLOCK"`
	ExecutionRequestsRoot types.Root             `ssz-index:"11"`
}

type SignedExecutionPayloadBid struct {
	Message   ExecutionPayloadBid
	Signature XMSSSignature
}

type ExecutionPayloadEnvelope struct {
	Payload               ExecutionPayload   `ssz-index:"0"`
	ExecutionRequests     ExecutionRequests  `ssz-index:"1"`
	BuilderIndex          types.BuilderIndex `ssz-index:"2"`
	BeaconBlockRoot       types.Root         `ssz-index:"3"`
	ParentBeaconBlockRoot types.Root         `ssz-index:"4"`
}

type SignedExecutionPayloadEnvelope struct {
	Message   ExecutionPayloadEnvelope
	Signature XMSSSignature
}

type NewPayloadRequest struct {
	ExecutionPayload      ExecutionPayload      `ssz-index:"0"`
	VersionedHashes       []types.VersionedHash `ssz-index:"1" ssz-max:"4096" dynssz-max:"MAX_BLOB_COMMITMENTS_PER_BLOCK"`
	ParentBeaconBlockRoot types.Root            `ssz-index:"2"`
	ExecutionRequests     ExecutionRequests     `ssz-index:"3"`
}

// DepositRequest keeps the execution layer's 48-byte public key and 96-byte signature: an XMSS key
// is 8 zero bytes then the XMSS public key, and the signature field starts with the VRF root.
// The other requests' 48-byte keys have the same layout.
type DepositRequest struct {
	Pubkey                [48]byte
	WithdrawalCredentials [32]byte
	Amount                types.Gwei
	Signature             [96]byte
	Index                 uint64
}

type WithdrawalRequest struct {
	SourceAddress   types.ExecutionAddress
	ValidatorPubkey [48]byte
	Amount          types.Gwei
}

type ConsolidationRequest struct {
	SourceAddress types.ExecutionAddress
	SourcePubkey  [48]byte
	TargetPubkey  [48]byte
}

type BuilderDepositRequest struct {
	Pubkey                [48]byte
	WithdrawalCredentials [32]byte
	Amount                types.Gwei
	Signature             [96]byte
}

type BuilderExitRequest struct {
	SourceAddress types.ExecutionAddress
	Pubkey        [48]byte
}

// ValidatorPQRegistrationRequest is applied only before Izar, whose blocks still carry the list.
type ValidatorPQRegistrationRequest struct {
	SourceAddress   types.ExecutionAddress
	ValidatorPubkey types.BLSPubkey
	PQData          [80]byte
	SweepThreshold  uint16
}

type BuilderPQRegistrationRequest struct {
	SourceAddress types.ExecutionAddress
	BuilderPubkey types.BLSPubkey
	PQData        [40]byte
}

type ExecutionRequests struct {
	Deposits                 []DepositRequest                 `ssz-index:"0" ssz-type:"progressive-list"`
	Withdrawals              []WithdrawalRequest              `ssz-index:"1" ssz-type:"progressive-list" ssz-max:"16" dynssz-max:"MAX_WITHDRAWAL_REQUESTS_PER_PAYLOAD"`
	Consolidations           []ConsolidationRequest           `ssz-index:"2" ssz-type:"progressive-list" ssz-max:"2" dynssz-max:"MAX_CONSOLIDATION_REQUESTS_PER_PAYLOAD"`
	BuilderDeposits          []BuilderDepositRequest          `ssz-index:"3" ssz-type:"progressive-list" ssz-max:"64" dynssz-max:"MAX_BUILDER_DEPOSIT_REQUESTS_PER_PAYLOAD"`
	BuilderExits             []BuilderExitRequest             `ssz-index:"4" ssz-type:"progressive-list" ssz-max:"16" dynssz-max:"MAX_BUILDER_EXIT_REQUESTS_PER_PAYLOAD"`
	ValidatorPQRegistrations []ValidatorPQRegistrationRequest `ssz-index:"5" ssz-type:"progressive-list" ssz-max:"1024" dynssz-max:"MAX_VALIDATOR_PQ_REGISTRATION_REQUESTS_PER_PAYLOAD"`
	BuilderPQRegistrations   []BuilderPQRegistrationRequest   `ssz-index:"6" ssz-type:"progressive-list" ssz-max:"1024" dynssz-max:"MAX_BUILDER_PQ_REGISTRATION_REQUESTS_PER_PAYLOAD"`
}
