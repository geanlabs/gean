package api

import (
	"net/http"
	"slices"
	"strconv"

	"github.com/geanlabs/gean/internal/core/p2p/host"
)

func (a *api) version(*http.Request) (*answer, error) {
	return &answer{data: map[string]any{"version": a.Version}}, nil
}

func (a *api) identity(*http.Request) (*answer, error) {
	id := a.Host.PeerID().String()
	addresses := []string{}
	for _, address := range a.Host.Addrs() {
		addresses = append(addresses, address.String()+"/p2p/"+id)
	}
	record := ""
	if node := a.Host.Node(); node != nil {
		record = node.String()
	}
	metaData := a.Chain.MetaData()
	return &answer{data: map[string]any{
		"peer_id": id, "enr": record, "p2p_addresses": addresses, "discovery_addresses": []string{},
		"metadata": map[string]any{
			"seq_number": decimal(metaData.SeqNumber), "attnets": hexString(metaData.Attnets[:]),
			"custody_group_count": decimal(metaData.CustodyGroupCount),
		},
	}}, nil
}

func (a *api) syncing(*http.Request) (*answer, error) {
	chain, now := a.Chain.Summary(), a.Chain.CurrentSlot()
	return &answer{data: map[string]any{
		"head_slot": decimal(chain.HeadSlot), "sync_distance": decimal(now - min(now, chain.HeadSlot)),
		"is_syncing": a.Behind(), "is_optimistic": chain.Optimistic, "el_offline": a.Chain.EngineAway(),
	}}, nil
}

func (a *api) health(r *http.Request) (*answer, error) {
	degraded := http.StatusPartialContent
	if text := r.URL.Query().Get("syncing_status"); text != "" {
		status, err := strconv.Atoi(text)
		// Go panics on a status below 100, and one below 200 is not the end of an answer.
		if err != nil || status < 200 || status > 599 {
			return nil, badRequest("syncing_status %q is not from 200 to 599", text)
		}
		degraded = status
	}
	if a.Behind() || a.Chain.Summary().Optimistic || a.Chain.EngineAway() {
		return &answer{status: degraded}, nil
	}
	return &answer{}, nil
}

func peerJSON(c host.Connection) map[string]any {
	direction := "inbound"
	if c.Outbound {
		direction = "outbound"
	}
	return map[string]any{
		"peer_id": c.ID.String(), "enr": nil, "last_seen_p2p_address": c.Address.String(),
		"state": "connected", "direction": direction,
	}
}

func (a *api) peers(r *http.Request) (*answer, error) {
	states, directions := queryList(r, "state"), queryList(r, "direction")
	list := []any{}
	for _, c := range a.Host.Connections() {
		peer := peerJSON(c)
		if (len(states) == 0 || slices.Contains(states, "connected")) &&
			(len(directions) == 0 || slices.Contains(directions, peer["direction"].(string))) {
			list = append(list, peer)
		}
	}
	return &answer{data: list, meta: map[string]any{"meta": map[string]any{"count": len(list)}}}, nil
}

func (a *api) peer(r *http.Request) (*answer, error) {
	for _, c := range a.Host.Connections() {
		if c.ID.String() == r.PathValue("peer_id") {
			return &answer{data: peerJSON(c)}, nil
		}
	}
	return nil, notFound("no such peer")
}

func (a *api) peerCount(*http.Request) (*answer, error) {
	return &answer{data: map[string]any{
		"connected": strconv.Itoa(len(a.Host.Connections())), "disconnected": "0", "connecting": "0", "disconnecting": "0",
	}}, nil
}

func (a *api) spec(*http.Request) (*answer, error) { return &answer{data: a.config.Spec()}, nil }

func (a *api) forkSchedule(*http.Request) (*answer, error) {
	list := []any{}
	for _, fork := range a.config.ForkSchedule() {
		list = append(list, map[string]any{
			"previous_version": hexString(fork.Previous[:]), "current_version": hexString(fork.Version[:]),
			"epoch": decimal(fork.Epoch),
		})
	}
	return &answer{data: list}, nil
}

func (a *api) depositContract(*http.Request) (*answer, error) {
	spec := a.config.Spec()
	return &answer{data: map[string]any{"chain_id": spec["DEPOSIT_CHAIN_ID"], "address": spec["DEPOSIT_CONTRACT_ADDRESS"]}}, nil
}
