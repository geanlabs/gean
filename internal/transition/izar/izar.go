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
	"github.com/geanlabs/gean/internal/crypto/vrf"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// SignatureVerifier returns nil only for a valid signature. Importing a block takes xmss.Verify; a
// caller that knows the signatures to be valid, or is building a block still unsigned, takes one
// that skips the work. Signatures of deposits and VRF proofs decide the post state, so they are
// verified whatever the verifier.
type SignatureVerifier func(publicKey xmss.PublicKey, message xmss.Message, signature xmss.Signature) error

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
	var shuffle *shuffler
	if shuffleIndices {
		shuffle = newShuffler(c, total, seed)
	}
	var selected []types.ValidatorIndex
	for i := uint64(0); uint64(len(selected)) < size; i++ {
		offset := i % 16 * 2
		if offset == 0 {
			binary.LittleEndian.PutUint64(input[32:], i/16)
			randomBytes = sha256.Sum256(input[:])
		}
		next := i % total
		if shuffle != nil {
			next = shuffle.shuffledIndex(next)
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
	seed := getSeed(c, s, ComputeEpochAtSlot(c, slot), domainPTCAttester)
	copy(input[:32], seed[:])
	binary.LittleEndian.PutUint64(input[32:], uint64(slot))
	committees, err := GetBeaconCommittees(c, s, slot)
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
func GetAttestingSet(s *izar.BeaconState, epoch types.Epoch) (*izar.AttestingSet, error) {
	set := &s.AttestingSets[uint64(epoch)%uint64(len(s.AttestingSets))]
	if set.Epoch != epoch {
		return nil, fmt.Errorf("no attesting set for epoch %d", epoch)
	}
	return set, nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-get_active_validator_indices
func getActiveValidatorIndices(s *izar.BeaconState, epoch types.Epoch) ([]types.ValidatorIndex, error) {
	set, err := GetAttestingSet(s, epoch)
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
func getTotalActiveStake(c *types.Config, s *izar.BeaconState) (types.Gwei, error) {
	epoch := getCurrentEpoch(c, s)
	var total types.Gwei
	for i := range s.Validators {
		if isActiveValidator(&s.Validators[i], epoch) {
			var err error
			if total, err = checkedAdd(total, s.Validators[i].EffectiveBalance, "total active stake"); err != nil {
				return 0, err
			}
		}
	}
	return max(c.EffectiveBalanceIncrement, total), nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-get_base_reward_per_increment
func getBaseRewardPerIncrement(c *types.Config, s *izar.BeaconState) (types.Gwei, error) {
	total, err := getTotalActiveStake(c, s)
	if err != nil {
		return 0, err
	}
	return c.EffectiveBalanceIncrement * types.Gwei(c.BaseRewardFactor) / types.Gwei(integerSquareroot(uint64(total))), nil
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
	set, err := GetAttestingSet(s, previousEpoch)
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
	participatingBalance, err := getTotalBalance(c, s, participating)
	if err != nil {
		return nil, nil, err
	}
	activeBalance, err := getTotalBalance(c, s, slices.Concat(set.Core, set.Orbit))
	if err != nil {
		return nil, nil, err
	}
	participatingIncrements, activeIncrements := participatingBalance/c.EffectiveBalanceIncrement, activeBalance/c.EffectiveBalanceIncrement
	perIncrement, err := getBaseRewardPerIncrement(c, s)
	if err != nil {
		return nil, nil, err
	}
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
	set, err := GetAttestingSet(s, epoch)
	if err != nil {
		return 0, err
	}
	inCore := members(s, set.Core)
	return getTotalBalance(c, s, slices.DeleteFunc(participants, func(index types.ValidatorIndex) bool {
		return !inCore[index]
	}))
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-process_justification_and_finalization
func ProcessJustificationAndFinalization(c *types.Config, s *izar.BeaconState) error {
	// The genesis checkpoints hold a zero root; skipping the first two epochs keeps the update from
	// overwriting it.
	currentEpoch := getCurrentEpoch(c, s)
	if currentEpoch <= genesisEpoch+1 {
		return nil
	}
	set, err := GetAttestingSet(s, currentEpoch)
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
	total, err := getTotalBalance(c, s, set.Core)
	if err != nil {
		return err
	}
	return weighJustificationAndFinalization(c, s, total, previous, current)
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
	previous, err := GetAttestingSet(s, epoch-1)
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
	shuffle := newShuffler(c, total, seed)
	orbit := make([]types.ValidatorIndex, min(c.OrbitSize, total))
	for i := range orbit {
		orbit[i] = candidates[shuffle.shuffledIndex(uint64(i))]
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

const (
	blsWithdrawalPrefix         = 0x00
	eth1WithdrawalPrefix        = 0x01
	compoundingWithdrawalPrefix = 0x02
)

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
	finalizedSlot := ComputeStartSlotAtEpoch(c, s.FinalizedCheckpoint.Epoch)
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

// CheckIndexedAttestation makes is_valid_indexed_attestation's checks that need no signature.
// VerifyAttestationSignatures makes the rest.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-is_valid_indexed_attestation
func CheckIndexedAttestation(s *izar.BeaconState, attestation *izar.IndexedAttestation) error {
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
	return nil
}

// VerifyAttestationSignatures verifies the signatures of an attestation that
// CheckIndexedAttestation accepted.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-is_valid_indexed_attestation
func VerifyAttestationSignatures(c *types.Config, s *izar.BeaconState, attestation *izar.IndexedAttestation, verify SignatureVerifier) error {
	root, err := c.SSZ().HashTreeRoot(&attestation.Data)
	if err != nil {
		return err
	}
	message := computeSigningRoot(root, getDomain(s, domainBeaconAttester, attestation.Data.Target.Epoch))
	for i, index := range attestation.AttestingIndices {
		if err := verify(s.Validators[index].Pubkey, message, attestation.Signature[i]); err != nil {
			return fmt.Errorf("attester %d: %w", index, err)
		}
	}
	return nil
}

// ProcessAttestation applies an attestation in a block whose parent is at parentSlot.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-process_attestation
func ProcessAttestation(c *types.Config, s *izar.BeaconState, attestation *izar.Attestation,
	parentSlot types.Slot, verify SignatureVerifier) error {
	data := &attestation.Data
	currentEpoch := getCurrentEpoch(c, s)
	if data.Target.Epoch != getPreviousEpoch(c, s) && data.Target.Epoch != currentEpoch {
		return fmt.Errorf("attestation target epoch %d is not the previous or current epoch", data.Target.Epoch)
	}
	if data.Target.Epoch != ComputeEpochAtSlot(c, data.Slot) {
		return fmt.Errorf("attestation target epoch %d does not hold its slot %d", data.Target.Epoch, data.Slot)
	}
	// The target epoch is at most the current one, so data.Slot is too low to overflow.
	if uint64(data.Slot)+c.MinAttestationInclusionDelay > uint64(s.Slot) {
		return fmt.Errorf("attestation of slot %d included at slot %d, too early", data.Slot, s.Slot)
	}
	if data.Index >= 2 {
		return fmt.Errorf("attestation index %d, want 0 or 1", data.Index)
	}
	attesters, err := GetAttestingIndices(c, s, attestation)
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
	set, err := GetAttestingSet(s, data.Target.Epoch)
	if err != nil {
		return err
	}
	indexed := &izar.IndexedAttestation{AttestingIndices: attesters, Data: *data, Signature: attestation.Signature}
	if err := CheckIndexedAttestation(s, indexed); err != nil {
		return err
	}
	if err := VerifyAttestationSignatures(c, s, indexed, verify); err != nil {
		return err
	}

	participation := s.PreviousEpochParticipation
	paymentIndex := uint64(data.Slot) % c.SlotsPerEpoch
	if data.Target.Epoch == currentEpoch {
		participation = s.CurrentEpochParticipation
		paymentIndex += c.SlotsPerEpoch
	}
	payment := &s.BuilderPendingPayments[paymentIndex]
	perIncrement, err := getBaseRewardPerIncrement(c, s)
	if err != nil {
		return err
	}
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

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-verify_block_signature
func verifyBlockSignature(c *types.Config, s *izar.BeaconState, signed *izar.SignedBeaconBlock, verify SignatureVerifier) error {
	proposer := signed.Message.ProposerIndex
	if uint64(proposer) >= uint64(len(s.Validators)) {
		return fmt.Errorf("unknown proposer %d", proposer)
	}
	root, err := c.SSZ().HashTreeRoot(&signed.Message)
	if err != nil {
		return err
	}
	epoch := ComputeEpochAtSlot(c, signed.Message.Slot)
	message := computeSigningRoot(root, getDomain(s, domainBeaconProposer, epoch))
	if err := verify(s.Validators[proposer].Pubkey, message, signed.Signature); err != nil {
		return fmt.Errorf("block signature: %w", err)
	}
	return nil
}

// VerifyProposer checks a block's proposer and signature against its parent's post state. The
// transition checks both again, but only after running every slot between the two blocks, which this
// spares for a block that its proposer did not sign.
func VerifyProposer(c *types.Config, parent *izar.BeaconState, signed *izar.SignedBeaconBlock, verify SignatureVerifier) error {
	block := &signed.Message
	if want, ok := ProposerAt(c, parent, block.Slot); ok && block.ProposerIndex != want {
		return fmt.Errorf("block proposer %d, want %d", block.ProposerIndex, want)
	}
	return verifyBlockSignature(c, parent, signed, verify)
}

// ProposerAt returns the proposer of a slot in the state's epoch or the next, or false for another.
func ProposerAt(c *types.Config, s *izar.BeaconState, slot types.Slot) (types.ValidatorIndex, bool) {
	first := ComputeStartSlotAtEpoch(c, getCurrentEpoch(c, s))
	if slot < first || uint64(slot-first) >= uint64(len(s.ProposerLookahead)) {
		return 0, false
	}
	return s.ProposerLookahead[slot-first], true
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-process_epoch
func processEpoch(c *types.Config, s *izar.BeaconState) error {
	for _, step := range []func(*types.Config, *izar.BeaconState) error{
		ProcessJustificationAndFinalization,
		ProcessInactivityUpdates,
		ProcessRewardsAndPenalties,
		ProcessRegistryUpdates,
		ProcessSlashings,
		ProcessPendingDeposits,
		ProcessPendingConsolidations,
		ProcessBuilderPendingPayments,
		ProcessEffectiveBalanceUpdates,
		ProcessSlashingsReset,
		ProcessRandaoMixesReset,
		ProcessHistoricalSummariesUpdate,
		ProcessParticipationFlagUpdates,
		ProcessProposerLookahead,
		// After the effective balances it ranks by, and before the PTC window, which reads the
		// committees of the set it fixes.
		ProcessAttestingSetUpdate,
		ProcessPTCWindow,
	} {
		if err := step(c, s); err != nil {
			return err
		}
	}
	return nil
}

// ProcessBlock applies a block to a state already at its slot. An error leaves the state partly
// changed.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-process_block
func ProcessBlock(c *types.Config, s *izar.BeaconState, block *izar.BeaconBlock, verify SignatureVerifier) error {
	parentSlot := s.LatestBlockHeader.Slot
	if err := ProcessParentExecutionPayload(c, s, block); err != nil {
		return fmt.Errorf("parent execution payload: %w", err)
	}
	if err := ProcessBlockHeader(c, s, block); err != nil {
		return err
	}
	if err := ProcessWithdrawals(c, s); err != nil {
		return fmt.Errorf("withdrawals: %w", err)
	}
	if err := ProcessExecutionPayloadBid(c, s, &block.Body.SignedExecutionPayloadBid, verify); err != nil {
		return fmt.Errorf("execution payload bid: %w", err)
	}
	if err := ProcessRandao(c, s, &block.Body); err != nil {
		return err
	}
	return processOperations(c, s, &block.Body, parentSlot, verify)
}

var domainRandao = [4]byte{0x02, 0x00, 0x00, 0x00}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-process_randao
func ProcessRandao(c *types.Config, s *izar.BeaconState, body *izar.BeaconBlockBody) error {
	proposer := &s.Validators[getBeaconProposerIndex(c, s)]
	reveal := (*[33][40]byte)(&body.RandaoReveal)
	if err := vrf.Verify(proposer.VRFRoot, uint64(s.Slot), reveal); err != nil {
		return fmt.Errorf("randao reveal: %w", err)
	}
	epoch := getCurrentEpoch(c, s)
	mix := GetRandaoMix(c, s, epoch)
	s.RandaoMixes[uint64(epoch)%c.EpochsPerHistoricalVector] = sha256.Sum256(
		slices.Concat(mix[:], reveal[0][:], domainRandao[:]))
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-verify_execution_payload_bid_signature
func VerifyExecutionPayloadBidSignature(c *types.Config, s *izar.BeaconState, signed *izar.SignedExecutionPayloadBid, verify SignatureVerifier) error {
	root, err := c.SSZ().HashTreeRoot(&signed.Message)
	if err != nil {
		return err
	}
	message := computeSigningRoot(root, getDomain(s, domainBeaconBuilder, getCurrentEpoch(c, s)))
	return verify(s.Builders[signed.Message.BuilderIndex].Pubkey, message, signed.Signature)
}

// CheckBuilder checks that index is a builder whose bids for payloads count.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-process_execution_payload_bid
func CheckBuilder(s *izar.BeaconState, index types.BuilderIndex) error {
	if uint64(index) >= uint64(len(s.Builders)) {
		return fmt.Errorf("unknown builder %d", index)
	}
	if !isActiveBuilder(s, index) {
		return fmt.Errorf("builder %d is not active", index)
	}
	if version := s.Builders[index].Version; version != payloadBuilderVersion {
		return fmt.Errorf("builder %d has version %d, not a payload builder's", index, version)
	}
	return nil
}

// checkBuilderBid checks a bid that a builder, not the proposer, made.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-process_execution_payload_bid
func checkBuilderBid(c *types.Config, s *izar.BeaconState, signed *izar.SignedExecutionPayloadBid, verify SignatureVerifier) error {
	index := signed.Message.BuilderIndex
	if err := CheckBuilder(s, index); err != nil {
		return err
	}
	covered, err := CanBuilderCoverBid(c, s, index, signed.Message.Value)
	if err != nil {
		return err
	}
	if !covered {
		return fmt.Errorf("builder %d cannot cover its bid of %d", index, signed.Message.Value)
	}
	return VerifyExecutionPayloadBidSignature(c, s, signed, verify)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-process_execution_payload_bid
func ProcessExecutionPayloadBid(c *types.Config, s *izar.BeaconState, signed *izar.SignedExecutionPayloadBid, verify SignatureVerifier) error {
	bid := &signed.Message
	epoch := getCurrentEpoch(c, s)
	switch {
	case s.Slot == 0 || bid.Slot != s.Slot:
		return fmt.Errorf("bid for slot %d at slot %d", bid.Slot, s.Slot)
	case uint64(len(bid.BlobKZGCommitments)) > c.GetBlobParameters(epoch).MaxBlobsPerBlock:
		return fmt.Errorf("bid has %d blobs, over the limit", len(bid.BlobKZGCommitments))
	case bid.ParentBlockHash != s.LatestBlockHash:
		return fmt.Errorf("bid's parent block hash %x, want %x", bid.ParentBlockHash, s.LatestBlockHash)
	case bid.BlockHash == bid.ParentBlockHash:
		return errors.New("bid's block hash is its parent's")
	case bid.PrevRandao != GetRandaoMix(c, s, epoch):
		return errors.New("bid's prev_randao is not the epoch's mix")
	}
	parentRoot, err := getBlockRootAtSlot(c, s, s.Slot-1)
	if err != nil {
		return err
	}
	if bid.ParentBlockRoot != parentRoot {
		return fmt.Errorf("bid's parent block root %x, want %x", bid.ParentBlockRoot, parentRoot)
	}
	if bid.BuilderIndex != BuilderIndexSelfBuild {
		if err := checkBuilderBid(c, s, signed, verify); err != nil {
			return err
		}
	} else if bid.Value != 0 || signed.Signature != (izar.XMSSSignature{}) {
		return errors.New("self-built bid has a value or a signature")
	}

	if bid.Value > 0 {
		s.BuilderPendingPayments[c.SlotsPerEpoch+uint64(bid.Slot)%c.SlotsPerEpoch] = izar.BuilderPendingPayment{
			Withdrawal: izar.BuilderPendingWithdrawal{
				FeeRecipient: bid.FeeRecipient, Amount: bid.Value, BuilderIndex: bid.BuilderIndex,
			},
			ProposerIndex: getBeaconProposerIndex(c, s),
		}
	}
	s.LatestExecutionPayloadBid = *bid
	// The state outlives the block, so it takes its own copy of the one slice in the bid.
	s.LatestExecutionPayloadBid.BlobKZGCommitments = slices.Clone(bid.BlobKZGCommitments)
	return nil
}

// CheckSignatureCounts bounds what a block's signatures cost before any is verified.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#new-has_valid_signature_counts
func CheckSignatureCounts(c *types.Config, body *izar.BeaconBlockBody) error {
	slashings := 0
	for i := range body.AttesterSlashings {
		slashing := &body.AttesterSlashings[i]
		slashings += len(slashing.Attestation1.AttestingIndices) + len(slashing.Attestation2.AttestingIndices)
	}
	if uint64(slashings) > c.MaxAttesterSlashingSignaturesPerBlock {
		return fmt.Errorf("block has %d attester slashing signatures, the limit is %d",
			slashings, c.MaxAttesterSlashingSignaturesPerBlock)
	}
	total := slashings
	for i := range body.Attestations {
		total += bitlistCount(body.Attestations[i].AggregationBits)
	}
	if uint64(total) > c.MaxAttestationSignaturesPerBlock {
		return fmt.Errorf("block has %d attestation signatures, the limit is %d",
			total, c.MaxAttestationSignaturesPerBlock)
	}
	return nil
}

// checkOrbitSignatureCount bounds the orbit's signatures, so after missed slots the room goes to
// the core.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#new-get_orbit_attestation_signature_count
func checkOrbitSignatureCount(c *types.Config, s *izar.BeaconState, body *izar.BeaconBlockBody) error {
	count := uint64(0)
	for i := range body.Attestations {
		attestation := &body.Attestations[i]
		set, err := GetAttestingSet(s, attestation.Data.Target.Epoch)
		if err != nil {
			return err
		}
		attesters, err := GetAttestingIndices(c, s, attestation)
		if err != nil {
			return err
		}
		for _, index := range attesters {
			if _, inOrbit := slices.BinarySearch(set.Orbit, index); inOrbit {
				count++
			}
		}
	}
	if count > c.MaxOrbitAttestationSignaturesPerBlock {
		return fmt.Errorf("block has %d orbit signatures, the limit is %d",
			count, c.MaxOrbitAttestationSignaturesPerBlock)
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-process_operations
func processOperations(c *types.Config, s *izar.BeaconState, body *izar.BeaconBlockBody, parentSlot types.Slot, verify SignatureVerifier) error {
	if err := CheckSignatureCounts(c, body); err != nil {
		return err
	}
	for i := range body.ProposerSlashings {
		if err := ProcessProposerSlashing(c, s, &body.ProposerSlashings[i], verify); err != nil {
			return fmt.Errorf("proposer slashing %d: %w", i, err)
		}
	}
	for i := range body.AttesterSlashings {
		if err := ProcessAttesterSlashing(c, s, &body.AttesterSlashings[i], verify); err != nil {
			return fmt.Errorf("attester slashing %d: %w", i, err)
		}
	}
	// Attestations change neither the attesting sets nor the seeds, so counting the orbit's
	// signatures before processing them gives the spec's count, and costs no signature check.
	if err := checkOrbitSignatureCount(c, s, body); err != nil {
		return err
	}
	for i := range body.Attestations {
		if err := ProcessAttestation(c, s, &body.Attestations[i], parentSlot, verify); err != nil {
			return fmt.Errorf("attestation %d: %w", i, err)
		}
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-process_proposer_slashing
func ProcessProposerSlashing(c *types.Config, s *izar.BeaconState, slashing *izar.ProposerSlashing, verify SignatureVerifier) error {
	if err := CheckProposerSlashing(c, s, slashing); err != nil {
		return err
	}
	if err := VerifyProposerSlashingSignatures(c, s, slashing, verify); err != nil {
		return err
	}
	return slashValidator(c, s, slashing.SignedHeader1.Message.ProposerIndex)
}

// CheckProposerSlashing makes process_proposer_slashing's checks that need no signature.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-process_proposer_slashing
func CheckProposerSlashing(c *types.Config, s *izar.BeaconState, slashing *izar.ProposerSlashing) error {
	header1, header2 := &slashing.SignedHeader1.Message, &slashing.SignedHeader2.Message
	proposer := header1.ProposerIndex
	switch {
	case header1.Slot != header2.Slot:
		return errors.New("headers are for different slots")
	case proposer != header2.ProposerIndex:
		return errors.New("headers have different proposers")
	case *header1 == *header2:
		return errors.New("headers are the same")
	case uint64(proposer) >= uint64(len(s.Validators)):
		return fmt.Errorf("unknown proposer %d", proposer)
	case !isSlashableValidator(&s.Validators[proposer], getCurrentEpoch(c, s)):
		return fmt.Errorf("proposer %d is not slashable", proposer)
	}
	return nil
}

// VerifyProposerSlashingSignatures verifies the signatures of a slashing that CheckProposerSlashing
// accepted.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-process_proposer_slashing
func VerifyProposerSlashingSignatures(c *types.Config, s *izar.BeaconState, slashing *izar.ProposerSlashing,
	verify SignatureVerifier) error {
	header := &slashing.SignedHeader1.Message
	pubkey := s.Validators[header.ProposerIndex].Pubkey
	domain := getDomain(s, domainBeaconProposer, ComputeEpochAtSlot(c, header.Slot))
	for _, signed := range []*izar.SignedBeaconBlockHeader{&slashing.SignedHeader1, &slashing.SignedHeader2} {
		root, err := c.SSZ().HashTreeRoot(&signed.Message)
		if err != nil {
			return err
		}
		if err := verify(pubkey, computeSigningRoot(root, domain), signed.Signature); err != nil {
			return err
		}
	}
	return nil
}

// ProcessDepositRequest ignores a request that names a BLS public key.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-process_deposit_request
func ProcessDepositRequest(_ *types.Config, s *izar.BeaconState, request *izar.DepositRequest) error {
	if isLegacyPubkey(request.Pubkey) {
		return nil
	}
	s.PendingDeposits = append(s.PendingDeposits, izar.PendingDeposit{
		Pubkey:                request.Pubkey,
		WithdrawalCredentials: request.WithdrawalCredentials,
		Amount:                request.Amount,
		Signature:             request.Signature,
		Slot:                  s.Slot,
	})
	return nil
}

// findValidator returns the index of the validator an execution request names, or false if the
// request names a BLS public key or an unknown one.
func findValidator(s *izar.BeaconState, requestPubkey [48]byte) (types.ValidatorIndex, bool) {
	if isLegacyPubkey(requestPubkey) {
		return 0, false
	}
	pubkey := izar.XMSSPubkey(requestPubkey[8:])
	for i := range s.Validators {
		if s.Validators[i].Pubkey == pubkey {
			return types.ValidatorIndex(i), true
		}
	}
	return 0, false
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-process_builder_deposit_request
func ProcessBuilderDepositRequest(c *types.Config, s *izar.BeaconState, request *izar.BuilderDepositRequest) error {
	if request.WithdrawalCredentials[0] != builderWithdrawalPrefix {
		return nil
	}
	pubkey := computeDepositPubkey(request.Pubkey, request.WithdrawalCredentials)
	address := types.ExecutionAddress(request.WithdrawalCredentials[12:])
	index := slices.IndexFunc(s.Builders, func(b izar.Builder) bool { return b.Pubkey == pubkey })
	if index < 0 {
		builder := izar.Builder{
			Pubkey:            pubkey,
			Version:           payloadBuilderVersion,
			ExecutionAddress:  address,
			Balance:           request.Amount,
			DepositEpoch:      getCurrentEpoch(c, s),
			WithdrawableEpoch: types.FarFutureEpoch,
		}
		if isLegacyPubkey(request.Pubkey) {
			initiateBuilderExit(c, s, &builder)
		}
		if index = getIndexForNewBuilder(c, s); index < len(s.Builders) {
			s.Builders[index] = builder
		} else {
			s.Builders = append(s.Builders, builder)
		}
		return nil
	}

	builder := &s.Builders[index]
	// A legacy deposit tops up only a builder with its own address.
	if isLegacyPubkey(request.Pubkey) && builder.ExecutionAddress != address {
		return nil
	}
	// An exited builder already swept to zero is swept again later.
	if builder.WithdrawableEpoch != types.FarFutureEpoch && builder.Balance == 0 {
		initiateBuilderExit(c, s, builder)
	}
	balance, err := checkedAdd(builder.Balance, request.Amount, "builder balance")
	if err != nil {
		return err
	}
	builder.Balance = balance
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-process_builder_exit_request
func ProcessBuilderExitRequest(c *types.Config, s *izar.BeaconState, request *izar.BuilderExitRequest) error {
	if isLegacyPubkey(request.Pubkey) {
		return nil
	}
	pubkey := izar.XMSSPubkey(request.Pubkey[8:])
	for i := range s.Builders {
		builder := &s.Builders[i]
		if builder.Pubkey != pubkey {
			continue
		}
		index := types.BuilderIndex(i)
		if !isActiveBuilder(s, index) || builder.ExecutionAddress != request.SourceAddress {
			return nil
		}
		pending, err := getPendingBalanceToWithdrawForBuilder(s, index)
		if err != nil || pending != 0 {
			return err
		}
		initiateBuilderExit(c, s, builder)
		return nil
	}
	return nil
}

// NamesBuilder reports whether an exit request is one that the builder's owner can make.
func NamesBuilder(request *izar.BuilderExitRequest, builder *izar.Builder) bool {
	return !isLegacyPubkey(request.Pubkey) && izar.XMSSPubkey(request.Pubkey[8:]) == builder.Pubkey &&
		request.SourceAddress == builder.ExecutionAddress
}

// fullExitRequestAmount is FULL_EXIT_REQUEST_AMOUNT: a withdrawal request of it exits the validator.
const fullExitRequestAmount = 0

// canExit reports whether v is active, has not begun to exit and has been active long enough to.
func canExit(c *types.Config, v *izar.Validator, epoch types.Epoch) bool {
	return isActiveValidator(v, epoch) && v.ExitEpoch == types.FarFutureEpoch &&
		uint64(epoch-v.ActivationEpoch) >= c.ShardCommitteePeriod
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-process_withdrawal_request
func ProcessWithdrawalRequest(c *types.Config, s *izar.BeaconState, request *izar.WithdrawalRequest) error {
	isFullExit := request.Amount == fullExitRequestAmount
	// With the partial withdrawal queue full, only full exits are processed.
	if uint64(len(s.PendingPartialWithdrawals)) == c.PendingPartialWithdrawalsLimit && !isFullExit {
		return nil
	}
	index, ok := findValidator(s, request.ValidatorPubkey)
	if !ok {
		return nil
	}
	v := &s.Validators[index]
	if v.ExecutionAddress != request.SourceAddress || !canExit(c, v, getCurrentEpoch(c, s)) {
		return nil
	}
	pending, err := getPendingBalanceToWithdraw(s, index)
	if err != nil {
		return err
	}
	if isFullExit {
		if pending != 0 {
			return nil
		}
		return initiateValidatorExit(c, s, index)
	}
	kept, err := checkedAdd(c.MinActivationBalance, pending, "balance kept from withdrawal")
	if err != nil {
		return err
	}
	if v.EffectiveBalance < c.MinActivationBalance || s.Balances[index] <= kept {
		return nil
	}
	amount := min(s.Balances[index]-kept, request.Amount)
	exitEpoch, err := computeExitEpochAndUpdateChurn(c, s, amount)
	if err != nil {
		return err
	}
	withdrawableEpoch, err := checkedAdd(exitEpoch, types.Epoch(c.MinValidatorWithdrawabilityDelay), "withdrawable epoch")
	if err != nil {
		return err
	}
	s.PendingPartialWithdrawals = append(s.PendingPartialWithdrawals, izar.PendingPartialWithdrawal{
		ValidatorIndex: index, Amount: amount, WithdrawableEpoch: withdrawableEpoch,
	})
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-process_consolidation_request
func ProcessConsolidationRequest(c *types.Config, s *izar.BeaconState, request *izar.ConsolidationRequest) error {
	if request.SourcePubkey == request.TargetPubkey ||
		uint64(len(s.PendingConsolidations)) == c.PendingConsolidationsLimit {
		return nil
	}
	churn, err := getConsolidationChurnLimit(c, s)
	if err != nil {
		return err
	}
	if churn <= c.MinActivationBalance {
		return nil
	}
	sourceIndex, ok := findValidator(s, request.SourcePubkey)
	if !ok {
		return nil
	}
	targetIndex, ok := findValidator(s, request.TargetPubkey)
	if !ok {
		return nil
	}
	source, target := &s.Validators[sourceIndex], &s.Validators[targetIndex]
	if source.ExecutionAddress != request.SourceAddress {
		return nil
	}
	// The sweep would at once withdraw what goes above the target's maximum.
	consolidated, err := checkedAdd(s.Balances[sourceIndex], s.Balances[targetIndex], "consolidated balance")
	if err != nil {
		return err
	}
	limit, err := checkedAdd(target.MaxEffectiveBalance, c.EffectiveBalanceIncrement, "consolidation limit")
	if err != nil {
		return err
	}
	epoch := getCurrentEpoch(c, s)
	if consolidated > limit || !canExit(c, source, epoch) ||
		!isActiveValidator(target, epoch) || target.ExitEpoch != types.FarFutureEpoch {
		return nil
	}
	pending, err := getPendingBalanceToWithdraw(s, sourceIndex)
	if err != nil || pending > 0 {
		return err
	}
	return initiateValidatorConsolidation(c, s, sourceIndex, targetIndex)
}

// forEach applies process to each of a payload's requests of one kind.
func forEach[T any](c *types.Config, s *izar.BeaconState, requests []T,
	process func(*types.Config, *izar.BeaconState, *T) error) error {
	for i := range requests {
		if err := process(c, s, &requests[i]); err != nil {
			return fmt.Errorf("%T %d: %w", requests[i], i, err)
		}
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-apply_parent_execution_payload
func applyParentExecutionPayload(c *types.Config, s *izar.BeaconState, requests *izar.ExecutionRequests) error {
	bid := &s.LatestExecutionPayloadBid
	parentSlot := s.LatestBlockHeader.Slot
	// The builder is paid before the requests, so its exit request is refused while the payment is
	// pending.
	switch ComputeEpochAtSlot(c, parentSlot) {
	case getCurrentEpoch(c, s):
		settleBuilderPayment(s, c.SlotsPerEpoch+uint64(parentSlot)%c.SlotsPerEpoch)
	case getPreviousEpoch(c, s):
		settleBuilderPayment(s, uint64(parentSlot)%c.SlotsPerEpoch)
	default:
		// An older parent's payment has left the window, so it is paid from its bid.
		if bid.Value > 0 {
			s.BuilderPendingWithdrawals = append(s.BuilderPendingWithdrawals, izar.BuilderPendingWithdrawal{
				FeeRecipient: bid.FeeRecipient, Amount: bid.Value, BuilderIndex: bid.BuilderIndex,
			})
		}
	}
	if err := forEach(c, s, requests.Deposits, ProcessDepositRequest); err != nil {
		return err
	}
	if err := forEach(c, s, requests.Withdrawals, ProcessWithdrawalRequest); err != nil {
		return err
	}
	if err := forEach(c, s, requests.Consolidations, ProcessConsolidationRequest); err != nil {
		return err
	}
	if err := forEach(c, s, requests.BuilderDeposits, ProcessBuilderDepositRequest); err != nil {
		return err
	}
	if err := forEach(c, s, requests.BuilderExits, ProcessBuilderExitRequest); err != nil {
		return err
	}
	setBit(s.ExecutionPayloadAvailability, uint64(parentSlot)%c.SlotsPerHistoricalRoot, true)
	s.LatestBlockHash = bid.BlockHash
	return nil
}

// ProcessParentExecutionPayload applies the parent's payload if block builds on it, and otherwise
// checks that block carries no requests.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-process_parent_execution_payload
func ProcessParentExecutionPayload(c *types.Config, s *izar.BeaconState, block *izar.BeaconBlock) error {
	requests := &block.Body.ParentExecutionRequests
	root, err := c.SSZ().HashTreeRoot(requests)
	if err != nil {
		return err
	}
	if block.Body.SignedExecutionPayloadBid.Message.ParentBlockHash != s.LatestExecutionPayloadBid.BlockHash {
		empty, err := c.SSZ().HashTreeRoot(&izar.ExecutionRequests{})
		if err != nil {
			return err
		}
		if root != empty {
			return errors.New("block carries requests of a payload it does not build on")
		}
		return nil
	}
	if want := s.LatestExecutionPayloadBid.ExecutionRequestsRoot; root != want {
		return fmt.Errorf("execution requests root %x, want %x", root, want)
	}
	return applyParentExecutionPayload(c, s, requests)
}

// PTC returns the payload timeliness committee of a slot in the epoch of the state, the one before or
// the next, or false for another slot. The selection draws with replacement, so a validator may be in it
// more than once.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-get_ptc
func PTC(c *types.Config, s *izar.BeaconState, slot types.Slot) ([]types.ValidatorIndex, bool) {
	epoch, current := ComputeEpochAtSlot(c, slot), getCurrentEpoch(c, s)
	if epoch+1 < current || epoch > current+1 {
		return nil, false
	}
	return s.PTCWindow[uint64(epoch+1-current)*c.SlotsPerEpoch+uint64(slot)%c.SlotsPerEpoch], true
}

// PTCSeats returns the seats a validator holds in the payload timeliness committee of the state's
// own slot.
func PTCSeats(c *types.Config, s *izar.BeaconState, index types.ValidatorIndex) []int {
	var seats []int
	committee, _ := PTC(c, s, s.Slot)
	for seat, member := range committee {
		if member == index {
			seats = append(seats, seat)
		}
	}
	return seats
}

// VerifyPayloadAttestationMessage verifies the signature of a payload vote on the state's own block.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-on_payload_attestation_message
func VerifyPayloadAttestationMessage(c *types.Config, s *izar.BeaconState, message *izar.PayloadAttestationMessage,
	verify SignatureVerifier) error {
	if uint64(message.ValidatorIndex) >= uint64(len(s.Validators)) {
		return fmt.Errorf("unknown validator %d", message.ValidatorIndex)
	}
	root, err := c.SSZ().HashTreeRoot(&message.Data)
	if err != nil {
		return err
	}
	domain := getDomain(s, domainPTCAttester, ComputeEpochAtSlot(c, message.Data.Slot))
	return verify(s.Validators[message.ValidatorIndex].Pubkey, computeSigningRoot(root, domain), message.Signature)
}

// VerifyExecutionPayloadEnvelope checks an envelope against the post state of its block, and leaves
// the payload itself to the execution engine. The caller finds the state by the envelope's block
// root, so this does not hash the state to compare the two.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/fork-choice.md#new-verify_execution_payload_envelope
func VerifyExecutionPayloadEnvelope(c *types.Config, s *izar.BeaconState, signed *izar.SignedExecutionPayloadEnvelope,
	verify SignatureVerifier) error {
	if err := CheckExecutionPayloadEnvelope(c, s, &signed.Message); err != nil {
		return err
	}
	return VerifyExecutionPayloadEnvelopeSignature(c, s, signed, verify)
}

// CheckExecutionPayloadEnvelope makes the checks of VerifyExecutionPayloadEnvelope that need no
// signature.
func CheckExecutionPayloadEnvelope(c *types.Config, s *izar.BeaconState, envelope *izar.ExecutionPayloadEnvelope) error {
	payload := &envelope.Payload
	if err := checkEnvelopeMatchesBlock(c, envelope, s.Slot, s.LatestBlockHeader.ParentRoot, s.LatestBlockHash,
		&s.LatestExecutionPayloadBid); err != nil {
		return err
	}
	switch {
	case payload.Timestamp != s.GenesisTime+uint64(s.Slot)*c.SlotDurationMs/1000:
		return fmt.Errorf("payload timestamp %d is not its slot's", payload.Timestamp)
	case !slices.Equal(payload.Withdrawals, s.PayloadExpectedWithdrawals):
		return errors.New("payload's withdrawals are not the expected ones")
	}
	return nil
}

// checkEnvelopeMatchesBlock checks an envelope against what its block commits to. The caller finds the
// block by the envelope's root.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/fork-choice.md#new-execution_payload_envelope_matches_block
func checkEnvelopeMatchesBlock(c *types.Config, envelope *izar.ExecutionPayloadEnvelope, slot types.Slot,
	parentRoot types.Root, parentHash types.Hash32, bid *izar.ExecutionPayloadBid) error {
	payload := &envelope.Payload
	requestsRoot, err := c.SSZ().HashTreeRoot(&envelope.ExecutionRequests)
	if err != nil {
		return err
	}
	switch {
	case envelope.BuilderIndex != bid.BuilderIndex:
		return fmt.Errorf("envelope of builder %d, want %d", envelope.BuilderIndex, bid.BuilderIndex)
	case payload.GasLimit != bid.GasLimit:
		return fmt.Errorf("payload gas limit %d, want %d", payload.GasLimit, bid.GasLimit)
	case payload.SlotNumber != uint64(slot):
		return fmt.Errorf("payload slot %d, want %d", payload.SlotNumber, slot)
	case envelope.ParentBeaconBlockRoot != parentRoot:
		return errors.New("envelope's parent beacon block root is not the block's")
	case payload.PrevRandao != bid.PrevRandao:
		return errors.New("payload's prev_randao is not the bid's")
	case payload.BlockHash != bid.BlockHash:
		return fmt.Errorf("payload block hash %x, want %x", payload.BlockHash, bid.BlockHash)
	case payload.ParentHash != parentHash:
		return fmt.Errorf("payload parent hash %x, want %x", payload.ParentHash, parentHash)
	case requestsRoot != bid.ExecutionRequestsRoot:
		return errors.New("envelope's execution requests are not the ones the bid commits to")
	}
	return nil
}

// CheckBackfilledEnvelope checks the envelope of a block from before the node's first state, except for
// the payload's hash.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/p2p-interface.md#executionpayloadenvelopesbyrange-v1
func CheckBackfilledEnvelope(c *types.Config, block *izar.BeaconBlock, envelope *izar.ExecutionPayloadEnvelope) error {
	bid := &block.Body.SignedExecutionPayloadBid.Message
	return checkEnvelopeMatchesBlock(c, envelope, block.Slot, block.ParentRoot, bid.ParentBlockHash, bid)
}

// VerifyBackfilledEnvelopeSignature verifies the signature of such an envelope if a later state has the
// key of its signer. An index of a builder may have gone to another since.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/p2p-interface.md#executionpayloadenvelopesbyrange-v1
func VerifyBackfilledEnvelopeSignature(c *types.Config, s *izar.BeaconState, block *izar.BeaconBlock,
	signed *izar.SignedExecutionPayloadEnvelope, verify SignatureVerifier) error {
	epoch := ComputeEpochAtSlot(c, block.Slot)
	var pubkey izar.XMSSPubkey
	switch index := signed.Message.BuilderIndex; {
	case index == BuilderIndexSelfBuild:
		if uint64(block.ProposerIndex) >= uint64(len(s.Validators)) {
			return fmt.Errorf("unknown proposer %d", block.ProposerIndex)
		}
		pubkey = s.Validators[block.ProposerIndex].Pubkey
	case uint64(index) < uint64(len(s.Builders)) && s.Builders[index].DepositEpoch < epoch:
		pubkey = s.Builders[index].Pubkey
	default:
		return nil
	}
	root, err := c.SSZ().HashTreeRoot(&signed.Message)
	if err != nil {
		return err
	}
	domain := computeDomain(domainBeaconBuilder, c.ComputeForkVersion(epoch), s.GenesisValidatorsRoot)
	return verify(pubkey, computeSigningRoot(root, domain), signed.Signature)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-verify_execution_payload_envelope_signature
func VerifyExecutionPayloadEnvelopeSignature(c *types.Config, s *izar.BeaconState,
	signed *izar.SignedExecutionPayloadEnvelope, verify SignatureVerifier) error {
	var pubkey izar.XMSSPubkey
	switch index := signed.Message.BuilderIndex; {
	case index == BuilderIndexSelfBuild:
		pubkey = s.Validators[s.LatestBlockHeader.ProposerIndex].Pubkey
	case uint64(index) < uint64(len(s.Builders)):
		pubkey = s.Builders[index].Pubkey
	default:
		return fmt.Errorf("unknown builder %d", index)
	}
	root, err := c.SSZ().HashTreeRoot(&signed.Message)
	if err != nil {
		return err
	}
	message := computeSigningRoot(root, getDomain(s, domainBeaconBuilder, getCurrentEpoch(c, s)))
	return verify(pubkey, message, signed.Signature)
}
