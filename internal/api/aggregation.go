package api

import (
	"net/http"
	"strconv"

	transition "github.com/geanlabs/gean/internal/transition/heze"
	"github.com/geanlabs/gean/internal/types"
)

// What is here is of the forks before Izar, where some validators aggregate the signatures of others.

// subscribe has the node join the subnets of the committees whose votes a validator client aggregates. It is on the one
// subnet that Izar has at any time.
func (a *api) subscribe(r *http.Request) (*answer, error) {
	var list []struct {
		Committee  string `json:"committee_index"`
		Committees string `json:"committees_at_slot"`
		Slot       string `json:"slot"`
		Aggregates bool   `json:"is_aggregator"`
	}
	if err := body(r, &list); err != nil {
		return nil, err
	}
	for _, entry := range list {
		slot, err := number[types.Slot]("slot", entry.Slot)
		if err != nil {
			return nil, err
		}
		index, err := number[types.CommitteeIndex]("committee_index", entry.Committee)
		if err != nil {
			return nil, err
		}
		committees, err := number[types.CommitteeIndex]("committees_at_slot", entry.Committees)
		if err != nil {
			return nil, err
		}
		if !entry.Aggregates {
			continue
		}
		if err := a.Gossip.Aggregate(slot, uint64(committees), index); err != nil {
			return nil, badRequest("%v", err)
		}
	}
	return &answer{}, nil
}

func (a *api) aggregate(r *http.Request) (*answer, error) {
	query := r.URL.Query()
	slot, err := number[types.Slot]("slot", query.Get("slot"))
	if err != nil {
		return nil, err
	}
	index, err := number[types.CommitteeIndex]("committee_index", query.Get("committee_index"))
	if err != nil {
		return nil, err
	}
	root, ok := parseRoot(query.Get("attestation_data_root"))
	if !ok {
		return nil, badRequest("invalid attestation_data_root")
	}
	aggregate, err := a.Chain.Aggregate(r.Context(), slot, root, index)
	if err != nil {
		return nil, err
	}
	if aggregate == nil {
		return nil, notFound("no votes of committee %d in slot %d for data %x", index, slot, root)
	}
	return a.container(aggregate, slot, nil)
}

// syncDuties returns the places that validators have in the sync committee of an epoch.
func (a *api) syncDuties(r *http.Request) (*answer, error) {
	epoch, err := number[types.Epoch]("epoch", r.PathValue("epoch"))
	if err != nil {
		return nil, err
	}
	wanted, err := wantedValidators(r)
	if err != nil {
		return nil, err
	}
	list := []any{}
	s, err := a.Chain.SyncState(r.Context(), epoch)
	if err != nil {
		return nil, err
	}
	if s != nil {
		committee := &s.CurrentSyncCommittee
		if period := a.config.EpochsPerSyncCommitteePeriod; uint64(epoch)/period != uint64(s.Slot)/a.config.SlotsPerEpoch/period {
			committee = &s.NextSyncCommittee
		}
		places := map[types.BLSPubkey][]string{}
		for i, key := range committee.Pubkeys {
			places[key] = append(places[key], strconv.Itoa(i))
		}
		for i := range s.Validators {
			index, key := types.ValidatorIndex(i), s.Validators[i].Pubkey //nolint:gosec // It is an index.
			if wanted[index] && len(places[key]) > 0 {
				list = append(list, map[string]any{
					"pubkey": hexString(key[:]), "validator_index": decimal(index), "validator_sync_committee_indices": places[key],
				})
			}
		}
	}
	return &answer{data: list, meta: map[string]any{"execution_optimistic": a.Chain.Summary().Optimistic}}, nil
}

func (a *api) contribution(r *http.Request) (*answer, error) {
	query := r.URL.Query()
	slot, err := number[types.Slot]("slot", query.Get("slot"))
	if err != nil {
		return nil, err
	}
	part, err := number[uint64]("subcommittee_index", query.Get("subcommittee_index"))
	if err != nil {
		return nil, err
	}
	block, ok := parseRoot(query.Get("beacon_block_root"))
	if !ok {
		return nil, badRequest("invalid beacon_block_root")
	}
	if part >= transition.SyncCommitteeSubnetCount {
		return nil, badRequest("no part %d of the sync committee", part)
	}
	contribution, err := a.Chain.Contribution(r.Context(), slot, part, block)
	if err != nil {
		return nil, err
	}
	if contribution == nil {
		return nil, notFound("no messages of part %d of the sync committee in slot %d for block %x", part, slot, block)
	}
	return &answer{data: lazy{contribution}}, nil
}
