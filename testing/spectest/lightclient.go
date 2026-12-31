//go:build spectests

package spectest

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/lightclient"
	"github.com/geanlabs/gean/internal/store"
	transition "github.com/geanlabs/gean/internal/transition/fulu"
	"github.com/geanlabs/gean/internal/transition/rules"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

var lightClient = handlers{
	"light_client/single_merkle_proof": merkleProof,
	"light_client/update_ranking":      updateRanking,
	"light_client/data_collection":     lightClientData,
}

func merkleProof(t *testing.T, c Case) {
	config := caseConfig(t, c)
	var want struct {
		Index  int      `yaml:"leaf_index"`
		Leaf   string   `yaml:"leaf"`
		Branch []string `yaml:"branch"`
	}
	readYAML(t, c, "proof.yaml", &want)
	fork := caseFork(t, c)
	var branch []types.Root
	if want.Index == gloas.ExecutionBlockHashGindex || want.Index == fulu.ExecutionPayloadGindex {
		block, err := versioned.NewBlock(fork)
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case block.Fulu != nil:
			readSSZ(t, config, c, "object", &block.Fulu.Message.Body)
		case block.Gloas != nil:
			readSSZ(t, config, c, "object", &block.Gloas.Message.Body)
		default:
			readSSZ(t, config, c, "object", &block.Heze.Message.Body)
		}
		header, err := lightclient.Header(config, block)
		if err != nil {
			t.Fatal(err)
		}
		leaf := types.Root(header.ExecutionBlockHash)
		branch = header.ExecutionBranch[:]
		if block.Fulu != nil {
			// Light clients of Fulu get the header of the whole payload.
			payload, err := transition.PayloadHeader(config, &block.Fulu.Message.Body.ExecutionPayload)
			if err != nil {
				t.Fatal(err)
			}
			if leaf, err = config.SSZ().HashTreeRoot(payload); err != nil {
				t.Fatal(err)
			}
			branch = branch[len(branch)-len(fulu.LightClientHeader{}.ExecutionBranch):]
		}
		if got := "0x" + hex.EncodeToString(leaf[:]); got != want.Leaf {
			t.Errorf("leaf %s, want %s", got, want.Leaf)
		}
	} else {
		state, err := versioned.NewState(fork)
		if err != nil {
			t.Fatal(err)
		}
		readSSZ(t, config, c, "object", state.Value())
		_, branches, err := lightclient.Prove(rules.New(config), state)
		if err != nil {
			t.Fatal(err)
		}
		switch want.Index {
		case gloas.CurrentSyncCommitteeGindex:
			branch = branches.CurrentSyncCommittee[:]
		case gloas.NextSyncCommitteeGindex:
			branch = branches.NextSyncCommittee[:]
		case gloas.FinalizedRootGindex:
			branch = branches.FinalizedRoot[:]
		case fulu.CurrentSyncCommitteeGindex:
			branch = branches.CurrentSyncCommittee[11-len(want.Branch):]
		case fulu.NextSyncCommitteeGindex:
			branch = branches.NextSyncCommittee[11-len(want.Branch):]
		case fulu.FinalizedRootGindex:
			branch = branches.FinalizedRoot[9-len(want.Branch):]
		default:
			t.Fatalf("no proof of index %d", want.Index)
		}
	}
	var got []string
	for _, hash := range branch {
		got = append(got, "0x"+hex.EncodeToString(hash[:]))
	}
	if !slices.Equal(got, want.Branch) {
		t.Errorf("branch %v, want %v", got, want.Branch)
	}
}

// commitmentsProof checks the branch that the columns of a block have.
func commitmentsProof(t *testing.T, c Case) {
	config := caseConfig(t, c)
	var want struct {
		Index  int      `yaml:"leaf_index"`
		Branch []string `yaml:"branch"`
	}
	readYAML(t, c, "proof.yaml", &want)
	block := new(fulu.SignedBeaconBlock)
	readSSZ(t, config, c, "object", &block.Message.Body)
	toFulu, err := da.ToFulu(config, block)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, hash := range toFulu(new(izar.DataColumnSidecar)).KZGCommitmentsInclusionProof {
		got = append(got, "0x"+hex.EncodeToString(hash[:]))
	}
	if want.Index != fulu.BlobKZGCommitmentsGindex || !slices.Equal(got, want.Branch) {
		t.Errorf("branch %v, want %v at %d", got, want.Branch, want.Index)
	}
}

func updateRanking(t *testing.T, c Case) {
	config := caseConfig(t, c)
	var meta struct {
		Count int `yaml:"updates_count"`
	}
	readYAML(t, c, "meta.yaml", &meta)
	var ranks []lightclient.Rank
	for n := range meta.Count {
		update, name := new(gloas.LightClientUpdate), fmt.Sprintf("updates_%d", n)
		if caseFork(t, c) == types.Fulu {
			older := new(fulu.LightClientUpdate)
			readSSZ(t, config, c, name, older)
			update.AttestedHeader.Beacon, update.FinalizedHeader.Beacon = older.AttestedHeader.Beacon, older.FinalizedHeader.Beacon
			copy(update.NextSyncCommitteeBranch[5:], older.NextSyncCommitteeBranch[:])
			copy(update.FinalityBranch[2:], older.FinalityBranch[:])
			update.SyncAggregate, update.SignatureSlot = older.SyncAggregate, older.SignatureSlot
		} else {
			readSSZ(t, config, c, name, update)
		}
		ranks = append(ranks, lightclient.RankOf(config, update))
	}
	for i := range ranks {
		for j := range ranks {
			if got := ranks[i].Better(ranks[j]); got != (i < j) {
				t.Errorf("update %d is better than %d: %t", i, j, got)
			}
		}
	}
}

// named is an object in a file.
type named struct {
	Digest string `yaml:"fork_digest"`
	Data   string `yaml:"data"`
}

type collectionStep struct {
	NewBlock *named `yaml:"new_block"`
	NewHead  *struct {
		Root   string `yaml:"head_block_root"`
		Checks struct {
			Finalized struct {
				Epoch types.Epoch `yaml:"epoch"`
				Root  string      `yaml:"root"`
			} `yaml:"latest_finalized_checkpoint"`
			Bootstraps []struct {
				Root      string `yaml:"block_root"`
				Bootstrap *named `yaml:"bootstrap"`
			} `yaml:"bootstraps"`
			Best []struct {
				Period uint64 `yaml:"period"`
				Update *named `yaml:"update"`
			} `yaml:"best_updates"`
			Finality   *named `yaml:"latest_finality_update"`
			Optimistic *named `yaml:"latest_optimistic_update"`
		} `yaml:"checks"`
	} `yaml:"new_head"`
}

// collection is a chain that is stored without its states.
type collection struct {
	t      *testing.T
	c      Case
	config *types.Config
	rules  *rules.Rules
	keeper *lightclient.Keeper
	states map[types.Root]*versioned.State
	blocks map[types.Root]*versioned.Block
	// final is the block of the last finalized checkpoint, whose epoch is finalized.Epoch.
	final     types.Root
	finalized izar.Checkpoint
}

func lightClientData(t *testing.T, c Case) {
	config := caseConfig(t, c)
	st := store.New(config, storage.NewInMemoryBackend())
	k := &collection{
		t: t, c: c, config: config, rules: rules.New(config), keeper: lightclient.NewKeeper(config, st),
		states: map[types.Root]*versioned.State{}, blocks: map[types.Root]*versioned.Block{},
	}
	var s *versioned.State
	var genesis *versioned.Block
	var stateRoot *[32]byte
	bits, initial := make([]byte, config.SyncCommitteeSize/8), filepath.Join(c.Dir, "initial_state.ssz_snappy")
	switch caseFork(t, c) {
	case types.Fulu:
		s = &versioned.State{Fulu: readState[fulu.BeaconState](t, config, initial)}
		genesis = &versioned.Block{Fulu: new(fulu.SignedBeaconBlock)}
		genesis.Fulu.Message.Body.SyncAggregate.SyncCommitteeBits = bits
		stateRoot = (*[32]byte)(&genesis.Fulu.Message.StateRoot)
	case types.Gloas:
		s = &versioned.State{Gloas: readState[gloas.BeaconState](t, config, initial)}
		genesis = &versioned.Block{Gloas: new(gloas.SignedBeaconBlock)}
		genesis.Gloas.Message.Body.SignedExecutionPayloadBid.Message = s.Gloas.LatestExecutionPayloadBid
		genesis.Gloas.Message.Body.SyncAggregate.SyncCommitteeBits = bits
		stateRoot = (*[32]byte)(&genesis.Gloas.Message.StateRoot)
	default:
		s = &versioned.State{Heze: readState[heze.BeaconState](t, config, initial)}
		genesis = &versioned.Block{Heze: new(heze.SignedBeaconBlock)}
		genesis.Heze.Message.Body.SignedExecutionPayloadBid.Message = s.Heze.LatestExecutionPayloadBid
		genesis.Heze.Message.Body.SyncAggregate.SyncCommitteeBits = bits
		stateRoot = (*[32]byte)(&genesis.Heze.Message.StateRoot)
	}
	first, err := k.rules.Root(s)
	if err != nil {
		t.Fatal(err)
	}
	*stateRoot = first
	k.final = k.root(genesis)
	k.blocks[k.final], k.states[k.final] = genesis, s
	if err := st.Init(k.final, genesis, s); err != nil {
		t.Fatal(err)
	}
	var steps []collectionStep
	readYAML(t, c, "steps.yaml", &steps)
	for n, step := range steps {
		if step.NewBlock != nil {
			var slot uint64
			if _, err := fmt.Sscanf(step.NewBlock.Data, "block_%d_", &slot); err != nil {
				t.Fatal(err)
			}
			block, err := versioned.NewBlock(config.ForkAt(types.Epoch(slot / config.SlotsPerEpoch)))
			if err != nil {
				t.Fatal(err)
			}
			readSSZ(t, config, c, step.NewBlock.Data, block.Value())
			root, parent := k.root(block), k.states[block.Header().ParentRoot]
			if k.states[root], err = k.rules.Apply(parent, block, meta{}.verifiers()); err != nil {
				t.Fatalf("step %d: %v", n, err)
			}
			k.blocks[root] = block
			if err := st.PutBlock(root, block); err != nil {
				t.Fatal(err)
			}
			if err := k.keeper.Add(k.rules, root, block, parent); err != nil {
				t.Fatalf("step %d: %v", n, err)
			}
			continue
		}
		k.newHead(n, &step)
	}
}

func (k *collection) root(b *versioned.Block) types.Root {
	k.t.Helper()
	root, err := k.config.SSZ().HashTreeRoot(b.Message())
	if err != nil {
		k.t.Fatal(err)
	}
	return root
}

// chain returns the blocks from one up to another, oldest first.
func (k *collection) chain(from, to types.Root) (chain []lightclient.Place) {
	for root := to; ; root = k.blocks[root].Header().ParentRoot {
		chain = append(chain, lightclient.Place{Slot: k.blocks[root].Slot(), Root: root})
		if root == from {
			slices.Reverse(chain)
			return chain
		}
	}
}

func (k *collection) newHead(n int, step *collectionStep) {
	t, checks := k.t, &step.NewHead.Checks
	var head types.Root
	digits, err := hex.DecodeString(strings.TrimPrefix(step.NewHead.Root, "0x"))
	if err != nil || copy(head[:], digits) != 32 {
		t.Fatalf("head %s", step.NewHead.Root)
	}
	if _, finalized := k.states[head].Checkpoints(); finalized.Epoch > k.finalized.Epoch {
		if err := k.keeper.Settle(k.chain(k.final, finalized.Root)); err != nil {
			t.Fatalf("step %d: %v", n, err)
		}
		k.final, k.finalized = finalized.Root, finalized
	}
	if got := fmt.Sprintf("0x%x", k.finalized.Root); got != checks.Finalized.Root || k.finalized.Epoch != checks.Finalized.Epoch {
		t.Fatalf("step %d: finalized %s of epoch %d, want %+v", n, got, k.finalized.Epoch, checks.Finalized)
	}

	chain := k.chain(k.final, head)[1:]
	// Finalized blocks have no states any more.
	state := func(root types.Root) (*versioned.State, error) {
		if k.blocks[root].Slot() < k.blocks[k.final].Slot() {
			return nil, fmt.Errorf("the state of slot %d is gone", k.blocks[root].Slot())
		}
		return k.states[root], nil
	}
	for _, b := range checks.Bootstraps {
		for root := range k.blocks {
			if fmt.Sprintf("0x%x", root) == b.Root {
				got, err := k.keeper.Bootstrap(k.rules, root, state)
				k.compare(n, "bootstrap", b.Bootstrap, got, got == nil, err)
			}
		}
	}
	for _, b := range checks.Best {
		got, err := k.keeper.Best(k.rules, b.Period, chain, state)
		k.compare(n, fmt.Sprintf("best update of period %d", b.Period), b.Update, got, got == nil, err)
	}
	finality, err := k.keeper.Finality(k.rules, chain, state)
	k.compare(n, "finality update", checks.Finality, finality, finality == nil, err)
	optimistic, err := k.keeper.Optimistic(chain)
	k.compare(n, "optimistic update", checks.Optimistic, optimistic, optimistic == nil, err)
}

func (k *collection) compare(n int, what string, want *named, got any, none bool, err error) {
	k.t.Helper()
	if err != nil {
		k.t.Fatalf("step %d: %s: %v", n, what, err)
	}
	if none || want == nil {
		if none != (want == nil) {
			k.t.Errorf("step %d: %s is there: %t, want %+v", n, what, !none, want)
		}
		return
	}
	got, err = k.keeper.OfItsFork(got)
	if err != nil || got == nil {
		k.t.Fatalf("step %d: %s: %v, %v", n, what, got, err)
	}
	encoded, err := k.config.SSZ().MarshalSSZ(got)
	if err != nil {
		k.t.Fatal(err)
	}
	if !bytes.Equal(encoded, readSnappy(k.t, filepath.Join(k.c.Dir, want.Data+".ssz_snappy"))) {
		k.t.Errorf("step %d: %s is not %s", n, what, want.Data)
	}
}
