package transition

import "github.com/geanlabs/gean/internal/types"

// BlockRewards is what a block pays its proposer for each kind of operation.
type BlockRewards struct {
	Attestations, SyncAggregate, ProposerSlashings, AttesterSlashings types.Gwei
}

// Total is the sum of all kinds.
func (r *BlockRewards) Total() types.Gwei {
	return r.Attestations + r.SyncAggregate + r.ProposerSlashings + r.AttesterSlashings
}

// FlagReward is what validators get for a participation flag in an epoch.
type FlagReward struct {
	// Increment is EFFECTIVE_BALANCE_INCREMENT, and PerIncrement the base reward of one.
	Increment, PerIncrement types.Gwei
	Weight, Denominator     types.Gwei
	// Participating and Active are the balances of those with the flag and of all.
	Participating, Active types.Gwei
	Leak                  bool
}

// Of returns the reward of a validator with the flag, which is nothing in an inactivity leak.
func (f *FlagReward) Of(effectiveBalance types.Gwei) types.Gwei {
	if f.Leak {
		return 0
	}
	base := effectiveBalance / f.Increment * f.PerIncrement
	return base * f.Weight * (f.Participating / f.Increment) / (f.Active / f.Increment * f.Denominator)
}

// AttestationRewards is what the validators get for their votes of an epoch. What they lose is negative.
type AttestationRewards struct {
	// Flags has the list of all validators for each flag index.
	Flags      [3][]int64
	Inactivity []int64
	// Eligible says which validators can get or lose anything.
	Eligible []bool
	// Ideal is by flag index too.
	Ideal [3]FlagReward
}

// Net subtracts the penalties of validators from their rewards.
func Net(rewards, penalties []types.Gwei) []int64 {
	net := make([]int64, len(rewards))
	for i := range net {
		net[i] = int64(rewards[i]) - int64(penalties[i]) //nolint:gosec // Each is less than there is ether.
	}
	return net
}
