package pq

import (
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/pq"
)

// The reference cases neither reach X_MAX_COMMITTEE_COUNT_PER_SLOT nor set X_COMMITTEE_COUNTS.
func TestGetCommitteeCountPerSlot(t *testing.T) {
	validators := func(n int) *pq.BeaconState {
		s := &pq.BeaconState{Validators: make([]pq.Validator, n)}
		for i := range s.Validators {
			s.Validators[i].ExitEpoch = types.FarFutureEpoch
		}
		return s
	}
	for _, tc := range []struct {
		name       string
		validators int
		counts     []uint64
		epoch      types.Epoch
		want       uint64
	}{
		{"too few validators for one committee", 10, nil, 0, 1},
		{"at the cap", 16 * 8 * 4, nil, 0, 3},
		{"the first stage", 10, []uint64{4, 2, 1}, 7, 4},
		{"the second stage", 10, []uint64{4, 2, 1}, 8, 2},
		{"the first stage again", 10, []uint64{4, 2, 1}, 24, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &types.Config{SlotsPerEpoch: 8, TargetCommitteeSize: 4, XMaxCommitteeCountPerSlot: 3,
				XCommitteeCounts: tc.counts}
			if got := getCommitteeCountPerSlot(c, validators(tc.validators), tc.epoch); got != tc.want {
				t.Errorf("got %d, want %d", got, tc.want)
			}
		})
	}
}

// An attestation waits MIN_ATTESTATION_INCLUSION_DELAY_PQ slots. The reference cases try only an
// inclusion delay of 0, not 1.
func TestProcessAttestationRefusesInclusionDelayOne(t *testing.T) {
	c := &types.Config{SlotsPerEpoch: 8, MinAttestationInclusionDelayPQ: 2}
	s := &pq.BeaconState{Slot: 3}
	attestation := &pq.Attestation{Data: pq.AttestationData{Slot: 2}}
	if err := ProcessAttestation(c, s, attestation, 0); err == nil || !strings.Contains(err.Error(), "too early") {
		t.Errorf("error %v, want one saying too early", err)
	}
}

// An attestation adds its attester's balance to the builder's payment weight only for a block in
// its own slot, and only on the attester's first flags of the epoch. Every reference case of the
// weight attests a block in its own slot with no flags set.
func TestProcessAttestationBuilderPaymentWeight(t *testing.T) {
	const balance = 32_000_000_000
	c := &types.Config{
		SlotsPerEpoch: 8, SlotsPerHistoricalRoot: 64, EpochsPerHistoricalVector: 64, MinSeedLookahead: 1,
		ShuffleRoundCount: 10, TargetCommitteeSize: 4, XMaxCommitteeCountPerSlot: 4,
		MinAttestationInclusionDelayPQ: 2, EffectiveBalanceIncrement: 1_000_000_000, BaseRewardFactor: 64,
	}
	for _, tc := range []struct {
		name          string
		emptySlot     bool // the attested slot has no block, so the attestation is not same-slot
		participation types.ParticipationFlags
		want          types.Gwei
	}{
		{"same slot, first flags", false, 0, balance},
		{"same slot, flags already set", false, 1 << TimelySourceFlagIndex, 0},
		{"an empty slot", true, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &pq.BeaconState{
				Slot:                         3,
				Validators:                   make([]pq.Validator, 4),
				Balances:                     make([]types.Gwei, 4),
				BlockRoots:                   make([]types.Root, 64),
				RandaoMixes:                  make([][32]byte, 64),
				ProposerLookahead:            make([]types.ValidatorIndex, 16),
				BuilderPendingPayments:       make([]pq.BuilderPendingPayment, 16),
				ExecutionPayloadAvailability: make([]byte, 8),
			}
			for i := range s.Validators {
				s.Validators[i] = pq.Validator{EffectiveBalance: balance, ExitEpoch: types.FarFutureEpoch}
			}
			s.BlockRoots[0] = types.Root{1}
			s.BlockRoots[1] = types.Root{2}
			if tc.emptySlot {
				s.BlockRoots[1] = s.BlockRoots[0]
			}
			attester := getBeaconCommittee(c, s, 1, 0)[0]
			s.CurrentEpochParticipation = make([]types.ParticipationFlags, 4)
			s.CurrentEpochParticipation[attester] = tc.participation
			payment := &s.BuilderPendingPayments[c.SlotsPerEpoch+1]
			payment.Withdrawal.Amount = 1
			attestation := &pq.Attestation{
				AggregationBits: []byte{0b11},
				Data: pq.AttestationData{Slot: 1, BeaconBlockRoot: s.BlockRoots[1],
					Target: pq.Checkpoint{Root: s.BlockRoots[0]}},
				CommitteeBits: []byte{1},
			}
			if err := ProcessAttestation(c, s, attestation, 0); err != nil {
				t.Fatal(err)
			}
			if payment.Weight != tc.want {
				t.Errorf("payment weight %d, want %d", payment.Weight, tc.want)
			}
		})
	}
}
