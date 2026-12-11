package types

import "testing"

func TestLoadPreset(t *testing.T) {
	for _, name := range []string{"minimal", "mainnet"} {
		if _, err := LoadPreset(name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := parse(map[string]any{}, []byte("A: 1\nA: 2\n")); err == nil {
		t.Error("parsed a name set twice")
	}
}
