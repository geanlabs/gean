package izar

import (
	"fmt"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// SigningRoot returns what a validator signs for an object, given as a pointer to its container, on the
// chain with a genesis validators root.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-compute_signing_root
func SigningRoot(c *types.Config, genesisValidatorsRoot types.Root, object any) (xmss.Message, error) {
	var domainType [4]byte
	var epoch types.Epoch
	switch o := object.(type) {
	case *izar.BeaconBlock:
		domainType, epoch = domainBeaconProposer, ComputeEpochAtSlot(c, o.Slot)
	case *izar.AttestationData:
		domainType, epoch = domainBeaconAttester, o.Target.Epoch
	case *izar.PayloadAttestationData:
		domainType, epoch = domainPTCAttester, ComputeEpochAtSlot(c, o.Slot)
	case *izar.ExecutionPayloadEnvelope:
		domainType, epoch = domainBeaconBuilder, ComputeEpochAtSlot(c, types.Slot(o.Payload.SlotNumber))
	case *izar.ProposerPreferences:
		domainType, epoch = domainProposerPreferences, ComputeEpochAtSlot(c, o.ProposalSlot)
	default:
		return xmss.Message{}, fmt.Errorf("validators do not sign %T", object)
	}
	if c.ForkAt(epoch) != types.Izar {
		return xmss.Message{}, fmt.Errorf("epoch %d is before Izar, when validators do not sign %T with XMSS keys", epoch, object)
	}
	root, err := c.SSZ().HashTreeRoot(object)
	if err != nil {
		return xmss.Message{}, err
	}
	return computeSigningRoot(root, transition.ComputeDomain(domainType, c.ComputeForkVersion(epoch), genesisValidatorsRoot)), nil
}
