package execution

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// fuluConfig is of a network that has Fulu from genesis and Gloas from slot 16.
func fuluConfig(t *testing.T) *types.Config {
	t.Helper()
	data, err := os.ReadFile("../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, fork := range []string{"ALTAIR", "BELLATRIX", "CAPELLA", "DENEB", "ELECTRA", "FULU"} {
		text = strings.Replace(text, "\n"+fork+"_FORK_EPOCH: 18446744073709551615", "\n"+fork+"_FORK_EPOCH: 0", 1)
	}
	c, err := types.ParseConfig([]byte(strings.Replace(text, "\nGLOAS_FORK_EPOCH: 18446744073709551615", "\nGLOAS_FORK_EPOCH: 2", 1)))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// fuluClient is newTestClient on a network that is in Fulu until slot 16.
func fuluClient(t *testing.T, answer string) (*Client, *rpcRequest) {
	t.Helper()
	client, last := newTestClient(t, answer)
	client.config = fuluConfig(t)
	return client, last
}

func TestNewPayloadOfFulu(t *testing.T) {
	client, last := fuluClient(t, `"result":{"status":"VALID"}`)
	payload := testPayload()
	payload.BlockAccessList = nil
	for slot, method := range map[uint64]string{15: "engine_newPayloadV4", 16: "engine_newPayloadV5"} {
		payload.SlotNumber = slot
		if status, err := client.NewPayload(t.Context(), &izar.NewPayloadRequest{ExecutionPayload: payload}); err != nil || status.Validity != Valid {
			t.Fatalf("slot %d: %+v, %v", slot, status, err)
		}
		if last.Method != method || len(last.Params) != 4 {
			t.Errorf("slot %d: called %s with %d parameters, want %s", slot, last.Method, len(last.Params), method)
		}
		var fields map[string]any
		if err := json.Unmarshal(last.Params[0], &fields); err != nil {
			t.Fatal(err)
		}
		_, hasSlot := fields["slotNumber"]
		_, hasList := fields["blockAccessList"]
		if later := slot == 16; hasSlot != later || hasList != later || fields["excessBlobGas"] != "0x14" {
			t.Errorf("slot %d: payload %s", slot, last.Params[0])
		}
	}
}

func TestForkchoiceUpdatedOfFulu(t *testing.T) {
	client, last := fuluClient(t, `"result":{"payloadStatus":{"status":"VALID"},"payloadId":"0x0102030405060708"}`)
	columns := &[16]byte{1}
	for _, tt := range []struct {
		name       string
		head       types.Slot
		attributes *PayloadAttributes
		method     string
	}{
		{"head of Fulu", 15, nil, "engine_forkchoiceUpdatedV3"},
		{"payload of Fulu", 14, &PayloadAttributes{SlotNumber: 15}, "engine_forkchoiceUpdatedV3"},
		{"first payload of Gloas", 15, &PayloadAttributes{SlotNumber: 16}, "engine_forkchoiceUpdatedV4"},
		{"head of Gloas", 16, nil, "engine_forkchoiceUpdatedV4"},
	} {
		if _, _, err := client.ForkchoiceUpdated(t.Context(), ForkchoiceState{Slot: tt.head}, tt.attributes, columns); err != nil {
			t.Fatal(err)
		}
		params := 3
		if tt.method == "engine_forkchoiceUpdatedV3" {
			params = 2
		}
		if last.Method != tt.method || len(last.Params) != params {
			t.Errorf("%s: called %s with %d parameters", tt.name, last.Method, len(last.Params))
		}
		if tt.attributes != nil && strings.Contains(string(last.Params[1]), "slotNumber") != (params == 3) {
			t.Errorf("%s: attributes %s", tt.name, last.Params[1])
		}
	}
}

func TestGetBlobs(t *testing.T) {
	hexes := func(n int) string {
		return strings.TrimSuffix(strings.Repeat(`"0x`+strings.Repeat("02", 48)+`",`, n), ",")
	}
	good := `{"blob":"0x0102","proofs":[` + hexes(128) + `]}`
	hashes := []types.VersionedHash{{1}, {2}}
	client, last := fuluClient(t, `"result":[`+good+`,`+good+`]`)
	blobs, proofs, err := client.GetBlobs(t.Context(), hashes)
	if err != nil || !reflect.DeepEqual(blobs, [][]byte{{1, 2}, {1, 2}}) || len(proofs) != 256 || proofs[255][0] != 2 {
		t.Errorf("%d blobs with %d proofs, %v", len(blobs), len(proofs), err)
	}
	if last.Method != "engine_getBlobsV2" || len(last.Params) != 1 {
		t.Errorf("called %s with %d parameters", last.Method, len(last.Params))
	}
	for answer, wantErr := range map[string]string{
		`null`:                "",
		`[` + good + `,null]`: "",
		`[` + good + `]`:      "1 answers for 2 blobs",
		`[` + good + `,{"blob":"0x01","proofs":[` + hexes(127) + `]}]`: "127 cell proofs",
	} {
		client, _ := fuluClient(t, `"result":`+answer)
		blobs, proofs, err := client.GetBlobs(t.Context(), hashes)
		if blobs != nil || proofs != nil || (err == nil) != (wantErr == "") || err != nil && !strings.Contains(err.Error(), wantErr) {
			t.Errorf("%.20s: %d blobs with %d proofs, %v, want %q", answer, len(blobs), len(proofs), err, wantErr)
		}
	}
}

// A block hash of Fulu leaves out the fields of later forks. The wanted one is from go-ethereum, for a types.Header of the
// same payload.
func TestBlockHashOfFulu(t *testing.T) {
	p := testPayload()
	p.SlotNumber, p.BlockAccessList, p.Transactions, p.Withdrawals = 15, nil, nil, nil
	parent := types.Root{9}
	got, err := BlockHash(fuluConfig(t), &izar.ExecutionPayloadEnvelope{Payload: p, ParentBeaconBlockRoot: parent})
	if err != nil {
		t.Fatal(err)
	}
	if want := "f0f87c22fc73ff38c7f2e7dd3f3a4766f1f043ba737fb2c50a50cf9d82ad532a"; hex.EncodeToString(got[:]) != want {
		t.Errorf("block hash %x, want %s", got, want)
	}
}

func TestGetPayloadOfFulu(t *testing.T) {
	payload := testPayload()
	payload.BlockAccessList = nil
	like := payloadToJSON(&payload)
	like.BlockAccessList, like.SlotNumber = nil, nil
	encoded, err := json.Marshal(like)
	if err != nil {
		t.Fatal(err)
	}
	answer := `"result":{"executionPayload":` + string(encoded) + `,"blockValue":"0x5","blobsBundle":{"commitments":[],"proofs":[],"blobs":[]},"executionRequests":[]}`
	client, last := fuluClient(t, answer)
	built, err := client.GetPayload(t.Context(), PayloadID{1}, 15)
	if err != nil {
		t.Fatal(err)
	}
	if payload.SlotNumber = 15; last.Method != "engine_getPayloadV5" || built.Payload.SlotNumber != 15 || built.Payload.BlockHash != payload.BlockHash {
		t.Errorf("called %s, slot %d", last.Method, built.Payload.SlotNumber)
	}
	// One of Gloas has to have them.
	if _, err := client.GetPayload(t.Context(), PayloadID{1}, 16); err == nil || last.Method != "engine_getPayloadV6" {
		t.Errorf("called %s, %v", last.Method, err)
	}
}
