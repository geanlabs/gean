package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/geanlabs/gean/internal/chain"
	"github.com/geanlabs/gean/internal/core/logger"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

var eventTopics = []string{
	"head", "head_v2", "block", "chain_reorg", "finalized_checkpoint", "execution_payload", "execution_payload_available",
	"fast_confirmation", "light_client_finality_update", "light_client_optimistic_update",
}

// gossipTopics are of messages that passed the gossip checks.
var gossipTopics = []string{
	"block_gossip", "single_attestation", "execution_payload_gossip", "data_column_sidecar", "payload_attestation_message",
	"proposer_preferences", "proposer_slashing", "attester_slashing", "attestation", "voluntary_exit", "bls_to_execution_change",
	"contribution_and_proof",
}

// events streams events of the topics asked for, as server-sent events.
func (a *api) events(w http.ResponseWriter, r *http.Request) {
	wanted, gossip := map[string]bool{}, false
	for _, list := range r.URL.Query()["topics"] {
		for topic := range strings.SplitSeq(list, ",") {
			// A client may ask for topics that this node has nothing for, and still gets the others.
			isGossip := slices.Contains(gossipTopics, topic)
			wanted[topic] = isGossip || slices.Contains(eventTopics, topic)
			gossip = gossip || isGossip
		}
	}
	if len(wanted) == 0 {
		fail(w, badRequest("no topics"))
		return
	}
	subscribe := a.Chain.Subscribe
	if gossip {
		subscribe = a.Chain.SubscribeGossip
	}
	events, stop := subscribe()
	defer stop()
	news := a.newLightClientNews(r.Context(), wanted)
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
			if head, ok := event.(chain.HeadEvent); ok && !head.PayloadChanged {
				news.add(messages)
			}
			for _, topic := range slices.Sorted(maps.Keys(messages)) {
				if !wanted[topic] {
					continue
				}
				data := messages[topic]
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
		messages := map[string]any{"head_v2": map[string]any{"version": a.forkAt(e.Slot), "data": map[string]any{
			"slot": decimal(e.Slot), "block": hexString(e.Root[:]), "state": state, "payload_status": payloadStatuses[e.Status],
			"epoch_transition": e.EpochTransition, "current_epoch_dependent_root": hexString(e.PreviousDependentRoot[:]),
			"next_epoch_dependent_root": hexString(e.CurrentDependentRoot[:]), "execution_optimistic": e.Optimistic,
		}}}
		// The first version is of blocks, not of payloads.
		if !e.PayloadChanged {
			messages["head"] = map[string]any{
				"slot": decimal(e.Slot), "block": hexString(e.Root[:]), "state": state, "epoch_transition": e.EpochTransition,
				"previous_duty_dependent_root": hexString(e.PreviousDependentRoot[:]),
				"current_duty_dependent_root":  hexString(e.CurrentDependentRoot[:]), "execution_optimistic": e.Optimistic,
			}
		}
		return messages, err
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
		block := map[string]any{"slot": decimal(e.Slot), "block": hexString(e.Root[:]), "execution_optimistic": e.Optimistic}
		if e.Bid != nil {
			block["builder_index"], block["block_hash"] = decimal(e.Bid.BuilderIndex), hexString(e.Bid.BlockHash[:])
		}
		return map[string]any{"block": block}, nil
	case chain.PayloadEvent:
		return map[string]any{
			"execution_payload": map[string]any{
				"slot": decimal(e.Slot), "builder_index": decimal(e.BuilderIndex), "block_hash": hexString(e.BlockHash[:]),
				"block_root": hexString(e.Root[:]), "execution_optimistic": e.Optimistic,
			},
			"execution_payload_available": map[string]any{"slot": decimal(e.Slot), "block_root": hexString(e.Root[:])},
		}, nil
	case *fulu.SignedBeaconBlock, *gloas.SignedBeaconBlock, *heze.SignedBeaconBlock, *izar.SignedBeaconBlock:
		block := versioned.BlockOf(e)
		root, err := a.config.SSZ().HashTreeRoot(block.Message())
		return map[string]any{"block_gossip": map[string]any{"slot": decimal(block.Slot()), "block": hexString(root[:])}}, err
	case *gloas.SignedExecutionPayloadEnvelope, *heze.SignedExecutionPayloadEnvelope, *izar.SignedExecutionPayloadEnvelope:
		envelope := versioned.EnvelopeOf(e)
		m := envelope.Message()
		return map[string]any{"execution_payload_gossip": map[string]any{
			"slot": decimal(envelope.Slot()), "builder_index": decimal(m.BuilderIndex),
			"block_hash": hexString(m.Payload.BlockHash[:]), "block_root": hexString(m.BeaconBlockRoot[:]),
		}}, nil
	case *fulu.DataColumnSidecar:
		header := &e.SignedBlockHeader.Message
		root, err := a.config.SSZ().HashTreeRoot(header)
		return map[string]any{"data_column_sidecar": map[string]any{
			"block_root": hexString(root[:]), "index": decimal(e.Index), "slot": decimal(header.Slot),
		}}, err
	case *izar.DataColumnSidecar:
		return map[string]any{"data_column_sidecar": map[string]any{
			"block_root": hexString(e.BeaconBlockRoot[:]), "index": decimal(e.Index), "slot": decimal(e.Slot),
		}}, nil
	case *heze.SingleAttestation, *izar.SingleAttestation:
		return map[string]any{"single_attestation": lazy{e}}, nil
	case *heze.PayloadAttestationMessage:
		return map[string]any{"payload_attestation_message": map[string]any{"version": a.forkAt(e.Data.Slot), "data": lazy{e}}}, nil
	case *izar.PayloadAttestationMessage:
		return map[string]any{"payload_attestation_message": map[string]any{"version": a.forkAt(e.Data.Slot), "data": lazy{e}}}, nil
	case *heze.SignedProposerPreferences:
		return map[string]any{"proposer_preferences": map[string]any{"version": a.forkAt(e.Message.ProposalSlot), "data": lazy{e}}}, nil
	case *izar.SignedProposerPreferences:
		return map[string]any{"proposer_preferences": map[string]any{"version": a.forkAt(e.Message.ProposalSlot), "data": lazy{e}}}, nil
	case *heze.ProposerSlashing, *izar.ProposerSlashing:
		return map[string]any{"proposer_slashing": lazy{e}}, nil
	case *fulu.AttesterSlashing, *heze.AttesterSlashing, *izar.AttesterSlashing:
		return map[string]any{"attester_slashing": lazy{e}}, nil
	case *fulu.SignedAggregateAndProof:
		return map[string]any{"attestation": lazy{&e.Message.Aggregate}}, nil
	case *heze.SignedAggregateAndProof:
		return map[string]any{"attestation": lazy{&e.Message.Aggregate}}, nil
	case *heze.SignedVoluntaryExit:
		return map[string]any{"voluntary_exit": lazy{e}}, nil
	case *heze.SignedBLSToExecutionChange:
		return map[string]any{"bls_to_execution_change": lazy{e}}, nil
	case *heze.SignedContributionAndProof:
		return map[string]any{"contribution_and_proof": lazy{e}}, nil
	case chain.ConfirmedEvent:
		return map[string]any{"fast_confirmation": map[string]any{
			"block": hexString(e.Root[:]), "slot": decimal(e.Slot), "current_slot": decimal(e.CurrentSlot),
		}}, nil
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
	root := signed.Header().StateRoot
	return hexString(root[:]), nil
}
