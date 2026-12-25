// Package types holds what every fork shares: the spec's basic types, its preset values, and a
// network's config with the fork it runs at each epoch. Each fork's containers are in a
// subpackage, such as izar.
package types

import "github.com/ethereum/go-ethereum/common/hexutil"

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
	ForkDigest       [4]byte
	ExecutionAddress [20]byte
	BLSPubkey        [48]byte
	BLSSignature     [96]byte
	KZGCommitment    [48]byte
	KZGProof         [48]byte

	// Uint256 is a 256-bit unsigned integer, little-endian, as SSZ encodes and hashes it.
	Uint256 [32]byte
)

// UnmarshalText reads a version written as 0x and 8 hex digits, as config.yaml writes one. YAML
// would read it as a number and drop its leading zeros; it hands the text here instead.
func (v *Version) UnmarshalText(text []byte) error {
	return hexutil.UnmarshalFixedText("Version", text, v[:])
}
