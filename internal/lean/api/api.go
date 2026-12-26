// Package api serves lean's HTTP API.
package api

import (
	"encoding/json"
	"net/http"

	"github.com/geanlabs/gean/internal/core/httpapi"
	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/lean/chain"
	"github.com/geanlabs/gean/internal/lean/genesis"
	"github.com/geanlabs/gean/internal/lean/transition"
	"github.com/geanlabs/gean/internal/lean/types"
)

// Duties is what the API tells of the node's duties, and changes of them.
type Duties interface {
	Aggregator() bool
	SetAggregator(on bool) (before bool)
	Syncing() bool
}

// Options is what the API serves.
type Options struct {
	Chain   *chain.Chain
	Network *genesis.Config
	Duties  Duties
	PeerID  string
	Version string
}

type checkpoint struct {
	Slot types.Slot `json:"slot"`
	Root types.Root `json:"root"`
}

type node struct {
	Root          types.Root           `json:"root"`
	Slot          types.Slot           `json:"slot"`
	ParentRoot    types.Root           `json:"parent_root"`
	ProposerIndex types.ValidatorIndex `json:"proposer_index"`
	Weight        int                  `json:"weight"`
}

// Handler returns the API's routes.
func Handler(o Options) http.Handler {
	mux := http.NewServeMux()
	reply := func(path string, get func() any) {
		mux.HandleFunc("GET /lean/v0/"+path, func(w http.ResponseWriter, _ *http.Request) {
			httpapi.WriteJSON(w, http.StatusOK, get())
		})
	}
	reply("health", func() any {
		return map[string]string{"status": "healthy", "service": "lean-rpc-api"}
	})
	reply("genesis", func() any {
		return map[string]uint64{"genesis_time": o.Network.GenesisTime, "validator_count": uint64(len(o.Network.Validators))}
	})
	reply("node/identity", func() any {
		return map[string]string{"version": o.Version, "peer_id": o.PeerID}
	})
	reply("node/syncing", o.syncing)
	reply("checkpoints/justified", func() any { return checkpointOf(o.Chain.Status().Justified) })
	reply("fork_choice", o.forkChoice)
	reply("admin/aggregator", func() any { return map[string]bool{"is_aggregator": o.Duties.Aggregator()} })
	mux.HandleFunc("POST /lean/v0/admin/aggregator", o.setAggregator)
	mux.HandleFunc("GET /lean/v0/states/finalized", o.finalizedState)
	mux.HandleFunc("GET /lean/v0/blocks/finalized", o.finalizedBlock)
	return mux
}

func checkpointOf(c types.Checkpoint) checkpoint { return checkpoint{c.Slot, c.Root} }

func (o *Options) syncing() any {
	status := o.Chain.Status()
	now := types.Slot(status.Intervals / types.IntervalsPerSlot)
	return struct {
		Syncing   bool       `json:"is_syncing"`
		Head      types.Slot `json:"head_slot"`
		Distance  types.Slot `json:"sync_distance"`
		Finalized types.Slot `json:"finalized_slot"`
	}{o.Duties.Syncing(), status.Head.Slot, now - min(now, status.Head.Slot), status.Finalized.Slot}
}

func (o *Options) forkChoice() any {
	status := o.Chain.Status()
	nodes := []node{}
	for _, b := range o.Chain.Tree() {
		// The tree starts somewhat before the finalized block.
		if b.Slot >= status.Finalized.Slot {
			nodes = append(nodes, node{b.Root, b.Slot, b.Parent, transition.Proposer(b.Slot, len(o.Network.Validators)), b.Weight})
		}
	}
	return struct {
		Nodes      []node     `json:"nodes"`
		Head       types.Root `json:"head"`
		Justified  checkpoint `json:"justified"`
		Finalized  checkpoint `json:"finalized"`
		Safe       types.Root `json:"safe_target"`
		Validators int        `json:"validator_count"`
	}{nodes, status.Head.Root, checkpointOf(status.Justified), checkpointOf(status.Finalized), status.Safe.Root, len(o.Network.Validators)}
}

func (o *Options) setAggregator(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&request); err != nil || request.Enabled == nil {
		http.Error(w, `the body has to be {"enabled": true} or {"enabled": false}`, http.StatusBadRequest)
		return
	}
	before := o.Duties.SetAggregator(*request.Enabled)
	if before != *request.Enabled {
		logger.Info(logger.Node, "aggregator: %t", *request.Enabled)
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]bool{"is_aggregator": *request.Enabled, "previous": before})
}

func (o *Options) finalizedState(w http.ResponseWriter, _ *http.Request) {
	state, err := o.Chain.State(o.Chain.Status().Finalized.Root)
	if err != nil {
		fail(w, err)
		return
	}
	writeSSZ(w, state)
}

func (o *Options) finalizedBlock(w http.ResponseWriter, _ *http.Request) {
	block, err := o.Chain.SignedBlock(o.Chain.Status().Finalized.Root)
	switch {
	case err != nil:
		fail(w, err)
	case block == nil:
		// Nobody has signed the genesis block, and one that the node started from is not here.
		http.Error(w, "the finalized block is not here", http.StatusNotFound)
	default:
		writeSSZ(w, block)
	}
}

func writeSSZ(w http.ResponseWriter, v interface{ MarshalSSZ() ([]byte, error) }) {
	encoded, err := v.MarshalSSZ()
	if err != nil {
		fail(w, err)
		return
	}
	httpapi.WriteSSZ(w, encoded)
}

func fail(w http.ResponseWriter, err error) {
	logger.Error(logger.Node, "answer a request to the API: %v", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}
