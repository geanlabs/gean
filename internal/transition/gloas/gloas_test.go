package gloas

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/gloas"
)

// An Eth1 vote wins with more than half of the slots of a voting period, not of the votes so far.
func TestEth1Data(t *testing.T) {
	c := &types.Config{SlotsPerEpoch: 8, EpochsPerEth1VotingPeriod: 4}
	vote, other := gloas.Eth1Data{DepositCount: 1}, gloas.Eth1Data{DepositCount: 2}
	s := &gloas.BeaconState{}
	processEth1Data(c, s, other)
	for i := range 17 {
		if s.Eth1Data == vote {
			t.Fatalf("won with %d votes of 32 slots", i)
		}
		processEth1Data(c, s, vote)
	}
	if s.Eth1Data != vote {
		t.Error("did not win with 17 votes of 32 slots")
	}
	for slot, want := range map[types.Slot]int{7: 18, 31: 0} {
		reset := *s
		reset.Slot = slot
		if ProcessEth1DataReset(c, &reset); len(reset.Eth1DataVotes) != want {
			t.Errorf("after slot %d: %d votes, want %d", slot, len(reset.Eth1DataVotes), want)
		}
	}
}

func TestRefusedBlocks(t *testing.T) {
	data, err := os.ReadFile("../../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := types.ParseConfig(bytes.Replace(data, []byte("HEZE_FORK_EPOCH: 18446744073709551615"), []byte("HEZE_FORK_EPOCH: 1"), 1))
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		slot types.Slot
		body gloas.BeaconBlockBody
		want string
	}{
		{"with a deposit", 4, gloas.BeaconBlockBody{Deposits: make([]gloas.Deposit, 1)}, "deposits"},
		{"in the state's slot", 3, gloas.BeaconBlockBody{}, "cannot advance"},
		{"in Heze's first slot", 8, gloas.BeaconBlockBody{}, "not of Gloas"},
	} {
		block := &gloas.SignedBeaconBlock{Message: gloas.BeaconBlock{Slot: tt.slot, Body: tt.body}}
		err := StateTransition(c, nil, nil, &gloas.BeaconState{Slot: 3}, block, nil)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("block %s: %v, want an error with %q", tt.name, err, tt.want)
		}
	}
}
