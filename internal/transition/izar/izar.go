package izar

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"golang.org/x/crypto/sha3"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

var domainOrbit = [4]byte{0x12, 0x00, 0x00, 0x00}

// participationFlagWeights is PARTICIPATION_FLAG_WEIGHTS_IZAR, indexed by the flag indices.
var participationFlagWeights = [...]uint64{15, 26, 15}

// computeSigningRoot takes the object's hash tree root.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-compute_signing_root
func computeSigningRoot(objectRoot types.Root, domain types.Domain) xmss.Message {
	// The hash tree root of SigningData, whose two fields are a chunk each.
	var chunks [64]byte
	copy(chunks[:], objectRoot[:])
	copy(chunks[32:], domain[:])
	root := sha256.Sum256(chunks[:])
	var message xmss.Message
	copy(message[:], root[:])
	return message
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-compute_balance_weighted_selection
func computeBalanceWeightedSelection(c *types.Config, s *izar.BeaconState, indices []types.ValidatorIndex,
	seed [32]byte, size uint64, shuffleIndices bool) ([]types.ValidatorIndex, error) {
	const maxRandomValue = 1<<16 - 1
	total := uint64(len(indices))
	if total == 0 {
		return nil, errors.New("balance-weighted selection from no validators")
	}
	var input [32 + 8]byte
	copy(input[:32], seed[:])
	var randomBytes [32]byte
	var selected []types.ValidatorIndex
	for i := uint64(0); uint64(len(selected)) < size; i++ {
		offset := i % 16 * 2
		if offset == 0 {
			binary.LittleEndian.PutUint64(input[32:], i/16)
			randomBytes = sha256.Sum256(input[:])
		}
		next := i % total
		if shuffleIndices {
			next = computeShuffledIndex(c, next, total, seed)
		}
		weight, err := checkedMul(s.Validators[indices[next]].EffectiveBalance, maxRandomValue,
			"weighted effective balance")
		if err != nil {
			return nil, err
		}
		randomValue := types.Gwei(binary.LittleEndian.Uint16(randomBytes[offset : offset+2]))
		if weight >= c.MaxEffectiveBalanceIzar*randomValue {
			selected = append(selected, indices[next])
		}
	}
	return selected, nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-compute_ptc
func computePTC(c *types.Config, s *izar.BeaconState, slot types.Slot) ([]types.ValidatorIndex, error) {
	var input [32 + 8]byte
	seed := getSeed(c, s, computeEpochAtSlot(c, slot), domainPTCAttester)
	copy(input[:32], seed[:])
	binary.LittleEndian.PutUint64(input[32:], uint64(slot))
	committees, err := getBeaconCommittees(c, s, slot)
	if err != nil {
		return nil, err
	}
	return computeBalanceWeightedSelection(c, s, slices.Concat(committees...), sha256.Sum256(input[:]),
		c.PTCSizeIzar, false)
}

// legacyDigest is the 40 bytes the legacy derivations make of their input: its Keccak-256 hash,
// then 8 zero bytes.
func legacyDigest(parts ...[]byte) (digest [40]byte) {
	h := sha3.NewLegacyKeccak256()
	for _, part := range parts {
		h.Write(part)
	}
	h.Sum(digest[:0])
	return digest
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#new-compute_legacy_vrf_root
func computeLegacyVRFRoot(pubkey [48]byte) izar.VRFRoot {
	return legacyDigest(pubkey[:], []byte{0x01})
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#new-compute_deposit_pubkey
func computeDepositPubkey(pubkey [48]byte, withdrawalCredentials [32]byte) izar.XMSSPubkey {
	if isLegacyPubkey(pubkey) {
		return legacyDigest(pubkey[:], withdrawalCredentials[:], []byte{0x02})
	}
	return izar.XMSSPubkey(pubkey[8:])
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#new-compute_deposit_vrf_root
func computeDepositVRFRoot(deposit *izar.PendingDeposit) izar.VRFRoot {
	if isLegacyPubkey(deposit.Pubkey) {
		return computeLegacyVRFRoot(deposit.Pubkey)
	}
	return izar.VRFRoot(deposit.Signature[:40])
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-is_fully_withdrawable_validator
func isFullyWithdrawableValidator(v *izar.Validator, balance types.Gwei, epoch types.Epoch) bool {
	return v.ExecutionAddress != types.ExecutionAddress{} && v.WithdrawableEpoch <= epoch && balance > 0
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-is_partially_withdrawable_validator
func isPartiallyWithdrawableValidator(v *izar.Validator, balance types.Gwei) bool {
	return v.ExecutionAddress != types.ExecutionAddress{} &&
		v.EffectiveBalance == v.MaxEffectiveBalance &&
		balance > v.MaxEffectiveBalance
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#new-is_legacy_pubkey
func isLegacyPubkey(pubkey [48]byte) bool {
	return [8]byte(pubkey[:8]) != [8]byte{}
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#new-get_attesting_set
func getAttestingSet(s *izar.BeaconState, epoch types.Epoch) (*izar.AttestingSet, error) {
	set := &s.AttestingSets[uint64(epoch)%uint64(len(s.AttestingSets))]
	if set.Epoch != epoch {
		return nil, fmt.Errorf("no attesting set for epoch %d", epoch)
	}
	return set, nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-get_active_validator_indices
func getActiveValidatorIndices(s *izar.BeaconState, epoch types.Epoch) ([]types.ValidatorIndex, error) {
	set, err := getAttestingSet(s, epoch)
	if err != nil {
		return nil, err
	}
	indices := slices.Concat(set.Core, set.Orbit)
	slices.Sort(indices)
	return indices, nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-get_eligible_validator_indices
func getEligibleValidatorIndices(c *types.Config, s *izar.BeaconState) ([]types.ValidatorIndex, error) {
	previous := getPreviousEpoch(c, s)
	attesting, err := getActiveValidatorIndices(s, previous)
	if err != nil {
		return nil, err
	}
	isAttesting := members(s, attesting)
	indices := make([]types.ValidatorIndex, 0, len(attesting))
	for i := range s.Validators {
		v := &s.Validators[i]
		if isAttesting[i] || (v.Slashed && previous+1 < v.WithdrawableEpoch) {
			indices = append(indices, types.ValidatorIndex(i))
		}
	}
	return indices, nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#new-get_attesting_candidates
func getAttestingCandidates(s *izar.BeaconState, epoch types.Epoch) []types.ValidatorIndex {
	indices := make([]types.ValidatorIndex, 0, len(s.Validators))
	for i := range s.Validators {
		if v := &s.Validators[i]; isActiveValidator(v, epoch) && !v.Slashed {
			indices = append(indices, types.ValidatorIndex(i))
		}
	}
	return indices
}

// Proposers are drawn from every candidate, not only the attesting set.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-get_beacon_proposer_indices
func getBeaconProposerIndices(c *types.Config, s *izar.BeaconState, epoch types.Epoch) ([]types.ValidatorIndex, error) {
	return computeProposerIndices(c, s, epoch, getSeed(c, s, epoch, domainBeaconProposer),
		getAttestingCandidates(s, epoch))
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#new-get_total_active_stake
func getTotalActiveStake(c *types.Config, s *izar.BeaconState) types.Gwei {
	epoch := getCurrentEpoch(c, s)
	var total types.Gwei
	for i := range s.Validators {
		if isActiveValidator(&s.Validators[i], epoch) {
			total += s.Validators[i].EffectiveBalance
		}
	}
	return max(c.EffectiveBalanceIncrement, total)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-get_base_reward_per_increment
func getBaseRewardPerIncrement(c *types.Config, s *izar.BeaconState) types.Gwei {
	return c.EffectiveBalanceIncrement * types.Gwei(c.BaseRewardFactor) /
		types.Gwei(integerSquareroot(uint64(getTotalActiveStake(c, s))))
}

// scaleOrbitReward multiplies an orbit validator's reward or penalty by how rarely its turn comes:
// the candidates the orbit was drawn from, over the orbit's size.
func scaleOrbitReward(set *izar.AttestingSet, amount types.Gwei) (types.Gwei, error) {
	scaled, err := checkedMul(amount, types.Gwei(set.OrbitCandidateCount), "orbit reward")
	return scaled / types.Gwei(len(set.Orbit)), err
}

// GetFlagIndexDeltas returns each validator's reward and penalty for the participation flag
// flagIndex in the previous epoch.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-get_flag_index_deltas
func GetFlagIndexDeltas(c *types.Config, s *izar.BeaconState, flagIndex int) (rewards, penalties []types.Gwei, err error) {
	rewards = make([]types.Gwei, len(s.Validators))
	penalties = make([]types.Gwei, len(s.Validators))
	previousEpoch := getPreviousEpoch(c, s)
	set, err := getAttestingSet(s, previousEpoch)
	if err != nil {
		return nil, nil, err
	}
	participating, err := getUnslashedParticipatingIndices(c, s, flagIndex, previousEpoch)
	if err != nil {
		return nil, nil, err
	}
	eligible, err := getEligibleValidatorIndices(c, s)
	if err != nil {
		return nil, nil, err
	}
	leak, err := isInInactivityLeak(c, s)
	if err != nil {
		return nil, nil, err
	}
	weight := types.Gwei(participationFlagWeights[flagIndex])
	participatingIncrements := getTotalBalance(c, s, participating) / c.EffectiveBalanceIncrement
	activeIncrements := getTotalBalance(c, s, slices.Concat(set.Core, set.Orbit)) / c.EffectiveBalanceIncrement
	perIncrement := getBaseRewardPerIncrement(c, s)
	isParticipating := members(s, participating)
	for _, index := range eligible {
		baseReward := getBaseReward(c, s, index, perIncrement)
		if isParticipating[index] {
			if !leak {
				rewardNumerator := baseReward * weight * participatingIncrements
				rewards[index] += rewardNumerator / (activeIncrements * weightDenominator)
			}
		} else if flagIndex != TimelyHeadFlagIndex {
			penalties[index] += baseReward * weight / weightDenominator
		}
	}
	for _, index := range set.Orbit {
		// A slashed validator pays its penalty every epoch, in the orbit or not.
		if s.Validators[index].Slashed {
			continue
		}
		if rewards[index], err = scaleOrbitReward(set, rewards[index]); err != nil {
			return nil, nil, err
		}
		if penalties[index], err = scaleOrbitReward(set, penalties[index]); err != nil {
			return nil, nil, err
		}
	}
	return rewards, penalties, nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#new-get_core_target_balance
func getCoreTargetBalance(c *types.Config, s *izar.BeaconState, epoch types.Epoch) (types.Gwei, error) {
	participants, err := getUnslashedParticipatingIndices(c, s, TimelyTargetFlagIndex, epoch)
	if err != nil {
		return 0, err
	}
	set, err := getAttestingSet(s, epoch)
	if err != nil {
		return 0, err
	}
	inCore := members(s, set.Core)
	return getTotalBalance(c, s, slices.DeleteFunc(participants, func(index types.ValidatorIndex) bool {
		return !inCore[index]
	})), nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-process_justification_and_finalization
func ProcessJustificationAndFinalization(c *types.Config, s *izar.BeaconState) error {
	// The genesis checkpoints hold a zero root; skipping the first two epochs keeps the update from
	// overwriting it.
	currentEpoch := getCurrentEpoch(c, s)
	if currentEpoch <= genesisEpoch+1 {
		return nil
	}
	set, err := getAttestingSet(s, currentEpoch)
	if err != nil {
		return err
	}
	previous, err := getCoreTargetBalance(c, s, currentEpoch-1)
	if err != nil {
		return err
	}
	current, err := getCoreTargetBalance(c, s, currentEpoch)
	if err != nil {
		return err
	}
	return weighJustificationAndFinalization(c, s, getTotalBalance(c, s, set.Core), previous, current)
}

// sortByCoreRank sorts validators as get_core_rank ranks them for the core of epoch: by effective
// balance, highest first, then by a hash of the epoch's seed and the index.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#new-get_core_rank
func sortByCoreRank(c *types.Config, s *izar.BeaconState, epoch types.Epoch, indices []types.ValidatorIndex) {
	type ranked struct {
		index    types.ValidatorIndex
		balance  types.Gwei
		tiebreak uint64
	}
	var input [32 + 8]byte
	seed := getSeed(c, s, epoch, domainOrbit)
	copy(input[:32], seed[:])
	ranks := make([]ranked, len(indices))
	for i, index := range indices {
		binary.LittleEndian.PutUint64(input[32:], uint64(index))
		hash := sha256.Sum256(input[:])
		ranks[i] = ranked{index, s.Validators[index].EffectiveBalance, binary.LittleEndian.Uint64(hash[:8])}
	}
	slices.SortFunc(ranks, func(a, b ranked) int {
		return cmp.Or(cmp.Compare(b.balance, a.balance), cmp.Compare(a.tiebreak, b.tiebreak),
			cmp.Compare(a.index, b.index))
	})
	for i, r := range ranks {
		indices[i] = r.index
	}
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#new-compute_core_indices_and_update_churn
func computeCoreIndicesAndUpdateChurn(c *types.Config, s *izar.BeaconState, epoch types.Epoch) ([]types.ValidatorIndex, error) {
	previous, err := getAttestingSet(s, epoch-1)
	if err != nil {
		return nil, err
	}
	// Core validators stay while active, slashed ones until their exit epoch.
	staying := make([]types.ValidatorIndex, 0, len(previous.Core))
	for _, index := range previous.Core {
		if isActiveValidator(&s.Validators[index], epoch) {
			staying = append(staying, index)
		}
	}
	leak, err := isInInactivityLeak(c, s)
	if err != nil {
		return nil, err
	}
	// During a leak no validator enters a non-empty core.
	if leak && len(staying) > 0 {
		return staying, nil
	}
	// The spec's get_core_entry_churn_limit is get_exit_churn_limit.
	churn, err := getExitChurnLimit(c, s)
	if err != nil {
		return nil, err
	}
	budget, err := checkedAdd(s.CoreEntryBalance, churn, "core entry budget")
	if err != nil {
		return nil, err
	}

	// The target core is the top of the core and the candidates that are not exiting.
	inCore := members(s, staying)
	target := slices.Clone(staying)
	for _, index := range getAttestingCandidates(s, epoch) {
		if !inCore[index] && s.Validators[index].ExitEpoch == types.FarFutureEpoch {
			target = append(target, index)
		}
	}
	sortByCoreRank(c, s, epoch, target)
	target = target[:min(uint64(len(target)), c.CoreSize)]
	entrants := slices.DeleteFunc(target, func(index types.ValidatorIndex) bool { return inCore[index] })
	sortByCoreRank(c, s, epoch, staying)

	admitted := 0
	for _, index := range entrants {
		// An entrant takes a free seat or displaces the lowest-ranked core validator. Displacing
		// one counts its balance twice, as it moves the quorum twice as much as an entry.
		cost := s.Validators[index].EffectiveBalance
		displaces := uint64(len(staying)+admitted) >= c.CoreSize
		if displaces {
			cost += 2 * s.Validators[staying[len(staying)-1]].EffectiveBalance
		}
		if cost > budget {
			break
		}
		if displaces {
			staying = staying[:len(staying)-1]
		}
		admitted++
		budget -= cost
	}
	// The leftover budget is kept only while an entrant waits.
	s.CoreEntryBalance = 0
	if admitted < len(entrants) {
		s.CoreEntryBalance = budget
	}
	core := append(staying, entrants[:admitted]...)
	sortByCoreRank(c, s, epoch, core)
	return core, nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#new-compute_orbit_indices
func computeOrbitIndices(c *types.Config, s *izar.BeaconState, epoch types.Epoch,
	candidates []types.ValidatorIndex) []types.ValidatorIndex {
	seed := getSeed(c, s, epoch, domainOrbit)
	total := uint64(len(candidates))
	orbit := make([]types.ValidatorIndex, min(c.OrbitSize, total))
	for i := range orbit {
		orbit[i] = candidates[computeShuffledIndex(c, uint64(i), total, seed)]
	}
	slices.Sort(orbit)
	return orbit
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#new-process_attesting_set_update
func ProcessAttestingSetUpdate(c *types.Config, s *izar.BeaconState) error {
	epoch := getCurrentEpoch(c, s) + types.Epoch(c.MinSeedLookahead) + 1
	core, err := computeCoreIndicesAndUpdateChurn(c, s, epoch)
	if err != nil {
		return err
	}
	inCore := members(s, core)
	candidates := slices.DeleteFunc(getAttestingCandidates(s, epoch), func(index types.ValidatorIndex) bool {
		return inCore[index]
	})
	s.AttestingSets[uint64(epoch)%uint64(len(s.AttestingSets))] = izar.AttestingSet{
		Epoch:               epoch,
		Core:                core,
		Orbit:               computeOrbitIndices(c, s, epoch, candidates),
		OrbitCandidateCount: uint64(len(candidates)),
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-get_validator_from_deposit
func getValidatorFromDeposit(c *types.Config, pubkey izar.XMSSPubkey, vrfRoot izar.VRFRoot,
	withdrawalCredentials [32]byte, amount types.Gwei) izar.Validator {
	increments := binary.LittleEndian.Uint16(withdrawalCredentials[1:3])
	threshold := types.Gwei(increments) * c.EffectiveBalanceIncrement
	if threshold < c.MinActivationBalance || threshold > c.MaxEffectiveBalanceIzar {
		threshold = c.MaxEffectiveBalanceIzar
	}
	return izar.Validator{
		Pubkey:                     pubkey,
		VRFRoot:                    vrfRoot,
		ExecutionAddress:           types.ExecutionAddress(withdrawalCredentials[12:]),
		MaxEffectiveBalance:        threshold,
		EffectiveBalance:           min(amount-amount%c.EffectiveBalanceIncrement, threshold),
		ActivationEligibilityEpoch: types.FarFutureEpoch,
		ActivationEpoch:            types.FarFutureEpoch,
		ExitEpoch:                  types.FarFutureEpoch,
		WithdrawableEpoch:          types.FarFutureEpoch,
	}
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-add_validator_to_registry
func addValidatorToRegistry(c *types.Config, s *izar.BeaconState, pubkey izar.XMSSPubkey,
	vrfRoot izar.VRFRoot, withdrawalCredentials [32]byte, amount types.Gwei) {
	s.Validators = append(s.Validators, getValidatorFromDeposit(c, pubkey, vrfRoot, withdrawalCredentials, amount))
	s.Balances = append(s.Balances, amount)
	s.PreviousEpochParticipation = append(s.PreviousEpochParticipation, 0)
	s.CurrentEpochParticipation = append(s.CurrentEpochParticipation, 0)
	s.InactivityScores = append(s.InactivityScores, 0)
}

const blsWithdrawalPrefix = 0x00

// applyPendingDeposit takes the deposit's compute_deposit_pubkey and the index of the validator
// that holds it, if one does, from the caller, which also needs them.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-apply_pending_deposit
func applyPendingDeposit(c *types.Config, s *izar.BeaconState, deposit *izar.PendingDeposit,
	pubkey izar.XMSSPubkey, index types.ValidatorIndex, exists bool) error {
	if exists {
		balance, err := checkedAdd(s.Balances[index], deposit.Amount, "validator balance")
		if err != nil {
			return err
		}
		s.Balances[index] = balance
		return nil
	}
	if deposit.WithdrawalCredentials[0] == blsWithdrawalPrefix {
		return nil
	}
	addValidatorToRegistry(c, s, pubkey, computeDepositVRFRoot(deposit), deposit.WithdrawalCredentials, deposit.Amount)
	if isLegacyPubkey(deposit.Pubkey) {
		// No one holds the derived key. The validator was never active, so it exits at once.
		epoch := getCurrentEpoch(c, s)
		v := &s.Validators[len(s.Validators)-1]
		v.ExitEpoch = epoch
		v.WithdrawableEpoch = epoch + types.Epoch(c.MinValidatorWithdrawabilityDelay)
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-process_pending_deposits
func ProcessPendingDeposits(c *types.Config, s *izar.BeaconState) error {
	if len(s.PendingDeposits) == 0 {
		s.DepositBalanceToConsume = 0
		return nil
	}
	nextEpoch := getCurrentEpoch(c, s) + 1
	churn, err := getActivationChurnLimit(c, s)
	if err != nil {
		return err
	}
	available, err := checkedAdd(s.DepositBalanceToConsume, churn, "deposit balance to consume")
	if err != nil {
		return err
	}
	finalizedSlot := computeStartSlotAtEpoch(c, s.FinalizedCheckpoint.Epoch)
	// The first validator holding a key, as the spec's list.index finds.
	byPubkey := make(map[izar.XMSSPubkey]types.ValidatorIndex, len(s.Validators))
	for i := range s.Validators {
		if _, ok := byPubkey[s.Validators[i].Pubkey]; !ok {
			byPubkey[s.Validators[i].Pubkey] = types.ValidatorIndex(i)
		}
	}

	var processed types.Gwei
	var postponed []izar.PendingDeposit
	next := 0
	churnLimitReached := false
	for i := range s.PendingDeposits {
		deposit := &s.PendingDeposits[i]
		if deposit.Slot > finalizedSlot || uint64(next) >= c.MaxPendingDepositsPerEpoch {
			break
		}
		pubkey := computeDepositPubkey(deposit.Pubkey, deposit.WithdrawalCredentials)
		index, exists := byPubkey[pubkey]
		exited := exists && s.Validators[index].ExitEpoch < types.FarFutureEpoch
		withdrawn := exists && s.Validators[index].WithdrawableEpoch < nextEpoch
		if exited && !withdrawn {
			// The validator is exiting: the deposit waits until it is withdrawable.
			postponed = append(postponed, *deposit)
			next++
			continue
		}
		// A withdrawn validator's deposit never becomes active, so it consumes no churn.
		if !withdrawn {
			total, err := checkedAdd(processed, deposit.Amount, "processed deposits")
			if err != nil {
				return err
			}
			if churnLimitReached = total > available; churnLimitReached {
				break
			}
			processed = total
		}
		count := len(s.Validators)
		if err := applyPendingDeposit(c, s, deposit, pubkey, index, exists); err != nil {
			return err
		}
		if len(s.Validators) > count {
			byPubkey[pubkey] = types.ValidatorIndex(count)
		}
		next++
	}
	s.PendingDeposits = append(slices.Clone(s.PendingDeposits[next:]), postponed...)
	s.DepositBalanceToConsume = 0
	if churnLimitReached {
		s.DepositBalanceToConsume = available - processed
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-process_effective_balance_updates
func ProcessEffectiveBalanceUpdates(c *types.Config, s *izar.BeaconState) error {
	hysteresisIncrement := c.EffectiveBalanceIncrement / types.Gwei(c.HysteresisQuotient)
	downwardThreshold := hysteresisIncrement * types.Gwei(c.HysteresisDownwardMultiplier)
	upwardThreshold := hysteresisIncrement * types.Gwei(c.HysteresisUpwardMultiplier)
	for i := range s.Validators {
		v := &s.Validators[i]
		balance := s.Balances[i]
		lower, err := checkedAdd(balance, downwardThreshold, "balance plus downward threshold")
		if err != nil {
			return err
		}
		upper, err := checkedAdd(v.EffectiveBalance, upwardThreshold, "effective balance plus upward threshold")
		if err != nil {
			return err
		}
		if lower < v.EffectiveBalance || upper < balance {
			v.EffectiveBalance = min(balance-balance%c.EffectiveBalanceIncrement, v.MaxEffectiveBalance)
		}
	}
	return nil
}

// getPendingPartialWithdrawals returns withdrawals with the pending partial withdrawals now due
// appended, and how many queue entries it took.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-get_pending_partial_withdrawals
func getPendingPartialWithdrawals(
	c *types.Config, s *izar.BeaconState, withdrawals []izar.Withdrawal,
) ([]izar.Withdrawal, uint64, error) {
	epoch := getCurrentEpoch(c, s)
	limit := min(uint64(len(withdrawals))+c.MaxPendingPartialsPerWithdrawalsSweep, c.MaxWithdrawalsPerPayload-1)
	var processed uint64
	for _, pending := range s.PendingPartialWithdrawals {
		if pending.WithdrawableEpoch > epoch || uint64(len(withdrawals)) >= limit {
			break
		}
		if uint64(pending.ValidatorIndex) >= uint64(len(s.Validators)) {
			return nil, 0, fmt.Errorf("pending partial withdrawal of unknown validator %d", pending.ValidatorIndex)
		}
		v := &s.Validators[pending.ValidatorIndex]
		balance := getBalanceAfterWithdrawals(s, pending.ValidatorIndex, withdrawals)
		if isEligibleForPartialWithdrawals(c, v, balance) {
			withdrawals = append(withdrawals, izar.Withdrawal{
				Index:          withdrawalIndex(s, withdrawals),
				ValidatorIndex: pending.ValidatorIndex,
				Address:        v.ExecutionAddress,
				Amount:         min(balance-c.MinActivationBalance, pending.Amount),
			})
		}
		processed++
	}
	return withdrawals, processed, nil
}

// getValidatorsSweepWithdrawals returns withdrawals with the validator sweep's appended. The count
// the spec also returns is unused after this last sweep.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-get_validators_sweep_withdrawals
func getValidatorsSweepWithdrawals(
	c *types.Config, s *izar.BeaconState, withdrawals []izar.Withdrawal,
) ([]izar.Withdrawal, error) {
	epoch := getCurrentEpoch(c, s)
	count := types.ValidatorIndex(len(s.Validators))
	validatorIndex := s.NextWithdrawalValidatorIndex
	for range min(uint64(count), c.MaxValidatorsPerWithdrawalsSweep) {
		if uint64(len(withdrawals)) >= c.MaxWithdrawalsPerPayload {
			break
		}
		if validatorIndex >= count {
			return nil, fmt.Errorf("next withdrawal validator %d out of range of %d", validatorIndex, count)
		}
		v := &s.Validators[validatorIndex]
		balance := getBalanceAfterWithdrawals(s, validatorIndex, withdrawals)
		var amount types.Gwei
		switch {
		case isFullyWithdrawableValidator(v, balance, epoch):
			amount = balance
		case isPartiallyWithdrawableValidator(v, balance):
			amount = balance - v.MaxEffectiveBalance
		}
		if amount > 0 {
			withdrawals = append(withdrawals, izar.Withdrawal{
				Index:          withdrawalIndex(s, withdrawals),
				ValidatorIndex: validatorIndex,
				Address:        v.ExecutionAddress,
				Amount:         amount,
			})
		}
		validatorIndex = (validatorIndex + 1) % count
	}
	return withdrawals, nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-is_valid_indexed_attestation
func verifyIndexedAttestation(c *types.Config, s *izar.BeaconState, attestation *izar.IndexedAttestation) error {
	indices := attestation.AttestingIndices
	if len(indices) == 0 {
		return errors.New("indexed attestation has no attester")
	}
	for i, index := range indices {
		if i > 0 && index <= indices[i-1] {
			return errors.New("attesting indices are not sorted and unique")
		}
	}
	if last := indices[len(indices)-1]; uint64(last) >= uint64(len(s.Validators)) {
		return fmt.Errorf("unknown attester %d", last)
	}
	if len(attestation.Signature) != len(indices) {
		return fmt.Errorf("%d signatures for %d attesters", len(attestation.Signature), len(indices))
	}
	root, err := c.SSZ().HashTreeRoot(&attestation.Data)
	if err != nil {
		return err
	}
	message := computeSigningRoot(root, getDomain(s, domainBeaconAttester, attestation.Data.Target.Epoch))
	for i, index := range indices {
		if err := xmss.Verify(s.Validators[index].Pubkey, message, attestation.Signature[i]); err != nil {
			return fmt.Errorf("attester %d: %w", index, err)
		}
	}
	return nil
}

// ProcessAttestation applies an attestation in a block whose parent is at parentSlot.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-process_attestation
func ProcessAttestation(c *types.Config, s *izar.BeaconState, attestation *izar.Attestation,
	parentSlot types.Slot) error {
	data := &attestation.Data
	currentEpoch := getCurrentEpoch(c, s)
	if data.Target.Epoch != getPreviousEpoch(c, s) && data.Target.Epoch != currentEpoch {
		return fmt.Errorf("attestation target epoch %d is not the previous or current epoch", data.Target.Epoch)
	}
	if data.Target.Epoch != computeEpochAtSlot(c, data.Slot) {
		return fmt.Errorf("attestation target epoch %d does not hold its slot %d", data.Target.Epoch, data.Slot)
	}
	// The target epoch is at most the current one, so data.Slot is too low to overflow.
	if uint64(data.Slot)+c.MinAttestationInclusionDelay > uint64(s.Slot) {
		return fmt.Errorf("attestation of slot %d included at slot %d, too early", data.Slot, s.Slot)
	}
	if data.Index >= 2 {
		return fmt.Errorf("attestation index %d, want 0 or 1", data.Index)
	}
	attesters, err := getAttestingIndices(c, s, attestation)
	if err != nil {
		return err
	}
	flags, err := getAttestationParticipationFlagIndices(c, s, data, uint64(s.Slot-data.Slot), parentSlot)
	if err != nil {
		return err
	}
	sameSlot, err := isAttestationSameSlot(c, s, data)
	if err != nil {
		return err
	}
	set, err := getAttestingSet(s, data.Target.Epoch)
	if err != nil {
		return err
	}
	if err := verifyIndexedAttestation(c, s, &izar.IndexedAttestation{
		AttestingIndices: attesters, Data: *data, Signature: attestation.Signature,
	}); err != nil {
		return err
	}

	participation := s.PreviousEpochParticipation
	paymentIndex := uint64(data.Slot) % c.SlotsPerEpoch
	if data.Target.Epoch == currentEpoch {
		participation = s.CurrentEpochParticipation
		paymentIndex += c.SlotsPerEpoch
	}
	payment := &s.BuilderPendingPayments[paymentIndex]
	perIncrement := getBaseRewardPerIncrement(c, s)
	var proposerRewardNumerator types.Gwei
	for _, index := range attesters {
		hadNoParticipation := participation[index] == 0
		newFlags := flags &^ participation[index]
		if newFlags == 0 {
			continue
		}
		participation[index] |= flags
		// This is the spec's get_attester_base_reward.
		baseReward := getBaseReward(c, s, index, perIncrement)
		if _, inOrbit := slices.BinarySearch(set.Orbit, index); inOrbit {
			if baseReward, err = scaleOrbitReward(set, baseReward); err != nil {
				return err
			}
		}
		for flagIndex, weight := range participationFlagWeights {
			if hasFlag(newFlags, flagIndex) {
				proposerRewardNumerator += baseReward * types.Gwei(weight)
			}
		}
		if hadNoParticipation && sameSlot && payment.Withdrawal.Amount > 0 {
			payment.Weight += s.Validators[index].EffectiveBalance
		}
	}

	const proposerRewardDenominator = (weightDenominator - proposerWeight) * weightDenominator / proposerWeight
	increaseBalance(s, getBeaconProposerIndex(c, s), proposerRewardNumerator/proposerRewardDenominator)
	return nil
}
