// Package fulu holds the containers of the Fulu fork that differ from Gloas's and Heze's, at the pinned consensus-specs
// commit (https://github.com/ethereum/consensus-specs/tree/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu). Its
// containers and lists are the plain ones, and not progressive as in the later forks. The rules of package izar hold for
// them too.
package fulu

import (
	"fmt"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

//go:generate go tool dynssz-gen -config generate.yaml -remove

// Heze returns what Heze's state has of this one. What only Gloas and later forks keep is empty, but for the hash of the
// last payload. The two share the memory of their lists.
func (s *BeaconState) Heze() *heze.BeaconState {
	h := &heze.BeaconState{LatestBlockHash: s.LatestExecutionPayloadHeader.BlockHash}
	types.CopyShared(h, s)
	return h
}

// SetHeze sets the fields that Heze's state has too.
func (s *BeaconState) SetHeze(h *heze.BeaconState) { types.CopyShared(s, h) }

// Heze returns what Heze's block has of this one, which is all but the Eth1 vote, the payload, its blobs' commitments and
// its requests. The two share the memory of their lists.
func (b *BeaconBlock) Heze() *heze.BeaconBlock {
	h := &heze.BeaconBlock{}
	types.CopyShared(h, b)
	types.CopyShared(&h.Body, &b.Body)
	for i := range b.Body.Attestations {
		h.Body.Attestations = append(h.Body.Attestations, heze.Attestation(b.Body.Attestations[i]))
	}
	for i := range b.Body.AttesterSlashings {
		h.Body.AttesterSlashings = append(h.Body.AttesterSlashings, *b.Body.AttesterSlashings[i].Heze())
	}
	return h
}

// Heze returns the slashing as Heze has it.
func (s *AttesterSlashing) Heze() *heze.AttesterSlashing {
	return &heze.AttesterSlashing{
		Attestation1: heze.IndexedAttestation(s.Attestation1), Attestation2: heze.IndexedAttestation(s.Attestation2),
	}
}

// Izar returns the requests as the later forks have them.
func (r *ExecutionRequests) Izar() *izar.ExecutionRequests {
	i := &izar.ExecutionRequests{}
	types.CopyShared(i, r)
	return i
}

// CheckLimits refuses a body with deposits, which the list still has room for.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/beacon-chain.md#modified-process_operations
func (b *BeaconBlockBody) CheckLimits() error {
	if len(b.Deposits) != 0 {
		return fmt.Errorf("block has %d deposits, want none", len(b.Deposits))
	}
	return nil
}
