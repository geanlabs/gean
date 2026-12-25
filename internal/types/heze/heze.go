// Package heze holds the containers of the Heze fork that differ from Izar's, at the pinned consensus-specs commit
// (https://github.com/ethereum/consensus-specs/tree/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/heze). The rules of
// package izar hold for them too.
package heze

//go:generate go tool dynssz-gen -config generate.yaml -remove
