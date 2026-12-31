package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"testing"

	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/testing/testchain"
)

func TestPool(t *testing.T) {
	t.Parallel()
	f := newBLSFixture(t, 1000)
	list := func(path string) []any {
		t.Helper()
		return at(t, f.ask("GET", path, ""), "data").([]any)
	}
	for slot := types.Slot(1); slot <= 2; slot++ {
		f.propose(slot)
		f.attest(slot)
		f.clock.Advance(f.untilSlot(slot + 1))
	}

	const attestations = "/eth/v2/beacon/pool/attestations"
	if got := f.ask("GET", attestations, ""); at(t, got, "version") != "gloas" || len(at(t, got, "data").([]any)) != 4 {
		t.Errorf("attestations %.300v, want those of two committees in each slot", got)
	}
	for query, want := range map[string]int{"?slot=1": 2, "?slot=2&committee_index=0": 1, "?committee_index=1": 2, "?slot=3": 0} {
		got := list(attestations + query)
		if len(got) != want {
			t.Errorf("%s: %d attestations, want %d", query, len(got), want)
		}
		for i := range got {
			attestation := new(heze.Attestation)
			f.read(got, fmt.Sprint(i), attestation)
			// All of the committee are in one aggregate, though each sent its own vote.
			if voters := transition.BitlistCount(attestation.AggregationBits); voters != testchain.Validators/int(f.config.SlotsPerEpoch)/2 { //nolint:gosec // It is small.
				t.Errorf("%s: an aggregate of %d votes", query, voters)
			}
		}
	}
	const payloadVotes = "/eth/v1/beacon/pool/payload_attestations"
	first, second := list(payloadVotes+"?slot=1"), list(payloadVotes+"?slot=2")
	if all := list(payloadVotes); len(first) == 0 || len(all) != len(first)+len(second) || at(t, second[0], "data.slot") != "2" {
		t.Errorf("payload votes: %d of slot 1, %d of slot 2, %d in all", len(first), len(second), len(all))
	}

	slashing := &heze.ProposerSlashing{}
	slashing.SignedHeader1.Message.ProposerIndex = 4
	attesters := &heze.AttesterSlashing{}
	attesters.Attestation1.AttestingIndices = []types.ValidatorIndex{5}
	lists := map[string]string{
		"/eth/v1/beacon/pool/proposer_slashings":       "0.signed_header_1.message.proposer_index",
		"/eth/v2/beacon/pool/attester_slashings":       "0.attestation_1.attesting_indices.0",
		"/eth/v1/beacon/pool/voluntary_exits":          "0.message.validator_index",
		"/eth/v1/beacon/pool/bls_to_execution_changes": "0.message.validator_index",
	}
	for path := range lists {
		if got := list(path); len(got) != 0 {
			t.Errorf("%s has %v at first", path, got)
		}
	}
	if err := f.node.Do(t.Context(), func(*validate.Checker) {
		for _, message := range []any{
			slashing, attesters, &heze.SignedVoluntaryExit{Message: heze.VoluntaryExit{ValidatorIndex: 6}},
			&heze.SignedBLSToExecutionChange{Message: heze.BLSToExecutionChange{ValidatorIndex: 7}},
		} {
			f.node.Receive("", message)
		}
	}); err != nil {
		t.Fatal(err)
	}
	got := map[string]any{}
	for path, field := range lists {
		got[path] = at(t, list(path), field)
	}
	if want := map[string]any{
		"/eth/v1/beacon/pool/proposer_slashings": "4", "/eth/v2/beacon/pool/attester_slashings": "5",
		"/eth/v1/beacon/pool/voluntary_exits": "6", "/eth/v1/beacon/pool/bls_to_execution_changes": "7",
	}; !maps.Equal(got, want) {
		t.Errorf("validators in the pools: %v, want %v", got, want)
	}
	for _, path := range []string{attestations + "?slot=x", attestations + "?committee_index=-1", payloadVotes + "?slot="} {
		if code, _ := f.get("GET", path, ""); code != 400 {
			t.Errorf("%s: status %d, want 400", path, code)
		}
	}
}

func TestProposerPreferences(t *testing.T) {
	t.Parallel()
	f := newBLSFixture(t, 1000)
	f.propose(1)
	const path = "/eth/v1/beacon/proposer_preferences"
	duties := f.ask("GET", "/eth/v2/validator/duties/proposer/1", "")
	dependent, ok := parseRoot(at(t, duties, "dependent_root").(string))
	if !ok {
		t.Fatalf("dependent root of %v", duties)
	}
	var texts []any
	var encoded []byte
	for slot := types.Slot(10); slot < 12; slot++ {
		proposer := f.duties("GET", "/eth/v2/validator/duties/proposer", slot)[0].validator
		signed := &heze.SignedProposerPreferences{Message: izar.ProposerPreferences{
			DependentRoot: dependent, ProposalSlot: slot, ValidatorIndex: proposer, FeeRecipient: types.ExecutionAddress{byte(slot)}, TargetGasLimit: 60_000_000,
		}}
		signed.Signature = f.keys.Sign(proposer, &signed.Message, [4]byte{0x0d}, 1)
		texts = append(texts, signed)
		one, err := f.config.SSZ().MarshalSSZ(signed)
		if err != nil {
			t.Fatal(err)
		}
		encoded = append(encoded, one...)
	}
	f.submit("/eth/v1/validator/proposer_preferences", texts)

	for query, want := range map[string]int{
		"": 2, "?slot=11": 1, "?slot=12": 0, "?dependent_root=" + hexRoot(dependent): 2, "?dependent_root=" + hexRoot(types.Root{1}): 0,
	} {
		got := f.ask("GET", path+query, "")
		if list := at(t, got, "data").([]any); len(list) != want || at(t, got, "version") != "gloas" && at(t, got, "version") != "heze" {
			t.Errorf("%s: %v, want %d", query, got, want)
		}
	}
	if response := f.do("GET", path, "application/octet-stream", ""); response.Body.String() != string(encoded) {
		t.Errorf("SSZ: status %d, %d bytes, want %d", response.Code, response.Body.Len(), len(encoded))
	}
	for _, query := range []string{"?slot=x", "?dependent_root=x"} {
		if code, _ := f.get("GET", path+query, ""); code != 400 {
			t.Errorf("%s: status %d, want 400", query, code)
		}
	}
	// Builders have no use for those of slots that are over.
	f.clock.Advance(f.untilSlot(11))
	if list := at(t, f.ask("GET", path, ""), "data").([]any); len(list) != 1 {
		t.Errorf("%d in slot 11, want 1", len(list))
	}
}

func TestVersions(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	want := execution.ClientVersion{Code: "GE", Name: "go-ethereum", Version: "1", Commit: "0x01020304"}
	var failure error
	var told execution.ClientVersion
	f.handler = Handler(Options{Chain: f.node, Version: "gean/0a0b0c0d", ExecutionVersion: func(_ context.Context, own execution.ClientVersion) ([]execution.ClientVersion, error) {
		told = own
		return []execution.ClientVersion{want}, failure
	}})
	_, got := f.get("GET", "/eth/v2/node/version", "")
	if at(t, got, "data.beacon_node.commit") != "0x0a0b0c0d" || at(t, got, "data.beacon_node.name") != "gean" || at(t, got, "data.execution_client.code") != "GE" || told.Commit != "0x0a0b0c0d" {
		t.Errorf("versions %v, and the execution client was told %v", got, told)
	}
	failure = errors.New("no such method")
	code, got := f.get("GET", "/eth/v2/node/version", "")
	if _, ok := at(t, got, "data").(map[string]any)["execution_client"]; code != 200 || ok {
		t.Errorf("without an answer: status %d, %v", code, got)
	}
}
