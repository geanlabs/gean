package p2p

import (
	"crypto/sha256"
	"slices"
	"testing"

	"github.com/geanlabs/gean/internal/types"
)

// The expected subnets are from a separate implementation of the spec's functions.
func TestAttestationSubnets(t *testing.T) {
	config := configWith(t, map[string]string{"IZAR": "2000"})
	for _, tt := range []struct {
		id    string
		epoch types.Epoch
		want  []uint64
	}{
		{"a", 0, []uint64{8, 9}},
		// The ID's remainder is 187, so its period ends at epoch 69.
		{"a", 68, []uint64{8, 9}},
		{"a", 69, []uint64{21, 22}},
		{"a", 1000, []uint64{29, 30}},
		{"b", 0, []uint64{38, 39}},
		{"b", 256, []uint64{15, 16}},
		{"b", 2000, []uint64{0}},
	} {
		if got := AttestationSubnets(config, sha256.Sum256([]byte(tt.id)), tt.epoch); !slices.Equal(got, tt.want) {
			t.Errorf("node %s at epoch %d: subnets %v, want %v", tt.id, tt.epoch, got, tt.want)
		}
	}
	if got, want := Attnets([]uint64{9, 63}), ([8]byte{1: 2, 7: 0x80}); got != want {
		t.Errorf("bits %x, want %x", got, want)
	}
}
