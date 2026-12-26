// Package heze is the Heze fork's state transition. Heze builds on every fork before it, so the link of each function is
// to the fork that last changed it.
package heze

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/geanlabs/gean/internal/state"
	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
)

const genesisEpoch types.Epoch = 0

const (
	blsWithdrawalPrefix         = 0x00
	eth1WithdrawalPrefix        = 0x01
	compoundingWithdrawalPrefix = 0x02
)

var (
	domainBeaconProposer       = [4]byte{0x00, 0x00, 0x00, 0x00}
	domainBeaconAttester       = [4]byte{0x01, 0x00, 0x00, 0x00}
	domainRandao               = [4]byte{0x02, 0x00, 0x00, 0x00}
	domainDeposit              = [4]byte{0x03, 0x00, 0x00, 0x00}
	domainVoluntaryExit        = [4]byte{0x04, 0x00, 0x00, 0x00}
	domainSyncCommittee        = [4]byte{0x07, 0x00, 0x00, 0x00}
	domainBLSToExecutionChange = [4]byte{0x0a, 0x00, 0x00, 0x00}
	domainBeaconBuilder        = [4]byte{0x0b, 0x00, 0x00, 0x00}
	domainPTCAttester          = [4]byte{0x0c, 0x00, 0x00, 0x00}
	domainBuilderDeposit       = [4]byte{0x0e, 0x00, 0x00, 0x00}
)

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#compute_epoch_at_slot
func computeEpochAtSlot(c *types.Config, slot types.Slot) types.Epoch {
	return types.Epoch(uint64(slot) / c.SlotsPerEpoch)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#compute_start_slot_at_epoch
func computeStartSlotAtEpoch(c *types.Config, epoch types.Epoch) types.Slot {
	return types.Slot(uint64(epoch) * c.SlotsPerEpoch)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#compute_activation_exit_epoch
func computeActivationExitEpoch(c *types.Config, epoch types.Epoch) types.Epoch {
	return epoch + 1 + types.Epoch(c.MaxSeedLookahead)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_current_epoch
func getCurrentEpoch(c *types.Config, s *heze.BeaconState) types.Epoch {
	return computeEpochAtSlot(c, s.Slot)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_previous_epoch
func getPreviousEpoch(c *types.Config, s *heze.BeaconState) types.Epoch {
	return max(getCurrentEpoch(c, s), 1) - 1
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_block_root
func getBlockRoot(c *types.Config, s *heze.BeaconState, epoch types.Epoch) (types.Root, error) {
	return getBlockRootAtSlot(c, s, computeStartSlotAtEpoch(c, epoch))
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_block_root_at_slot
func getBlockRootAtSlot(c *types.Config, s *heze.BeaconState, slot types.Slot) (types.Root, error) {
	if slot >= s.Slot || uint64(s.Slot) > uint64(slot)+c.SlotsPerHistoricalRoot {
		return types.Root{}, fmt.Errorf("no block root for slot %d at slot %d", slot, s.Slot)
	}
	return s.BlockRoots[uint64(slot)%c.SlotsPerHistoricalRoot], nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#is_active_validator
func isActiveValidator(v *heze.Validator, epoch types.Epoch) bool {
	return v.ActivationEpoch <= epoch && epoch < v.ExitEpoch
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_active_validator_indices
func getActiveValidatorIndices(s *heze.BeaconState, epoch types.Epoch) []types.ValidatorIndex {
	var mu sync.Mutex
	parts := map[int][]types.ValidatorIndex{}
	transition.InParts(len(s.Validators), func(start, end int) {
		part := make([]types.ValidatorIndex, 0, end-start)
		for i := start; i < end; i++ {
			if isActiveValidator(&s.Validators[i], epoch) {
				part = append(part, types.ValidatorIndex(i)) //nolint:gosec // It is an index.
			}
		}
		mu.Lock()
		defer mu.Unlock()
		parts[start] = part
	})
	if len(parts) == 1 {
		return parts[0]
	}
	indices := make([]types.ValidatorIndex, 0, len(s.Validators))
	for _, start := range slices.Sorted(maps.Keys(parts)) {
		indices = append(indices, parts[start]...)
	}
	return indices
}

// getTotalBalance is get_total_balance of the validators that in reports.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_total_balance
func getTotalBalance(c *types.Config, s *heze.BeaconState, in func(int) bool) (types.Gwei, error) {
	var mu sync.Mutex
	var total types.Gwei
	var failed error
	transition.InParts(len(s.Validators), func(start, end int) {
		var part types.Gwei
		var err error
		for i := start; i < end && err == nil; i++ {
			if in(i) {
				part, err = transition.CheckedAdd(part, s.Validators[i].EffectiveBalance, "total balance")
			}
		}
		mu.Lock()
		defer mu.Unlock()
		if err == nil {
			total, err = transition.CheckedAdd(total, part, "total balance")
		}
		failed = cmp.Or(failed, err)
	})
	return max(c.EffectiveBalanceIncrement, total), failed
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_total_active_balance
func getTotalActiveBalance(c *types.Config, s *heze.BeaconState) (types.Gwei, error) {
	epoch := getCurrentEpoch(c, s)
	return getTotalBalance(c, s, func(i int) bool { return isActiveValidator(&s.Validators[i], epoch) })
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#increase_balance
func increaseBalance(s *heze.BeaconState, index types.ValidatorIndex, delta types.Gwei) error {
	balance, err := transition.CheckedAdd(s.Balances[index], delta, "validator balance")
	if err == nil {
		s.Balances[index] = balance
	}
	return err
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#decrease_balance
func decreaseBalance(s *heze.BeaconState, index types.ValidatorIndex, delta types.Gwei) {
	s.Balances[index] -= min(delta, s.Balances[index])
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#new-get_max_effective_balance
func getMaxEffectiveBalance(c *types.Config, v *heze.Validator) types.Gwei {
	if v.WithdrawalCredentials[0] == compoundingWithdrawalPrefix {
		return c.MaxEffectiveBalanceElectra
	}
	return c.MinActivationBalance
}

// effectiveBalances returns the lookup that a balance-weighted selection makes.
func effectiveBalances(s *heze.BeaconState) func(types.ValidatorIndex) types.Gwei {
	return func(index types.ValidatorIndex) types.Gwei { return s.Validators[index].EffectiveBalance }
}

// Committees finds the committees of an epoch's slots.
type Committees struct {
	config   *types.Config
	shuffled []types.ValidatorIndex // the active validators; each committee is a part of it
	perSlot  uint64                 // get_committee_count_per_slot
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_committee_count_per_slot
func newCommittees(c *types.Config, active []types.ValidatorIndex, seed [32]byte) *Committees {
	count, shuffled := uint64(len(active)), slices.Clone(active)
	transition.NewShuffler(c, count, seed).Shuffle(shuffled)
	return &Committees{
		config: c, shuffled: shuffled,
		perSlot: max(1, min(c.MaxCommitteesPerSlot, count/c.SlotsPerEpoch/c.TargetCommitteeSize)),
	}
}

// CommitteeCache keeps the committees of the last epochs, as to shuffle or search all validators for each block takes too
// long. It is safe for concurrent use.
type CommitteeCache struct {
	mu     sync.Mutex
	recent []cachedCommittees // the latest used is last
	// places has where validators were found by their keys. Those of the sync committee are looked up in each block.
	places map[types.BLSPubkey]int
}

// maxPlaces is far more than the validators of two sync committees.
const maxPlaces = 1 << 14

// place returns where a validator was found, if it is there in this state too: states of other branches may have another
// at that index, or none.
func (cc *CommitteeCache) place(s *heze.BeaconState, pubkey types.BLSPubkey) (int, bool) {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	i, ok := cc.places[pubkey]
	return i, ok && i < len(s.Validators) && s.Validators[i].Pubkey == pubkey
}

func (cc *CommitteeCache) found(pubkey types.BLSPubkey, i int) {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	if cc.places == nil || len(cc.places) >= maxPlaces {
		cc.places = map[types.BLSPubkey]int{}
	}
	cc.places[pubkey] = i
}

type cachedCommittees struct {
	seed       [32]byte
	active     []types.ValidatorIndex
	committees *Committees
}

// cachedEpochs has room for the previous, the current and the next epoch, and for one of another branch.
const cachedEpochs = 4

// Get finds committees by what they are computed from, so states of different branches can share a cache: the seed alone
// does not do, as a proposer's two blocks may have the same reveal but different exits.
func (cc *CommitteeCache) Get(c *types.Config, s *heze.BeaconState, epoch types.Epoch) *Committees {
	active, seed := getActiveValidatorIndices(s, epoch), transition.GetSeed(c, s.RandaoMixes, epoch, domainBeaconAttester)
	cc.mu.Lock()
	defer cc.mu.Unlock()
	i := slices.IndexFunc(cc.recent, func(e cachedCommittees) bool { return e.seed == seed && slices.Equal(e.active, active) })
	var found cachedCommittees
	if i >= 0 {
		found = cc.recent[i]
		cc.recent = slices.Delete(cc.recent, i, i+1)
	} else {
		found = cachedCommittees{seed, active, newCommittees(c, active, seed)}
		if len(cc.recent) == cachedEpochs {
			cc.recent = slices.Delete(cc.recent, 0, 1)
		}
	}
	cc.recent = append(cc.recent, found)
	return found.committees
}

// get returns a committee, whose index has to be below perSlot.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_beacon_committee
func (cs *Committees) get(slot types.Slot, index uint64) []types.ValidatorIndex {
	slots, active := cs.config.SlotsPerEpoch, uint64(len(cs.shuffled))
	index += uint64(slot) % slots * cs.perSlot
	return cs.shuffled[active*index/(cs.perSlot*slots) : active*(index+1)/(cs.perSlot*slots)]
}

// computePTC takes the committees of the slot's epoch.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-compute_ptc
func computePTC(c *types.Config, s *heze.BeaconState, cs *Committees, slot types.Slot) ([]types.ValidatorIndex, error) {
	seed := transition.GetSeed(c, s.RandaoMixes, computeEpochAtSlot(c, slot), domainPTCAttester)
	var indices []types.ValidatorIndex
	for i := range cs.perSlot {
		indices = append(indices, cs.get(slot, i)...)
	}
	return transition.ComputeBalanceWeightedSelection(c, effectiveBalances(s), c.MaxEffectiveBalanceElectra, indices,
		sha256.Sum256(binary.LittleEndian.AppendUint64(seed[:], uint64(slot))), c.PTCSize, false)
}

// getBeaconProposerIndices leaves out slashed validators, but not in Fulu.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#modified-get_beacon_proposer_indices
func getBeaconProposerIndices(c *types.Config, s *heze.BeaconState, epoch types.Epoch) ([]types.ValidatorIndex, error) {
	slashed := beforeGloas(c, s)
	var indices []types.ValidatorIndex
	for i := range s.Validators {
		if v := &s.Validators[i]; isActiveValidator(v, epoch) && (!v.Slashed || slashed) {
			indices = append(indices, types.ValidatorIndex(i))
		}
	}
	return transition.ComputeProposerIndices(c, effectiveBalances(s), c.MaxEffectiveBalanceElectra, computeStartSlotAtEpoch(c, epoch),
		transition.GetSeed(c, s.RandaoMixes, epoch, domainBeaconProposer), indices)
}

// beforeGloas reports whether the state is of Fulu. These rules are Fulu's too, where the two forks differ in little.
func beforeGloas(c *types.Config, s *heze.BeaconState) bool {
	return c.ForkAt(getCurrentEpoch(c, s)) < types.Gloas
}

// balanceChurnLimit takes the total active balance, and what part of it may change in an epoch.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#new-get_balance_churn_limit
func balanceChurnLimit(c *types.Config, active types.Gwei, quotient uint64) types.Gwei {
	churn := max(c.MinPerEpochChurnLimitElectra, active/types.Gwei(quotient))
	return churn - churn%c.EffectiveBalanceIncrement
}

// getExitChurnLimit takes the total active balance. In Fulu it is get_activation_exit_churn_limit.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-get_exit_churn_limit
func getExitChurnLimit(c *types.Config, s *heze.BeaconState, active types.Gwei) types.Gwei {
	if beforeGloas(c, s) {
		return min(c.MaxPerEpochActivationExitChurnLimit, balanceChurnLimit(c, active, c.ChurnLimitQuotient))
	}
	return balanceChurnLimit(c, active, c.ChurnLimitQuotientGloas)
}

// getActivationChurnLimit takes the total active balance.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-get_activation_churn_limit
func getActivationChurnLimit(c *types.Config, s *heze.BeaconState, active types.Gwei) types.Gwei {
	churn := getExitChurnLimit(c, s, active)
	if beforeGloas(c, s) {
		return churn
	}
	return min(c.MaxPerEpochActivationChurnLimitGloas, churn)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#modified-compute_exit_epoch_and_update_churn
func computeExitEpochAndUpdateChurn(c *types.Config, s *heze.BeaconState, active, exitBalance types.Gwei) (types.Epoch, error) {
	earliest := max(s.EarliestExitEpoch, computeActivationExitEpoch(c, getCurrentEpoch(c, s)))
	perEpoch, toConsume := getExitChurnLimit(c, s, active), s.ExitBalanceToConsume
	// A later earliest exit epoch has none of its churn spent yet.
	if s.EarliestExitEpoch < earliest {
		toConsume = perEpoch
	}
	var err error
	s.ExitBalanceToConsume, s.EarliestExitEpoch, err = transition.ConsumeChurn(exitBalance, toConsume, perEpoch, earliest)
	return s.EarliestExitEpoch, err
}

// initiateValidatorExit takes the total active balance, which an exit does not change in its own epoch.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#modified-initiate_validator_exit
func initiateValidatorExit(c *types.Config, s *heze.BeaconState, active types.Gwei, index types.ValidatorIndex) error {
	v := &s.Validators[index]
	if v.ExitEpoch != types.FarFutureEpoch {
		return nil
	}
	exit, err := computeExitEpochAndUpdateChurn(c, s, active, v.EffectiveBalance)
	if err != nil {
		return err
	}
	withdrawable, err := transition.CheckedAdd(exit, types.Epoch(c.MinValidatorWithdrawabilityDelay), "withdrawable epoch")
	if err != nil {
		return err
	}
	v.ExitEpoch, v.WithdrawableEpoch = exit, withdrawable
	return nil
}

// ProcessSlots advances the state to slot, running epoch processing at each epoch's last slot.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#beacon-chain-state-transition-function
func ProcessSlots(c *types.Config, h *state.HezeHasher, cache *CommitteeCache, s *heze.BeaconState, slot types.Slot) error {
	if s.Slot >= slot {
		return fmt.Errorf("state at slot %d cannot advance to slot %d", s.Slot, slot)
	}
	for s.Slot < slot {
		root, err := h.Root(s)
		if err != nil {
			return err
		}
		if err := ProcessSlot(c, cache, s, root, ProcessPendingDeposits); err != nil {
			return err
		}
	}
	return nil
}

// ProcessSlot is one step of process_slots, with the epoch processing if it is an epoch's last. It takes the state's root,
// and how the fork processes pending deposits, as those are what differs in Gloas.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#modified-process_slot
func ProcessSlot(c *types.Config, cache *CommitteeCache, s *heze.BeaconState, root types.Root, pendingDeposits EpochStep) error {
	index := uint64(s.Slot) % c.SlotsPerHistoricalRoot
	s.StateRoots[index] = root
	if s.LatestBlockHeader.StateRoot == (types.Root{}) {
		s.LatestBlockHeader.StateRoot = root
	}
	var err error
	if s.BlockRoots[index], err = c.SSZ().HashTreeRoot(&s.LatestBlockHeader); err != nil {
		return err
	}
	if !beforeGloas(c, s) {
		transition.SetBit(s.ExecutionPayloadAvailability, (uint64(s.Slot)+1)%c.SlotsPerHistoricalRoot, false)
	}
	if (uint64(s.Slot)+1)%c.SlotsPerEpoch == 0 {
		if err := processEpoch(c, cache, s, pendingDeposits); err != nil {
			return err
		}
	}
	s.Slot++
	return nil
}
