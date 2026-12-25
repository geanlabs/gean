package heze

import (
	"bytes"
	"crypto/sha256"
	"os"
	"slices"
	"testing"

	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// signed is a verifier that accepts any signature and keeps the last message.
type signed struct{ message types.Root }

func (v *signed) verify(_ []types.BLSPubkey, message types.Root, _ types.BLSSignature) error {
	v.message = message
	return nil
}

// blockState is testState at the first slot of epoch, which is also the first epoch of the state's fork.
func blockState(c *types.Config, epoch types.Epoch, count int) *heze.BeaconState {
	s := testState(c, epoch, count)
	s.Slot = computeStartSlotAtEpoch(c, epoch)
	s.Fork = izar.Fork{PreviousVersion: types.Version{1}, CurrentVersion: types.Version{2}, Epoch: epoch}
	s.ProposerLookahead = make([]types.ValidatorIndex, 2*c.SlotsPerEpoch)
	s.BuilderPendingPayments = make([]izar.BuilderPendingPayment, 2*c.SlotsPerEpoch)
	s.ExecutionPayloadAvailability = make([]byte, c.SlotsPerHistoricalRoot/8)
	s.Slashings = make([]types.Gwei, c.EpochsPerSlashingsVector)
	return s
}

func newTestProcessor(t *testing.T, c *types.Config, s *heze.BeaconState) (*BlockProcessor, *signed) {
	t.Helper()
	v := &signed{}
	p, err := NewBlockProcessor(c, new(CommitteeCache), s, v.verify)
	if err != nil {
		t.Fatal(err)
	}
	return p, v
}

// voteOf returns an attestation by all of committee 0 for the block of slot.
func voteOf(t *testing.T, c *types.Config, s *heze.BeaconState, slot types.Slot) *heze.Attestation {
	t.Helper()
	epoch := computeEpochAtSlot(c, slot)
	root, err := getBlockRootAtSlot(c, s, slot)
	if err != nil {
		t.Fatal(err)
	}
	target, err := getBlockRoot(c, s, epoch)
	if err != nil {
		t.Fatal(err)
	}
	members := uint64(len(new(CommitteeCache).Get(c, s, epoch).get(slot, 0)))
	a := &heze.Attestation{AggregationBits: make([]byte, members/8+1), CommitteeBits: []byte{1}}
	for i := range members + 1 {
		transition.SetBit(a.AggregationBits, i, true)
	}
	a.Data = izar.AttestationData{Slot: slot, BeaconBlockRoot: root, Target: izar.Checkpoint{Epoch: epoch, Root: target}}
	return a
}

func TestAttestationData(t *testing.T) {
	c := testConfig(t)
	for _, tt := range []struct {
		name   string
		change func(*izar.AttestationData)
		valid  bool
	}{
		{"valid", func(*izar.AttestationData) {}, true},
		// The vote is for an older block, for which any index would else only not match the payload.
		{"index 2", func(d *izar.AttestationData) { d.Index, d.BeaconBlockRoot = 2, types.Root{9} }, false},
		{"slot of another epoch", func(d *izar.AttestationData) { d.Target.Epoch-- }, false},
	} {
		s := blockState(c, 4, 64)
		s.Slot += 2
		p, _ := newTestProcessor(t, c, s)
		a := voteOf(t, c, s, s.Slot-1)
		tt.change(&a.Data)
		if err := p.ProcessAttestation(a, s.Slot-1); (err == nil) != tt.valid {
			t.Errorf("%s: %v", tt.name, err)
		}
	}
}

// Only a vote for the block of its own slot, that also earns a flag, counts towards the builder's payment.
func TestAttestationWeighsPayment(t *testing.T) {
	c := testConfig(t)
	for _, tt := range []struct {
		name   string
		delay  types.Slot
		change func(*izar.AttestationData)
		weighs bool
	}{
		{"same slot", 1, func(*izar.AttestationData) {}, true},
		{"older block", 1, func(d *izar.AttestationData) { d.BeaconBlockRoot = types.Root{9} }, false},
		{"no flag", 5, func(d *izar.AttestationData) { d.Target.Root = types.Root{9} }, false},
	} {
		s := blockState(c, 4, 64)
		s.Slot += 7
		slot := s.Slot - tt.delay
		payment := &s.BuilderPendingPayments[c.SlotsPerEpoch+uint64(slot)%c.SlotsPerEpoch]
		payment.Withdrawal.Amount = 1
		p, _ := newTestProcessor(t, c, s)
		a := voteOf(t, c, s, slot)
		tt.change(&a.Data)
		if err := p.ProcessAttestation(a, s.Slot-1); err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if (payment.Weight > 0) != tt.weighs {
			t.Errorf("%s: weight %d", tt.name, payment.Weight)
		}
	}
}

// What was signed before the fork has the version before it, though the block that includes it is of the fork.
func TestDomainsAcrossFork(t *testing.T) {
	c := testConfig(t)
	s := blockState(c, 4, 64)
	s.CurrentSyncCommittee.Pubkeys = slices.Repeat([]types.BLSPubkey{s.Validators[0].Pubkey}, int(c.SyncCommitteeSize))
	before, err := getBlockRootAtSlot(c, s, s.Slot-1)
	if err != nil {
		t.Fatal(err)
	}
	vote := voteOf(t, c, s, s.Slot-1)
	header := izar.BeaconBlockHeader{Slot: s.Slot - 1}
	other := izar.BeaconBlockHeader{Slot: s.Slot - 1, BodyRoot: types.Root{1}}
	for _, tt := range []struct {
		name       string
		domainType [4]byte
		object     any
		process    func(*BlockProcessor) error
	}{
		{"attestation", domainBeaconAttester, &vote.Data, func(p *BlockProcessor) error { return p.ProcessAttestation(vote, s.Slot-1) }},
		{"proposer slashing", domainBeaconProposer, &other, func(p *BlockProcessor) error {
			return p.ProcessProposerSlashing(&heze.ProposerSlashing{
				SignedHeader1: heze.SignedBeaconBlockHeader{Message: header}, SignedHeader2: heze.SignedBeaconBlockHeader{Message: other},
			})
		}},
		{"sync aggregate", domainSyncCommittee, &before, func(p *BlockProcessor) error {
			return p.ProcessSyncAggregate(&heze.SyncAggregate{SyncCommitteeBits: slices.Repeat([]byte{0xff}, int(c.SyncCommitteeSize/8))})
		}},
	} {
		p, v := newTestProcessor(t, c, s)
		if err := tt.process(p); err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		want, err := computeSigningRoot(c, tt.object, transition.ComputeDomain(tt.domainType, s.Fork.PreviousVersion, s.GenesisValidatorsRoot))
		if err != nil {
			t.Fatal(err)
		}
		if v.message != want {
			t.Errorf("%s: signed %x, want %x", tt.name, v.message, want)
		}
	}
}

// A validator that already withdraws to an address keeps it, even if the rest of its credentials is the key's hash.
func TestBLSToExecutionChangeNeedsBLSCredentials(t *testing.T) {
	c := testConfig(t)
	for prefix, valid := range map[byte]bool{blsWithdrawalPrefix: true, eth1WithdrawalPrefix: false, compoundingWithdrawalPrefix: false} {
		s := blockState(c, 4, 4)
		key := types.BLSPubkey{1}
		s.Validators[1].WithdrawalCredentials = sha256.Sum256(key[:])
		s.Validators[1].WithdrawalCredentials[0] = prefix
		p, _ := newTestProcessor(t, c, s)
		change := &heze.SignedBLSToExecutionChange{Message: heze.BLSToExecutionChange{ValidatorIndex: 1, FromBLSPubkey: key}}
		if err := p.ProcessBLSToExecutionChange(change); (err == nil) != valid {
			t.Errorf("prefix %#x: %v", prefix, err)
		}
	}
}

func TestPayloadAttestationBeforeGloas(t *testing.T) {
	c := testConfig(t) // which does not schedule Gloas
	s := blockState(c, 4, 4)
	s.PTCWindow = slices.Repeat([][]types.ValidatorIndex{make([]types.ValidatorIndex, c.PTCSize)}, int(3*c.SlotsPerEpoch))
	p, _ := newTestProcessor(t, c, s)
	a := &heze.PayloadAttestation{AggregationBits: slices.Repeat([]byte{0xff}, int(c.PTCSize/8))}
	a.Data.Slot = s.Slot - 1
	if err := p.ProcessPayloadAttestation(a); err == nil {
		t.Error("a payload attestation is valid before there was a committee")
	}
}

// forkConfig returns a config with some forks from genesis on.
func forkConfig(t *testing.T, forks ...string) *types.Config {
	t.Helper()
	data, err := os.ReadFile("../../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, fork := range append([]string{"ALTAIR", "BELLATRIX", "CAPELLA", "DENEB", "ELECTRA", "FULU"}, forks...) {
		key := "\n" + fork + "_FORK_EPOCH: "
		data = bytes.Replace(data, []byte(key+"18446744073709551615"), []byte(key+"0"), 1)
	}
	c, err := types.ParseConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func gloasConfig(t *testing.T) *types.Config { return forkConfig(t, "GLOAS") }

// A network may go from Fulu to Heze.
func TestPTCWithoutGloas(t *testing.T) {
	c := forkConfig(t, "HEZE")
	if fork := c.ForkAt(4); fork != types.Heze || c.ForkEpoch(types.Gloas) != types.FarFutureEpoch {
		t.Fatalf("epoch 4 is of %s", fork)
	}
	s := blockState(c, 4, 4)
	s.PTCWindow = slices.Repeat([][]types.ValidatorIndex{make([]types.ValidatorIndex, c.PTCSize)}, int(3*c.SlotsPerEpoch))
	if _, ok := PTC(c, s, s.Slot); !ok {
		t.Error("no committee")
	}
}

func TestWithdrawalSweeps(t *testing.T) {
	c := testConfig(t)
	s := blockState(c, 4, 4)
	for i := range s.Validators {
		s.Validators[i].WithdrawalCredentials[0] = eth1WithdrawalPrefix
		s.Balances[i] = 33 * eth
	}
	// Above the maximum, but not yet with an effective balance of the maximum.
	s.Validators[1].EffectiveBalance = 31 * eth
	// The sweep passes over all builders it may, of which only the last after them has something to withdraw.
	s.Builders = make([]heze.Builder, c.MaxBuildersPerWithdrawalsSweep+1)
	s.Builders[c.MaxBuildersPerWithdrawalsSweep].Balance = eth
	if err := ProcessWithdrawals(c, s); err != nil {
		t.Fatal(err)
	}
	var got []types.ValidatorIndex
	for _, w := range s.PayloadExpectedWithdrawals {
		got = append(got, w.ValidatorIndex)
	}
	if want := []types.ValidatorIndex{0, 2, 3}; !slices.Equal(got, want) {
		t.Errorf("withdrawals of %v, want %v", got, want)
	}
	if want := types.BuilderIndex(c.MaxBuildersPerWithdrawalsSweep); s.NextWithdrawalBuilderIndex != want {
		t.Errorf("next builder %d, want %d", s.NextWithdrawalBuilderIndex, want)
	}
}

// The registrations of one payload see each other.
func TestPQRegistrationsOfOnePayload(t *testing.T) {
	c := testConfig(t)
	s := blockState(c, 4, 5)
	for i := range s.Validators {
		s.Validators[i].WithdrawalCredentials[0] = eth1WithdrawalPrefix
	}
	register := func(validator int, key byte) izar.ValidatorPQRegistrationRequest {
		return izar.ValidatorPQRegistrationRequest{ValidatorPubkey: s.Validators[validator].Pubkey, PQData: [80]byte{key}}
	}
	consolidate := func(validator, target int) izar.ValidatorPQRegistrationRequest {
		r := register(validator, 0)
		copy(r.PQData[32:], s.Validators[target].Pubkey[:])
		return r
	}
	s.ValidatorPQRegistrations = []heze.ValidatorPQRegistration{{ValidatorIndex: 0, TargetIndex: 0, PQData: [80]byte{1}}}
	requests := izar.ExecutionRequests{ValidatorPQRegistrations: []izar.ValidatorPQRegistrationRequest{
		register(1, 1),    // refused: validator 0 has the key
		register(0, 2),    // gives key 1 up
		register(1, 1),    // now free
		register(2, 1),    // refused: validator 1 has it now
		consolidate(3, 2), // refused: validator 2 is not registered
		consolidate(3, 1),
		consolidate(4, 3), // refused: validator 3 is not registered for itself
		register(0, 2),    // its own key
		register(3, 3),    // takes the consolidation back
	}}
	p, _ := newTestProcessor(t, c, s)
	if err := p.applyParentExecutionPayload(&requests); err != nil {
		t.Fatal(err)
	}
	want := []heze.ValidatorPQRegistration{
		{ValidatorIndex: 0, TargetIndex: 0, PQData: [80]byte{2}, Slot: s.Slot},
		{ValidatorIndex: 1, TargetIndex: 1, PQData: [80]byte{1}, Slot: s.Slot},
		{ValidatorIndex: 3, TargetIndex: 3, PQData: [80]byte{3}, Slot: s.Slot},
	}
	if !slices.Equal(s.ValidatorPQRegistrations, want) {
		t.Errorf("registrations %v, want %v", s.ValidatorPQRegistrations, want)
	}
}

// Two branches can have the same seed but different active validators.
func TestCommitteeCache(t *testing.T) {
	c := testConfig(t)
	var cache CommitteeCache
	s := blockState(c, 4, 64)
	first := cache.Get(c, s, 4)
	if cache.Get(c, s, 4) != first {
		t.Error("the committees were computed again")
	}
	s.Validators[5].ExitEpoch = 4
	if got := cache.Get(c, s, 4); len(got.shuffled) != 63 || slices.Contains(got.shuffled, 5) {
		t.Error("the committees have a validator that has left")
	}
	for epoch := range types.Epoch(10) {
		cache.Get(c, s, epoch)
	}
	if len(cache.recent) != cachedEpochs {
		t.Errorf("%d epochs are cached, want %d", len(cache.recent), cachedEpochs)
	}
}

// Only a compounding validator may withdraw a part, and only one that has more than the minimum left.
func TestPartialWithdrawalNeedsCompounding(t *testing.T) {
	c := testConfig(t)
	for prefix, want := range map[byte]int{eth1WithdrawalPrefix: 0, compoundingWithdrawalPrefix: 1} {
		s := blockState(c, types.Epoch(c.ShardCommitteePeriod), 4)
		s.Validators[1].WithdrawalCredentials[0] = prefix
		s.Balances[1] = 40 * eth
		p, _ := newTestProcessor(t, c, s)
		if err := p.ProcessWithdrawalRequest(&izar.WithdrawalRequest{ValidatorPubkey: s.Validators[1].Pubkey, Amount: eth}); err != nil {
			t.Fatal(err)
		}
		if got := len(s.PendingPartialWithdrawals); got != want {
			t.Errorf("prefix %#x: %d pending withdrawals, want %d", prefix, got, want)
		}
	}
}

// Consolidations wait until the churn of an epoch is more than one validator's minimum.
func TestConsolidationNeedsChurn(t *testing.T) {
	c := testConfig(t)
	for churn, want := range map[types.Gwei]int{c.MinActivationBalance: 0, c.MinActivationBalance + eth: 1} {
		s := blockState(c, types.Epoch(c.ShardCommitteePeriod), 4)
		for i := range s.Validators {
			s.Validators[i].WithdrawalCredentials[0] = compoundingWithdrawalPrefix
		}
		s.Validators[0].EffectiveBalance = churn*types.Gwei(c.ConsolidationChurnLimitQuotient) - 3*32*eth
		p, _ := newTestProcessor(t, c, s)
		request := &izar.ConsolidationRequest{SourcePubkey: s.Validators[1].Pubkey, TargetPubkey: s.Validators[2].Pubkey}
		if err := p.ProcessConsolidationRequest(request); err != nil {
			t.Fatal(err)
		}
		if got := len(s.PendingConsolidations); got != want {
			t.Errorf("churn %d: %d consolidations, want %d", churn, got, want)
		}
	}
}

func TestBlockOfUnknownProposer(t *testing.T) {
	c := testConfig(t)
	s := testState(c, 4, 4)
	p, err := NewBlockProcessor(c, new(CommitteeCache), s, nil)
	if err != nil {
		t.Fatal(err)
	}
	block := &heze.BeaconBlock{Slot: s.Slot, ProposerIndex: 4}
	if err := p.ProcessBlock(block, types.Root{}, types.Root{}, types.BLSSignature{}); err == nil {
		t.Error("took a block of validator 4 of 4")
	}
}

// A vote is signed for the fork of its slot, whatever the state's.
func TestPayloadVoteDomain(t *testing.T) {
	c := testConfig(t)
	s := blockState(c, 4, 4)
	for slot, version := range map[types.Slot]types.Version{s.Slot: s.Fork.CurrentVersion, s.Slot - 1: s.Fork.PreviousVersion} {
		vote, v := &heze.PayloadAttestationMessage{Data: izar.PayloadAttestationData{Slot: slot}}, &signed{}
		root, err := c.SSZ().HashTreeRoot(&vote.Data)
		if err != nil {
			t.Fatal(err)
		}
		err = VerifyPayloadAttestationMessage(c, s, vote, v.verify)
		if want := signingRoot(root, transition.ComputeDomain(domainPTCAttester, version, s.GenesisValidatorsRoot)); err != nil || v.message != want {
			t.Errorf("vote of slot %d: signs %x, %v, want %x", slot, v.message, err, want)
		}
	}
}
