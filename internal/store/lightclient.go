package store

import (
	"bytes"
	"encoding/binary"
	"errors"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
)

const (
	// updates has the best light client update of each sync committee period, by period.
	updates storage.Table = "light-client-updates"
	// bootstraps has a bootstrap by slot and block root, and committees the sync committee it is of, by period.
	bootstraps storage.Table = "light-client-bootstraps"
	committees storage.Table = "light-client-committees"
)

// bootstrap is a light client bootstrap without its sync committee, which is the same for a whole period.
type bootstrap struct {
	Header gloas.LightClientHeader
	Branch [11]types.Root
}

func (s *Store) period(slot types.Slot) uint64 {
	return uint64(slot) / s.config.SlotsPerEpoch / s.config.EpochsPerSyncCommitteePeriod
}

func periodKey(period uint64) []byte { return binary.BigEndian.AppendUint64(nil, period) }

// PutLightClientData stores the best updates of some periods, and bootstraps of finalized blocks by their roots.
func (s *Store) PutLightClientData(best map[uint64]*gloas.LightClientUpdate, starts map[types.Root]*gloas.LightClientBootstrap) error {
	return s.write(func(b *batch) {
		for period, update := range best {
			b.putSSZ(updates, periodKey(period), nil, update)
		}
		for root, start := range starts {
			slot := start.Header.Beacon.Slot
			b.putSSZ(bootstraps, blockKey(slot, root), nil, &bootstrap{start.Header, start.CurrentSyncCommitteeBranch})
			b.putSSZ(committees, periodKey(s.period(slot)), nil, &start.CurrentSyncCommittee)
		}
	})
}

// decode reads a value into a container, and reports whether there is one.
func (s *Store) decode(table storage.Table, key []byte, into any) (bool, error) {
	value, err := s.get(table, key)
	if err != nil || value == nil {
		return false, err
	}
	return true, s.config.SSZ().UnmarshalSSZ(into, value)
}

// LightClientUpdate returns the best stored update of a period, or nil.
func (s *Store) LightClientUpdate(period uint64) (*gloas.LightClientUpdate, error) {
	update := new(gloas.LightClientUpdate)
	if ok, err := s.decode(updates, periodKey(period), update); !ok || err != nil {
		return nil, err
	}
	return update, nil
}

// LightClientBootstrap returns the stored bootstrap of a block of slot, or nil.
func (s *Store) LightClientBootstrap(slot types.Slot, root types.Root) (*gloas.LightClientBootstrap, error) {
	start, committee := new(bootstrap), new(heze.SyncCommittee)
	if ok, err := s.decode(bootstraps, blockKey(slot, root), start); !ok || err != nil {
		return nil, err
	}
	if ok, err := s.decode(committees, periodKey(s.period(slot)), committee); !ok || err != nil {
		return nil, errors.Join(err, errors.New("a bootstrap is stored without its sync committee"))
	}
	return &gloas.LightClientBootstrap{Header: start.Header, CurrentSyncCommittee: *committee, CurrentSyncCommitteeBranch: start.Branch}, nil
}

// expireLightClientData deletes what is for the periods that ended before a slot. Bootstraps go with their blocks.
func (s *Store) expireLightClientData(b *batch, slot types.Slot) {
	for _, table := range []storage.Table{updates, committees} {
		for it, err := range s.scan(table, nil) {
			if err != nil {
				b.err = errors.Join(b.err, err)
				return
			}
			if bytes.Compare(it.Key(), periodKey(s.period(slot))) >= 0 {
				break
			}
			b.delete(table, it.Key())
		}
	}
}
