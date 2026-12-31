package api

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/specjson"
	"github.com/geanlabs/gean/testing/testchain"
)

func toJSON(t *testing.T, container any) string {
	t.Helper()
	text, err := specjson.Marshal(container)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// produced has the node make the block of slot 43, and returns it signed with its envelope.
func (f *fixture) produced() (*izar.SignedBeaconBlock, *izar.SignedExecutionPayloadEnvelope) {
	f.t.Helper()
	reveal := "0x"
	for _, part := range f.chain.Reveal(43) {
		reveal += fmt.Sprintf("%x", part)
	}
	response := f.post("/eth/v4/validator/blocks/43?include_payload=false&randao_reveal=" + reveal)
	block := new(izar.BeaconBlock)
	var answer struct{ Data json.RawMessage }
	err := json.Unmarshal(response.Body.Bytes(), &answer)
	if err == nil {
		err = specjson.Unmarshal(answer.Data, block)
	}
	if err != nil {
		f.t.Fatalf("%v in %.300s", err, response.Body)
	}
	root, err := f.config.SSZ().HashTreeRoot(block)
	if err != nil {
		f.t.Fatal(err)
	}
	return &izar.SignedBeaconBlock{Message: *block}, f.node.Made(root).Envelope.Izar
}

func TestPublishBlockAndEnvelope(t *testing.T) {
	t.Parallel()
	for _, blobs := range []int{0, 2} {
		f := newFixture(t)
		f.engine.SetBlobs(blobs)
		block, envelope := f.produced()
		root := envelope.Message.BeaconBlockRoot
		if code, got := f.get("POST", "/eth/v1/beacon/execution_payload_envelopes", toJSON(t, envelope)); code != 400 {
			t.Errorf("an envelope before its block: status %d, %v", code, got)
		}
		for range 2 {
			if code, got := f.get("POST", "/eth/v2/beacon/blocks", toJSON(t, block)); code != 200 {
				t.Fatalf("block: status %d, %v", code, got)
			}
		}
		if head := f.node.Summary().Head; head != root {
			t.Errorf("head %x, want the block %x", head, root)
		}
		if code, got := f.get("POST", "/eth/v1/beacon/execution_payload_envelopes", toJSON(t, envelope)); code != 200 {
			t.Fatalf("envelope: status %d, %v", code, got)
		}
		if code, got := f.get("GET", "/eth/v1/validator/payload_attestation_data?slot=43", ""); code != 200 ||
			at(t, got, "data.payload_present") != true || at(t, got, "data.blob_data_available") != true {
			t.Errorf("%d blobs: payload vote: status %d, %v", blobs, code, got)
		}

		second := *block
		second.Message.Body.Graffiti[0] = 1
		if code, _ := f.get("POST", "/eth/v2/beacon/blocks", toJSON(t, &second)); code != 400 {
			t.Errorf("a second block of the slot: status %d, want 400", code)
		}
	}
}

// Another node of the validator client may have made the block, and then its blobs come along.
func TestPublishForeignEnvelope(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	made := f.chain.Build(f.blocks[40], 43, testchain.Options{Blobs: 1})
	encoded, err := f.config.SSZ().MarshalSSZ(made.Signed)
	if err != nil {
		t.Fatal(err)
	}
	send := func(path, body string, headers map[string]string) int {
		request := httptest.NewRequest("POST", path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/octet-stream")
		for name, value := range headers {
			request.Header.Set(name, value)
		}
		response := httptest.NewRecorder()
		f.handler.ServeHTTP(response, request)
		if response.Code != 200 {
			t.Logf("%s", response.Body)
		}
		return response.Code
	}
	if code := send("/eth/v2/beacon/blocks?broadcast_validation=consensus", string(encoded), nil); code != 200 {
		t.Fatalf("block: status %d", code)
	}
	envelope, err := f.config.SSZ().MarshalSSZ(made.Envelope)
	if err != nil {
		t.Fatal(err)
	}
	if code := send("/eth/v1/beacon/execution_payload_envelopes", string(envelope), nil); code != 400 {
		t.Errorf("without blobs: status %d, want 400", code)
	}
	proofs := make([]types.KZGProof, 128)
	for i := range proofs {
		proofs[i][0] = 0xc0
	}
	contents, err := f.config.SSZ().MarshalSSZ(&izar.SignedExecutionPayloadEnvelopeContents{
		SignedExecutionPayloadEnvelope: made.Envelope, KZGProofs: proofs, Blobs: [][]byte{make([]byte, 131072)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if code := send("/eth/v1/beacon/execution_payload_envelopes", string(contents), map[string]string{"Eth-Blob-Data-Included": "true"}); code != 200 {
		t.Errorf("with blobs: status %d", code)
	}
}

func TestSubmitVotes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	votes := f.chain.SingleVotes(f.blocks[40], 42)
	bad := *votes[1]
	bad.CommitteeIndex = 50
	list := func(items ...*izar.SingleAttestation) string {
		var texts []string
		for _, item := range items {
			texts = append(texts, toJSON(t, item))
		}
		return "[" + strings.Join(texts, ",") + "]"
	}
	const path = "/eth/v2/beacon/pool/attestations"
	code, got := f.get("POST", path, list(votes[0], &bad, votes[1]))
	if code != 400 || len(at(t, got, "failures").([]any)) != 1 || at(t, got, "failures.0.index") != 1.0 {
		t.Errorf("one bad vote of three: status %d, %v", code, got)
	}
	for range 2 {
		if code, got := f.get("POST", path, list(votes...)); code != 200 {
			t.Errorf("votes: status %d, %v", code, got)
		}
	}
	pool := func(query string) []any {
		t.Helper()
		code, got := f.get("GET", path+query, "")
		if code != 200 || at(t, got, "version") != "izar" {
			t.Fatalf("pool: status %d, %v", code, got)
		}
		return at(t, got, "data").([]any)
	}
	if got := pool(""); len(got) != len(votes) || at(t, got[0], "data.slot") != decimal(votes[0].Data.Slot) {
		t.Errorf("%d votes in the pool, want %d", len(got), len(votes))
	}
	if got := pool("?slot=1"); len(got) != 0 {
		t.Errorf("%d votes of slot 1", len(got))
	}
	for _, body := range []string{`{}`, `[{}]`, `[1]`, `["x"]`} {
		if code, _ := f.get("POST", path, body); code != 400 {
			t.Errorf("%s: status %d, want 400", body, code)
		}
	}
}

func TestSubmitSlashing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	slashing := &izar.ProposerSlashing{}
	slashing.SignedHeader1.Message = izar.BeaconBlockHeader{ProposerIndex: 3}
	slashing.SignedHeader2.Message = izar.BeaconBlockHeader{ProposerIndex: 3, StateRoot: types.Root{1}}
	const path = "/eth/v1/beacon/pool/proposer_slashings"
	if code, got := f.get("POST", path, toJSON(t, slashing)); code != 200 {
		t.Errorf("status %d, %v", code, got)
	}
	slashing.SignedHeader1.Message.ProposerIndex = 4
	if code, _ := f.get("POST", path, toJSON(t, slashing)); code != 400 {
		t.Errorf("headers of two proposers: status %d, want 400", code)
	}
	if _, got := f.get("GET", path, ""); len(at(t, got, "data").([]any)) != 1 || at(t, got, "data.0.signed_header_1.message.proposer_index") != "3" {
		t.Errorf("slashings in the pool: %v", got)
	}
}
