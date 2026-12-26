package testchain

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"
	"testing"

	blst "github.com/supranational/blst/bindings/go"

	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// BLSConfigYAML is ConfigYAML with Gloas from genesis on, and the two forks after it from later epochs.
func BLSConfigYAML(t testing.TB, hezeEpoch, izarEpoch types.Epoch) []byte {
	t.Helper()
	data := ConfigYAML(t)
	for fork, epoch := range map[string]types.Epoch{"HEZE": hezeEpoch, "IZAR": izarEpoch} {
		key := "\n" + fork + "_FORK_EPOCH: "
		data = bytes.Replace(data, []byte(key+"0\n"), fmt.Appendf(nil, "%s%d\n", key, epoch), 1)
	}
	return data
}

// BLS is the genesis of a chain of Gloas, whose validators have BLS keys.
type BLS struct {
	Config  *types.Config
	Genesis *versioned.Block
	State   *versioned.State

	t       testing.TB
	secrets []*blst.SecretKey
	izar    *Chain
}

// NewBLS returns a genesis for a config of BLSConfigYAML.
func NewBLS(t testing.TB, hezeEpoch, izarEpoch types.Epoch) *BLS {
	t.Helper()
	return newBLS(t, hezeEpoch, izarEpoch, New(t))
}

// NewBLSWith is NewBLS for validators with the keys for Izar that register returns for each.
func NewBLSWith(t testing.TB, hezeEpoch, izarEpoch types.Epoch, register func(index int) (izar.XMSSPubkey, izar.VRFRoot)) *BLS {
	t.Helper()
	return newBLS(t, hezeEpoch, izarEpoch, NewWith(t, register))
}

func newBLS(t testing.TB, hezeEpoch, izarEpoch types.Epoch, chain *Chain) *BLS {
	t.Helper()
	config, err := types.ParseConfig(BLSConfigYAML(t, hezeEpoch, izarEpoch))
	if err != nil {
		t.Fatal(err)
	}
	if config.ForkEpoch(types.Heze) != hezeEpoch || config.ForkEpoch(types.Izar) != izarEpoch {
		t.Fatal("the config does not have the forks")
	}
	b := &BLS{Config: config, t: t, izar: chain}
	like := b.izar.Genesis.State
	version := config.ForkVersion(types.Gloas)
	s := &gloas.BeaconState{
		GenesisTime: like.GenesisTime, GenesisValidatorsRoot: like.GenesisValidatorsRoot,
		Fork:       izar.Fork{PreviousVersion: version, CurrentVersion: version},
		BlockRoots: like.BlockRoots, StateRoots: like.StateRoots, RandaoMixes: like.RandaoMixes, Slashings: like.Slashings,
		Balances: like.Balances, PreviousEpochParticipation: like.PreviousEpochParticipation,
		CurrentEpochParticipation: like.CurrentEpochParticipation, InactivityScores: like.InactivityScores,
		LatestBlockHash: like.LatestBlockHash, ProposerLookahead: like.ProposerLookahead,
		ExecutionPayloadAvailability: like.ExecutionPayloadAvailability, BuilderPendingPayments: like.BuilderPendingPayments,
		Eth1Data: gloas.Eth1Data{DepositCount: Validators, BlockHash: like.LatestBlockHash},
	}
	for i := range Validators {
		secret := blst.KeyGen(append(make([]byte, 31), byte(i+1)))
		b.secrets = append(b.secrets, secret)
		v := heze.Validator{
			Pubkey: types.BLSPubkey(new(blst.P1Affine).From(secret).Compress()), EffectiveBalance: s.Balances[i],
			ExitEpoch: types.FarFutureEpoch, WithdrawableEpoch: types.FarFutureEpoch,
		}
		v.WithdrawalCredentials[0], v.WithdrawalCredentials[31] = 1, byte(i)
		s.Validators = append(s.Validators, v)
	}
	var keys []*blst.P1Affine
	for i := range config.SyncCommitteeSize {
		key := s.Validators[i%Validators].Pubkey
		s.CurrentSyncCommittee.Pubkeys = append(s.CurrentSyncCommittee.Pubkeys, key)
		keys = append(keys, new(blst.P1Affine).Uncompress(key[:]))
	}
	var sum blst.P1Aggregate
	sum.Aggregate(keys, false)
	s.CurrentSyncCommittee.AggregatePubkey = types.BLSPubkey(sum.ToAffine().Compress())
	// The next one has the same members, each a place earlier.
	s.NextSyncCommittee = s.CurrentSyncCommittee
	s.NextSyncCommittee.Pubkeys = append(slices.Clone(s.CurrentSyncCommittee.Pubkeys[1:]), s.CurrentSyncCommittee.Pubkeys[0])
	for slot := range 3 * config.SlotsPerEpoch {
		s.PTCWindow = append(s.PTCWindow, make([]types.ValidatorIndex, config.PTCSize))
		for seat := range s.PTCWindow[slot] {
			s.PTCWindow[slot][seat] = types.ValidatorIndex(seat % Validators) //nolint:gosec // It is an index.
		}
	}

	genesis := &gloas.SignedBeaconBlock{}
	genesis.Message.Body.SyncAggregate.SyncCommitteeBits = make([]byte, config.SyncCommitteeSize/8)
	s.LatestBlockHeader.BodyRoot = b.root(&genesis.Message.Body)
	genesis.Message.StateRoot = b.root(s)
	b.Genesis, b.State = &versioned.Block{Gloas: genesis}, &versioned.State{Gloas: s}
	return b
}

func (b *BLS) root(value any) types.Root {
	b.t.Helper()
	root, err := b.Config.SSZ().HashTreeRoot(value)
	if err != nil {
		b.t.Fatal(err)
	}
	return root
}

// Secret returns a validator's secret key.
func (b *BLS) Secret(validator int) [32]byte { return [32]byte(b.secrets[validator].Serialize()) }

// Sign returns a validator's signature of the object that is pointed to, or of a root, in a domain at an epoch.
func (b *BLS) Sign(validator types.ValidatorIndex, object any, domainType [4]byte, epoch types.Epoch) types.BLSSignature {
	b.t.Helper()
	root, ok := object.(types.Root)
	if !ok {
		root = b.root(object)
	}
	domain := transition.ComputeDomain(domainType, b.Config.ComputeForkVersion(epoch), b.State.GenesisValidatorsRoot())
	message := sha256.Sum256(append(root[:], domain[:]...))
	signature := new(blst.P2Affine).Sign(b.secrets[validator], message[:], []byte("BLS_SIG_BLS12381G2_XMD:SHA-256_SSWU_RO_POP_"))
	return types.BLSSignature(signature.Compress())
}

// RevealOf returns a proposer's randao reveal for an epoch from before Izar.
func (b *BLS) RevealOf(proposer types.ValidatorIndex, epoch types.Epoch) types.BLSSignature {
	b.t.Helper()
	var root types.Root
	binary.LittleEndian.PutUint64(root[:], uint64(epoch))
	return b.Sign(proposer, root, [4]byte{2}, epoch)
}

// SignBlock signs a block from before Izar, and the envelope of its payload, as its proposer.
func (b *BLS) SignBlock(block *versioned.Block, envelope *versioned.Envelope) {
	b.t.Helper()
	proposer, epoch := block.Header().ProposerIndex, types.Epoch(uint64(block.Slot())/b.Config.SlotsPerEpoch)
	root := b.root(block.Message())
	switch {
	case block.Fulu != nil:
		block.Fulu.Signature = b.Sign(proposer, root, [4]byte{0}, epoch)
	case block.Gloas != nil:
		block.Gloas.Signature = b.Sign(proposer, root, [4]byte{0}, epoch)
		envelope.Gloas.Signature = b.Sign(proposer, &envelope.Gloas.Message, [4]byte{0x0b}, epoch)
	case block.Heze != nil:
		block.Heze.Signature = b.Sign(proposer, root, [4]byte{0}, epoch)
		envelope.Heze.Signature = b.Sign(proposer, &envelope.Heze.Message, [4]byte{0x0b}, epoch)
	}
}

// Reveal returns the randao reveal of a slot of Izar, which is the same for every proposer.
func (b *BLS) Reveal(slot types.Slot) izar.VRFProof { return b.izar.Reveal(slot) }

// Registrations returns the requests that give each validator its keys for Izar.
func (b *BLS) Registrations() []izar.ValidatorPQRegistrationRequest {
	var requests []izar.ValidatorPQRegistrationRequest
	for i := range b.State.Gloas.Validators {
		v, like := &b.State.Gloas.Validators[i], &b.izar.Genesis.State.Validators[i]
		request := izar.ValidatorPQRegistrationRequest{
			SourceAddress: types.ExecutionAddress(v.WithdrawalCredentials[12:]), ValidatorPubkey: v.Pubkey,
		}
		copy(request.PQData[copy(request.PQData[:], like.Pubkey[:]):], like.VRFRoot[:])
		requests = append(requests, request)
	}
	return requests
}
