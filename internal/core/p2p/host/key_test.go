package host

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node.key")
	var keys [2]string
	for i := range keys {
		if err := EnsureKey(path); err != nil {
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
