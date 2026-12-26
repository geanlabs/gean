package gloas

import "testing"

func TestSetHeze(t *testing.T) {
	s := &BeaconState{Slot: 1, Eth1DepositIndex: 5}
	h := s.Heze()
	h.Slot = 2
	if s.SetHeze(h); s.Slot != 2 || s.Eth1DepositIndex != 5 {
		t.Errorf("slot %d and deposit index %d, want 2 and 5", s.Slot, s.Eth1DepositIndex)
	}
}

func TestCheckLimits(t *testing.T) {
	if err := (&BeaconBlockBody{}).CheckLimits(); err != nil {
		t.Error(err)
	}
	if err := (&BeaconBlockBody{Deposits: make([]Deposit, 1)}).CheckLimits(); err == nil {
		t.Error("a body may have no deposit")
	}
}
