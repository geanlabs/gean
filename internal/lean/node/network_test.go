package node

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/lean/keygen"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestLoadNetwork(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "network")
	must(t, keygen.Run(keygen.Options{Dir: dir, Validators: 3, Nodes: 2, Port: 9000, Slots: 8}, io.Discard))
	cfg := &Config{NetworkDir: dir, Name: "node0"}
	n, err := loadNetwork(cfg)
	must(t, err)
	if len(n.validators) != 2 || len(n.peers) != 2 || n.committees != 1 || cfg.NodeKeyFile != filepath.Join(dir, "node0.key") {
		t.Errorf("%d validators, %d peers, %d committees, key %s", len(n.validators), len(n.peers), n.committees, cfg.NodeKeyFile)
	}
	if others := n.othersThan(n.peers[0].ID); len(others) != 1 || others[0].ID != n.peers[1].ID {
		t.Errorf("others %v", others)
	}

	path := filepath.Join(dir, "validator-config.yaml")
	for text, want := range map[string]uint64{"config:\n  attestation_committee_count: 4\n": 4, "shuffle: roundrobin\n": 1} {
		must(t, os.WriteFile(path, []byte(text), 0o600))
		if n, err := loadNetwork(&Config{NetworkDir: dir}); err != nil || n.committees != want || len(n.validators) != 0 {
			t.Errorf("%q: %v", text, err)
		}
	}
	must(t, os.WriteFile(path, []byte("config:\n  attestation_committee_count: 4\n"), 0o600))
	if n, err := loadNetwork(&Config{NetworkDir: dir, Committees: 2}); err != nil || n.committees != 2 {
		t.Errorf("the file goes before what the operator says: %v", err)
	}
	for want, cfg := range map[string]*Config{
		"no node":          {NetworkDir: dir, Name: "node9"},
		"no vote subnet 4": {NetworkDir: dir, AggregateSubnets: []uint64{4}},
		"--bootnodes":      {NetworkDir: dir, Bootnodes: []string{"nonsense"}},
		"no such file":     {NetworkDir: t.TempDir()},
	} {
		if _, err := loadNetwork(cfg); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %q", err, want)
		}
	}
	must(t, os.WriteFile(path, []byte("config:\n  attestation_committee_count: 0\n"), 0o600))
	if _, err := loadNetwork(&Config{NetworkDir: dir}); err == nil {
		t.Error("took a network without vote subnets")
	}
}
