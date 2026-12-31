package validate

import (
	"bytes"
	"errors"
	"testing"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/transition/rules"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
)

// newChecker returns a checker of a chain that is one block, of slot 0, whose payload timeliness
// committee has validators 0 and 1. It takes any signature.
func newChecker(t *testing.T) (*Checker, types.Root) {
	t.Helper()
	c := testchain.Config(t)
	window := make([][]types.ValidatorIndex, 3*c.SlotsPerEpoch)
	for slot := range window {
		window[slot] = make([]types.ValidatorIndex, c.PTCSizeIzar)
		window[slot][1] = 1
	}
	anchor := &izar.BeaconState{
		Validators: make([]izar.Validator, 3), RandaoMixes: make([][32]byte, c.EpochsPerHistoricalVector),
		AttestingSets: []izar.AttestingSet{{Core: []types.ValidatorIndex{0, 1}}}, PTCWindow: window,
	}
	block := &izar.SignedBeaconBlock{}
	var err error
	if block.Message.StateRoot, err = c.SSZ().HashTreeRoot(anchor); err != nil {
		t.Fatal(err)
	}
	root, err := c.SSZ().HashTreeRoot(&block.Message)
	if err != nil {
		t.Fatal(err)
	}
	anySignature := func(xmss.PublicKey, xmss.Message, xmss.Signature) error { return nil }
	chain, err := importer.New(c, store.New(c, storage.NewInMemoryBackend()), &versioned.Block{Izar: block}, &versioned.State{Izar: anchor}, anySignature)
	if err != nil {
		t.Fatal(err)
	}
	return New(c, chain, rules.Verifiers{XMSS: anySignature}), root
}

// Two votes of a validator may both be with a worker at once. Only the first to come back counts, and
// one that fails there leaves the other its place.
func TestAcceptOnce(t *testing.T) {
	c, root := newChecker(t)
	message := &versioned.PayloadAttestationMessage{Izar: &izar.PayloadAttestationMessage{
		ValidatorIndex: 1, Data: izar.PayloadAttestationData{BeaconBlockRoot: root},
	}}
	first, err := c.PayloadAttestationMessage(message, 0)
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.PayloadAttestationMessage(message, 0)
	if err != nil {
		t.Fatalf("a vote that was not accepted yet kept another out: %v", err)
	}
	if err := errors.Join(first.Verify(), second.Verify(), second.Accept()); err != nil {
		t.Fatal(err)
	}
	if err := first.Accept(); !errors.Is(err, ErrSeen) || Rejected(err) {
		t.Errorf("second vote accepted: err = %v, want %v, and not the sender's fault", err, ErrSeen)
	}
	if _, err := c.PayloadAttestationMessage(message, 0); !errors.Is(err, ErrSeen) {
		t.Errorf("third vote: err = %v, want %v", err, ErrSeen)
	}
}

func TestPruneKeepsWhatStillCounts(t *testing.T) {
	c, _ := newChecker(t)
	slot := types.Slot(40)
	if err := c.chain.OnTick(uint64(slot) * c.config.SlotDurationMs); err != nil {
		t.Fatal(err)
	}
	for _, s := range []types.Slot{slot, slot - 1, slot - 20} {
		c.payloadAttestations[slotVote{slot: s}] = true
		c.preferences[preferencesKey{slot: s}] = &versioned.Preferences{}
		epoch := types.Epoch(uint64(s) / c.config.SlotsPerEpoch)
		c.attestations[epochVote{epoch: epoch}] = true
		c.aggregators[epochVote{epoch: epoch}] = true
		c.aggregates[committeeVote{data: izar.AttestationData{Slot: s, Target: izar.Checkpoint{Epoch: epoch}}}] = seenBits{{1}}
		c.syncMessages[syncVote{slot: s}] = true
		c.contributionAggregators[syncVote{slot: s}] = true
		c.contributions[syncPart{slot: s}] = seenBits{{1}}
	}
	c.Prune()
	if len(c.payloadAttestations) != 2 || len(c.preferences) != 2 || len(c.attestations) != 2 {
		t.Errorf("%d payload votes, %d preferences and %d attestations left, want 2 of each",
			len(c.payloadAttestations), len(c.preferences), len(c.attestations))
	}
	for name, left := range map[string]int{
		"aggregators": len(c.aggregators), "aggregates": len(c.aggregates), "sync committee messages": len(c.syncMessages),
		"contribution aggregators": len(c.contributionAggregators), "contributions": len(c.contributions),
	} {
		if left != 2 {
			t.Errorf("%d %s left, want 2", left, name)
		}
	}
}

// What is signed with BLS has nothing to say in Izar. Who sends it for a slot of Izar breaks the rules if the message
// has a topic there, but what comes a little late does not.
func TestBLSInIzar(t *testing.T) {
	c, root := newChecker(t)
	var genesisMs uint64
	// The vote is good but for its fork. With two validators, most slots have an empty committee.
	vote := izar.AttestationData{BeaconBlockRoot: root, Target: izar.Checkpoint{Root: root}}
	var attester types.ValidatorIndex
	for ; ; vote.Slot++ {
		committees, err := c.rules.Committees(c.chain.RecentState(root), vote.Slot)
		if err != nil {
			t.Fatal(err)
		}
		if len(committees) != 1 {
			t.Fatalf("%d committees, want 1", len(committees))
		}
		if len(committees[0]) > 0 {
			attester = committees[0][0]
			break
		}
	}
	voteMs := uint64(vote.Slot) * c.config.SlotDurationMs
	for _, tt := range []struct {
		name     string
		check    func() (*Pending, error)
		rejected bool
	}{
		{"attestation", func() (*Pending, error) {
			return c.Attestation(&versioned.SingleAttestation{BLS: &heze.SingleAttestation{AttesterIndex: attester, Data: vote}}, uint64(vote.Slot), voteMs)
		}, true},
		{"aggregate", func() (*Pending, error) {
			signed := &heze.SignedAggregateAndProof{}
			signed.Message.Aggregate = heze.Attestation{Data: vote, CommitteeBits: []byte{1}}
			return c.AggregateAndProof(signed, voteMs)
		}, true},
		{"bid", func() (*Pending, error) {
			return c.ExecutionPayloadBid(&versioned.Bid{BLS: &heze.SignedExecutionPayloadBid{}}, genesisMs)
		}, true},
		{"preferences", func() (*Pending, error) {
			signed := &heze.SignedProposerPreferences{}
			signed.Message.ProposalSlot = 1
			return c.ProposerPreferences(&versioned.Preferences{BLS: signed}, genesisMs)
		}, false},
		{"proposer slashing", func() (*Pending, error) {
			return c.ProposerSlashing(&versioned.ProposerSlashing{BLS: &heze.ProposerSlashing{}})
		}, false},
		{"attester slashing", func() (*Pending, error) {
			slashing := &heze.AttesterSlashing{}
			slashing.Attestation1.AttestingIndices = []types.ValidatorIndex{0}
			slashing.Attestation2.AttestingIndices = []types.ValidatorIndex{0}
			return c.AttesterSlashing(&versioned.AttesterSlashing{BLS: slashing}, genesisMs)
		}, false},
		{"exit", func() (*Pending, error) { return c.VoluntaryExit(&heze.SignedVoluntaryExit{}, genesisMs) }, false},
		{"credential change", func() (*Pending, error) { return c.BLSToExecutionChange(&heze.SignedBLSToExecutionChange{}) }, false},
		{"sync committee message", func() (*Pending, error) {
			return c.SyncCommitteeMessage(&heze.SyncCommitteeMessage{BeaconBlockRoot: root}, 0, genesisMs)
		}, false},
		{"contribution", func() (*Pending, error) {
			return c.ContributionAndProof(&heze.SignedContributionAndProof{}, genesisMs)
		}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.check()
			if err == nil || errors.Is(err, ErrSeen) || Rejected(err) != tt.rejected {
				t.Errorf("err = %v, want one that rejects the message: %t", err, tt.rejected)
			}
		})
	}
}

// The topics of Izar are joined before it starts, so a vote on one that is too early is not its sender's fault.
func TestAttestationBeforeIzar(t *testing.T) {
	c, root := newChecker(t)
	later, err := types.ParseConfig(bytes.Replace(testchain.ConfigYAML(t), []byte("\nIZAR_FORK_EPOCH: 0"), []byte("\nIZAR_FORK_EPOCH: 1"), 1))
	if err != nil {
		t.Fatal(err)
	}
	c.config = later
	vote := &izar.SingleAttestation{Data: izar.AttestationData{BeaconBlockRoot: root, Target: izar.Checkpoint{Root: root}}}
	if _, err := c.Attestation(&versioned.SingleAttestation{Izar: vote}, 0, 0); err == nil || errors.Is(err, ErrSeen) || Rejected(err) {
		t.Errorf("err = %v, want one that ignores the vote", err)
	}
}

// newChain returns a chain of testchain, a checker of it, and what imports a block of it.
func newChain(t *testing.T) (*testchain.Chain, *Checker, func(*testchain.Block)) {
	t.Helper()
	c := testchain.New(t)
	chain, err := importer.New(c.Config, store.New(c.Config, storage.NewInMemoryBackend()), &versioned.Block{Izar: c.Genesis.Signed},
		&versioned.State{Izar: c.Genesis.State}, testchain.AnySignature)
	if err != nil {
		t.Fatal(err)
	}
	return c, New(c.Config, chain, rules.Verifiers{XMSS: testchain.AnySignature}), func(b *testchain.Block) {
		t.Helper()
		store := chain.ForkChoice()
		if err := chain.OnTick(store.SlotStartMs(max(b.Signed.Message.Slot, store.CurrentSlot()))); err != nil {
			t.Fatal(err)
		}
		if err := chain.OnBlock(&versioned.Block{Izar: b.Signed}); err != nil {
			t.Fatal(err)
		}
	}
}

// Branches have other committees, and an honest vote for one that is not the head's is no reason to blame a peer.
func TestVotesOfEveryBranch(t *testing.T) {
	c, checker, add := newChain(t)
	perEpoch := types.Slot(c.Config.SlotsPerEpoch)
	extend := func(parent *testchain.Block, from, to types.Slot, graffiti byte) *testchain.Block {
		for slot := from; slot <= to; slot++ {
			parent = c.Build(parent, slot, testchain.Options{Empty: true, NoVotes: true, Graffiti: graffiti})
			add(parent)
		}
		return parent
	}
	trunk := extend(c.Genesis, 1, perEpoch, 0)
	last := 4 * perEpoch
	// The second branch leaves out a slot, so that it has other randomness from there on.
	tips := []*testchain.Block{extend(trunk, perEpoch+1, last, 1), extend(trunk, perEpoch+2, last, 2)}
	nowMs := checker.chain.ForkChoice().SlotStartMs(last)
	for n, tip := range tips {
		votes := c.SingleVotes(tip, last)
		if len(votes) == 0 {
			t.Fatal("nobody votes")
		}
		for _, vote := range votes {
			if _, err := checker.Attestation(&versioned.SingleAttestation{Izar: vote}, 0, nowMs); err != nil {
				t.Errorf("branch %d, validator %d: %v", n, vote.AttesterIndex, err)
			}
		}
	}
}

// A bid builds on the payload of its parent block or on the last one before it, once that is verified.
func TestParentGasLimit(t *testing.T) {
	c, checker, add := newChain(t)
	full := c.Build(c.Genesis, 1, testchain.Options{})
	add(full)
	bid := &izar.ExecutionPayloadBid{ParentBlockRoot: full.Root, ParentBlockHash: full.Envelope.Message.Payload.BlockHash}
	if _, err := checker.parentGasLimit(bid, &versioned.State{Izar: full.State}); err == nil {
		t.Error("a bid may build on a payload that is not verified")
	}
	envelope := &versioned.Envelope{Izar: full.Envelope}
	if _, err := checker.chain.CheckExecutionPayloadEnvelope(envelope); err != nil {
		t.Fatal(err)
	}
	if err := checker.chain.OnPayloadStatus(envelope, execution.PayloadStatus{Validity: execution.Valid}); err != nil {
		t.Fatal(err)
	}
	// Nobody has the payload of the next block.
	next := c.Build(full, 2, testchain.Options{})
	add(next)
	for _, parent := range []*testchain.Block{full, next} {
		bid.ParentBlockRoot = parent.Root
		got, err := checker.parentGasLimit(bid, &versioned.State{Izar: parent.State})
		if want := full.Envelope.Message.Payload.GasLimit; err != nil || got != want {
			t.Errorf("on the block of slot %d: gas limit %d, %v, want %d", parent.Signed.Message.Slot, got, err, want)
		}
	}
}

// A column that is as old as the finalized block is late, which is not its sender's fault.
func TestFinalizedColumn(t *testing.T) {
	c, root := newChecker(t)
	if _, err := c.DataColumnSidecar(&izar.DataColumnSidecar{BeaconBlockRoot: root}, 0, 0); err == nil || errors.Is(err, ErrSeen) || Rejected(err) {
		t.Errorf("err = %v, want one that ignores the column", err)
	}
}

func TestCovers(t *testing.T) {
	seen := seenBits{{0b0011, 0}, {0b1100, 1}}
	for _, tt := range []struct {
		voters []byte
		want   bool
	}{
		{[]byte{0b0001, 0}, true},
		{[]byte{0b1100, 1}, true},
		{[]byte{0b0111, 0}, false}, // no single one has them all
		{[]byte{0b0011, 1}, false},
		{[]byte{0b0001}, false},
	} {
		if got := seen.covers(tt.voters); got != tt.want {
			t.Errorf("covers(%b) = %t, want %t", tt.voters, got, tt.want)
		}
	}
}

func TestMarkAggregate(t *testing.T) {
	aggregators, aggregates := map[string]bool{}, map[string]seenBits{}
	for _, tt := range []struct {
		by, vote string
		voters   byte
		want     error
	}{
		{"a", "v", 0b0011, nil},
		{"a", "v", 0b0111, ErrSeen},
		{"b", "v", 0b0001, ErrSeen},
		{"b", "v", 0b0110, nil},
		{"c", "v", 0b0110, ErrSeen},
		{"c", "w", 0b0110, nil},
	} {
		if err := markAggregate(aggregators, tt.by, aggregates, tt.vote, []byte{tt.voters}); !errors.Is(err, tt.want) {
			t.Errorf("aggregate %04b of %s by %s: %v, want %v", tt.voters, tt.vote, tt.by, err, tt.want)
		}
	}
}
