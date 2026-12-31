package heze

import (
	"bytes"
	"slices"
	"testing"

	blst "github.com/supranational/blst/bindings/go"

	"github.com/geanlabs/gean/internal/state"
	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// signers signs as the validators of testState.
type signers struct {
	t      *testing.T
	config *types.Config
	state  *heze.BeaconState
}

func (s *signers) sign(index types.ValidatorIndex, root types.Root) types.BLSSignature {
	secret := blst.KeyGen(append(make([]byte, 30), byte(index>>8), byte(index)))
	return types.BLSSignature(new(blst.P2Affine).Sign(secret, root[:], []byte("BLS_SIG_BLS12381G2_XMD:SHA-256_SSWU_RO_POP_")).Compress())
}

func (s *signers) root(object any, domainType [4]byte, slot types.Slot) types.Root {
	root, err := computeSigningRoot(s.config, object, getDomain(s.state, domainType, computeEpochAtSlot(s.config, slot)))
	if err != nil {
		s.t.Fatal(err)
	}
	return root
}

func (s *signers) vote(data izar.AttestationData, index types.CommitteeIndex, voter types.ValidatorIndex) *heze.SingleAttestation {
	return &heze.SingleAttestation{
		CommitteeIndex: index, AttesterIndex: voter, Data: data, Signature: s.sign(voter, s.root(&data, domainBeaconAttester, data.Slot)),
	}
}

// packState returns a state in the middle of an epoch whose committees have two or more members.
func packState(t *testing.T, c *types.Config) *heze.BeaconState {
	t.Helper()
	s := blockState(c, 4, 64)
	s.Slot += 4
	s.PTCWindow = make([][]types.ValidatorIndex, 3*c.SlotsPerEpoch)
	for i := range s.PTCWindow {
		s.PTCWindow[i] = make([]types.ValidatorIndex, c.PTCSize)
		for seat := range s.PTCWindow[i] {
			s.PTCWindow[i][seat] = types.ValidatorIndex(seat % 5) //nolint:gosec // It is small.
		}
	}
	for i := range c.SyncCommitteeSize {
		// Validators 0 to 9 have several places each.
		s.CurrentSyncCommittee.Pubkeys = append(s.CurrentSyncCommittee.Pubkeys, s.Validators[i%10].Pubkey)
	}
	s.LatestBlockHeader.Slot = s.Slot - 1
	return s
}

// What gets into a block is what pays, and its aggregated signatures are valid.
func TestPack(t *testing.T) {
	c := gloasConfig(t)
	s := packState(t, c)
	sign := &signers{t, c, s}
	cache := new(CommitteeCache)
	operations := &Operations{}
	var data []izar.AttestationData
	for slot := s.Slot - 3; slot < s.Slot; slot++ {
		one := voteOf(t, c, s, slot).Data
		data = append(data, one)
		committees := cache.Get(c, s, one.Target.Epoch).OfSlot(slot)
		for i, committee := range committees {
			index := types.CommitteeIndex(i) //nolint:gosec // It is small.
			var votes []*heze.SingleAttestation
			for _, voter := range committee {
				votes = append(votes, sign.vote(one, index, voter))
			}
			// Aggregates have the first voter and the first half. The votes are of the others but the last.
			half := max(1, len(votes)/2)
			for _, some := range [][]*heze.SingleAttestation{votes[:1], votes[:half]} {
				aggregate, err := Aggregate(c, &one, committees, index, some)
				if err != nil {
					t.Fatal(err)
				}
				operations.Aggregates = append(operations.Aggregates, aggregate)
			}
			operations.Votes = append(operations.Votes, votes[half:max(half, len(votes)-1)]...)
		}
	}
	// This one is of another chain.
	other := data[2]
	other.Source.Epoch++
	operations.Votes = append(operations.Votes, sign.vote(other, 0, 1))

	parent := types.Root{7}
	slot := s.Slot - 1
	for voter := range types.ValidatorIndex(4) {
		message := &heze.PayloadAttestationMessage{ValidatorIndex: voter, Data: izar.PayloadAttestationData{BeaconBlockRoot: parent, Slot: slot, PayloadPresent: voter != 3}}
		message.Signature = sign.sign(voter, sign.root(&message.Data, domainPTCAttester, slot))
		operations.PayloadVotes = append(operations.PayloadVotes, message)
	}
	previous, _ := getBlockRootAtSlot(c, s, slot)
	for voter := range types.ValidatorIndex(9) {
		message := &heze.SyncCommitteeMessage{Slot: slot, BeaconBlockRoot: previous, ValidatorIndex: voter}
		message.Signature = sign.sign(voter, signingRoot(previous, getDomain(s, domainSyncCommittee, computeEpochAtSlot(c, slot))))
		if voter < 6 {
			operations.SyncMessages = append(operations.SyncMessages, message)
		}
		if voter > 3 {
			contribution, err := Contribute(c, s, slot, previous, 1, []*heze.SyncCommitteeMessage{message})
			if err != nil {
				t.Fatal(err)
			}
			if contribution != nil {
				operations.Contributions = append(operations.Contributions, contribution)
			}
		}
	}

	full := bytes.Repeat([]byte{0xff}, int(c.SyncCommitteeSize/SyncCommitteeSubnetCount/8)) //nolint:gosec // It is small.
	operations.Contributions = append(operations.Contributions, &heze.SyncCommitteeContribution{
		Slot: slot, BeaconBlockRoot: types.Root{8}, SubcommitteeIndex: 1, AggregationBits: full,
	})

	body := &heze.BeaconBlockBody{}
	if err := Pack(c, cache, state.Copy(s), parent, body, operations); err != nil {
		t.Fatal(err)
	}
	if len(body.Attestations) != 3 || body.Attestations[0].Data != data[2] {
		t.Fatalf("%d attestations, the first of slot %d", len(body.Attestations), body.Attestations[0].Data.Slot)
	}
	keys := new(Keys)
	p, err := NewBlockProcessor(c, cache, s, keys.Verify)
	if err != nil {
		t.Fatal(err)
	}
	s.LatestBlockHeader.ParentRoot = parent
	for i := range body.Attestations {
		a := &body.Attestations[i]
		if err := p.ProcessAttestation(a, s.LatestBlockHeader.Slot); err != nil {
			t.Errorf("attestation of slot %d: %v", a.Data.Slot, err)
		}
		committees := cache.Get(c, s, a.Data.Target.Epoch).OfSlot(a.Data.Slot)
		want := 0
		for _, committee := range committees {
			want += max(1, len(committee)-1)
		}
		if got := transition.BitlistCount(a.AggregationBits); got != want {
			t.Errorf("slot %d has %d votes, want %d", a.Data.Slot, got, want)
		}
	}
	if n := len(body.PayloadAttestations); n != 2 || count(body.PayloadAttestations[0].AggregationBits) <= count(body.PayloadAttestations[1].AggregationBits) {
		t.Errorf("%d payload attestations", n)
	}
	for i := range body.PayloadAttestations {
		if err := p.ProcessPayloadAttestation(&body.PayloadAttestations[i]); err != nil {
			t.Errorf("payload attestation %d: %v", i, err)
		}
	}
	// The aggregate is on the parent, whose root the state has in its history.
	packed, err := packSyncAggregate(c, s, previous, operations)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.ProcessSyncAggregate(&packed); err != nil {
		t.Errorf("sync aggregate: %v", err)
	}
	var seats []bool
	for i := range c.SyncCommitteeSize {
		seats = append(seats, transition.Bit(packed.SyncCommitteeBits, i))
	}
	size := c.SyncCommitteeSize / SyncCommitteeSubnetCount
	for i, sits := range seats {
		voter := uint64(i) % 10 //nolint:gosec // It is an index.
		if voter < 6 && !sits || voter == 9 && sits || uint64(i)/size != 1 && voter > 5 && sits {
			t.Errorf("place %d of validator %d: %t", i, voter, sits)
		}
	}
	if !slices.Contains(seats, true) {
		t.Error("nobody signed")
	}
}

// Without operations the aggregate of the sync committee still has a signature.
func TestPackNothing(t *testing.T) {
	c := gloasConfig(t)
	s := packState(t, c)
	body := &heze.BeaconBlockBody{}
	if err := Pack(c, new(CommitteeCache), s, types.Root{}, body, &Operations{}); err != nil {
		t.Fatal(err)
	}
	if body.SyncAggregate.SyncCommitteeSignature != infinitySignature || uint64(len(body.SyncAggregate.SyncCommitteeBits)) != c.SyncCommitteeSize/8 {
		t.Errorf("sync aggregate %+v", body.SyncAggregate)
	}
}

// Each kind is limited, and a validator is slashed or exits once.
func TestPackChoosesOperations(t *testing.T) {
	c := gloasConfig(t)
	s := packState(t, c)
	for i := range s.Validators {
		s.Validators[i].WithdrawalCredentials[0] = eth1WithdrawalPrefix
	}
	s.Slot += types.Slot(c.ShardCommitteePeriod * c.SlotsPerEpoch)
	s.LatestBlockHeader.Slot = s.Slot - 1
	for i := range s.BlockRoots {
		s.BlockRoots[i] = types.Root{byte(i + 1)}
	}
	operations := &Operations{}
	for index := range types.ValidatorIndex(40) {
		slashing := &heze.ProposerSlashing{}
		slashing.SignedHeader1.Message.ProposerIndex, slashing.SignedHeader2.Message.ProposerIndex = index/2, index/2
		slashing.SignedHeader2.Message.BodyRoot[0] = 1
		operations.ProposerSlashings = append(operations.ProposerSlashings, slashing)
		operations.Exits = append(operations.Exits, &heze.SignedVoluntaryExit{Message: heze.VoluntaryExit{ValidatorIndex: index}})
	}
	body := &heze.BeaconBlockBody{}
	if err := Pack(c, new(CommitteeCache), s, types.Root{}, body, operations); err != nil {
		t.Fatal(err)
	}
	if uint64(len(body.ProposerSlashings)) != c.MaxProposerSlashings {
		t.Errorf("%d proposer slashings, want %d", len(body.ProposerSlashings), c.MaxProposerSlashings)
	}
	if n := len(body.VoluntaryExits); uint64(n) != c.MaxVoluntaryExits || body.VoluntaryExits[0].Message.ValidatorIndex != 16 {
		t.Errorf("%d exits, want %d of those that are not slashed", n, c.MaxVoluntaryExits)
	}
}

// A block with attester slashings is invalid from the epoch that disables them, but the pool may still have some.
func TestPackAttesterSlashingsDisabled(t *testing.T) {
	c := gloasConfig(t)
	s := packState(t, c)
	slashing := &heze.AttesterSlashing{}
	slashing.Attestation1.AttestingIndices, slashing.Attestation2.AttestingIndices = []types.ValidatorIndex{1}, []types.ValidatorIndex{1}
	slashing.Attestation2.Data.BeaconBlockRoot[0] = 1
	epoch := getCurrentEpoch(c, s)
	for disabled, want := range map[types.Epoch]int{epoch: 0, epoch + 1: 1} {
		c.AttesterSlashingsDisabledEpoch = disabled
		body := &heze.BeaconBlockBody{}
		if err := Pack(c, new(CommitteeCache), state.Copy(s), types.Root{}, body, &Operations{AttesterSlashings: []*heze.AttesterSlashing{slashing}}); err != nil {
			t.Fatal(err)
		}
		if len(body.AttesterSlashings) != want {
			t.Errorf("%d attester slashings in epoch %d, with them disabled from %d, want %d", len(body.AttesterSlashings), epoch, disabled, want)
		}
	}
}
