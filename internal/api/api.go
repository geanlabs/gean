// Package api serves the Beacon API, as far as gean has what it asks for.
//
// https://github.com/ethereum/beacon-APIs
package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/geanlabs/gean/internal/chain"
	"github.com/geanlabs/gean/internal/core/httpapi"
	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/core/p2p/host"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/p2p"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// Options is what the API is of.
type Options struct {
	Chain *chain.Chain
	Host  *host.Host
	// Gossip is where the messages of validators go.
	Gossip *p2p.Gossip
	// Behind reports whether the node is catching up with its peers.
	Behind func() bool
	// Version names the client and its build.
	Version string
	// ExecutionVersion asks the execution client for its own. It may be nil.
	ExecutionVersion func(context.Context, execution.ClientVersion) ([]execution.ClientVersion, error)
}

type api struct {
	Options
	config *types.Config
	// slow has the request that does what takes much of the processor.
	slow chan struct{}
}

// Handler returns the handler of all routes.
func Handler(o Options) http.Handler {
	a := &api{o, o.Chain.Config, make(chan struct{}, 1)}
	mux := http.NewServeMux()
	for route, handle := range map[string]func(*http.Request) (*answer, error){
		"GET /eth/v1/node/version":            a.version,
		"GET /eth/v2/node/version":            a.versions,
		"GET /eth/v1/node/identity":           a.identity,
		"GET /eth/v1/node/syncing":            a.syncing,
		"GET /eth/v1/node/health":             a.health,
		"GET /eth/v1/node/peers":              a.peers,
		"GET /eth/v1/node/peers/{peer_id}":    a.peer,
		"GET /eth/v1/node/peer_count":         a.peerCount,
		"GET /eth/v1/config/spec":             a.spec,
		"GET /eth/v1/config/fork_schedule":    a.forkSchedule,
		"GET /eth/v1/config/deposit_contract": a.depositContract,

		"GET /eth/v1/beacon/genesis":                                a.genesis,
		"GET /eth/v1/beacon/headers":                                a.headers,
		"GET /eth/v1/beacon/headers/{block_id}":                     a.header,
		"GET /eth/v2/beacon/blocks/{block_id}":                      a.block,
		"GET /eth/v1/beacon/blocks/{block_id}/root":                 a.blockRoot,
		"GET /eth/v2/beacon/blocks/{block_id}/attestations":         a.blockAttestations,
		"GET /eth/v1/beacon/execution_payload_envelopes/{block_id}": a.envelope,
		"GET /eth/v1/beacon/blobs/{block_id}":                       a.blobs,
		"GET /eth/v1/debug/beacon/data_column_sidecars/{block_id}":  a.dataColumns,

		"GET /eth/v1/beacon/rewards/blocks/{block_id}":          a.blockRewards,
		"POST /eth/v1/beacon/rewards/sync_committee/{block_id}": a.syncCommitteeRewards,
		"POST /eth/v1/beacon/rewards/attestations/{epoch}":      a.attestationRewards,

		"POST /eth/v2/beacon/blocks":                        a.synced(a.publishBlock),
		"POST /eth/v1/beacon/execution_payload_envelopes":   a.synced(a.publishEnvelope),
		"GET /eth/v2/beacon/pool/attestations":              a.poolAttestations,
		"GET /eth/v1/beacon/pool/payload_attestations":      a.poolPayloadVotes,
		"GET /eth/v1/beacon/pool/proposer_slashings":        a.poolProposerSlashings,
		"GET /eth/v2/beacon/pool/attester_slashings":        a.poolAttesterSlashings,
		"GET /eth/v1/beacon/pool/voluntary_exits":           a.poolExits,
		"GET /eth/v1/beacon/pool/bls_to_execution_changes":  a.poolCredentialChanges,
		"GET /eth/v1/beacon/proposer_preferences":           a.proposerPreferences,
		"POST /eth/v1/beacon/execution_payload_bids":        a.publishBid,
		"POST /eth/v2/beacon/pool/attestations":             a.synced(a.submitAll(kind{of[heze.SingleAttestation](), of[izar.SingleAttestation]()})),
		"POST /eth/v1/beacon/pool/payload_attestations":     a.synced(a.submitAll(kind{of[heze.PayloadAttestationMessage](), of[izar.PayloadAttestationMessage]()})),
		"POST /eth/v1/beacon/pool/proposer_slashings":       a.submitOne(kind{of[heze.ProposerSlashing](), of[izar.ProposerSlashing]()}),
		"POST /eth/v2/beacon/pool/attester_slashings":       a.submitOne(kind{of[heze.AttesterSlashing](), of[izar.AttesterSlashing]()}),
		"POST /eth/v1/beacon/pool/voluntary_exits":          a.submitOne(kind{bls: of[heze.SignedVoluntaryExit]()}),
		"POST /eth/v1/beacon/pool/bls_to_execution_changes": a.submitAll(kind{bls: of[heze.SignedBLSToExecutionChange]()}),
		"POST /eth/v1/beacon/pool/sync_committees":          a.synced(a.submitAll(kind{bls: of[heze.SyncCommitteeMessage]()})),

		"GET /eth/v2/debug/beacon/states/{state_id}":                  a.state,
		"GET /eth/v2/debug/beacon/heads":                              a.heads,
		"GET /eth/v2/debug/fork_choice":                               a.forkChoice,
		"GET /eth/v1/beacon/states/{state_id}/root":                   a.stateRoot,
		"GET /eth/v1/beacon/states/{state_id}/fork":                   a.stateFork,
		"GET /eth/v1/beacon/states/{state_id}/finality_checkpoints":   a.finalityCheckpoints,
		"GET /eth/v1/beacon/states/{state_id}/randao":                 a.randao,
		"GET /eth/v1/beacon/states/{state_id}/validators":             a.validators,
		"POST /eth/v1/beacon/states/{state_id}/validators":            a.validators,
		"GET /eth/v1/beacon/states/{state_id}/validators/{validator}": a.validator,
		"GET /eth/v1/beacon/states/{state_id}/validator_balances":     a.validatorBalances,
		"POST /eth/v1/beacon/states/{state_id}/validator_balances":    a.validatorBalances,
		"GET /eth/v1/beacon/states/{state_id}/validator_identities":   a.validatorIdentities,
		"POST /eth/v1/beacon/states/{state_id}/validator_identities":  a.validatorIdentities,
		"GET /eth/v1/beacon/states/{state_id}/committees":             a.committees,
		"POST /eth/v1/beacon/states/{state_id}/builders":              a.builders,

		"GET /eth/v1/beacon/states/{state_id}/pending_deposits":            a.stateList(func(s *izar.BeaconState) any { return s.PendingDeposits }, func(s *heze.BeaconState) any { return s.PendingDeposits }),
		"GET /eth/v1/beacon/states/{state_id}/pending_partial_withdrawals": a.stateList(func(s *izar.BeaconState) any { return s.PendingPartialWithdrawals }, func(s *heze.BeaconState) any { return s.PendingPartialWithdrawals }),
		"GET /eth/v1/beacon/states/{state_id}/pending_consolidations":      a.stateList(func(s *izar.BeaconState) any { return s.PendingConsolidations }, func(s *heze.BeaconState) any { return s.PendingConsolidations }),
		"GET /eth/v1/beacon/states/{state_id}/proposer_lookahead":          a.stateList(func(s *izar.BeaconState) any { return s.ProposerLookahead }, func(s *heze.BeaconState) any { return s.ProposerLookahead }),
		"GET /eth/v1/beacon/states/{state_id}/builder_pending_withdrawals": a.stateList(func(s *izar.BeaconState) any { return s.BuilderPendingWithdrawals }, func(s *heze.BeaconState) any { return s.BuilderPendingWithdrawals }),
		"GET /eth/v1/beacon/states/{state_id}/builder_pending_payments":    a.stateList(func(s *izar.BeaconState) any { return s.BuilderPendingPayments }, func(s *heze.BeaconState) any { return s.BuilderPendingPayments }),
		"GET /eth/v1/beacon/states/{state_id}/ptc":                         a.ptc,
		"GET /eth/v1/beacon/states/{state_id}/sync_committees":             a.syncCommittees,

		"GET /eth/v1/beacon/light_client/bootstrap/{block_root}": a.lightClientBootstrap,
		"GET /eth/v1/beacon/light_client/updates":                a.lightClientUpdates,
		"GET /eth/v1/beacon/light_client/finality_update":        a.lightClientFinality,
		"GET /eth/v1/beacon/light_client/optimistic_update":      a.lightClientOptimistic,

		"GET /eth/v1/validator/duties/proposer/{epoch}":         a.synced(a.proposerDuties),
		"GET /eth/v2/validator/duties/proposer/{epoch}":         a.synced(a.proposerDuties),
		"POST /eth/v1/validator/duties/attester/{epoch}":        a.synced(a.attesterDuties),
		"POST /eth/v1/validator/duties/ptc/{epoch}":             a.synced(a.ptcDuties),
		"GET /eth/v1/validator/attestation_data":                a.synced(a.attestationData),
		"GET /eth/v1/validator/payload_attestation_data":        a.synced(a.payloadAttestationData),
		"POST /eth/v1/validator/proposer_preferences":           a.submitAll(kind{of[heze.SignedProposerPreferences](), of[izar.SignedProposerPreferences]()}),
		"POST /eth/v1/validator/beacon_committee_subscriptions": a.subscribe,
		// The node is on all subnets of the sync committee.
		"POST /eth/v1/validator/sync_committee_subscriptions":                   func(*http.Request) (*answer, error) { return &answer{}, nil },
		"POST /eth/v1/validator/duties/sync/{epoch}":                            a.synced(a.syncDuties),
		"GET /eth/v2/validator/aggregate_attestation":                           a.synced(a.aggregate),
		"POST /eth/v2/validator/aggregate_and_proofs":                           a.synced(a.submitAll(kind{bls: of[heze.SignedAggregateAndProof]()})),
		"GET /eth/v1/validator/sync_committee_contribution":                     a.synced(a.contribution),
		"POST /eth/v1/validator/contribution_and_proofs":                        a.synced(a.submitAll(kind{bls: of[heze.SignedContributionAndProof]()})),
		"POST /eth/v1/validator/prepare_beacon_proposer":                        a.prepareProposers,
		"POST /eth/v1/validator/liveness/{epoch}":                               a.synced(a.liveness),
		"GET /eth/v3/validator/blocks/{slot}":                                   a.synced(a.produceFulu),
		"POST /eth/v4/validator/blocks/{slot}":                                  a.synced(a.produceBlock),
		"GET /eth/v1/validator/execution_payload_envelopes/{slot}/{block_root}": a.madeEnvelope,
	} {
		mux.Handle(route, respond(handle))
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		fail(w, httpError{http.StatusNotFound, "no such endpoint"})
	})
	mux.HandleFunc("GET /eth/v1/events", a.events)
	return mux
}

// answer is what an endpoint returns.
type answer struct {
	// status is 200 unless set.
	status int
	// data goes in the "data" of the JSON, and meta next to it. Without data, the answer has no body.
	data any
	// list is the whole JSON of an answer that has no "data".
	list []any
	meta map[string]any
	// fork is set if the form of the data depends on it.
	fork    string
	headers map[string]string
	// ssz returns the data in SSZ, for endpoints that have it.
	ssz func() ([]byte, error)
}

// httpError is an error for the client.
type httpError struct {
	status  int
	message string
}

// listError is an error for a client that sent a list, with what is wrong by the place in it.
type listError map[int]error

func (e listError) Error() string { return fmt.Sprintf("%d of the messages were refused", len(e)) }

func (e httpError) Error() string { return e.message }

func badRequest(format string, args ...any) error {
	return httpError{http.StatusBadRequest, fmt.Sprintf(format, args...)}
}

func notFound(format string, args ...any) error {
	return httpError{http.StatusNotFound, fmt.Sprintf(format, args...)}
}

func respond(handle func(*http.Request) (*answer, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The largest body is a payload with its blobs in JSON.
		r.Body = http.MaxBytesReader(w, r.Body, 64<<20)
		a, err := handle(r)
		if err != nil {
			fail(w, err)
			return
		}
		for name, value := range a.headers {
			w.Header().Set(name, value)
		}
		if a.fork != "" {
			w.Header().Set("Eth-Consensus-Version", a.fork)
		}
		if a.ssz != nil && prefersSSZ(r.Header.Get("Accept")) {
			encoded, err := a.ssz()
			if err != nil {
				fail(w, err)
				return
			}
			httpapi.WriteSSZ(w, encoded)
			return
		}
		status := a.status
		if status == 0 {
			status = http.StatusOK
		}
		if a.list != nil {
			httpapi.WriteJSON(w, status, a.list)
			return
		}
		if a.data == nil {
			w.WriteHeader(status)
			return
		}
		body := map[string]any{"data": a.data}
		for name, value := range a.meta {
			body[name] = value
		}
		if a.fork != "" {
			body["version"] = a.fork
		}
		httpapi.WriteJSON(w, status, body)
	})
}

func fail(w http.ResponseWriter, err error) {
	var known httpError
	var refused listError
	switch {
	case errors.As(err, &refused):
		failures := []any{}
		for _, i := range slices.Sorted(maps.Keys(refused)) {
			failures = append(failures, map[string]any{"index": i, "message": refused[i].Error()})
		}
		httpapi.WriteJSON(w, http.StatusBadRequest, map[string]any{"code": http.StatusBadRequest, "message": err.Error(), "failures": failures})
		return
	case errors.As(err, &known):
	case errors.Is(err, chain.ErrNoState):
		known = httpError{http.StatusNotFound, err.Error()}
	case errors.Is(err, chain.ErrCannotPropose), errors.Is(err, chain.ErrNoDuty), errors.Is(err, chain.ErrNoLiveness):
		known = httpError{http.StatusBadRequest, err.Error()}
	case errors.Is(err, chain.ErrOptimistic), errors.Is(err, chain.ErrUnwatched):
		known = httpError{http.StatusServiceUnavailable, err.Error()}
	default:
		logger.Warn(logger.API, "%v", err)
		known = httpError{http.StatusInternalServerError, err.Error()}
	}
	httpapi.WriteJSON(w, known.status, map[string]any{"code": known.status, "message": known.message})
}

// prefersSSZ reports whether an Accept header ranks SSZ over JSON.
func prefersSSZ(accept string) bool {
	var ssz, json float64
	for option := range strings.SplitSeq(accept, ",") {
		media, parameters, _ := strings.Cut(option, ";")
		quality := 1.0
		for parameter := range strings.SplitSeq(parameters, ";") {
			if value, ok := strings.CutPrefix(strings.TrimSpace(parameter), "q="); ok {
				quality, _ = strconv.ParseFloat(value, 64)
			}
		}
		switch strings.TrimSpace(media) {
		case "application/octet-stream":
			ssz = max(ssz, quality)
		case "application/json", "application/*", "*/*":
			json = max(json, quality)
		}
	}
	return ssz > json
}

func hexString(b []byte) string { return fmt.Sprintf("0x%x", b) }

func decimal[T ~uint64](v T) string { return strconv.FormatUint(uint64(v), 10) }
