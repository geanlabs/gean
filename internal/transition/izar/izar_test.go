package izar

import (
	"os"
	"testing"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// An attestation adds its attester's balance to the builder's payment weight only for a block in
// its own slot, and only on the attester's first flags of the epoch. Every reference case of the
// weight attests a block in its own slot with no flags set.
func TestProcessAttestationBuilderPaymentWeight(t *testing.T) {
	const balance = 32_000_000_000
	data, err := os.ReadFile("../../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := types.ParseConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	key, err := xmss.SecretKeyFromSeed([32]byte{1}, 0, 3)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(key.Close)
	pubkey, err := key.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	for leaf, tc := range []struct {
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
			// One validator for each slot of the epoch.
			s := &izar.BeaconState{
				Slot:                         2,
				Validators:                   make([]izar.Validator, 8),
				Balances:                     make([]types.Gwei, 8),
				BlockRoots:                   make([]types.Root, 64),
				RandaoMixes:                  make([][32]byte, 64),
				ProposerLookahead:            make([]types.ValidatorIndex, 16),
				BuilderPendingPayments:       make([]izar.BuilderPendingPayment, 16),
				ExecutionPayloadAvailability: make([]byte, 8),
				CurrentEpochParticipation:    make([]types.ParticipationFlags, 8),
				AttestingSets: []izar.AttestingSet{
					{Core: []types.ValidatorIndex{0, 1, 2, 3, 4, 5, 6, 7}}, {Epoch: 1}, {Epoch: 2},
				},
			}
			for i := range s.Validators {
				s.Validators[i] = izar.Validator{
					Pubkey: pubkey, EffectiveBalance: balance, ExitEpoch: types.FarFutureEpoch,
				}
			}
			s.BlockRoots[0] = types.Root{1}
			s.BlockRoots[1] = types.Root{2}
			if tc.emptySlot {
				s.BlockRoots[1] = s.BlockRoots[0]
			}
			committees, err := GetBeaconCommittees(c, s, 1)
			if err != nil {
				t.Fatal(err)
			}
			s.CurrentEpochParticipation[committees[0][0]] = tc.participation
			payment := &s.BuilderPendingPayments[c.SlotsPerEpoch+1]
			payment.Withdrawal.Amount = 1
			attestation := &izar.Attestation{
				AggregationBits: []byte{0b11},
				Data: izar.AttestationData{Slot: 1, BeaconBlockRoot: s.BlockRoots[1],
					Target: izar.Checkpoint{Root: s.BlockRoots[0]}},
				CommitteeBits: []byte{1},
			}
			root, err := c.SSZ().HashTreeRoot(&attestation.Data)
			if err != nil {
				t.Fatal(err)
			}
			signature, err := key.Sign(uint32(leaf), computeSigningRoot(root, getDomain(s, domainBeaconAttester, 0)))
			if err != nil {
				t.Fatal(err)
			}
			attestation.Signature = []izar.XMSSSignature{signature}
			if err := ProcessAttestation(c, s, attestation, 0, xmss.Verify); err != nil {
				t.Fatal(err)
			}
			if payment.Weight != tc.want {
				t.Errorf("payment weight %d, want %d", payment.Weight, tc.want)
			}
		})
	}
}
