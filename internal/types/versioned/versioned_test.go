package versioned

import (
	"os"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/gloas"
)

func TestDecodeBlock(t *testing.T) {
	data, err := os.ReadFile("../../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	config := strings.NewReplacer("IZAR_FORK_EPOCH: 18446744073709551615", "IZAR_FORK_EPOCH: 3", "HEZE_FORK_EPOCH: 18446744073709551615", "HEZE_FORK_EPOCH: 2",
		"GLOAS_FORK_EPOCH: 18446744073709551615", "GLOAS_FORK_EPOCH: 1", "_FORK_EPOCH: 18446744073709551615", "_FORK_EPOCH: 0").Replace(string(data))
	c, err := types.ParseConfig([]byte(config))
	if err != nil {
		t.Fatal(err)
	}
	for fork, slot := range map[types.Fork]types.Slot{types.Gloas: 8, types.Heze: 23, types.Izar: 24} {
		b, err := NewBlock(fork)
		if err != nil {
			t.Fatal(err)
		}
		switch fork {
		case types.Gloas:
			b.Gloas.Message.Slot = slot
		case types.Heze:
			b.Heze.Message.Slot = slot
		default:
			b.Izar.Message.Slot = slot
		}
		encoded, err := c.SSZ().MarshalSSZ(b.Value())
		if err != nil {
			t.Fatal(err)
		}
		got, err := DecodeBlock(c, slot, encoded)
		if err != nil || got.Slot() != slot || (got.Gloas != nil) != (fork == types.Gloas) || (got.Heze != nil) != (fork == types.Heze) || (got.Izar != nil) != (fork == types.Izar) {
			t.Errorf("block of slot %d: %+v, %v", slot, got, err)
		}
		if _, err := DecodeBlock(c, slot^1, encoded); err == nil {
			t.Errorf("took a block of slot %d for one of slot %d", slot, slot^1)
		}
	}
	if _, err := DecodeBlock(c, 7, nil); err == nil || !strings.Contains(err.Error(), "fulu") {
		t.Errorf("block of Fulu: %v", err)
	}
	deposit := &gloas.SignedBeaconBlock{Message: gloas.BeaconBlock{Slot: 8}}
	deposit.Message.Body.Deposits = []gloas.Deposit{{Proof: make([][32]byte, 33)}}
	encoded, err := c.SSZ().MarshalSSZ(deposit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeBlock(c, 8, encoded); err == nil || !strings.Contains(err.Error(), "deposits") {
		t.Errorf("block with a deposit: %v", err)
	}
}
