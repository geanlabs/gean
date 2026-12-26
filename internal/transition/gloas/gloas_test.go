package gloas

import (
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/gloas"
)

// An Eth1 vote wins with more than half of the slots of a voting period, not of the votes so far.
func TestEth1Data(t *testing.T) {
	c := &types.Config{SlotsPerEpoch: 8, EpochsPerEth1VotingPeriod: 4}
	vote, other := gloas.Eth1Data{DepositCount: 1}, gloas.Eth1Data{DepositCount: 2}
	s := &gloas.BeaconState{}
	ProcessEth1Data(c, &s.Eth1Data, &s.Eth1DataVotes, other)
	for i := range 17 {
		if s.Eth1Data == vote {
			t.Fatalf("won with %d votes of 32 slots", i)
		}
		ProcessEth1Data(c, &s.Eth1Data, &s.Eth1DataVotes, vote)
	}
	if s.Eth1Data != vote {
		t.Error("did not win with 17 votes of 32 slots")
	}
	for slot, want := range map[types.Slot]int{7: 18, 31: 0} {
		reset := *s
		if ProcessEth1DataReset(c, slot, &reset.Eth1DataVotes); len(reset.Eth1DataVotes) != want {
			t.Errorf("after slot %d: %d votes, want %d", slot, len(reset.Eth1DataVotes), want)
		}
	}
}
