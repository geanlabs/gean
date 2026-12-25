package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/geanlabs/gean/internal/chain"
	"github.com/geanlabs/gean/internal/core/logger"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
)

var eventTopics = []string{"head", "block", "chain_reorg", "finalized_checkpoint", "execution_payload", "execution_payload_available"}

// events streams events of the topics asked for, as server-sent events.
func (a *api) events(w http.ResponseWriter, r *http.Request) {
	wanted := map[string]bool{}
	for _, list := range r.URL.Query()["topics"] {
		for topic := range strings.SplitSeq(list, ",") {
			// A client may ask for topics that this node has nothing for, and still gets the others.
			wanted[topic] = slices.Contains(eventTopics, topic)
		}
	}
	if len(wanted) == 0 {
		fail(w, badRequest("no topics"))
		return
	}
	events, stop := a.Chain.Subscribe()
	defer stop()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	flush := http.NewResponseController(w).Flush
	if err := flush(); err != nil {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case event, ok := <-events:
			if !ok {
				return
			}
			messages, err := a.eventMessages(event)
			if err != nil {
				logger.Warn(logger.API, "event %T: %v", event, err)
				continue
			}
			for topic, data := range messages {
				if !wanted[topic] {
					continue
				}
				text, err := json.Marshal(data)
				if err != nil {
					logger.Warn(logger.API, "event %s: %v", topic, err)
					continue
				}
				if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", topic, text); err != nil {
					return
				}
			}
			if err := flush(); err != nil {
				return
			}
		}
	}
}

// eventMessages returns what an event is to clients, by topic.
func (a *api) eventMessages(event any) (map[string]any, error) {
	switch e := event.(type) {
	case chain.HeadEvent:
		state, err := a.stateRootOf(e.Root)
		return map[string]any{"head": map[string]any{
			"slot": decimal(e.Slot), "block": hexString(e.Root[:]), "state": state, "epoch_transition": e.EpochTransition,
			"previous_duty_dependent_root": hexString(e.PreviousDependentRoot[:]),
			"current_duty_dependent_root":  hexString(e.CurrentDependentRoot[:]), "execution_optimistic": e.Optimistic,
		}}, err
	case chain.ReorgEvent:
		before, err := a.stateRootOf(e.OldHead)
		if err != nil {
			return nil, err
		}
		after, err := a.stateRootOf(e.NewHead)
		return map[string]any{"chain_reorg": map[string]any{
			"slot": decimal(e.Slot), "depth": decimal(e.Depth), "old_head_block": hexString(e.OldHead[:]), "new_head_block": hexString(e.NewHead[:]),
			"old_head_state": before, "new_head_state": after,
			"epoch": decimal(transition.ComputeEpochAtSlot(a.config, e.Slot)), "execution_optimistic": e.Optimistic,
		}}, err
	case chain.BlockEvent:
		return map[string]any{"block": map[string]any{
			"slot": decimal(e.Slot), "block": hexString(e.Root[:]), "execution_optimistic": e.Optimistic,
			"builder_index": decimal(e.Bid.BuilderIndex), "block_hash": hexString(e.Bid.BlockHash[:]),
		}}, nil
	case chain.PayloadEvent:
		return map[string]any{
			"execution_payload": map[string]any{
				"slot": decimal(e.Slot), "builder_index": decimal(e.BuilderIndex), "block_hash": hexString(e.BlockHash[:]),
				"block_root": hexString(e.Root[:]), "execution_optimistic": e.Optimistic,
			},
			"execution_payload_available": map[string]any{"slot": decimal(e.Slot), "block_root": hexString(e.Root[:])},
		}, nil
	case chain.FinalizedEvent:
		state, err := a.stateRootOf(e.Root)
		return map[string]any{"finalized_checkpoint": map[string]any{
			"block": hexString(e.Root[:]), "state": state, "epoch": decimal(e.Epoch), "execution_optimistic": e.Optimistic,
		}}, err
	}
	return nil, fmt.Errorf("unknown event")
}

// stateRootOf returns the root of a block's post state.
func (a *api) stateRootOf(block types.Root) (string, error) {
	signed, err := a.Chain.Store.Block(block)
	if err != nil {
		return "", err
	}
	if signed == nil {
		return "", fmt.Errorf("no block %x", block)
	}
	return hexString(signed.Message.StateRoot[:]), nil
}
