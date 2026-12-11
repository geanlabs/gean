// Package pq holds the containers of the PQ fork, at the pinned consensus-specs commit
// (https://github.com/ethereum/consensus-specs/tree/66f143ec87da07452e3059b0954584014043125e/specs/_features/pq),
// with those it keeps from earlier forks. Field order, types and limits are the spec's: a change
// moves every root.
//
// Sizes the spec takes from a preset resolve at run time, so encode and hash these through an
// encoder made from one: dynssz.NewDynSsz with types.LoadPreset's values. A progressive
// container's fields carry their ssz-index; a gap is a field the fork removed.
package pq

//go:generate go tool dynssz-gen -config generate.yaml -remove

type (
	XMSSPubkey    [32]byte
	XMSSSignature [2404]byte
	// VRFProof is a slot's secret, then its leaf's Merkle branch: VRF_TREE_DEPTH + 1 entries.
	VRFProof [32][32]byte
	// Cell holds FIELD_ELEMENTS_PER_CELL field elements of BYTES_PER_FIELD_ELEMENT bytes.
	Cell [2048]byte
)
