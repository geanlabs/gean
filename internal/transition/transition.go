// Package transition holds what the state transitions of the forks share.
package transition

import (
	"math"

	"github.com/geanlabs/gean/internal/types"
)

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#integer_squareroot
func IntegerSquareroot(n uint64) uint64 {
	if n == math.MaxUint64 {
		return math.MaxUint32
	}
	x := n
	y := (x + 1) / 2
	for y < x {
		x = y
		y = (x + n/x) / 2
	}
	return x
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#compute_domain
func ComputeDomain(domainType [4]byte, version types.Version, genesisValidatorsRoot types.Root) types.Domain {
	root := types.ComputeForkDataRoot(version, genesisValidatorsRoot)
	var domain types.Domain
	copy(domain[:4], domainType[:])
	copy(domain[4:], root[:28])
	return domain
}

// ConsumeChurn spends balance from a queue whose earliest epoch has toConsume left of perEpoch,
// moving to later epochs as each runs out.
func ConsumeChurn(balance, toConsume, perEpoch types.Gwei, earliest types.Epoch) (types.Gwei, types.Epoch, error) {
	if balance > toConsume {
		additionalEpochs := (balance-toConsume-1)/perEpoch + 1
		added, err := CheckedMul(additionalEpochs, perEpoch, "churn")
		if err != nil {
			return 0, 0, err
		}
		if earliest, err = CheckedAdd(earliest, types.Epoch(additionalEpochs), "earliest churn epoch"); err != nil {
			return 0, 0, err
		}
		if toConsume, err = CheckedAdd(toConsume, added, "churn to consume"); err != nil {
			return 0, 0, err
		}
	}
	return toConsume - balance, earliest, nil
}

const (
	builderPaymentThresholdNumerator   = 6
	builderPaymentThresholdDenominator = 10
)

// BuilderPaymentQuorum is get_builder_payment_quorum_threshold for a total active balance.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-get_builder_payment_quorum_threshold
func BuilderPaymentQuorum(c *types.Config, totalActiveBalance types.Gwei) types.Gwei {
	perSlotBalance := totalActiveBalance / types.Gwei(c.SlotsPerEpoch)
	return perSlotBalance * builderPaymentThresholdNumerator / builderPaymentThresholdDenominator
}
