package api

import (
	"encoding/hex"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/geanlabs/gean/internal/core/p2p/host"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/p2p"
	"github.com/geanlabs/gean/internal/types"
)

func (a *api) version(*http.Request) (*answer, error) {
	return &answer{data: map[string]any{"version": a.Version}}, nil
}

// versions returns this client's version and that of the execution client, if it tells.
func (a *api) versions(r *http.Request) (*answer, error) {
	name, commit, _ := strings.Cut(a.Version, "/")
	own := execution.ClientVersion{Code: "GN", Name: name, Version: a.Version, Commit: "0x00000000"}
	if digits, err := hex.DecodeString(commit); err == nil && len(digits) == 4 {
		own.Commit = hexString(digits)
	}
	data := map[string]any{"beacon_node": own}
	if a.ExecutionVersion != nil {
		if versions, err := a.ExecutionVersion(r.Context(), own); err == nil && len(versions) > 0 {
			data["execution_client"] = versions[0]
		}
	}
	return &answer{data: data}, nil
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
	syncnets := p2p.Syncnets(a.config, types.Epoch(uint64(a.Chain.CurrentSlot())/a.config.SlotsPerEpoch))
	return &answer{data: map[string]any{
		"peer_id": id, "enr": record, "p2p_addresses": addresses, "discovery_addresses": []string{},
		"metadata": map[string]any{
			"seq_number": decimal(metaData.SeqNumber), "attnets": hexString(metaData.Attnets[:]),
			"syncnets":            hexString(syncnets[:]),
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

// constants are those of the spec that the Beacon API's spec has besides the preset and the config, and
// that clients read: the domain types of the forks up to Izar, how many validators aggregate, and Gloas's builder
// payment threshold.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#constants
var constants = map[string]any{
	"DOMAIN_BEACON_PROPOSER": "0x00000000", "DOMAIN_BEACON_ATTESTER": "0x01000000", "DOMAIN_RANDAO": "0x02000000",
	"DOMAIN_DEPOSIT": "0x03000000", "DOMAIN_VOLUNTARY_EXIT": "0x04000000", "DOMAIN_SELECTION_PROOF": "0x05000000",
	"DOMAIN_AGGREGATE_AND_PROOF": "0x06000000", "DOMAIN_APPLICATION_MASK": "0x00000001",
	"DOMAIN_SYNC_COMMITTEE": "0x07000000", "DOMAIN_SYNC_COMMITTEE_SELECTION_PROOF": "0x08000000",
	"DOMAIN_CONTRIBUTION_AND_PROOF": "0x09000000", "DOMAIN_BLS_TO_EXECUTION_CHANGE": "0x0a000000",
	"DOMAIN_BEACON_BUILDER": "0x0b000000", "DOMAIN_PTC_ATTESTER": "0x0c000000", "DOMAIN_PROPOSER_PREFERENCES": "0x0d000000",
	"DOMAIN_BUILDER_DEPOSIT": "0x0e000000", "DOMAIN_ORBIT": "0x12000000",
	"TARGET_AGGREGATORS_PER_COMMITTEE": "16", "SYNC_COMMITTEE_SUBNET_COUNT": "4", "TARGET_AGGREGATORS_PER_SYNC_SUBCOMMITTEE": "16",
	"BUILDER_PAYMENT_THRESHOLD_NUMERATOR": "6", "BUILDER_PAYMENT_THRESHOLD_DENOMINATOR": "10",
}

func (a *api) spec(*http.Request) (*answer, error) {
	spec := maps.Clone(a.config.Spec())
	maps.Copy(spec, constants)
	return &answer{data: spec}, nil
}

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
