// Package types holds what every fork's containers share: the spec's basic types and its preset
// values. Each fork's containers are in a subpackage, such as pq.
package types

type (
	Slot               uint64
	Epoch              uint64
	CommitteeIndex     uint64
	ValidatorIndex     uint64
	BuilderIndex       uint64
	WithdrawalIndex    uint64
	ColumnIndex        uint64
	RowIndex           uint64
	Gwei               uint64
	ParticipationFlags uint8

	Root             [32]byte
	Hash32           [32]byte
	Domain           [32]byte
	VersionedHash    [32]byte
	Version          [4]byte
	ExecutionAddress [20]byte
	BLSPubkey        [48]byte
	BLSSignature     [96]byte
	KZGCommitment    [48]byte
	KZGProof         [48]byte

	// Uint256 is a 256-bit unsigned integer, little-endian, as SSZ encodes and hashes it.
	Uint256 [32]byte
)
