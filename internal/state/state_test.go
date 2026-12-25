package state

import (
	"os"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

func TestDecode(t *testing.T) {
	// The states below are encoded with the minimal encoder itself: decoding them through the
	// config shows PRESET_BASE chose it.
	data, err := os.ReadFile("../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := types.ParseConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	minimal, err := types.Encoder("minimal")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		fork types.Fork
		want string
	}{
		{types.Izar, ""},
		{types.Heze, "fork version 0x08000001, not izar's 0x09000001"},
	} {
		t.Run(tc.fork.String(), func(t *testing.T) {
			encoded, err := minimal.MarshalSSZ(&izar.BeaconState{
				Fork: izar.Fork{CurrentVersion: c.ForkVersion(tc.fork)},
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = Decode(c, encoded)
			if tc.want == "" {
				if err != nil {
					t.Error(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want one saying %q", err, tc.want)
			}
		})
	}
}
