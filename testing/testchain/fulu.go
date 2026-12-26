package testchain

import (
	"bytes"
	"fmt"
	"regexp"
	"testing"

	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/transition/rules"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// Fulu is a chain that starts in Fulu.
type Fulu struct {
	*BLS
	rules *rules.Rules
}

// FuluBlock is a block with its post state and all of its columns.
type FuluBlock struct {
	Root    types.Root
	Signed  *fulu.SignedBeaconBlock
	State   *versioned.State
	Columns []*fulu.DataColumnSidecar
}

// ofLaterForks are the values that the config of a network without Heze and Izar does not have.
var ofLaterForks = regexp.MustCompile(`(?m)^((HEZE|IZAR)_FORK_(VERSION|EPOCH)|UNREGISTERED_VALIDATOR_WITHDRAWABILITY_DELAY|CORE_SIZE|ORBIT_SIZE|ATTESTATION_SUBNET_COUNT_IZAR):.*\n`)

// FuluConfigYAML returns the config of a chain that NewFulu returns. It is like that of mainnet, which does not know of
// the forks after Gloas.
func FuluConfigYAML(t testing.TB, gloasEpoch types.Epoch) []byte {
	t.Helper()
	const never = types.FarFutureEpoch
	config := ofLaterForks.ReplaceAll(BLSConfigYAML(t, never, never), nil)
	return bytes.Replace(config, []byte("\nGLOAS_FORK_EPOCH: 0\n"), fmt.Appendf(nil, "\nGLOAS_FORK_EPOCH: %d\n", gloasEpoch), 1)
}

// NewFulu returns a chain that has Gloas from an epoch on, and no later fork.
func NewFulu(t testing.TB, gloasEpoch types.Epoch) *Fulu {
	t.Helper()
	const never = types.FarFutureEpoch
	like := NewBLS(t, never, never)
	config, err := types.ParseConfig(FuluConfigYAML(t, gloasEpoch))
	if err != nil {
		t.Fatal(err)
	}
	if config.ForkAt(0) != types.Fulu || config.ForkEpoch(types.Gloas) != gloasEpoch {
		t.Fatal("the config does not have the forks")
	}
	like.Config = config
	s, from, version := new(fulu.BeaconState), like.State.Gloas, config.ForkVersion(types.Fulu)
	s.SetHeze(like.State.AsHeze())
	s.Fork = izar.Fork{PreviousVersion: version, CurrentVersion: version}
	s.LatestExecutionPayloadHeader.BlockHash = from.LatestBlockHash
	genesis := new(fulu.SignedBeaconBlock)
	genesis.Message.Body.SyncAggregate.SyncCommitteeBits = make([]byte, config.SyncCommitteeSize/8)
	s.LatestBlockHeader.BodyRoot = like.root(&genesis.Message.Body)
	genesis.Message.StateRoot = like.root(s)
	like.Genesis, like.State = &versioned.Block{Fulu: genesis}, &versioned.State{Fulu: s}
	return &Fulu{like, rules.New(config)}
}

// First returns the genesis block.
func (f *Fulu) First() *FuluBlock {
	return &FuluBlock{Root: f.root(&f.Genesis.Fulu.Message), Signed: f.Genesis.Fulu, State: f.State}
}

// Build returns a block of Fulu with some blobs, which are all zero. The payload's extra data tells it from others.
func (f *Fulu) Build(parent *FuluBlock, slot types.Slot, blobs int, extra byte) *FuluBlock {
	f.t.Helper()
	before, err := f.rules.Advance(parent.State, slot)
	if err != nil {
		f.t.Fatal(err)
	}
	proposer, _ := f.rules.ProposerAt(before, slot)
	epoch := types.Epoch(uint64(slot) / f.Config.SlotsPerEpoch)
	signed := &fulu.SignedBeaconBlock{Message: fulu.BeaconBlock{Slot: slot, ProposerIndex: proposer, ParentRoot: parent.Root}}
	body := &signed.Message.Body
	body.RandaoReveal = f.RevealOf(proposer, epoch)
	body.Eth1Data = before.Fulu.Eth1Data
	body.SyncAggregate.SyncCommitteeBits = make([]byte, f.Config.SyncCommitteeSize/8)
	body.SyncAggregate.SyncCommitteeSignature = types.BLSSignature{0xc0}
	for range blobs {
		body.BlobKZGCommitments = append(body.BlobKZGCommitments, types.KZGCommitment{0xc0})
	}
	payload := &body.ExecutionPayload
	payload.ParentHash, payload.PrevRandao = before.LatestBlockHash(), before.RandaoMixes()[uint64(epoch)%f.Config.EpochsPerHistoricalVector]
	payload.BlockNumber, payload.GasLimit, payload.ExtraData = uint64(slot), 60_000_000, []byte{extra}
	payload.Timestamp = f.State.GenesisTime() + uint64(slot)*f.Config.SlotDurationMs/1000
	request := signed.Message.NewPayloadRequest(nil)
	if payload.BlockHash, err = execution.BlockHash(f.Config, &izar.ExecutionPayloadEnvelope{
		Payload: request.ExecutionPayload, ParentBeaconBlockRoot: parent.Root,
	}); err != nil {
		f.t.Fatal(err)
	}
	anySignature := rules.Verifiers{BLS: func([]types.BLSPubkey, types.Root, types.BLSSignature) error { return nil }}
	post, err := f.rules.Seal(before, &versioned.Block{Fulu: signed}, anySignature)
	if err != nil {
		f.t.Fatal(err)
	}
	b := &FuluBlock{Root: f.root(&signed.Message), Signed: signed, State: post}
	f.SignBlock(&versioned.Block{Fulu: signed}, nil)
	if blobs == 0 {
		return b
	}
	zeros, proofs := make([][]byte, blobs), make([]types.KZGProof, blobs*da.NumberOfColumns)
	for i := range zeros {
		zeros[i] = make([]byte, 131072)
	}
	for i := range proofs {
		proofs[i] = types.KZGProof{0xc0}
	}
	columns, err := da.Sidecars(slot, b.Root, zeros, proofs)
	if err == nil {
		var toFulu func(*izar.DataColumnSidecar) *fulu.DataColumnSidecar
		toFulu, err = da.ToFulu(f.Config, signed)
		for _, column := range columns {
			b.Columns = append(b.Columns, toFulu(column))
		}
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return b
}
