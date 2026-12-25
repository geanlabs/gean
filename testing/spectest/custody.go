//go:build spectests

package spectest

import (
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/types"
)

func readYAML(t *testing.T, c Case, name string, out any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(c.Dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(data, out); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func custodyGroups(t *testing.T, c Case) {
	var meta struct {
		NodeID string   `yaml:"node_id"`
		Count  uint64   `yaml:"custody_group_count"`
		Result []uint64 `yaml:"result"`
	}
	readYAML(t, c, "meta.yaml", &meta)
	id, ok := new(big.Int).SetString(meta.NodeID, 10)
	if !ok {
		t.Fatalf("node ID %q", meta.NodeID)
	}
	var nodeID [32]byte
	id.FillBytes(nodeID[:])
	got, err := da.CustodyGroups(caseConfig(t, c), nodeID, meta.Count)
	if err != nil || !slices.Equal(got, meta.Result) {
		t.Errorf("groups %v, %v, want %v", got, err, meta.Result)
	}
}

func custodyColumns(t *testing.T, c Case) {
	var meta struct {
		Group  uint64              `yaml:"custody_group"`
		Result []types.ColumnIndex `yaml:"result"`
	}
	readYAML(t, c, "meta.yaml", &meta)
	got, err := da.ColumnsForCustodyGroup(caseConfig(t, c), meta.Group)
	if err != nil || !slices.Equal(got, meta.Result) {
		t.Errorf("columns %v, %v, want %v", got, err, meta.Result)
	}
}
