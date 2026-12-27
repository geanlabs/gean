package network

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/core/p2p/discovery"
	"github.com/geanlabs/gean/internal/types"
)

func TestPublic(t *testing.T) {
	// The digests are those that bootnodes of the networks signed when these started.
	digests := map[string]types.ForkDigest{"hoodi": {0xd2, 0xf1, 0x99, 0x7f}, "mainnet": {0xb5, 0x30, 0x3f, 0x2a}}
	if len(geneses) != len(digests) {
		t.Errorf("%d public networks, want %d", len(geneses), len(digests))
	}
	for name, want := range digests {
		t.Run(name, func(t *testing.T) {
			c, err := Config(name)
			if err != nil {
				t.Fatal(err)
			}
			genesis, ok := Public(name)
			if got := c.ComputeForkDigest(genesis.ValidatorsRoot, 0); !ok || got != want {
				t.Errorf("fork digest %x at genesis, %t, want %x", got, ok, want)
			}
			if c.ForkEpoch(types.Gloas) == types.FarFutureEpoch || c.AttesterSlashingsDisabledEpoch == types.FarFutureEpoch {
				t.Error("the config lacks what the network has scheduled")
			}
			list, err := fs.ReadFile(Files(name), "bootstrap_nodes.yaml")
			if err != nil {
				t.Fatal(err)
			}
			if _, nodes, err := discovery.ParseBootnodes(string(list)); err != nil || len(nodes) != strings.Count(string(list), "\n- ") || len(nodes) == 0 {
				t.Errorf("%d bootnodes, %v", len(nodes), err)
			}
		})
	}
}
