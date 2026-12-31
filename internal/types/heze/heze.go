// Package heze holds the containers of the Heze fork that differ from Izar's, at the pinned consensus-specs commit
// (https://github.com/ethereum/consensus-specs/tree/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/heze). The rules of
// package izar hold for them too.
package heze

//go:generate go tool dynssz-gen -config generate.yaml -remove
