package node

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/testing/testchain"
)

func TestLoadMetaData(t *testing.T) {
	c := testchain.Config(t)
	st := store.New(c, storage.NewInMemoryBackend())
	for _, step := range []struct {
		custody, wantNumber uint64
		wantErr             bool
	}{
		{8, 0, false}, {8, 0, false}, {4, 1, false}, {4, 1, false}, {8, 1, true}, {4, 1, false},
	} {
		got, err := loadMetaData(c, st, step.custody)
		if step.wantErr != (err != nil) {
			t.Fatalf("custody %d: error %v", step.custody, err)
		}
		if err == nil && (got.SeqNumber != step.wantNumber || got.CustodyGroupCount != step.custody || got.Attnets != [8]byte{1}) {
			t.Errorf("custody %d: %+v, want number %d", step.custody, got, step.wantNumber)
		}
	}
}

func TestEnsureKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node.key")
	var keys [2]string
	for i := range keys {
		if err := ensureKey(path); err != nil {
			t.Fatal(err)
		}
		key, err := os.ReadFile(path)
		if err != nil || len(key) != 64 {
			t.Fatalf("key of %d characters, %v", len(key), err)
		}
		keys[i] = string(key)
	}
	if keys[0] != keys[1] {
		t.Error("the key was replaced")
	}
}
