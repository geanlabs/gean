package state

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/pq"
)

func TestDecode(t *testing.T) {
	data, err := os.ReadFile("../types/testdata/pq-devnet-3/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// The devnet with the minimal preset, so a state is small. The states below are encoded with
	// the minimal encoder itself: decoding them through the config shows PRESET_BASE chose it.
	c, err := types.ParseConfig(bytes.Replace(data, []byte("PRESET_BASE: 'mainnet'"),
		[]byte("PRESET_BASE: 'minimal'"), 1))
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
		{types.PQ, ""},
		// The fork the devnet's genesis was upgraded from.
		{types.Gloas, "fork version 0x80397780, not pq's 0xe0397780"},
	} {
		t.Run(tc.fork.String(), func(t *testing.T) {
			encoded, err := minimal.MarshalSSZ(&pq.BeaconState{
				Fork: pq.Fork{CurrentVersion: c.ForkVersion(tc.fork)},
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
