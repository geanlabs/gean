// Package izar holds the containers of the Izar fork, at the pinned consensus-specs commit
// (https://github.com/ethereum/consensus-specs/tree/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar),
// with those it keeps from earlier forks. Field order, types and limits are the spec's: a change
// moves every root.
//
// Sizes the spec takes from a preset resolve at run time, so encode and hash these through the
// preset's encoder: a network's types.Config.SSZ, or types.Encoder. A progressive
// container's fields carry their ssz-index; a gap is a field a fork removed.
package izar

//go:generate go tool dynssz-gen -config generate.yaml -remove

type (
	XMSSPubkey    [40]byte
	XMSSSignature [2264]byte
	VRFRoot       [40]byte
	// VRFProof is a slot's secret, then its leaf's Merkle branch: VRF_TREE_DEPTH + 1 entries.
	VRFProof [33][40]byte
	// Cell holds FIELD_ELEMENTS_PER_CELL field elements of BYTES_PER_FIELD_ELEMENT bytes.
	Cell [2048]byte
)
