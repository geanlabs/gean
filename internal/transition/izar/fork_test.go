package izar

import (
	"os"
	"slices"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

func testConfig(t *testing.T) *types.Config {
	t.Helper()
	data, err := os.ReadFile("../../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := types.ParseConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

const eth = types.Gwei(1_000_000_000)

// hezeState returns a state at the start of epoch 8, of which epoch 6 is finalized. It has 16 validators with 32 ETH,
// of which all but the last registered keys.
func hezeState(c *types.Config) *heze.BeaconState {
	s := &heze.BeaconState{
		Slot: types.Slot(8 * c.SlotsPerEpoch), FinalizedCheckpoint: izar.Checkpoint{Epoch: 6},
		RandaoMixes: make([][32]byte, c.EpochsPerHistoricalVector), BuilderPendingPayments: make([]izar.BuilderPendingPayment, 2*c.SlotsPerEpoch),
	}
	for i := range uint64(c.MinSeedLookahead+2) * c.SlotsPerEpoch {
		s.PTCWindow = append(s.PTCWindow, make([]types.ValidatorIndex, 2*c.PTCSizeIzar))
		s.PTCWindow[i][0] = types.ValidatorIndex(i % 16)
	}
	for i := range types.ValidatorIndex(16) {
		v := heze.Validator{
			Pubkey: types.BLSPubkey{0x80, byte(i)}, EffectiveBalance: 32 * eth, ExitEpoch: types.FarFutureEpoch, WithdrawableEpoch: types.FarFutureEpoch,
		}
		v.WithdrawalCredentials[0], v.WithdrawalCredentials[31] = compoundingWithdrawalPrefix, byte(i)
		s.Validators, s.Balances = append(s.Validators, v), append(s.Balances, 32*eth)
		if i < 15 {
			s.ValidatorPQRegistrations = append(s.ValidatorPQRegistrations, heze.ValidatorPQRegistration{
				ValidatorIndex: i, TargetIndex: i, PQData: [80]byte{1, byte(i)}, Slot: types.Slot(6 * c.SlotsPerEpoch),
			})
		}
	}
	return s
}

func mustUpgrade(t *testing.T, c *types.Config, pre *heze.BeaconState) *izar.BeaconState {
	t.Helper()
	post, err := UpgradeToIzar(c, pre)
	if err != nil {
		t.Fatal(err)
	}
	return post
}

// A consolidation leaves what is to be withdrawn, and what the target has no room for.
func TestUpgradeConsolidates(t *testing.T) {
	c := testConfig(t)
	for _, tt := range []struct {
		name   string
		change func(*heze.BeaconState)
		// source and target are the balances after the upgrade.
		source, target types.Gwei
	}{
		{"all", func(*heze.BeaconState) {}, 0, 64 * eth},
		{"withdrawals are pending", func(s *heze.BeaconState) {
			s.PendingPartialWithdrawals = []izar.PendingPartialWithdrawal{{ValidatorIndex: 1, Amount: 3 * eth}, {ValidatorIndex: 2, Amount: 9 * eth}, {ValidatorIndex: 1, Amount: 2 * eth}}
		}, 5 * eth, 59 * eth},
		{"more are pending than there is", func(s *heze.BeaconState) {
			s.PendingPartialWithdrawals = []izar.PendingPartialWithdrawal{{ValidatorIndex: 1, Amount: 33 * eth}}
		}, 32 * eth, 32 * eth},
		{"the target is almost full", func(s *heze.BeaconState) { s.ValidatorPQRegistrations[2].SweepThreshold = 40 }, 24 * eth, 40 * eth},
		{"the source is not active yet", func(s *heze.BeaconState) { s.Validators[1].ActivationEpoch = 9 }, 32 * eth, 32 * eth},
		{"the source becomes active", func(s *heze.BeaconState) { s.Validators[1].ActivationEpoch = 8 }, 0, 64 * eth},
		{"the target's keys are not final", func(s *heze.BeaconState) { s.ValidatorPQRegistrations[2].Slot++ }, 32 * eth, 32 * eth},
	} {
		pre := hezeState(c)
		pre.PendingConsolidations = []izar.PendingConsolidation{{SourceIndex: 1, TargetIndex: 2}}
		tt.change(pre)
		post := mustUpgrade(t, c, pre)
		if post.Balances[1] != tt.source || post.Balances[2] != tt.target {
			t.Errorf("%s: balances %d and %d, want %d and %d", tt.name, post.Balances[1], post.Balances[2], tt.source, tt.target)
		}
		if len(post.PendingConsolidations) != 0 {
			t.Errorf("%s: %d consolidations are left", tt.name, len(post.PendingConsolidations))
		}
	}
}

func TestUpgradeSweepThreshold(t *testing.T) {
	c := testConfig(t)
	electra := c.MaxEffectiveBalanceElectra
	for _, tt := range []struct {
		threshold uint16
		prefix    byte
		effective types.Gwei
		want      types.Gwei
	}{
		{0, compoundingWithdrawalPrefix, 32 * eth, electra},
		{31, compoundingWithdrawalPrefix, 32 * eth, electra},
		{31, eth1WithdrawalPrefix, 32 * eth, 32 * eth},
		{32, compoundingWithdrawalPrefix, 32 * eth, 32 * eth},
		{100, eth1WithdrawalPrefix, 32 * eth, 100 * eth},
		{100, compoundingWithdrawalPrefix, 120 * eth, 120 * eth},
		{8192, compoundingWithdrawalPrefix, 32 * eth, 8192 * eth},
		{8193, compoundingWithdrawalPrefix, 32 * eth, electra},
	} {
		pre := hezeState(c)
		pre.ValidatorPQRegistrations[3].SweepThreshold = tt.threshold
		pre.Validators[3].WithdrawalCredentials[0], pre.Validators[3].EffectiveBalance, pre.Balances[3] = tt.prefix, tt.effective, tt.effective
		if got := mustUpgrade(t, c, pre).Validators[3]; got.MaxEffectiveBalance != tt.want {
			t.Errorf("threshold %d with prefix %d and %d Gwei: %d, want %d", tt.threshold, tt.prefix, tt.effective, got.MaxEffectiveBalance, tt.want)
		}
	}
}

// A validator without a key is exited, and its pending withdrawals are dropped.
func TestUpgradeWithoutKey(t *testing.T) {
	c := testConfig(t)
	pre := hezeState(c)
	kept := izar.PendingPartialWithdrawal{ValidatorIndex: 4, Amount: eth, WithdrawableEpoch: 9}
	pre.PendingPartialWithdrawals = []izar.PendingPartialWithdrawal{{ValidatorIndex: 15, Amount: eth}, kept}
	post := mustUpgrade(t, c, pre)
	if !slices.Equal(post.PendingPartialWithdrawals, []izar.PendingPartialWithdrawal{kept}) {
		t.Errorf("pending withdrawals %+v, want only that of validator 4", post.PendingPartialWithdrawals)
	}
	withdrawable := types.Epoch(8 + c.UnregisteredValidatorWithdrawabilityDelay)
	if v := post.Validators[15]; v.ExitEpoch != 8 || v.WithdrawableEpoch != withdrawable {
		t.Errorf("exits in epoch %d and is withdrawable in %d, want 8 and %d", v.ExitEpoch, v.WithdrawableEpoch, withdrawable)
	}
	if v := post.Validators[4]; v.ExitEpoch != types.FarFutureEpoch || v.Pubkey != (izar.XMSSPubkey{1, 4}) {
		t.Errorf("validator 4 has key %x and exits in epoch %d", v.Pubkey, v.ExitEpoch)
	}
	for _, epoch := range []types.Epoch{8, 9} {
		if set, err := GetAttestingSet(post, epoch); err != nil || slices.Contains(slices.Concat(set.Core, set.Orbit), 15) || len(set.Core) != 15 {
			t.Errorf("epoch %d: attesting set %+v, %v", epoch, set, err)
		}
	}
	if slices.Contains(post.ProposerLookahead, 15) {
		t.Errorf("proposers %v have validator 15", post.ProposerLookahead)
	}
}

// The key that a validator without one is given can also be registered, and does not count as a key.
func TestUpgradeRegisteredLegacyKey(t *testing.T) {
	c := testConfig(t)
	pre := hezeState(c)
	key := computeLegacyXMSSPubkey(pre.Validators[5].Pubkey)
	copy(pre.ValidatorPQRegistrations[5].PQData[:], key[:])
	if got := mustUpgrade(t, c, pre).Validators[5].ExitEpoch; got != 8 {
		t.Errorf("exits in epoch %d, want 8", got)
	}
}
