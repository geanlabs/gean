// Package testchain makes valid chains for tests, of the minimal preset and without real signatures.
package testchain

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	leanpq "leanvm.org/go"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/state"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

const (
	// Validators is how many validators a chain has.
	Validators = 64
	// maxSlot is the last slot that the validators can propose in.
	maxSlot     = 4095
	genesisTime = 1_700_000_000
)

// ConfigYAML returns the minimal preset's config.yaml, with Izar from genesis on.
func ConfigYAML(t testing.TB) []byte {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	data, err := os.ReadFile(filepath.Join(filepath.Dir(file), "../spectest/configs/minimal.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, fork := range []string{"ALTAIR", "BELLATRIX", "CAPELLA", "DENEB", "ELECTRA", "FULU", "GLOAS", "HEZE", "IZAR"} {
		key := []byte("\n" + fork + "_FORK_EPOCH: ")
		data = bytes.Replace(data, append(key, []byte("18446744073709551615")...), append(key, '0'), 1)
	}
	return data
}

// Config returns the config of ConfigYAML.
func Config(t testing.TB) *types.Config {
	t.Helper()
	c, err := types.ParseConfig(ConfigYAML(t))
	if err != nil {
		t.Fatal(err)
	}
	if c.ForkAt(0) != types.Izar {
		t.Fatal("the config does not start with Izar")
	}
	return c
}

// AnySignature verifies nothing.
func AnySignature(xmss.PublicKey, xmss.Message, xmss.Signature) error { return nil }

// Block is a block with all that belongs to it.
type Block struct {
	Root     types.Root
	Signed   *izar.SignedBeaconBlock
	State    *izar.BeaconState
	Envelope *izar.SignedExecutionPayloadEnvelope
	Columns  []*izar.DataColumnSidecar

	parent *Block
}

// Chain makes blocks on a genesis block.
type Chain struct {
	Config  *types.Config
	Genesis *Block

	t      testing.TB
	hasher *state.Hasher
	vrf    *leanpq.VrfKey
}

// New returns a chain of only its genesis block.
func New(t testing.TB) *Chain {
	t.Helper()
	return NewOn(t, types.Hash32{0xee})
}

// NewOn is New for a chain whose first payload is on a given execution block.
func NewOn(t testing.TB, executionGenesis types.Hash32) *Chain {
	t.Helper()
	return newChain(t, executionGenesis, nil)
}

// NewWith is New for validators with the keys that register returns for each. Build cannot make blocks for them.
func NewWith(t testing.TB, register func(index int) (izar.XMSSPubkey, izar.VRFRoot)) *Chain {
	t.Helper()
	return newChain(t, types.Hash32{0xee}, register)
}

func newChain(t testing.TB, executionGenesis types.Hash32, register func(int) (izar.XMSSPubkey, izar.VRFRoot)) *Chain {
	t.Helper()
	c := &Chain{Config: Config(t), t: t}
	c.hasher = state.NewHasher(c.Config)
	var err error
	if c.vrf, err = leanpq.VrfKeyFromSeedPruned([32]byte{1}, 0, maxSlot); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.vrf.Close)
	vrfRoot, err := c.vrf.Root()
	if err != nil {
		t.Fatal(err)
	}

	config := c.Config
	s := &izar.BeaconState{
		GenesisTime: genesisTime, GenesisValidatorsRoot: types.Root{0x99},
		Fork:                         izar.Fork{PreviousVersion: config.ForkVersion(types.Izar), CurrentVersion: config.ForkVersion(types.Izar)},
		BlockRoots:                   make([]types.Root, config.SlotsPerHistoricalRoot),
		StateRoots:                   make([]types.Root, config.SlotsPerHistoricalRoot),
		RandaoMixes:                  make([][32]byte, config.EpochsPerHistoricalVector),
		Slashings:                    make([]types.Gwei, config.EpochsPerSlashingsVector),
		PreviousEpochParticipation:   make([]types.ParticipationFlags, Validators),
		CurrentEpochParticipation:    make([]types.ParticipationFlags, Validators),
		InactivityScores:             make([]uint64, Validators),
		LatestBlockHash:              executionGenesis,
		ProposerLookahead:            make([]types.ValidatorIndex, 2*config.SlotsPerEpoch),
		ExecutionPayloadAvailability: bytes.Repeat([]byte{0xff}, int(config.SlotsPerHistoricalRoot/8)), //nolint:gosec // It is 8.
		BuilderPendingPayments:       make([]izar.BuilderPendingPayment, 2*config.SlotsPerEpoch),
		AttestingSets:                make([]izar.AttestingSet, 3),
	}
	core := make([]types.ValidatorIndex, Validators)
	for i := range core {
		core[i] = types.ValidatorIndex(i) //nolint:gosec // It is small.
		balance := types.Gwei(32_000_000_000)
		s.Validators = append(s.Validators, izar.Validator{
			Version: 1, Pubkey: izar.XMSSPubkey{byte(i + 1)}, VRFRoot: vrfRoot, ExecutionAddress: types.ExecutionAddress{1},
			MaxEffectiveBalance: balance, EffectiveBalance: balance,
			ExitEpoch: types.FarFutureEpoch, WithdrawableEpoch: types.FarFutureEpoch,
		})
		if register != nil {
			s.Validators[i].Pubkey, s.Validators[i].VRFRoot = register(i)
		}
		s.Balances = append(s.Balances, balance)
	}
	// Its bids count once an epoch is finalized.
	s.Builders = []izar.Builder{{Pubkey: izar.XMSSPubkey{0xbb}, Balance: 100_000_000_000, WithdrawableEpoch: types.FarFutureEpoch}}
	for epoch := range s.AttestingSets {
		s.AttestingSets[epoch] = izar.AttestingSet{Epoch: types.Epoch(epoch), Core: core} //nolint:gosec // It is small.
	}
	for range 3 * config.SlotsPerEpoch {
		s.PTCWindow = append(s.PTCWindow, make([]types.ValidatorIndex, config.PTCSizeIzar))
	}

	genesis := &izar.SignedBeaconBlock{}
	genesis.Message.Body.SignedExecutionPayloadBid.Message = s.LatestExecutionPayloadBid
	s.LatestBlockHeader.BodyRoot = c.root(&genesis.Message.Body)
	genesis.Message.StateRoot = c.stateRoot(s)
	c.Genesis = &Block{Root: c.root(&genesis.Message), Signed: genesis, State: s}
	return c
}

func (c *Chain) root(value any) types.Root {
	c.t.Helper()
	root, err := c.Config.SSZ().HashTreeRoot(value)
	if err != nil {
		c.t.Fatal(err)
	}
	return root
}

func (c *Chain) stateRoot(s *izar.BeaconState) types.Root {
	c.t.Helper()
	root, err := c.hasher.Root(s)
	if err != nil {
		c.t.Fatal(err)
	}
	return root
}

// Options says how a block differs from the usual.
type Options struct {
	// Empty leaves the parent's payload out of the chain.
	Empty bool
	// Blobs is how many blobs the payload has.
	Blobs int
	// NoVotes leaves out the votes for the parent.
	NoVotes bool
	// Graffiti makes one block differ from another.
	Graffiti byte
}

// Extend makes blocks for the next count slots. Each has the votes of all of the last slot's attesters.
func (c *Chain) Extend(parent *Block, count int) []*Block {
	c.t.Helper()
	blocks := make([]*Block, count)
	for i := range blocks {
		parent = c.Build(parent, parent.Signed.Message.Slot+1, Options{})
		blocks[i] = parent
	}
	return blocks
}

// Reveal returns the randao reveal of a slot, which is the same for every proposer.
func (c *Chain) Reveal(slot types.Slot) (reveal izar.VRFProof) {
	c.t.Helper()
	proof, err := c.vrf.Proof(uint32(slot)) //nolint:gosec // Proof refuses slots past maxSlot.
	if err != nil {
		c.t.Fatal(err)
	}
	for i := range reveal {
		copy(reveal[i][:], proof[i*40:])
	}
	return reveal
}

// Build makes a block of slot on parent.
func (c *Chain) Build(parent *Block, slot types.Slot, o Options) *Block {
	c.t.Helper()
	config := c.Config
	s := state.Copy(parent.State)
	if err := transition.ProcessSlots(config, c.hasher, s, slot); err != nil {
		c.t.Fatal(err)
	}
	proposer, ok := transition.ProposerAt(config, s, slot)
	if !ok {
		c.t.Fatalf("no proposer for slot %d", slot)
	}
	block := izar.BeaconBlock{Slot: slot, ProposerIndex: proposer, ParentRoot: parent.Root}
	block.Body.Graffiti[0] = o.Graffiti
	block.Body.RandaoReveal = c.Reveal(slot)
	if !o.NoVotes && (parent.Signed.Message.Slot > 0 || slot > 1) {
		block.Body.Attestations = c.votes(s, parent, slot-1, !o.Empty)
	}

	// The withdrawals and the block that the payload builds on depend on whether the parent's is in.
	parentHash := parent.State.LatestBlockHash
	if parent.Envelope != nil && !o.Empty {
		parentHash = parent.Envelope.Message.Payload.BlockHash
	}
	bid := &block.Body.SignedExecutionPayloadBid.Message
	*bid = izar.ExecutionPayloadBid{
		ParentBlockHash: parentHash, ParentBlockRoot: parent.Root,
		PrevRandao: transition.GetRandaoMix(config, s, transition.ComputeEpochAtSlot(config, slot)),
		GasLimit:   60_000_000, BuilderIndex: transition.BuilderIndexSelfBuild, Slot: slot,
		ExecutionRequestsRoot: c.root(&izar.ExecutionRequests{}),
	}
	for range o.Blobs {
		// An empty blob is a polynomial of zeros, whose commitment is the point at infinity.
		bid.BlobKZGCommitments = append(bid.BlobKZGCommitments, types.KZGCommitment{0xc0})
	}
	// The payload has to have the withdrawals that the block finds due.
	due := state.Copy(s)
	if err := transition.ProcessParentExecutionPayload(config, due, &block); err != nil {
		c.t.Fatal(err)
	}
	if err := transition.ProcessWithdrawals(config, due); err != nil {
		c.t.Fatal(err)
	}
	envelope := &izar.SignedExecutionPayloadEnvelope{Message: izar.ExecutionPayloadEnvelope{
		BuilderIndex: transition.BuilderIndexSelfBuild, ParentBeaconBlockRoot: parent.Root,
		Payload: izar.ExecutionPayload{
			ParentHash: parentHash, PrevRandao: bid.PrevRandao, GasLimit: bid.GasLimit, SlotNumber: uint64(slot),
			BlockNumber: uint64(slot), Timestamp: s.GenesisTime + uint64(slot)*config.SlotDurationMs/1000,
			ExtraData: []byte{o.Graffiti}, Withdrawals: due.PayloadExpectedWithdrawals,
		},
	}}
	var err error
	if bid.BlockHash, err = execution.BlockHash(config, &envelope.Message); err != nil {
		c.t.Fatal(err)
	}
	envelope.Message.Payload.BlockHash = bid.BlockHash

	if _, err := transition.ProcessBlock(config, s, &block, AnySignature); err != nil {
		c.t.Fatalf("slot %d: %v", slot, err)
	}
	block.StateRoot = c.stateRoot(s)
	root := c.root(&block)
	envelope.Message.BeaconBlockRoot = root
	if err := transition.CheckExecutionPayloadEnvelope(config, s, &envelope.Message); err != nil {
		c.t.Fatal(err)
	}
	proofs := slices.Repeat([]types.KZGProof{{0xc0}}, o.Blobs*da.NumberOfColumns)
	columns, err := da.Sidecars(slot, root, slices.Repeat([][]byte{make([]byte, 131072)}, o.Blobs), proofs)
	if err != nil {
		c.t.Fatal(err)
	}
	return &Block{
		Root: root, Signed: &izar.SignedBeaconBlock{Message: block}, State: s, Envelope: envelope, Columns: columns, parent: parent,
	}
}

// SingleVotes returns the vote for head of each attester of a slot, as gossip has them.
func (c *Chain) SingleVotes(head *Block, slot types.Slot) []*izar.SingleAttestation {
	c.t.Helper()
	data, committees := c.vote(head.State, head, slot)
	var votes []*izar.SingleAttestation
	for index, committee := range committees {
		for _, attester := range committee {
			votes = append(votes, &izar.SingleAttestation{
				CommitteeIndex: types.CommitteeIndex(index), AttesterIndex: attester, Data: data, //nolint:gosec // It is small.
			})
		}
	}
	return votes
}

// vote returns what the attesters of a slot sign on a chain that ends in head, and who they are.
func (c *Chain) vote(s *izar.BeaconState, head *Block, slot types.Slot) (izar.AttestationData, [][]types.ValidatorIndex) {
	c.t.Helper()
	config := c.Config
	committees, err := transition.GetBeaconCommittees(config, s, slot)
	if err != nil {
		c.t.Fatal(err)
	}
	epoch := transition.ComputeEpochAtSlot(config, slot)
	target := head
	for target.Signed.Message.Slot > transition.ComputeStartSlotAtEpoch(config, epoch) {
		target = target.parent
	}
	source := s.CurrentJustifiedCheckpoint
	if epoch < transition.ComputeEpochAtSlot(config, s.Slot) {
		source = s.PreviousJustifiedCheckpoint
	}
	return izar.AttestationData{
		Slot: slot, BeaconBlockRoot: head.Root, Source: source, Target: izar.Checkpoint{Epoch: epoch, Root: target.Root},
	}, committees
}

// votes returns the attestations that all attesters of a slot make on a chain that ends in head. If they
// attest after its slot, they say whether its payload is in the chain.
func (c *Chain) votes(s *izar.BeaconState, head *Block, slot types.Slot, full bool) []izar.Attestation {
	c.t.Helper()
	data, committees := c.vote(s, head, slot)
	if full && head.Envelope != nil && slot > head.Signed.Message.Slot {
		data.Index = 1
	}
	bits := 0
	committeeBits := make([]byte, (c.Config.MaxCommitteesPerSlot+7)/8)
	for i, committee := range committees {
		bits += len(committee)
		committeeBits[i/8] |= 1 << (i % 8)
	}
	aggregation := make([]byte, bits/8+1)
	for i := range bits + 1 {
		aggregation[i/8] |= 1 << (i % 8)
	}
	return []izar.Attestation{{
		AggregationBits: aggregation, Data: data, CommitteeBits: committeeBits,
		Signature: make([]izar.XMSSSignature, bits),
	}}
}
