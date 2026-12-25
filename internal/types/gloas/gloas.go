// Package gloas holds the containers of the Gloas fork that differ from Heze's, at the pinned consensus-specs commit
// (https://github.com/ethereum/consensus-specs/tree/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas). The rules of
// package izar hold for them too.
package gloas

import (
	"fmt"
	"reflect"

	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

//go:generate go tool dynssz-gen -config generate.yaml -remove

// Heze returns the state as Heze has it, without what Heze removed. The two share the memory of their lists.
func (s *BeaconState) Heze() *heze.BeaconState {
	h := &heze.BeaconState{}
	copyShared(h, s)
	return h
}

// SetHeze sets the fields that Heze's state has too.
func (s *BeaconState) SetHeze(h *heze.BeaconState) { copyShared(s, h) }

// Heze returns the block as Heze has it, without what Heze removed. The two share the memory of their lists.
func (b *BeaconBlock) Heze() *heze.BeaconBlock {
	h := &heze.BeaconBlock{}
	copyShared(h, b)
	copyShared(&h.Body, &b.Body)
	copyShared(&h.Body.ParentExecutionRequests, &b.Body.ParentExecutionRequests)
	return h
}

// NewBeaconBlock returns a block of Heze as Gloas has it, with a vote for the deposit contract's state. The two share the
// memory of their lists.
func NewBeaconBlock(h *heze.BeaconBlock, vote Eth1Data) *BeaconBlock {
	b := &BeaconBlock{}
	copyShared(b, h)
	copyShared(&b.Body, &h.Body)
	copyShared(&b.Body.ParentExecutionRequests, &h.Body.ParentExecutionRequests)
	b.Body.Eth1Data = vote
	return b
}

// CheckLimits refuses a body with deposits. Decoding does not, as the encoder takes a limit of 0 for none, so what
// decodes a block has to call this.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#modified-deposits
func (b *BeaconBlockBody) CheckLimits() error {
	if len(b.Deposits) != 0 {
		return fmt.Errorf("block has %d deposits, want none", len(b.Deposits))
	}
	return nil
}

// NewExecutionRequests returns the requests as Gloas has them, without the registrations of PQ keys.
func NewExecutionRequests(requests *izar.ExecutionRequests) *ExecutionRequests {
	r := &ExecutionRequests{}
	copyShared(r, requests)
	return r
}

// NewExecutionPayloadEnvelope returns the envelope as Gloas has it. The two share the memory of their lists.
func NewExecutionPayloadEnvelope(i *izar.ExecutionPayloadEnvelope) *ExecutionPayloadEnvelope {
	e := &ExecutionPayloadEnvelope{}
	copyShared(e, i)
	copyShared(&e.ExecutionRequests, &i.ExecutionRequests)
	return e
}

// Izar returns the envelope as Heze and Izar have it. The two share the memory of their lists.
func (e *ExecutionPayloadEnvelope) Izar() *izar.ExecutionPayloadEnvelope {
	i := &izar.ExecutionPayloadEnvelope{}
	copyShared(i, e)
	copyShared(&i.ExecutionRequests, &e.ExecutionRequests)
	return i
}

// copyShared copies the fields that have the same name and type in both containers. A field of the same name but
// another type is a container that has to be copied by itself.
func copyShared(to, from any) {
	target, source := reflect.ValueOf(to).Elem(), reflect.ValueOf(from).Elem()
	for i := range target.NumField() {
		if field := source.FieldByName(target.Type().Field(i).Name); field.IsValid() && field.Type() == target.Field(i).Type() {
			target.Field(i).Set(field)
		}
	}
}
