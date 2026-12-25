package izar

import (
	"fmt"
	"slices"

	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// UpgradeToIzar returns the state that the Izar fork makes of the last one of Heze, whose slot is the fork epoch's
// first. The two share memory, so pre must not be used after it, even if there is an error.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork.md#upgrading-the-state
func UpgradeToIzar(c *types.Config, pre *heze.BeaconState) (*izar.BeaconState, error) {
	epoch := ComputeEpochAtSlot(c, pre.Slot)
	payments, withdrawals, err := upgradeBuilderPayments(c, pre)
	if err != nil {
		return nil, err
	}
	registrations := finalizedRegistrations(c, pre)
	validators, legacy := upgradeValidators(c, pre, registrations)
	post := &izar.BeaconState{
		GenesisTime:           pre.GenesisTime,
		GenesisValidatorsRoot: pre.GenesisValidatorsRoot,
		Slot:                  pre.Slot,
		Fork: izar.Fork{
			PreviousVersion: pre.Fork.CurrentVersion, CurrentVersion: c.ForkVersion(types.Izar), Epoch: epoch,
		},
		LatestBlockHeader:             pre.LatestBlockHeader,
		BlockRoots:                    pre.BlockRoots,
		StateRoots:                    pre.StateRoots,
		HistoricalRoots:               pre.HistoricalRoots,
		Validators:                    validators,
		Balances:                      pre.Balances,
		RandaoMixes:                   pre.RandaoMixes,
		Slashings:                     pre.Slashings,
		PreviousEpochParticipation:    pre.PreviousEpochParticipation,
		CurrentEpochParticipation:     pre.CurrentEpochParticipation,
		JustificationBits:             pre.JustificationBits,
		PreviousJustifiedCheckpoint:   pre.PreviousJustifiedCheckpoint,
		CurrentJustifiedCheckpoint:    pre.CurrentJustifiedCheckpoint,
		FinalizedCheckpoint:           pre.FinalizedCheckpoint,
		InactivityScores:              pre.InactivityScores,
		LatestBlockHash:               pre.LatestBlockHash,
		NextWithdrawalIndex:           pre.NextWithdrawalIndex,
		NextWithdrawalValidatorIndex:  pre.NextWithdrawalValidatorIndex,
		HistoricalSummaries:           pre.HistoricalSummaries,
		DepositBalanceToConsume:       pre.DepositBalanceToConsume,
		ExitBalanceToConsume:          pre.ExitBalanceToConsume,
		EarliestExitEpoch:             pre.EarliestExitEpoch,
		ConsolidationBalanceToConsume: pre.ConsolidationBalanceToConsume,
		EarliestConsolidationEpoch:    pre.EarliestConsolidationEpoch,
		Builders:                      upgradeBuilders(c, pre),
		NextWithdrawalBuilderIndex:    pre.NextWithdrawalBuilderIndex,
		ExecutionPayloadAvailability:  pre.ExecutionPayloadAvailability,
		BuilderPendingPayments:        payments,
		BuilderPendingWithdrawals:     withdrawals,
		LatestExecutionPayloadBid:     pre.LatestExecutionPayloadBid,
		PayloadExpectedWithdrawals:    pre.PayloadExpectedWithdrawals,
		AttestingSets:                 make([]izar.AttestingSet, c.AttestingSetEpochs),
	}
	if err := consolidateAtUpgrade(c, pre, post, registrations, legacy); err != nil {
		return nil, err
	}
	post.PendingDeposits = upgradePendingDeposits(pre, post)
	for _, withdrawal := range pre.PendingPartialWithdrawals {
		if !legacy[withdrawal.ValidatorIndex] {
			post.PendingPartialWithdrawals = append(post.PendingPartialWithdrawals, withdrawal)
		}
	}
	exitLegacyValidators(c, pre, post, legacy)
	if err := ProcessEffectiveBalanceUpdates(c, post); err != nil {
		return nil, err
	}
	initializeAttestingSets(c, post)

	// Those that were drawn before the upgrade may have been exited by it.
	for e := epoch; e <= epoch+types.Epoch(c.MinSeedLookahead); e++ {
		proposers, err := getBeaconProposerIndices(c, post, e)
		if err != nil {
			return nil, err
		}
		post.ProposerLookahead = append(post.ProposerLookahead, proposers...)
	}
	for offset, committee := range pre.PTCWindow {
		if uint64(offset) < c.SlotsPerEpoch {
			committee = slices.Clone(committee[:c.PTCSizeIzar])
		} else if committee, err = computePTC(c, post, pre.Slot+types.Slot(uint64(offset)-c.SlotsPerEpoch)); err != nil {
			return nil, err
		}
		post.PTCWindow = append(post.PTCWindow, committee)
	}
	return post, nil
}

// VerifyFirstProposer checks the signature of a block of Izar whose parent is from before it, given the parent's post
// state. The upgrade draws the proposers anew, so whether it is the proposer's turn shows only after it. But it takes long,
// and this spares it for a block that no validator signed: one that has not registered a key cannot sign.
func VerifyFirstProposer(c *types.Config, parent *heze.BeaconState, signed *izar.SignedBeaconBlock, verify SignatureVerifier) error {
	proposer := signed.Message.ProposerIndex
	i := slices.IndexFunc(parent.ValidatorPQRegistrations, func(r heze.ValidatorPQRegistration) bool {
		return r.ValidatorIndex == proposer && r.TargetIndex == proposer
	})
	if i < 0 {
		return fmt.Errorf("proposer %d has no key for Izar", proposer)
	}
	root, err := c.SSZ().HashTreeRoot(&signed.Message)
	if err != nil {
		return err
	}
	version := c.ComputeForkVersion(ComputeEpochAtSlot(c, signed.Message.Slot))
	domain := transition.ComputeDomain(domainBeaconProposer, version, parent.GenesisValidatorsRoot)
	key := izar.XMSSPubkey(parent.ValidatorPQRegistrations[i].PQData[:40])
	if err := verify(key, computeSigningRoot(root, domain), signed.Signature); err != nil {
		return fmt.Errorf("block signature: %w", err)
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#new-compute_legacy_xmss_pubkey
func computeLegacyXMSSPubkey(pubkey types.BLSPubkey) izar.XMSSPubkey {
	return legacyDigest(pubkey[:], []byte{0x00})
}

// hezeMaxEffectiveBalance is Heze's get_max_effective_balance.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#new-get_max_effective_balance
func hezeMaxEffectiveBalance(c *types.Config, v *heze.Validator) types.Gwei {
	if v.WithdrawalCredentials[0] == compoundingWithdrawalPrefix {
		return c.MaxEffectiveBalanceElectra
	}
	return c.MinActivationBalance
}

// finalizedRegistrations returns the registrations of validators that count: those last changed by the finalized slot.
func finalizedRegistrations(c *types.Config, pre *heze.BeaconState) []heze.ValidatorPQRegistration {
	finalized := ComputeStartSlotAtEpoch(c, pre.FinalizedCheckpoint.Epoch)
	return slices.DeleteFunc(slices.Clone(pre.ValidatorPQRegistrations), func(r heze.ValidatorPQRegistration) bool {
		return r.Slot > finalized
	})
}

// upgradeValidators returns the validators, and which of them have no key for Izar.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork.md#new-upgrade_validators_to_izar
func upgradeValidators(c *types.Config, pre *heze.BeaconState, registrations []heze.ValidatorPQRegistration) ([]izar.Validator, []bool) {
	validators, legacy := make([]izar.Validator, len(pre.Validators)), make([]bool, len(pre.Validators))
	for i := range pre.Validators {
		v := &pre.Validators[i]
		legacy[i] = true
		validators[i] = izar.Validator{
			Pubkey:                     computeLegacyXMSSPubkey(v.Pubkey),
			VRFRoot:                    computeLegacyVRFRoot(v.Pubkey),
			MaxEffectiveBalance:        hezeMaxEffectiveBalance(c, v),
			EffectiveBalance:           v.EffectiveBalance,
			Slashed:                    v.Slashed,
			ActivationEligibilityEpoch: v.ActivationEligibilityEpoch,
			ActivationEpoch:            v.ActivationEpoch,
			ExitEpoch:                  v.ExitEpoch,
			WithdrawableEpoch:          v.WithdrawableEpoch,
		}
		if prefix := v.WithdrawalCredentials[0]; prefix == eth1WithdrawalPrefix || prefix == compoundingWithdrawalPrefix {
			validators[i].ExecutionAddress = types.ExecutionAddress(v.WithdrawalCredentials[12:])
		}
	}
	for _, r := range registrations {
		if r.ValidatorIndex != r.TargetIndex {
			continue
		}
		v, pubkey := &validators[r.ValidatorIndex], izar.XMSSPubkey(r.PQData[:40])
		// A validator can register the very key that one without a key is given, and counts as one then.
		legacy[r.ValidatorIndex] = pubkey == v.Pubkey
		v.Pubkey, v.VRFRoot = pubkey, izar.VRFRoot(r.PQData[40:])
		// This is get_upgrade_sweep_threshold.
		threshold := types.Gwei(r.SweepThreshold) * c.EffectiveBalanceIncrement
		if threshold < c.MinActivationBalance || threshold > c.MaxEffectiveBalanceIzar {
			threshold = hezeMaxEffectiveBalance(c, &pre.Validators[r.ValidatorIndex])
		}
		v.MaxEffectiveBalance = max(threshold, v.EffectiveBalance)
	}
	return validators, legacy
}

// consolidateAtUpgrade moves the balances of the pending consolidations, and then of those that validators registered.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork.md#new-process_consolidations
func consolidateAtUpgrade(c *types.Config, pre *heze.BeaconState, post *izar.BeaconState,
	registrations []heze.ValidatorPQRegistration, legacy []bool) error {
	consolidations := slices.Clone(pre.PendingConsolidations)
	for _, r := range registrations {
		if r.ValidatorIndex != r.TargetIndex && pre.Validators[r.ValidatorIndex].ExitEpoch == types.FarFutureEpoch {
			consolidations = append(consolidations, izar.PendingConsolidation{SourceIndex: r.ValidatorIndex, TargetIndex: r.TargetIndex})
		}
	}
	// What is to be withdrawn stays with the source.
	locked := map[types.ValidatorIndex]types.Gwei{}
	for _, withdrawal := range pre.PendingPartialWithdrawals {
		var err error
		if locked[withdrawal.ValidatorIndex], err = transition.CheckedAdd(locked[withdrawal.ValidatorIndex], withdrawal.Amount, "balance to withdraw"); err != nil {
			return err
		}
	}
	epoch := getCurrentEpoch(c, post)
	for _, consolidation := range consolidations {
		from, to := consolidation.SourceIndex, consolidation.TargetIndex
		source, target := &post.Validators[from], &post.Validators[to]
		if source.ActivationEpoch > epoch || source.Slashed || target.ExitEpoch != types.FarFutureEpoch || legacy[to] {
			continue
		}
		capacity := target.MaxEffectiveBalance - min(post.Balances[to], target.MaxEffectiveBalance)
		amount := min(capacity, post.Balances[from]-min(locked[from], post.Balances[from]))
		decreaseBalance(post, from, amount)
		increaseBalance(post, to, amount)
	}
	return nil
}

// upgradePendingDeposits gives the deposits for validators their new keys. A deposit with an XMSS key is not valid
// before the upgrade.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork.md#new-process_legacy_deposits
func upgradePendingDeposits(pre *heze.BeaconState, post *izar.BeaconState) []izar.PendingDeposit {
	// indices has the first validator of each key that a deposit is for.
	indices := map[types.BLSPubkey]int{}
	for i := range pre.PendingDeposits {
		indices[pre.PendingDeposits[i].Pubkey] = -1
	}
	for i := range pre.Validators {
		if index, ok := indices[pre.Validators[i].Pubkey]; ok && index < 0 {
			indices[pre.Validators[i].Pubkey] = i
		}
	}
	var deposits []izar.PendingDeposit
	for _, deposit := range pre.PendingDeposits {
		if i := indices[deposit.Pubkey]; i >= 0 {
			deposit.Pubkey = [48]byte{}
			copy(deposit.Pubkey[8:], post.Validators[i].Pubkey[:])
		} else if !isLegacyPubkey(deposit.Pubkey) {
			continue
		}
		deposits = append(deposits, deposit)
	}
	return deposits
}

// exitLegacyValidators exits the validators without a key for Izar.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork.md#new-initiate_legacy_validator_exits
func exitLegacyValidators(c *types.Config, pre *heze.BeaconState, post *izar.BeaconState, legacy []bool) {
	epoch := getCurrentEpoch(c, post)
	withdrawable := epoch + types.Epoch(c.UnregisteredValidatorWithdrawabilityDelay)
	for i := range post.Validators {
		before, v := &pre.Validators[i], &post.Validators[i]
		if !legacy[i] || before.Slashed || before.WithdrawableEpoch < epoch {
			continue
		}
		if before.ExitEpoch == types.FarFutureEpoch {
			v.ExitEpoch, v.WithdrawableEpoch = epoch, withdrawable
			continue
		}
		v.ExitEpoch = min(before.ExitEpoch, epoch)
		v.WithdrawableEpoch = max(before.WithdrawableEpoch, withdrawable)
	}
}

// registeredBuilders returns the keys for Izar of the builders that have one and are not exiting. Those of builders
// count even if they are not finalized.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork.md#new-get_eligible_builder_pq_registrations
func registeredBuilders(pre *heze.BeaconState) map[types.BLSPubkey]izar.XMSSPubkey {
	staying := map[types.BLSPubkey]bool{}
	for i := range pre.Builders {
		if pre.Builders[i].WithdrawableEpoch == types.FarFutureEpoch {
			staying[pre.Builders[i].Pubkey] = true
		}
	}
	registered := map[types.BLSPubkey]izar.XMSSPubkey{}
	for _, r := range pre.BuilderPQRegistrations {
		if staying[r.BuilderPubkey] {
			registered[r.BuilderPubkey] = r.PQData
		}
	}
	return registered
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork.md#new-upgrade_builders_to_izar
func upgradeBuilders(c *types.Config, pre *heze.BeaconState) []izar.Builder {
	registered := registeredBuilders(pre)
	builders := make([]izar.Builder, len(pre.Builders))
	for i := range pre.Builders {
		b := &pre.Builders[i]
		pubkey, ok := registered[b.Pubkey]
		withdrawable := b.WithdrawableEpoch
		if !ok {
			pubkey, withdrawable = computeLegacyXMSSPubkey(b.Pubkey), min(withdrawable, ComputeEpochAtSlot(c, pre.Slot))
		}
		builders[i] = izar.Builder{
			Pubkey: pubkey, Version: b.Version, ExecutionAddress: b.ExecutionAddress, Balance: b.Balance,
			DepositEpoch: b.DepositEpoch, WithdrawableEpoch: withdrawable,
		}
	}
	return builders
}

// upgradeBuilderPayments settles the payments of the builders without a key for Izar: those that have the votes are to
// be withdrawn, and the others are dropped.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork.md#new-process_builder_payments
func upgradeBuilderPayments(c *types.Config, pre *heze.BeaconState) ([]izar.BuilderPendingPayment, []izar.BuilderPendingWithdrawal, error) {
	epoch := ComputeEpochAtSlot(c, pre.Slot)
	var active types.Gwei
	for i := range pre.Validators {
		if v := &pre.Validators[i]; v.ActivationEpoch <= epoch && epoch < v.ExitEpoch {
			var err error
			if active, err = transition.CheckedAdd(active, v.EffectiveBalance, "total active balance"); err != nil {
				return nil, nil, err
			}
		}
	}
	quorum := transition.BuilderPaymentQuorum(c, max(active, c.EffectiveBalanceIncrement))
	registered := registeredBuilders(pre)
	payments, withdrawals := slices.Clone(pre.BuilderPendingPayments), slices.Clone(pre.BuilderPendingWithdrawals)
	for i, payment := range payments {
		if payment.Withdrawal.Amount == 0 {
			continue
		}
		if _, ok := registered[pre.Builders[payment.Withdrawal.BuilderIndex].Pubkey]; ok {
			continue
		}
		if payment.Weight >= quorum {
			withdrawals = append(withdrawals, payment.Withdrawal)
		}
		payments[i] = izar.BuilderPendingPayment{}
	}
	return payments, withdrawals, nil
}

// initializeAttestingSets chooses who votes in the upgrade epoch and the next. Both have the same core.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork.md#new-initialize_attesting_sets
func initializeAttestingSets(c *types.Config, s *izar.BeaconState) {
	epoch := getCurrentEpoch(c, s)
	set := func(a izar.AttestingSet) { s.AttestingSets[uint64(a.Epoch)%uint64(len(s.AttestingSets))] = a }
	if epoch > 0 {
		set(izar.AttestingSet{Epoch: epoch - 1})
	}
	core := slices.DeleteFunc(getAttestingCandidates(s, epoch), func(index types.ValidatorIndex) bool {
		return s.Validators[index].ExitEpoch != types.FarFutureEpoch
	})
	sortByCoreRank(c, s, epoch, core)
	core = core[:min(uint64(len(core)), c.CoreSize)]
	inCore := members(s, core)
	for _, e := range []types.Epoch{epoch, epoch + 1} {
		candidates := slices.DeleteFunc(getAttestingCandidates(s, e), func(index types.ValidatorIndex) bool { return inCore[index] })
		set(izar.AttestingSet{
			Epoch: e, Core: slices.Clone(core), Orbit: computeOrbitIndices(c, s, e, candidates), OrbitCandidateCount: uint64(len(candidates)),
		})
	}
}
