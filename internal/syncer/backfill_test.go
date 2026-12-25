package syncer

import (
	"bytes"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/testing/testchain"
)

func TestFirstKnown(t *testing.T) {
	const never = "18446744073709551615"
	for _, tt := range []struct {
		name              string
		gloas, heze, izar string
		want              types.Slot
	}{
		{"from genesis", "0", "0", "0", 0},
		{"gloas after fulu", "2", "3", "5", 16},
		{"no gloas", never, "3", "5", 24},
		{"neither gloas nor heze", never, never, "5", 40},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data := testchain.ConfigYAML(t)
			for fork, epoch := range map[string]string{"GLOAS": tt.gloas, "HEZE": tt.heze, "IZAR": tt.izar} {
				key := "\n" + fork + "_FORK_EPOCH: "
				data = bytes.Replace(data, []byte(key+"0"), []byte(key+epoch), 1)
			}
			c, err := types.ParseConfig(data)
			if err != nil {
				t.Fatal(err)
			}
			if got := (&Syncer{config: c}).firstKnown(); got != tt.want {
				t.Errorf("slot %d, want %d", got, tt.want)
			}
		})
	}
}
