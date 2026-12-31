package heze

import (
	"bytes"
	"fmt"
	"os"
	"slices"
	"testing"

	blst "github.com/supranational/blst/bindings/go"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

const eth = types.Gwei(1_000_000_000)

func testConfig(t *testing.T) *types.Config { return testConfigWith(t, 0) }

// testConfigWith returns a config whose Heze and Izar start in an epoch.
func testConfigWith(t *testing.T, at types.Epoch) *types.Config {
	t.Helper()
	data, err := os.ReadFile("../../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// The rules are those of the fork that the config has at an epoch.
	for _, fork := range []string{"HEZE", "IZAR"} {
		data = bytes.Replace(data, []byte(fork+"_FORK_EPOCH: 18446744073709551615"), fmt.Appendf(nil, "%s_FORK_EPOCH: %d", fork, at), 1)
	}
	c, err := types.ParseConfig(bytes.ReplaceAll(data, []byte("_FORK_EPOCH: 18446744073709551615"), []byte("_FORK_EPOCH: 0")))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// testState returns a state at the last slot of epoch, with count active validators of 32 ETH.
func testState(c *types.Config, epoch types.Epoch, count int) *heze.BeaconState {
	s := &heze.BeaconState{
		Slot: computeStartSlotAtEpoch(c, epoch+1) - 1, BlockRoots: make([]types.Root, c.SlotsPerHistoricalRoot),
		RandaoMixes: make([][32]byte, c.EpochsPerHistoricalVector), InactivityScores: make([]uint64, count),
		PreviousEpochParticipation: make([]types.ParticipationFlags, count), CurrentEpochParticipation: make([]types.ParticipationFlags, count),
	}
	for i := range s.BlockRoots {
		s.BlockRoots[i][0] = byte(i + 1)
	}
	for i := range count {
		secret := blst.KeyGen(append(make([]byte, 30), byte(i>>8), byte(i)))
		s.Validators = append(s.Validators, heze.Validator{
			Pubkey: types.BLSPubkey(new(blst.P1Affine).From(secret).Compress()), EffectiveBalance: 32 * eth,
			ExitEpoch: types.FarFutureEpoch, WithdrawableEpoch: types.FarFutureEpoch,
		})
		s.Balances = append(s.Balances, 32*eth)
	}
	return s
}

// vote sets the target flag of the first count validators in the current epoch.
func vote(s *heze.BeaconState, count int) {
	for i := range count {
		s.CurrentEpochParticipation[i] = 1 << TimelyTargetFlagIndex
	}
}

func TestJustification(t *testing.T) {
	c := testConfig(t)
	for _, tt := range []struct {
		name  string
		epoch types.Epoch
		votes int
		want  types.Epoch
	}{
		{"two thirds", 2, 8, 2},
		{"less", 2, 7, 0},
		{"all, but in the last epoch that does not justify", 1, 12, 0},
	} {
		s := testState(c, tt.epoch, 12)
		vote(s, tt.votes)
		if err := ProcessJustificationAndFinalization(c, s); err != nil {
			t.Fatal(err)
		}
		if got := s.CurrentJustifiedCheckpoint.Epoch; got != tt.want {
			t.Errorf("%s: epoch %d is justified, want %d", tt.name, got, tt.want)
		}
	}
}

// A slashed validator that has exited is penalized until the epoch before it is withdrawable.
func TestSlashedValidatorIsEligible(t *testing.T) {
	for withdrawable, want := range map[types.Epoch]bool{5: false, 6: false, 7: true} {
		v := heze.Validator{Slashed: true, ExitEpoch: 1, WithdrawableEpoch: withdrawable}
		if got := isEligible(&v, 5); got != want {
			t.Errorf("withdrawable in epoch %d: %v, want %v", withdrawable, got, want)
		}
	}
}

// The deposit of an exited validator waits until the epoch after the one in which it is withdrawable.
func TestPendingDepositOfExitedValidator(t *testing.T) {
	c := testConfig(t)
	for _, tt := range []struct {
		withdrawable types.Epoch
		applied      bool
	}{{4, true}, {5, false}, {6, false}} {
		s := testState(c, 4, 4)
		s.Validators[1].ExitEpoch, s.Validators[1].WithdrawableEpoch = 3, tt.withdrawable
		s.PendingDeposits = []izar.PendingDeposit{{Pubkey: s.Validators[1].Pubkey, Amount: eth}}
		if err := ProcessPendingDeposits(c, s); err != nil {
			t.Fatal(err)
		}
		if applied := s.Balances[1] == 33*eth; applied != tt.applied || len(s.PendingDeposits) == 0 != tt.applied {
			t.Errorf("withdrawable in epoch %d: balance %d with %d pending", tt.withdrawable, s.Balances[1], len(s.PendingDeposits))
		}
	}
}

// Without a valid signature, anyone could make a validator with another's key and their own withdrawal address.
func TestPendingDepositNeedsSignature(t *testing.T) {
	c := testConfig(t)
	secret := blst.KeyGen(slices.Repeat([]byte{7}, 32))
	deposit := izar.PendingDeposit{Pubkey: [48]byte(new(blst.P1Affine).From(secret).Compress()), WithdrawalCredentials: [32]byte{compoundingWithdrawalPrefix}, Amount: 32 * eth}
	sign := func(d izar.PendingDeposit) izar.PendingDeposit {
		root, err := depositSigningRoot(c, domainDeposit, &heze.DepositMessage{Pubkey: d.Pubkey, WithdrawalCredentials: d.WithdrawalCredentials, Amount: d.Amount})
		if err != nil {
			t.Fatal(err)
		}
		tag := []byte("BLS_SIG_BLS12381G2_XMD:SHA-256_SSWU_RO_POP_")
		d.Signature = [96]byte(new(blst.P2Affine).Sign(secret, root[:], tag).Compress())
		return d
	}
	changed := sign(deposit)
	changed.WithdrawalCredentials[31] = 1
	for _, tt := range []struct {
		name    string
		deposit izar.PendingDeposit
		want    int
	}{{"signed", sign(deposit), 5}, {"not signed", deposit, 4}, {"changed after it was signed", changed, 4}} {
		s := testState(c, 4, 4)
		s.PendingDeposits = []izar.PendingDeposit{tt.deposit}
		if err := ProcessPendingDeposits(c, s); err != nil {
			t.Fatal(err)
		}
		if len(s.Validators) != tt.want || len(s.PendingDeposits) != 0 {
			t.Errorf("%s: %d validators and %d deposits, want %d and none", tt.name, len(s.Validators), len(s.PendingDeposits), tt.want)
		}
	}
}

// Only a deposit from before Heze makes a validator that withdraws with a BLS key, also if it is applied later.
func TestPendingDepositWithBLSCredentials(t *testing.T) {
	c := testConfigWith(t, 2)
	secret := blst.KeyGen(slices.Repeat([]byte{7}, 32))
	message := heze.DepositMessage{Pubkey: [48]byte(new(blst.P1Affine).From(secret).Compress()), Amount: 32 * eth}
	root, err := depositSigningRoot(c, domainDeposit, &message)
	if err != nil {
		t.Fatal(err)
	}
	tag := []byte("BLS_SIG_BLS12381G2_XMD:SHA-256_SSWU_RO_POP_")
	deposit := izar.PendingDeposit{
		Pubkey: message.Pubkey, Amount: message.Amount, Signature: [96]byte(new(blst.P2Affine).Sign(secret, root[:], tag).Compress()),
	}
	fork := computeStartSlotAtEpoch(c, 2)
	for _, tt := range []struct {
		slot types.Slot
		want int
	}{{fork - 1, 5}, {fork, 4}} {
		s := testState(c, 4, 4)
		s.FinalizedCheckpoint.Epoch = 3
		deposit.Slot = tt.slot
		s.PendingDeposits = []izar.PendingDeposit{deposit}
		if err := ProcessPendingDeposits(c, s); err != nil {
			t.Fatal(err)
		}
		if len(s.Validators) != tt.want {
			t.Errorf("deposit of slot %d: %d validators, want %d", tt.slot, len(s.Validators), tt.want)
		}
	}
}

// The next sync committee is drawn from those that are active in the next epoch.
func TestNextSyncCommitteeIsActive(t *testing.T) {
	c := testConfig(t)
	s := testState(c, types.Epoch(c.EpochsPerSyncCommitteePeriod-1), 8)
	next := getCurrentEpoch(c, s) + 1
	leaving, joining := &s.Validators[0], &s.Validators[1]
	leaving.ExitEpoch, joining.ActivationEpoch = next, next
	if err := ProcessSyncCommitteeUpdates(c, s); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(s.NextSyncCommittee.Pubkeys, leaving.Pubkey) || !slices.Contains(s.NextSyncCommittee.Pubkeys, joining.Pubkey) {
		t.Error("the committee has a validator that left, or not the one that joined")
	}
}

func TestExitChurnLimitIsWholeIncrements(t *testing.T) {
	c := testConfig(t)
	active := types.Gwei(c.ChurnLimitQuotientGloas) * (1000*eth + eth/2)
	if got := getExitChurnLimit(c, &heze.BeaconState{}, active); got != 1000*eth {
		t.Errorf("churn %d, want %d", got, 1000*eth)
	}
}

func TestCommitteeCount(t *testing.T) {
	c := testConfig(t)
	enough := int(c.MaxCommitteesPerSlot * c.SlotsPerEpoch * c.TargetCommitteeSize)
	for count, want := range map[int]uint64{1: 1, enough - 1: c.MaxCommitteesPerSlot - 1, enough: c.MaxCommitteesPerSlot, 2 * enough: c.MaxCommitteesPerSlot} {
		s := &heze.BeaconState{RandaoMixes: make([][32]byte, c.EpochsPerHistoricalVector), Validators: make([]heze.Validator, count)}
		for i := range s.Validators {
			s.Validators[i].ExitEpoch = types.FarFutureEpoch
		}
		if got := new(CommitteeCache).Get(c, s, 1).perSlot; got != want {
			t.Errorf("%d validators: %d committees, want %d", count, got, want)
		}
	}
}
