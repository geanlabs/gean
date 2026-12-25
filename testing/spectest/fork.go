//go:build spectests

package spectest

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/geanlabs/gean/internal/state"
	"github.com/geanlabs/gean/internal/transition/gloas"
	"github.com/geanlabs/gean/internal/transition/heze"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	gloastypes "github.com/geanlabs/gean/internal/types/gloas"
	hezetypes "github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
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

func upgradeToHeze(config *types.Config, pre *gloastypes.BeaconState) (*hezetypes.BeaconState, error) {
	return heze.UpgradeToHeze(config, pre), nil
}

// chain is a fork's state transition, for states S and blocks B.
type chain[S, B any] struct {
	slots func(*S, types.Slot) error
	block func(*S, *B) error
	// first applies a block to a state already at its slot.
	first func(*S, *B) error
	slot  func(*B) types.Slot
}

func gloasChain(c *types.Config, m meta) chain[gloastypes.BeaconState, gloastypes.SignedBeaconBlock] {
	h, cache, verify := state.NewGloasHasher(c), new(heze.CommitteeCache), m.hezeVerifier()
	return chain[gloastypes.BeaconState, gloastypes.SignedBeaconBlock]{
		slots: func(s *gloastypes.BeaconState, slot types.Slot) error {
			return gloas.ProcessSlots(c, h, cache, s, slot)
		},
		block: func(s *gloastypes.BeaconState, b *gloastypes.SignedBeaconBlock) error {
			return gloas.StateTransition(c, h, cache, s, b, verify)
		},
	}
}

func hezeChain(c *types.Config, m meta) chain[hezetypes.BeaconState, hezetypes.SignedBeaconBlock] {
	h, cache, verify := state.NewHezeHasher(c), new(heze.CommitteeCache), m.hezeVerifier()
	return chain[hezetypes.BeaconState, hezetypes.SignedBeaconBlock]{
		slots: func(s *hezetypes.BeaconState, slot types.Slot) error { return heze.ProcessSlots(c, h, cache, s, slot) },
		block: func(s *hezetypes.BeaconState, b *hezetypes.SignedBeaconBlock) error {
			return heze.StateTransition(c, h, cache, s, b, verify)
		},
		first: func(s *hezetypes.BeaconState, b *hezetypes.SignedBeaconBlock) error {
			return heze.ApplyBlock(c, h, cache, s, b, verify)
		},
		slot: func(b *hezetypes.SignedBeaconBlock) types.Slot { return b.Message.Slot },
	}
}

func izarChain(c *types.Config, m meta) chain[izar.BeaconState, izar.SignedBeaconBlock] {
	h, verify := state.NewHasher(c), m.verifier()
	return chain[izar.BeaconState, izar.SignedBeaconBlock]{
		slots: func(s *izar.BeaconState, slot types.Slot) error { return transition.ProcessSlots(c, h, s, slot) },
		block: func(s *izar.BeaconState, b *izar.SignedBeaconBlock) error {
			return transition.StateTransition(c, h, s, b, verify)
		},
		first: func(s *izar.BeaconState, b *izar.SignedBeaconBlock) error {
			return transition.ApplyBlock(c, h, s, b, verify)
		},
		slot: func(b *izar.SignedBeaconBlock) types.Slot { return b.Message.Slot },
	}
}

// transitionTo returns the handler that applies the case's blocks to a state of one fork, and upgrades it where fork
// starts. Without a post, the last block is not valid.
func transitionTo[S, B, S2, B2 any](fork types.Fork, before func(*types.Config, meta) chain[S, B],
	upgrade func(*types.Config, *S) (*S2, error), after func(*types.Config, meta) chain[S2, B2]) func(*testing.T, Case) {
	return func(t *testing.T, c Case) {
		meta := readMeta(t, c)
		if meta.BlocksCount == nil || meta.ForkEpoch == nil {
			t.Fatal("meta.yaml has no blocks_count or no fork_epoch")
		}
		config := forkConfig(t, c, fork, *meta.ForkEpoch)
		old, next := before(config, meta), after(config, meta)
		pre, applied := readState[S](t, config, filepath.Join(c.Dir, "pre.ssz_snappy")), 0
		if meta.ForkBlock != nil {
			for ; applied <= *meta.ForkBlock; applied++ {
				if err := old.block(pre, readBlock[B](t, config, c, applied)); err != nil {
					t.Fatalf("block %d: %v", applied, err)
				}
			}
		}
		forkSlot := types.Slot(uint64(*meta.ForkEpoch) * config.SlotsPerEpoch)
		if err := old.slots(pre, forkSlot); err != nil {
			t.Fatal(err)
		}
		s, err := upgrade(config, pre)
		if err != nil {
			t.Fatal(err)
		}
		post := filepath.Join(c.Dir, "post.ssz_snappy")
		_, statErr := os.Stat(post)
		invalid := errors.Is(statErr, fs.ErrNotExist)
		if invalid && applied == *meta.BlocksCount {
			t.Fatal("no post, and no block after the fork to refuse")
		}
		for ; applied < *meta.BlocksCount; applied++ {
			block := readBlock[B2](t, config, c, applied)
			apply := next.block
			if next.slot(block) == forkSlot {
				apply = next.first
			}
			err := apply(s, block)
			if refuse := invalid && applied == *meta.BlocksCount-1; (err != nil) != refuse {
				t.Fatalf("block %d: %v, want an error: %v", applied, err, refuse)
			}
		}
		if !invalid {
			checkState(t, config, s, readSnappy(t, post))
		}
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

func readBlock[B any](t *testing.T, config *types.Config, c Case, i int) *B {
	t.Helper()
	block, path := new(B), fmt.Sprintf("blocks_%d.ssz_snappy", i)
	if err := config.SSZ().UnmarshalSSZ(block, readSnappy(t, filepath.Join(c.Dir, path))); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return block
}
