package store

import (
	"errors"
	"testing"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
)

func TestLightClientData(t *testing.T) {
	s := newTestStore(t, storage.NewInMemoryBackend())
	// A period has 8 slots.
	s.config.EpochsPerSyncCommitteePeriod = 1
	committee := func(first byte) heze.SyncCommittee {
		c := heze.SyncCommittee{Pubkeys: make([]types.BLSPubkey, s.config.SyncCommitteeSize)}
		c.Pubkeys[0][0] = first
		return c
	}
	best := map[uint64]*gloas.LightClientUpdate{}
	for period := range uint64(3) {
		best[period] = &gloas.LightClientUpdate{NextSyncCommittee: committee(1), SignatureSlot: types.Slot(8*period + 5)}
		best[period].SyncAggregate.SyncCommitteeBits = make([]byte, s.config.SyncCommitteeSize/8)
	}
	starts := map[types.Root]*gloas.LightClientBootstrap{}
	for _, slot := range []types.Slot{11, 16} {
		start := &gloas.LightClientBootstrap{CurrentSyncCommittee: committee(byte(slot))}
		start.Header.Beacon.Slot, start.CurrentSyncCommitteeBranch[10] = slot, types.Root{byte(slot)}
		starts[types.Root{byte(slot)}] = start
	}
	if err := s.PutLightClientData(best, starts); err != nil {
		t.Fatal(err)
	}
	check := func(step string, first uint64) {
		t.Helper()
		for period := range uint64(4) {
			got, err := s.LightClientUpdate(period)
			if want := period >= first && period < 3; err != nil || (got != nil) != want || want && got.SignatureSlot != best[period].SignatureSlot {
				t.Errorf("%s: update of period %d: %t, %v", step, period, got != nil, err)
			}
		}
		for root, want := range starts {
			slot := want.Header.Beacon.Slot
			got, err := s.LightClientBootstrap(slot, root)
			held := uint64(slot)/8 >= first
			if err != nil || (got != nil) != held || held && (got.CurrentSyncCommittee.Pubkeys[0] != want.CurrentSyncCommittee.Pubkeys[0] || got.CurrentSyncCommitteeBranch != want.CurrentSyncCommitteeBranch) {
				t.Errorf("%s: bootstrap of slot %d: %t, %v", step, slot, got != nil, err)
			}
			if value, err := s.get(committees, periodKey(uint64(slot)/8)); err != nil || (value != nil) != held {
				t.Errorf("%s: committee of slot %d: %t, %v", step, slot, value != nil, err)
			}
		}
	}
	check("at first", 0)
	if err := errors.Join(s.Finalize(16, types.Root{16}, testState(s.config, 16)), s.Expire(16, 16)); err != nil {
		t.Fatal(err)
	}
	check("expired", 2)
}
