// Package gloas holds the containers of the Gloas fork that differ from Heze's, at the pinned consensus-specs commit
// (https://github.com/ethereum/consensus-specs/tree/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas). The rules of
// package izar hold for them too.
package gloas

import (
	"fmt"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

//go:generate go tool dynssz-gen -config generate.yaml -remove

// Heze returns the state as Heze has it, without what Heze removed. The two share the memory of their lists.
func (s *BeaconState) Heze() *heze.BeaconState {
	h := &heze.BeaconState{}
	types.CopyShared(h, s)
	return h
}

// SetHeze sets the fields that Heze's state has too.
func (s *BeaconState) SetHeze(h *heze.BeaconState) { types.CopyShared(s, h) }

// Heze returns the block as Heze has it, without what Heze removed. The two share the memory of their lists.
func (b *BeaconBlock) Heze() *heze.BeaconBlock {
	h := &heze.BeaconBlock{}
	types.CopyShared(h, b)
	types.CopyShared(&h.Body, &b.Body)
	types.CopyShared(&h.Body.ParentExecutionRequests, &b.Body.ParentExecutionRequests)
	return h
}

// NewBeaconBlock returns a block of Heze as Gloas has it, with a vote for the deposit contract's state. The two share the
// memory of their lists.
func NewBeaconBlock(h *heze.BeaconBlock, vote Eth1Data) *BeaconBlock {
	b := &BeaconBlock{}
	types.CopyShared(b, h)
	types.CopyShared(&b.Body, &h.Body)
	types.CopyShared(&b.Body.ParentExecutionRequests, &h.Body.ParentExecutionRequests)
	b.Body.Eth1Data = vote
	return b
}

// CheckLimits refuses a body with deposits. Decoding does not, as the encoder takes a limit of 0 for none, so what
// decodes a block has to call this.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#modified-deposits
func (b *BeaconBlockBody) CheckLimits() error {
	if len(b.Deposits) != 0 {
		return fmt.Errorf("block has %d deposits, want none", len(b.Deposits))
	}
	return nil
}

// NewExecutionRequests returns the requests as Gloas has them, without the registrations of PQ keys.
func NewExecutionRequests(requests *izar.ExecutionRequests) *ExecutionRequests {
	r := &ExecutionRequests{}
	types.CopyShared(r, requests)
	return r
}

// NewExecutionPayloadEnvelope returns the envelope as Gloas has it. The two share the memory of their lists.
func NewExecutionPayloadEnvelope(i *izar.ExecutionPayloadEnvelope) *ExecutionPayloadEnvelope {
	e := &ExecutionPayloadEnvelope{}
	types.CopyShared(e, i)
	types.CopyShared(&e.ExecutionRequests, &i.ExecutionRequests)
	return e
}

// Izar returns the envelope as Heze and Izar have it. The two share the memory of their lists.
func (e *ExecutionPayloadEnvelope) Izar() *izar.ExecutionPayloadEnvelope {
	i := &izar.ExecutionPayloadEnvelope{}
	types.CopyShared(i, e)
	types.CopyShared(&i.ExecutionRequests, &e.ExecutionRequests)
	return i
}
