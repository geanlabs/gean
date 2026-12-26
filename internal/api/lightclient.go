package api

import (
	"context"
	"encoding/binary"
	"math/bits"
	"net/http"

	"github.com/geanlabs/gean/internal/core/logger"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
)

// maxLightClientUpdates is MAX_REQUEST_LIGHT_CLIENT_UPDATES.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/altair/light-client/p2p-interface.md#configs
const maxLightClientUpdates = 128

// lightClientData answers with data in the containers of the fork of its slot.
func (a *api) lightClientData(data any, slot types.Slot) (*answer, error) {
	data, err := a.Chain.Importer.LightClients().OfItsFork(data)
	if err != nil {
		return nil, err
	}
	if data == nil {
		return nil, notFound("the block of slot %d is no longer stored", slot)
	}
	return a.container(data, slot, nil)
}

func (a *api) lightClientBootstrap(r *http.Request) (*answer, error) {
	root, ok := parseRoot(r.PathValue("block_root"))
	if !ok {
		return nil, badRequest("invalid block root %q", r.PathValue("block_root"))
	}
	start, err := alone(r.Context(), a, func() (*gloas.LightClientBootstrap, error) { return a.Chain.LightClientBootstrap(r.Context(), root) })
	if err != nil {
		return nil, err
	}
	if start == nil {
		return nil, notFound("no bootstrap for block %x", root)
	}
	return a.lightClientData(start, start.Header.Beacon.Slot)
}

func (a *api) lightClientFinality(r *http.Request) (*answer, error) {
	update, err := alone(r.Context(), a, func() (*gloas.LightClientFinalityUpdate, error) {
		return a.Chain.LightClientFinalityUpdate(r.Context())
	})
	if err != nil {
		return nil, err
	}
	if update == nil {
		return nil, notFound("no finality update yet")
	}
	return a.lightClientData(update, update.AttestedHeader.Beacon.Slot)
}

func (a *api) lightClientOptimistic(*http.Request) (*answer, error) {
	update, err := a.Chain.LightClientOptimisticUpdate()
	if err != nil {
		return nil, err
	}
	if update == nil {
		return nil, notFound("no optimistic update yet")
	}
	return a.lightClientData(update, update.AttestedHeader.Beacon.Slot)
}

// lightClientUpdates returns the best updates of some periods in a row, from the first that there is one for.
func (a *api) lightClientUpdates(r *http.Request) (*answer, error) {
	start, err := number[uint64]("start_period", r.URL.Query().Get("start_period"))
	if err != nil {
		return nil, err
	}
	count, err := number[uint64]("count", r.URL.Query().Get("count"))
	if err != nil {
		return nil, err
	}
	perPeriod := a.config.SlotsPerEpoch * a.config.EpochsPerSyncCommitteePeriod
	now := uint64(a.Chain.CurrentSlot()) / perPeriod
	type update struct {
		data any
		slot types.Slot
	}
	var updates []update
	list := []any{}
	for period := start; period <= now && period-start < count && len(updates) < maxLightClientUpdates; period++ {
		best, err := alone(r.Context(), a, func() (*gloas.LightClientUpdate, error) { return a.Chain.LightClientUpdate(r.Context(), period) })
		if err != nil {
			return nil, err
		}
		var data any
		if best != nil {
			if data, err = a.Chain.Importer.LightClients().OfItsFork(best); err != nil {
				return nil, err
			}
		}
		if data != nil {
			slot := best.AttestedHeader.Beacon.Slot
			updates = append(updates, update{data, slot})
			list = append(list, a.versioned(data, slot))
		} else if len(updates) > 0 {
			break
		}
	}
	// Each update may be of another fork, which its digest tells.
	return &answer{list: list, ssz: func() ([]byte, error) {
		encoded := []byte{}
		for _, update := range updates {
			one, err := a.config.SSZ().MarshalSSZ(update.data)
			if err != nil {
				return nil, err
			}
			digest := a.config.ComputeForkDigest(a.Chain.GenesisRoot, transition.ComputeEpochAtSlot(a.config, update.slot))
			encoded = binary.LittleEndian.AppendUint64(encoded, uint64(len(digest)+len(one)))
			encoded = append(append(encoded, digest[:]...), one...)
		}
		return encoded, nil
	}}, nil
}

// versioned is a container with the fork of its slot.
func (a *api) versioned(value any, slot types.Slot) map[string]any {
	return map[string]any{"version": a.forkAt(slot), "data": lazy{value}}
}

// lightClientNews tells a client that streams events of new updates.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/altair/light-client/full-node.md#create_light_client_finality_update
type lightClientNews struct {
	*api
	ctx                  context.Context
	finality, optimistic bool
	// attested and finalized are what the client was told of last, and most is set if two thirds had signed for the latter.
	attested, finalized gloas.LightClientHeader
	most                bool
}

// newLightClientNews returns news that start after what the head's chain has now.
func (a *api) newLightClientNews(ctx context.Context, wanted map[string]bool) *lightClientNews {
	n := &lightClientNews{api: a, ctx: ctx, finality: wanted["light_client_finality_update"], optimistic: wanted["light_client_optimistic_update"]}
	n.add(map[string]any{})
	return n
}

// add adds to messages what is new with the head.
func (n *lightClientNews) add(messages map[string]any) {
	if n.finality {
		update, err := alone(n.ctx, n.api, func() (*gloas.LightClientFinalityUpdate, error) { return n.Chain.LightClientFinalityUpdate(n.ctx) })
		if err != nil {
			logger.Warn(logger.API, "light client finality update: %v", err)
		} else if update != nil {
			most := n.signedByMost(&update.SyncAggregate)
			if update.FinalizedHeader != n.finalized || most && !n.most {
				n.finalized, n.most = update.FinalizedHeader, most
				n.tell(messages, "light_client_finality_update", update, update.AttestedHeader.Beacon.Slot)
			}
		}
	}
	if n.optimistic {
		update, err := n.Chain.LightClientOptimisticUpdate()
		if err != nil {
			logger.Warn(logger.API, "light client optimistic update: %v", err)
		} else if update != nil && update.AttestedHeader != n.attested {
			n.attested = update.AttestedHeader
			n.tell(messages, "light_client_optimistic_update", update, update.AttestedHeader.Beacon.Slot)
		}
	}
}

func (n *lightClientNews) tell(messages map[string]any, topic string, data any, slot types.Slot) {
	if data, err := n.Chain.Importer.LightClients().OfItsFork(data); err != nil {
		logger.Warn(logger.API, "%s: %v", topic, err)
	} else if data != nil {
		messages[topic] = n.versioned(data, slot)
	}
}

func (n *lightClientNews) signedByMost(aggregate *heze.SyncAggregate) bool {
	count := 0
	for _, b := range aggregate.SyncCommitteeBits {
		count += bits.OnesCount8(b)
	}
	return uint64(count)*3 >= n.config.SyncCommitteeSize*2 //nolint:gosec // It is no more than the committee.
}
