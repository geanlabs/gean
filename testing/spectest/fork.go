//go:build spectests

package spectest

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/store"
	shared "github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/transition/gloas"
	"github.com/geanlabs/gean/internal/transition/heze"
	"github.com/geanlabs/gean/internal/transition/rules"
	"github.com/geanlabs/gean/internal/types"
	fulutypes "github.com/geanlabs/gean/internal/types/fulu"
	gloastypes "github.com/geanlabs/gean/internal/types/gloas"
	hezetypes "github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// upgrade returns the handler that makes a fork's first state of a case's last one of the fork before.
func upgrade[S, P any](upgrade func(*types.Config, *S) (*P, error)) func(*testing.T, Case) {
	return func(t *testing.T, c Case) {
		config := caseConfig(t, c)
		post, err := upgrade(config, readState[S](t, config, filepath.Join(c.Dir, "pre.ssz_snappy")))
		if err != nil {
			t.Fatal(err)
		}
		checkState(t, config, post, readSnappy(t, filepath.Join(c.Dir, "post.ssz_snappy")))
	}
}

func upgradeToGloas(config *types.Config, pre *fulutypes.BeaconState) (*gloastypes.BeaconState, error) {
	return gloas.UpgradeToGloas(config, new(heze.CommitteeCache), pre)
}

func upgradeToHeze(config *types.Config, pre *gloastypes.BeaconState) (*hezetypes.BeaconState, error) {
	return heze.UpgradeToHeze(config, pre), nil
}

// verifiers are for the case's signatures.
func (m meta) verifiers() rules.Verifiers {
	return rules.Verifiers{BLS: m.hezeVerifier(), XMSS: m.verifier()}
}

// newState is versioned.NewState, but also makes one of Fulu.
func newState(fork types.Fork) (*versioned.State, error) {
	if fork == types.Fulu {
		return &versioned.State{Fulu: new(fulutypes.BeaconState)}, nil
	}
	return versioned.NewState(fork)
}

// newBlock is versioned.NewBlock, but also makes one of Fulu.
func newBlock(fork types.Fork) (*versioned.Block, error) {
	if fork == types.Fulu {
		return &versioned.Block{Fulu: new(fulutypes.SignedBeaconBlock)}, nil
	}
	return versioned.NewBlock(fork)
}

// readVersioned decodes the case's pre state, of a fork.
func readVersioned(t *testing.T, config *types.Config, c Case, fork types.Fork) *versioned.State {
	t.Helper()
	s, err := newState(fork)
	if err != nil {
		t.Fatal(err)
	}
	readSSZ(t, config, c, "pre", s.Value())
	return s
}

// caseFork returns the fork that the case is of.
func caseFork(t *testing.T, c Case) types.Fork {
	t.Helper()
	for fork := types.Fulu; fork <= types.Izar; fork++ {
		if fork.String() == c.Fork {
			return fork
		}
	}
	t.Fatalf("unknown fork %q", c.Fork)
	return 0
}

// checkVersioned is checkState for a state of any fork.
func checkVersioned(t *testing.T, config *types.Config, s *versioned.State, want []byte) {
	t.Helper()
	switch {
	case s.Fulu != nil:
		checkState(t, config, s.Fulu, want)
	case s.Gloas != nil:
		checkState(t, config, s.Gloas, want)
	case s.Heze != nil:
		checkState(t, config, s.Heze, want)
	default:
		checkState(t, config, s.Izar, want)
	}
}

// slots advances the state by the number of slots in the case's slots.yaml.
func slots(t *testing.T, c Case) {
	config := caseConfig(t, c)
	data, err := os.ReadFile(filepath.Join(c.Dir, "slots.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var count types.Slot
	if err := yaml.Unmarshal(data, &count); err != nil {
		t.Fatalf("slots.yaml: %v", err)
	}
	s := readVersioned(t, config, c, caseFork(t, c))
	if s, err = rules.New(config).Advance(s, s.Slot()+count); err != nil {
		t.Fatal(err)
	}
	checkVersioned(t, config, s, readSnappy(t, filepath.Join(c.Dir, "post.ssz_snappy")))
}

// blocks applies the case's blocks in turn.
func blocks(t *testing.T, c Case) {
	config, fork, meta := caseConfig(t, c), caseFork(t, c), readMeta(t, c)
	applyBlocks(t, config, c, readVersioned(t, config, c, fork), 0, func(int) types.Fork { return fork }, meta)
}

// applyBlocks applies the case's blocks, advances the state to a slot that is later, and compares it with the case's
// post. Without one, the last block is not valid.
func applyBlocks(t *testing.T, config *types.Config, c Case, s *versioned.State, end types.Slot, fork func(int) types.Fork, m meta) {
	t.Helper()
	if m.BlocksCount == nil {
		t.Fatal("meta.yaml has no blocks_count")
	}
	post := filepath.Join(c.Dir, "post.ssz_snappy")
	_, statErr := os.Stat(post)
	invalid, r := errors.Is(statErr, fs.ErrNotExist), rules.New(config)
	if invalid && *m.BlocksCount == 0 {
		t.Fatal("no post, and no block to refuse")
	}
	for i := range *m.BlocksCount {
		block, err := newBlock(fork(i))
		if err != nil {
			t.Fatal(err)
		}
		// A block over one of its lists' limits is invalid because it does not decode.
		err = config.SSZ().UnmarshalSSZ(block.Value(), readSnappy(t, filepath.Join(c.Dir, fmt.Sprintf("blocks_%d.ssz_snappy", i))))
		if err == nil {
			var next *versioned.State
			if next, err = r.Apply(s, block, m.verifiers()); err == nil {
				advanced, err := r.Advance(s, block.Slot())
				if err != nil {
					t.Fatal(err)
				}
				// The state that a block is applied to stays as it is, so it can serve again.
				for range 2 {
					if _, err := r.Apply(advanced, block, m.verifiers()); err != nil {
						t.Fatalf("block %d on the state advanced to its slot: %v", i, err)
					}
				}
				s = next
			}
		}
		if refuse := invalid && i == *m.BlocksCount-1; (err != nil) != refuse {
			t.Fatalf("block %d: %v, want an error: %v", i, err, refuse)
		}
	}
	if invalid {
		return
	}
	s, err := r.Advance(s, end)
	if err != nil {
		t.Fatal(err)
	}
	checkVersioned(t, config, s, readSnappy(t, post))
}

// transitionTo returns the handler that applies the case's blocks to a state of the fork before, up to and over the
// start of fork.
func transitionTo(fork types.Fork) func(*testing.T, Case) {
	return func(t *testing.T, c Case) {
		meta := readMeta(t, c)
		if meta.BlocksCount == nil || meta.ForkEpoch == nil {
			t.Fatal("meta.yaml has no blocks_count or no fork_epoch")
		}
		config := forkConfig(t, c, fork, *meta.ForkEpoch)
		of := func(block int) types.Fork {
			if meta.ForkBlock != nil && block <= *meta.ForkBlock {
				return fork - 1
			}
			return fork
		}
		// The node does not follow Fulu.
		if fork > types.Gloas {
			importAcross(t, config, c, fork, of, meta)
		}
		start := types.Slot(uint64(*meta.ForkEpoch) * config.SlotsPerEpoch)
		applyBlocks(t, config, c, readVersioned(t, config, c, fork-1), start, of, meta)
	}
}

// forkConfig is the preset's default config on a network where fork starts at epoch, those before it at 0, and those
// after it never.
func forkConfig(t *testing.T, c Case, fork types.Fork, epoch types.Epoch) *types.Config {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("configs", c.Preset+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]yaml.Node
	if err := yaml.Unmarshal(data, &values); err != nil {
		t.Fatal(err)
	}
	for f := types.Altair; f <= types.Izar; f++ {
		start := types.Epoch(0)
		if f == fork {
			start = epoch
		} else if f > fork {
			start = types.FarFutureEpoch
		}
		var node yaml.Node
		if err := node.Encode(uint64(start)); err != nil {
			t.Fatal(err)
		}
		values[strings.ToUpper(f.String())+"_FORK_EPOCH"] = node
	}
	if data, err = yaml.Marshal(values); err != nil {
		t.Fatal(err)
	}
	config, err := types.ParseConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	return config
}

// importAcross feeds the case's blocks to an importer, and then opens its store again. A case that does not start at
// genesis has no block to start from.
func importAcross(t *testing.T, config *types.Config, c Case, fork types.Fork, of func(int) types.Fork, m meta) {
	t.Helper()
	anchor := readVersioned(t, config, c, fork-1)
	if anchor.Slot() != 0 {
		return
	}
	parent, err := newBlock(fork - 1)
	if err != nil {
		t.Fatal(err)
	}
	root, err := config.SSZ().HashTreeRoot(anchor.Value())
	if err != nil {
		t.Fatal(err)
	}
	if parent.Gloas != nil {
		parent.Gloas.Message.StateRoot = root
	} else {
		parent.Heze.Message.StateRoot = root
	}
	*parent.Bid() = *anchor.LatestBid()
	st := store.New(config, storage.NewInMemoryBackend())
	i, err := importer.New(config, st, parent, anchor, m.verifier())
	if err != nil {
		t.Fatal(err)
	}
	i.VerifyBLS = m.hezeVerifier()
	_, statErr := os.Stat(filepath.Join(c.Dir, "post.ssz_snappy"))
	invalid, last, full := errors.Is(statErr, fs.ErrNotExist), types.Root{}, false
	for n := range *m.BlocksCount {
		block, err := newBlock(of(n))
		if err != nil {
			t.Fatal(err)
		}
		readSSZ(t, config, c, fmt.Sprintf("blocks_%d", n), block.Value())
		if err := i.OnTick(i.ForkChoice().SlotStartMs(block.Slot())); err != nil {
			t.Fatal(err)
		}
		// The case does not have the payloads that its blocks build on.
		if on := block.Header().ParentRoot; n > 0 && block.Bid().ParentBlockHash == parent.Bid().BlockHash && !i.ForkChoice().PayloadVerified(on) {
			full = true
			if err := i.ForkChoice().OnPayload(on, true); err != nil {
				t.Fatal(err)
			}
		}
		if !invalid {
			checkTransition(t, i, block, m.BLSSetting != signaturesIgnored)
			if of(n) != parent.Fork() {
				checkVoteAcross(t, config, i, block.Slot())
			}
			checker := validate.New(config, i, m.verifiers())
			pending, err := checker.BeaconBlock(block, i.ForkChoice().SlotStartMs(block.Slot()))
			if got, reason := outcome(pending, err); got != "valid" {
				t.Errorf("block %d from gossip: %s, %v", n, got, reason)
			}
		}
		voted := 0
		i.Voted = func([]types.ValidatorIndex, types.Slot) { voted++ }
		err = i.OnBlock(block)
		if refuse := invalid && n == *m.BlocksCount-1; (err != nil) != refuse {
			t.Fatalf("import block %d: %v, want an error: %v", n, err, refuse)
		}
		if err != nil {
			continue
		}
		// Each vote counts, but for those from before Izar in Izar.
		want := 0
		for _, attestation := range block.Attestations() {
			if of(n) < types.Izar || attestation.Data().Target.Epoch >= *m.ForkEpoch {
				want++
			}
		}
		if voted != want {
			t.Errorf("block %d: %d attestations count, want %d", n, voted, want)
		}
		root, err := config.SSZ().HashTreeRoot(block.Message())
		if err != nil {
			t.Fatal(err)
		}
		// The first state of an epoch is what the others are rebuilt from.
		epoch := func(b *versioned.Block) uint64 { return uint64(b.Slot()) / config.SlotsPerEpoch }
		if stored, err := st.State(block.Slot(), root); err != nil || (stored != nil) != (epoch(block) > epoch(parent)) {
			t.Errorf("block %d of epoch %d after one of epoch %d: its state is stored: %t, %v", n, epoch(block), epoch(parent), stored != nil, err)
		}
		parent, last = block, root
	}
	if !invalid {
		s, err := i.State(last)
		if err != nil {
			t.Fatal(err)
		}
		if encoded, err := config.SSZ().MarshalSSZ(s.Value()); err != nil || !bytes.Equal(encoded, readSnappy(t, filepath.Join(c.Dir, "post.ssz_snappy"))) {
			t.Errorf("the imported head has another state than the case's post: %v", err)
		}
	}
	if justified, err := i.State(i.ForkChoice().Justified().Root); err != nil {
		t.Error(err)
	} else if justified.Izar == nil {
		// A slashing from before Izar counts by a state from before it, also once the clock is in Izar.
		i.VerifyBLS = func([]types.BLSPubkey, types.Root, types.BLSSignature) error { return nil }
		slashing := &hezetypes.AttesterSlashing{}
		slashing.Attestation1.AttestingIndices = []types.ValidatorIndex{0}
		slashing.Attestation2.AttestingIndices = []types.ValidatorIndex{0}
		slashing.Attestation2.Data.BeaconBlockRoot[0] = 1
		if err := i.OnAttesterSlashing(&versioned.AttesterSlashing{BLS: slashing}); err != nil {
			t.Errorf("slashing from before Izar at slot %d: %v", i.ForkChoice().CurrentSlot(), err)
		}
		i.VerifyBLS = m.hezeVerifier()
	}
	if !full {
		restart(t, config, st, i)
	}
}

// checkVoteAcross checks votes of slot, the head's fork being the one before. They are signed for their own.
func checkVoteAcross(t *testing.T, config *types.Config, i *importer.Importer, slot types.Slot) {
	t.Helper()
	head, epoch := i.ForkChoice().Head().Root, types.Epoch(uint64(slot)/config.SlotsPerEpoch)
	s, err := i.EpochState(head, epoch)
	if err != nil {
		t.Fatal(err)
	}
	committees, err := i.Rules().Committees(s, slot)
	if err != nil {
		t.Fatal(err)
	}
	attester, subnet := committees[0][0], uint64(len(committees))*(uint64(slot)%config.SlotsPerEpoch)%validate.AttestationSubnetCount
	data := izar.AttestationData{Slot: slot, BeaconBlockRoot: head, Target: izar.Checkpoint{Epoch: epoch, Root: head}}
	vote := &versioned.SingleAttestation{BLS: &hezetypes.SingleAttestation{AttesterIndex: attester, Data: data}}
	var genesisRoot types.Root
	if s.Izar != nil {
		vote, subnet = &versioned.SingleAttestation{Izar: &izar.SingleAttestation{AttesterIndex: attester, Data: data}}, 0
		genesisRoot = s.Izar.GenesisValidatorsRoot
	} else {
		genesisRoot = s.AsHeze().GenesisValidatorsRoot
	}
	var want [32]byte
	signed := 0
	wants := func(object types.Root, domainType byte) {
		domain := shared.ComputeDomain([4]byte{domainType}, config.ForkVersion(s.Fork()), genesisRoot)
		want, signed = sha256.Sum256(append(object[:], domain[:]...)), 0
	}
	check := func(got []byte) error {
		if signed++; !bytes.Equal(got, want[:]) {
			return errors.New("signed for another fork")
		}
		return nil
	}
	checker := validate.New(config, i, rules.Verifiers{
		BLS: func(_ []types.BLSPubkey, message types.Root, _ types.BLSSignature) error { return check(message[:]) },
		XMSS: func(_ xmss.PublicKey, message xmss.Message, _ xmss.Signature) error {
			return check(message[:len(want)])
		},
	})
	root, err := config.SSZ().HashTreeRoot(&data)
	if err != nil {
		t.Fatal(err)
	}
	wants(root, 1)
	pending, err := checker.Attestation(vote, subnet, i.ForkChoice().SlotStartMs(slot))
	if got, reason := outcome(pending, err); got != "valid" || signed != 1 {
		t.Errorf("vote of slot %d, the first of %s: %s, %v", slot, s.Fork(), got, reason)
	}
	if s.Izar != nil {
		return
	}
	member := heze.SyncSubcommittee(config, s.AsHeze(), slot, 0)[0]
	index := slices.IndexFunc(s.AsHeze().Validators, func(v hezetypes.Validator) bool { return v.Pubkey == member })
	message := &hezetypes.SyncCommitteeMessage{Slot: slot, BeaconBlockRoot: head, ValidatorIndex: types.ValidatorIndex(index)} //nolint:gosec // an index of the list
	wants(head, 7)
	pending, err = checker.SyncCommitteeMessage(message, 0, i.ForkChoice().SlotStartMs(slot))
	if got, reason := outcome(pending, err); got != "valid" || signed != 1 {
		t.Errorf("sync committee message of slot %d, the first of %s: %s, %v", slot, s.Fork(), got, reason)
	}
}

// checkTransition runs the transition of a block that is yet to be imported a few times. None may change what the next
// starts from, and one with a bad signature in the block has to fail.
func checkTransition(t *testing.T, i *importer.Importer, block *versioned.Block, signed bool) {
	t.Helper()
	pending, err := i.CheckBlock(block)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := pending.Transition(); err != nil {
			t.Fatalf("transition of the block of slot %d: %v", block.Slot(), err)
		}
	}
	if signed {
		// This is found before the work of an upgrade, which anyone could cause otherwise.
		forged := *block
		switch {
		case block.Gloas != nil:
			b := *block.Gloas
			b.Signature[5] ^= 1
			forged.Gloas = &b
		case block.Heze != nil:
			b := *block.Heze
			b.Signature[5] ^= 1
			forged.Heze = &b
		default:
			b := *block.Izar
			b.Signature[5] ^= 1
			forged.Izar = &b
		}
		if pending, err = i.CheckBlock(&forged); err != nil {
			t.Fatal(err)
		}
		if err := pending.Transition(); err == nil || !strings.Contains(err.Error(), "block signature") {
			t.Errorf("block of slot %d with another signature: %v", block.Slot(), err)
		}
		if err := i.AddBlock(pending, errors.New("forged")); err == nil || i.Invalid(pending.Root) {
			t.Errorf("the block of slot %d counts as invalid after a forged one", block.Slot())
		}
	}
	if block.Izar != nil {
		return
	}
	good, calls := i.VerifyBLS, 0
	defer func() { i.VerifyBLS = good }()
	// The first two are of the proposer, before and in the transition.
	i.VerifyBLS = func([]types.BLSPubkey, types.Root, types.BLSSignature) error {
		if calls++; calls > 2 {
			return errors.New("bad signature")
		}
		return nil
	}
	if pending, err = i.CheckBlock(block); err != nil {
		t.Fatal(err)
	}
	if err := pending.Transition(); err == nil {
		t.Errorf("took the block of slot %d with a bad signature", block.Slot())
	}
}
