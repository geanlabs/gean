// Package pool keeps the operations that gossip brought until a block of this node may take them.
package pool

import (
	"maps"
	"slices"

	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// maxSlashings bounds each kind of slashing. Gossip lets one in per validator.
const maxSlashings = 256

// Pool is for one goroutine. It takes only what passed the gossip checks.
type Pool struct {
	config       *types.Config
	attestations map[izar.AttestationData]map[types.ValidatorIndex]*izar.SingleAttestation
	proposer     []*izar.ProposerSlashing
	attester     []*izar.AttesterSlashing
}

// New returns an empty pool.
func New(c *types.Config) *Pool {
	return &Pool{config: c, attestations: map[izar.AttestationData]map[types.ValidatorIndex]*izar.SingleAttestation{}}
}

// AddAttestation keeps a vote.
func (p *Pool) AddAttestation(vote *izar.SingleAttestation) {
	votes := p.attestations[vote.Data]
	if votes == nil {
		votes = map[types.ValidatorIndex]*izar.SingleAttestation{}
		p.attestations[vote.Data] = votes
	}
	votes[vote.AttesterIndex] = vote
}

// AddProposerSlashing keeps a slashing.
func (p *Pool) AddProposerSlashing(slashing *izar.ProposerSlashing) {
	p.proposer = append(p.proposer, slashing)
	p.proposer = p.proposer[max(0, len(p.proposer)-maxSlashings):]
}

// AddAttesterSlashing keeps a slashing.
func (p *Pool) AddAttesterSlashing(slashing *izar.AttesterSlashing) {
	p.attester = append(p.attester, slashing)
	p.attester = p.attester[max(0, len(p.attester)-maxSlashings):]
}

// Operations returns all there is, of the votes those whose data fits. The caller may keep it.
func (p *Pool) Operations(fits func(*izar.AttestationData) bool) *transition.Operations {
	operations := &transition.Operations{
		ProposerSlashings: slices.Clone(p.proposer), AttesterSlashings: slices.Clone(p.attester),
		Attestations: map[izar.AttestationData][]*izar.SingleAttestation{},
	}
	for data, votes := range p.attestations {
		if fits(&data) {
			operations.Attestations[data] = slices.Collect(maps.Values(votes))
		}
	}
	return operations
}

// Prune drops what no block from epoch on can have, given the state of the finalized block.
func (p *Pool) Prune(epoch types.Epoch, finalized *izar.BeaconState) {
	maps.DeleteFunc(p.attestations, func(data izar.AttestationData, _ map[types.ValidatorIndex]*izar.SingleAttestation) bool {
		return data.Target.Epoch+1 < epoch
	})
	p.proposer = slices.DeleteFunc(p.proposer, func(slashing *izar.ProposerSlashing) bool {
		return transition.CheckProposerSlashing(p.config, finalized, slashing) != nil
	})
	p.attester = slices.DeleteFunc(p.attester, func(slashing *izar.AttesterSlashing) bool {
		_, err := transition.CheckAttesterSlashing(p.config, finalized, slashing)
		return err != nil
	})
}
