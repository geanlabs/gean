package validate

import (
	"errors"
	"slices"

	"github.com/geanlabs/gean/internal/transition/heze"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// ProposerSlashing checks a message of the proposer_slashing topic.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/p2p-interface.md#proposer_slashing
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/p2p-interface.md#modified-proposer_slashing
func (c *Checker) ProposerSlashing(slashing *versioned.ProposerSlashing) (*Pending, error) {
	proposer := slashing.Proposer()
	if c.slashedProposers[proposer] {
		return nil, ErrSeen
	}
	s, err := c.head(slashing.Izar != nil)
	if err != nil {
		return nil, err
	}
	if slashing.Izar != nil {
		err = transition.CheckProposerSlashing(c.config, s.Izar, slashing.Izar)
	} else {
		err = heze.CheckProposerSlashing(c.config, s.AsHeze(), slashing.BLS)
	}
	if err != nil {
		return nil, rejection{err}
	}
	return &Pending{
		Verify: func() error {
			if slashing.Izar != nil {
				return transition.VerifyProposerSlashingSignatures(c.config, s.Izar, slashing.Izar, c.verify.XMSS)
			}
			return heze.VerifyProposerSlashingSignatures(c.config, s.AsHeze(), slashing.BLS, c.verify.BLS)
		},
		Accept: func() error { return mark(c.slashedProposers, proposer) },
	}, nil
}

// AttesterSlashing checks a message of the attester_slashing topic.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/p2p-interface.md#modified-attester_slashing
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/p2p-interface.md#modified-attester_slashing
func (c *Checker) AttesterSlashing(slashing *versioned.AttesterSlashing, nowMs uint64) (*Pending, error) {
	first, second := slashing.Attesters()
	if count := len(first) + len(second); slashing.Izar != nil && uint64(count) > c.config.MaxAttesterSlashingSignaturesPerBlock {
		return nil, reject("attester slashing has %d signatures, more than a block can", count)
	}
	if slashing.Izar == nil && c.epochStarted(c.config.AttesterSlashingsDisabledEpoch, nowMs) {
		return nil, errors.New("attester slashings are disabled")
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
	s, err := c.head(slashing.Izar != nil)
	if err != nil {
		return nil, err
	}
	if slashing.Izar != nil {
		_, err = transition.CheckAttesterSlashing(c.config, s.Izar, slashing.Izar)
	} else {
		_, err = heze.CheckAttesterSlashing(c.config, s.AsHeze(), slashing.BLS)
	}
	if err != nil {
		return nil, rejection{err}
	}
	return &Pending{
		Verify: func() error {
			if slashing.Izar != nil {
				return transition.VerifyAttesterSlashingSignatures(c.config, s.Izar, slashing.Izar, c.verify.XMSS)
			}
			return heze.VerifyAttesterSlashingSignatures(c.config, s.AsHeze(), slashing.BLS, c.verify.BLS)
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
