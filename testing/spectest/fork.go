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
	hezetransition "github.com/geanlabs/gean/internal/transition/heze"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// upgrade makes the first state of Izar of a case's last one of Heze.
func upgrade(t *testing.T, c Case) {
	config := caseConfig(t, c)
	var pre heze.BeaconState
	if err := config.SSZ().UnmarshalSSZ(&pre, readSnappy(t, filepath.Join(c.Dir, "pre.ssz_snappy"))); err != nil {
		t.Fatal(err)
	}
	post, err := transition.UpgradeToIzar(config, &pre)
	if err != nil {
		t.Fatal(err)
	}
	checkState(t, config, post, readSnappy(t, filepath.Join(c.Dir, "post.ssz_snappy")))
}

// transitionToIzar applies the case's blocks to a state of Heze, and upgrades it where Izar starts. Without a post, the
// last block is not valid.
func transitionToIzar(t *testing.T, c Case) {
	meta := readMeta(t, c)
	if meta.BlocksCount == nil || meta.ForkEpoch == nil {
		t.Fatal("meta.yaml has no blocks_count or no fork_epoch")
	}
	config := forkConfig(t, c, *meta.ForkEpoch)
	pre := readState[heze.BeaconState](t, config, filepath.Join(c.Dir, "pre.ssz_snappy"))
	applyHeze, applied := hezeBlocks(config, meta), 0
	if meta.ForkBlock != nil {
		for ; applied <= *meta.ForkBlock; applied++ {
			if err := applyHeze(pre, readBlock[heze.SignedBeaconBlock](t, config, c, applied)); err != nil {
				t.Fatalf("block %d: %v", applied, err)
			}
		}
	}
	forkSlot := types.Slot(uint64(*meta.ForkEpoch) * config.SlotsPerEpoch)
	if err := hezetransition.ProcessSlots(config, state.NewHezeHasher(config), new(hezetransition.CommitteeCache), pre, forkSlot); err != nil {
		t.Fatal(err)
	}
	s, err := transition.UpgradeToIzar(config, pre)
	if err != nil {
		t.Fatal(err)
	}
	post := filepath.Join(c.Dir, "post.ssz_snappy")
	_, statErr := os.Stat(post)
	invalid := errors.Is(statErr, fs.ErrNotExist)
	if invalid && applied == *meta.BlocksCount {
		t.Fatal("no post, and no block after the fork to refuse")
	}
	hasher := state.NewHasher(config)
	for ; applied < *meta.BlocksCount; applied++ {
		block := readBlock[izar.SignedBeaconBlock](t, config, c, applied)
		apply := transition.StateTransition
		if block.Message.Slot == forkSlot {
			apply = transition.ApplyBlock
		}
		err := apply(config, hasher, s, block, meta.verifier())
		if refuse := invalid && applied == *meta.BlocksCount-1; (err != nil) != refuse {
			t.Fatalf("block %d: %v, want an error: %v", applied, err, refuse)
		}
	}
	if !invalid {
		checkState(t, config, s, readSnappy(t, post))
	}
}

// forkConfig is the preset's default config on a network where Izar starts at epoch, and the forks before it at 0.
func forkConfig(t *testing.T, c Case, epoch types.Epoch) *types.Config {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("configs", c.Preset+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]yaml.Node
	if err := yaml.Unmarshal(data, &values); err != nil {
		t.Fatal(err)
	}
	for fork := types.Altair; fork <= types.Izar; fork++ {
		start := types.Epoch(0)
		if fork == types.Izar {
			start = epoch
		}
		var node yaml.Node
		if err := node.Encode(uint64(start)); err != nil {
			t.Fatal(err)
		}
		values[strings.ToUpper(fork.String())+"_FORK_EPOCH"] = node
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
