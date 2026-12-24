package izar

import "github.com/geanlabs/gean/internal/types"

type DataColumnsByRootIdentifier struct {
	BlockRoot types.Root
	Columns   []types.ColumnIndex `ssz-max:"128" dynssz-max:"NUMBER_OF_COLUMNS"`
}

type DataColumnSidecar struct {
	Index           types.ColumnIndex
	Column          []Cell           `ssz-type:"progressive-list" ssz-max:"4096" dynssz-max:"MAX_BLOB_COMMITMENTS_PER_BLOCK"`
	KZGProofs       []types.KZGProof `ssz-type:"progressive-list" ssz-max:"4096" dynssz-max:"MAX_BLOB_COMMITMENTS_PER_BLOCK"`
	Slot            types.Slot
	BeaconBlockRoot types.Root
}

type MatrixEntry struct {
	Cell        Cell
	KZGProof    types.KZGProof
	ColumnIndex types.ColumnIndex
	RowIndex    types.RowIndex
}

type PartialDataColumnGroupID struct {
	BeaconBlockRoot types.Root
	Slot            types.Slot
}

type PartialDataColumnPartsMetadata struct {
	Available []byte `ssz-type:"progressive-bitlist" ssz-max:"4096" dynssz-max:"MAX_BLOB_COMMITMENTS_PER_BLOCK"`
	Requests  []byte `ssz-type:"progressive-bitlist" ssz-max:"4096" dynssz-max:"MAX_BLOB_COMMITMENTS_PER_BLOCK"`
}

type PartialDataColumnSidecar struct {
	CellsPresentBitmap []byte           `ssz-type:"progressive-bitlist" ssz-max:"4096" dynssz-max:"MAX_BLOB_COMMITMENTS_PER_BLOCK"`
	PartialColumn      []Cell           `ssz-type:"progressive-list" ssz-max:"4096" dynssz-max:"MAX_BLOB_COMMITMENTS_PER_BLOCK"`
	KZGProofs          []types.KZGProof `ssz-type:"progressive-list" ssz-max:"4096" dynssz-max:"MAX_BLOB_COMMITMENTS_PER_BLOCK"`
}

type ProposerPreferences struct {
	DependentRoot  types.Root
	ProposalSlot   types.Slot
	ValidatorIndex types.ValidatorIndex
	FeeRecipient   types.ExecutionAddress
	TargetGasLimit uint64
}

type SignedProposerPreferences struct {
	Message   ProposerPreferences
	Signature XMSSSignature
}

// Eth1Block is the part of an execution block the spec reads.
type Eth1Block struct {
	Timestamp    uint64
	DepositRoot  types.Root
	DepositCount uint64
}

type PowBlock struct {
	BlockHash       types.Hash32
	ParentHash      types.Hash32
	TotalDifficulty types.Uint256
}
