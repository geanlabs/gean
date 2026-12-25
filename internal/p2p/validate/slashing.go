package validate

import (
	"slices"

	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// ProposerSlashing checks a message of the proposer_slashing topic.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/p2p-interface.md#modified-proposer_slashing
func (c *Checker) ProposerSlashing(slashing *izar.ProposerSlashing) (*Pending, error) {
	proposer := slashing.SignedHeader1.Message.ProposerIndex
	if c.slashedProposers[proposer] {
		return nil, ErrSeen
	}
	s, err := c.head()
	if err != nil {
		return nil, err
	}
	if err := transition.CheckProposerSlashing(c.config, s, slashing); err != nil {
		return nil, rejection{err}
	}
	return &Pending{
		Verify: func() error {
			return transition.VerifyProposerSlashingSignatures(c.config, s, slashing, c.verify)
		},
		Accept: func() error { return mark(c.slashedProposers, proposer) },
	}, nil
}

// AttesterSlashing checks a message of the attester_slashing topic.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/p2p-interface.md#modified-attester_slashing
func (c *Checker) AttesterSlashing(slashing *izar.AttesterSlashing) (*Pending, error) {
	first, second := slashing.Attestation1.AttestingIndices, slashing.Attestation2.AttestingIndices
	if count := len(first) + len(second); uint64(count) > c.config.MaxAttesterSlashingSignaturesPerBlock {
		return nil, reject("attester slashing has %d signatures, more than a block can", count)
	}
	inFirst := make(map[types.ValidatorIndex]bool, len(first))
	for _, index := range first {
		inFirst[index] = true
	}
	var both []types.ValidatorIndex
	for _, index := range second {
		if inFirst[index] {
			both = append(both, index)
		}
	}
	allSeen := func() bool {
		return !slices.ContainsFunc(both, func(index types.ValidatorIndex) bool { return !c.slashedAttesters[index] })
	}
	if allSeen() {
		return nil, ErrSeen
	}
	s, err := c.head()
	if err != nil {
		return nil, err
	}
	if _, err := transition.CheckAttesterSlashing(c.config, s, slashing); err != nil {
		return nil, rejection{err}
	}
	return &Pending{
		Verify: func() error {
			return transition.VerifyAttesterSlashingSignatures(c.config, s, slashing, c.verify)
		},
		Accept: func() error {
			if allSeen() {
				return ErrSeen
			}
			for _, index := range both {
				c.slashedAttesters[index] = true
			}
			return nil
		},
	}, nil
}
