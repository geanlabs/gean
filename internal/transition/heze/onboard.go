package heze

import (
	"fmt"
	"runtime"

	"golang.org/x/sync/errgroup"

	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// InitializePTCWindow returns the payload timeliness committees of the state's epoch and of those it looks ahead to. The
// epoch before has none.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork.md#new-initialize_ptc_window
func InitializePTCWindow(c *types.Config, cache *CommitteeCache, s *heze.BeaconState) ([][]types.ValidatorIndex, error) {
	var window [][]types.ValidatorIndex
	for range c.SlotsPerEpoch {
		window = append(window, make([]types.ValidatorIndex, c.PTCSize))
	}
	for ahead := range c.MinSeedLookahead + 1 {
		epoch := getCurrentEpoch(c, s) + types.Epoch(ahead)
		cs, start := cache.Get(c, s, epoch), computeStartSlotAtEpoch(c, epoch)
		for i := range c.SlotsPerEpoch {
			members, err := computePTC(c, s, cs, start+types.Slot(i))
			if err != nil {
				return nil, err
			}
			window = append(window, members)
		}
	}
	return window, nil
}

// OnboardBuilders takes the deposits for builders out of the queue, and makes builders of them. The state has none yet.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork.md#new-onboard_builders_from_pending_deposits
func OnboardBuilders(c *types.Config, s *heze.BeaconState) error {
	forBuilder := func(i int) bool { return s.PendingDeposits[i].WithdrawalCredentials[0] == builderWithdrawalPrefix }
	valid, err := verifyDeposits(c, s.PendingDeposits, forBuilder)
	if err != nil {
		return err
	}
	// Only the keys that a deposit for a builder has are looked up.
	validators := map[types.BLSPubkey]bool{}
	for i := range s.PendingDeposits {
		if forBuilder(i) {
			validators[s.PendingDeposits[i].Pubkey] = false
		}
	}
	for i := range s.Validators {
		if _, ok := validators[s.Validators[i].Pubkey]; ok {
			validators[s.Validators[i].Pubkey] = true
		}
	}
	builders := map[types.BLSPubkey]int{}
	// unverified has the deposits kept so far for each key that is looked up, but for those that are not valid.
	unverified := map[types.BLSPubkey][]*izar.PendingDeposit{}
	var kept []izar.PendingDeposit
	for i := range s.PendingDeposits {
		deposit := &s.PendingDeposits[i]
		if !forBuilder(i) {
			kept = append(kept, *deposit)
			if known, ok := validators[deposit.Pubkey]; ok && !known {
				unverified[deposit.Pubkey] = append(unverified[deposit.Pubkey], deposit)
			}
			continue
		}
		if index, ok := builders[deposit.Pubkey]; ok {
			builder := &s.Builders[index]
			if builder.Balance, err = transition.CheckedAdd(builder.Balance, deposit.Amount, "builder balance"); err != nil {
				return err
			}
			continue
		}
		if valid[i] {
			builders[deposit.Pubkey] = len(s.Builders)
			s.Builders = append(s.Builders, heze.Builder{
				Pubkey: deposit.Pubkey, Version: payloadBuilderVersion, ExecutionAddress: types.ExecutionAddress(deposit.WithdrawalCredentials[12:]),
				Balance: deposit.Amount, DepositEpoch: computeEpochAtSlot(c, deposit.Slot), WithdrawableEpoch: types.FarFutureEpoch,
			})
			continue
		}
		// What tops up a validator stays, also one that an earlier deposit is about to make.
		for !validators[deposit.Pubkey] && len(unverified[deposit.Pubkey]) > 0 {
			first := unverified[deposit.Pubkey][0]
			unverified[deposit.Pubkey] = unverified[deposit.Pubkey][1:]
			if validators[deposit.Pubkey], err = isValidPendingDeposit(c, first); err != nil {
				return err
			}
		}
		if validators[deposit.Pubkey] {
			kept = append(kept, *deposit)
		}
	}
	s.PendingDeposits = kept
	return nil
}

func isValidPendingDeposit(c *types.Config, d *izar.PendingDeposit) (bool, error) {
	message := &heze.DepositMessage{Pubkey: d.Pubkey, WithdrawalCredentials: d.WithdrawalCredentials, Amount: d.Amount}
	return isValidDepositSignature(c, domainDeposit, message, d.Signature)
}

// verifyDeposits reports which of the chosen deposits have a valid signature. There may be many of them.
func verifyDeposits(c *types.Config, deposits []izar.PendingDeposit, chosen func(int) bool) ([]bool, error) {
	valid := make([]bool, len(deposits))
	var group errgroup.Group
	group.SetLimit(runtime.GOMAXPROCS(0))
	for i := range deposits {
		if !chosen(i) {
			continue
		}
		group.Go(func() (err error) {
			if valid[i], err = isValidPendingDeposit(c, &deposits[i]); err != nil {
				return fmt.Errorf("pending deposit %d: %w", i, err)
			}
			return nil
		})
	}
	return valid, group.Wait()
}
