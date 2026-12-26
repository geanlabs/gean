package execution

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

var (
	secret = [32]byte{1, 2, 3}
	now    = time.Unix(1_700_000_000, 0)
)

func testConfig(t *testing.T) *types.Config {
	t.Helper()
	data, err := os.ReadFile("../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := types.ParseConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type rpcRequest struct {
	Method string            `json:"method"`
	Params []json.RawMessage `json:"params"`
}

// newTestClient returns a client of a server that answers every call with the given members of a
// JSON-RPC response, and the last request that server got.
func newTestClient(t *testing.T, answer string) (*Client, *rpcRequest) {
	t.Helper()
	last := &rpcRequest{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := checkToken(r.Header.Get("Authorization")); err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		*last = rpcRequest{}
		if err := json.NewDecoder(r.Body).Decode(last); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,`+answer+`}`)
	}))
	t.Cleanup(server.Close)
	return NewClient(testConfig(t), server.URL, secret, clock.NewFake(now)), last
}

// checkToken verifies a token as an execution client does.
func checkToken(header string) error {
	parts := strings.Split(strings.TrimPrefix(header, "Bearer "), ".")
	if len(parts) != 3 {
		return errors.New("not a token")
	}
	mac := hmac.New(sha256.New, secret[:])
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if parts[2] != base64.RawURLEncoding.EncodeToString(mac.Sum(nil)) {
		return errors.New("wrong signature")
	}
	claims, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return err
	}
	if want := fmt.Sprintf(`{"iat":%d}`, now.Unix()); string(claims) != want {
		return fmt.Errorf("claims %s, want %s", claims, want)
	}
	return nil
}

func testPayload() izar.ExecutionPayload {
	return izar.ExecutionPayload{
		ParentHash: types.Hash32{1}, FeeRecipient: types.ExecutionAddress{2}, StateRoot: [32]byte{3},
		ReceiptsRoot: [32]byte{4}, LogsBloom: [256]byte{5}, PrevRandao: [32]byte{6}, BlockNumber: 7,
		GasLimit: 60_000_000, GasUsed: 9, Timestamp: 10, ExtraData: []byte{11},
		BaseFeePerGas: types.Uint256{0, 1}, BlockHash: types.Hash32{12}, Transactions: [][]byte{{13, 14}},
		Withdrawals: []izar.Withdrawal{{Index: 15, ValidatorIndex: 16, Address: types.ExecutionAddress{17}, Amount: 18}},
		BlobGasUsed: 19, ExcessBlobGas: 20, BlockAccessList: []byte{21}, SlotNumber: 22,
	}
}

func TestNewPayload(t *testing.T) {
	valid := types.Hash32{0xaa}
	for _, tt := range []struct {
		answer  string
		want    PayloadStatus
		wantErr string
	}{
		{answer: `"result":{"status":"VALID","latestValidHash":null,"validationError":null}`, want: PayloadStatus{Status: "VALID", Validity: Valid}},
		{answer: `"result":{"status":"SYNCING"}`, want: PayloadStatus{Status: "SYNCING", Validity: Unknown}},
		{answer: `"result":{"status":"ACCEPTED"}`, want: PayloadStatus{Status: "ACCEPTED", Validity: Unknown}},
		{answer: `"result":{"status":"INVALID_BLOCK_HASH"}`, want: PayloadStatus{Status: "INVALID_BLOCK_HASH", Validity: Invalid}},
		{
			answer: `"result":{"status":"INVALID","latestValidHash":"0xaa` + strings.Repeat("00", 31) + `","validationError":"bad gas"}`,
			want:   PayloadStatus{Status: "INVALID", Validity: Invalid, LatestValidHash: &valid, Reason: "bad gas"},
		},
		{answer: `"result":{"status":"MAYBE"}`, wantErr: "MAYBE"},
		{answer: `"result":{}`, wantErr: "status"},
		{answer: `"result":null`, wantErr: "no result"},
		{answer: `"error":{"code":-38005,"message":"Unsupported fork"}`, wantErr: "Unsupported fork (-38005)"},
	} {
		client, last := newTestClient(t, tt.answer)
		got, err := client.NewPayload(context.Background(), &izar.NewPayloadRequest{
			ExecutionPayload: testPayload(), ParentBeaconBlockRoot: types.Root{9},
		})
		if tt.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("%s: err = %v, want %q", tt.answer, err, tt.wantErr)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: %+v, %v, want %+v", tt.answer, got, err, tt.want)
		}
		if last.Method != "engine_newPayloadV5" || len(last.Params) != 4 {
			t.Errorf("called %s with %d parameters", last.Method, len(last.Params))
		}
		// An empty list must not be sent as null.
		if string(last.Params[1]) != "[]" || string(last.Params[3]) != "[]" {
			t.Errorf("versioned hashes %s and requests %s, want empty lists", last.Params[1], last.Params[3])
		}
	}
}

func TestPayloadJSON(t *testing.T) {
	want := testPayload()
	encoded, err := json.Marshal(payloadToJSON(&want))
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"gasLimit":"0x3938700"`, `"baseFeePerGas":"0x100"`, `"transactions":["0x0d0e"]`, `"slotNumber":"0x16"`} {
		if !strings.Contains(string(encoded), field) {
			t.Errorf("%s lacks %s", encoded, field)
		}
	}
	var decoded payloadJSON
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	got, err := decoded.payload()
	if err != nil || !reflect.DeepEqual(*got, want) {
		t.Errorf("decoded %+v, %v, want %+v", got, err, want)
	}

	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	for name := range fields {
		value := fields[name]
		delete(fields, name)
		partial, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		var j payloadJSON
		if err := json.Unmarshal(partial, &j); err != nil {
			t.Fatal(err)
		}
		if _, err := j.payload(); err == nil {
			t.Errorf("took a payload without %s", name)
		}
		fields[name] = value
	}
}

func TestForkchoiceUpdated(t *testing.T) {
	client, last := newTestClient(t, `"result":{"payloadStatus":{"status":"VALID"},"payloadId":"0x0102030405060708"}`)
	status, id, err := client.ForkchoiceUpdated(context.Background(), ForkchoiceState{Head: types.Hash32{1}},
		&PayloadAttributes{Timestamp: 16, SlotNumber: 2, TargetGasLimit: 3}, &[16]byte{0xff})
	if err != nil || status.Validity != Valid || id == nil || *id != (PayloadID{1, 2, 3, 4, 5, 6, 7, 8}) {
		t.Fatalf("status %+v, ID %x, %v", status, id, err)
	}
	if want := `"withdrawals":[]`; !strings.Contains(string(last.Params[1]), want) {
		t.Errorf("attributes %s lack %s", last.Params[1], want)
	}
	if want := `"0xff` + strings.Repeat("00", 15) + `"`; string(last.Params[2]) != want {
		t.Errorf("custody columns %s, want %s", last.Params[2], want)
	}
	if _, _, err = client.ForkchoiceUpdated(context.Background(), ForkchoiceState{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if string(last.Params[1]) != "null" || string(last.Params[2]) != "null" {
		t.Errorf("parameters %s, want no attributes and no columns", last.Params)
	}
}

func TestGetPayload(t *testing.T) {
	want := testPayload()
	payload, err := json.Marshal(payloadToJSON(&want))
	if err != nil {
		t.Fatal(err)
	}
	commitment, proof := `"0x`+strings.Repeat("01", 48)+`"`, `"0x`+strings.Repeat("02", 48)+`"`
	answer := func(blobs string) string {
		return fmt.Sprintf(`"result":{"executionPayload":%s,"blockValue":"0x102","shouldOverrideBuilder":true,
			"blobsBundle":{"commitments":[%s],"proofs":[%s,%s],"blobs":[%s]},"executionRequests":[]}`,
			payload, commitment, proof, proof, blobs)
	}
	client, last := newTestClient(t, answer(`"0xabcd"`))
	built, err := client.GetPayload(context.Background(), PayloadID{1}, 22)
	if err != nil {
		t.Fatal(err)
	}
	if string(last.Params[0]) != `"0x0100000000000000"` {
		t.Errorf("payload ID %s", last.Params[0])
	}
	if !reflect.DeepEqual(built.Payload, want) || len(built.Blobs.Blobs) != 1 || len(built.Blobs.Proofs) != 2 ||
		built.Blobs.Commitments[0][47] != 1 || built.Value.Int64() != 0x102 || !built.OverrideBuilder {
		t.Errorf("built %+v", built)
	}
	client, _ = newTestClient(t, answer(""))
	if _, err := client.GetPayload(context.Background(), PayloadID{1}, 22); err == nil {
		t.Error("took a commitment without its blob")
	}
}

func TestGetColumns(t *testing.T) {
	cell := func(b string) string { return `"0x` + strings.Repeat(b, 2048) + `"` }
	proof := func(b string) string { return `"0x` + strings.Repeat(b, 48) + `"` }
	row := func(cells, proofs string) string { return `{"blob_cells":[` + cells + `],"proofs":[` + proofs + `]}` }
	full := row(cell("01")+","+cell("02"), proof("03")+","+proof("04"))
	partial := row(cell("01")+",null", proof("03")+",null")
	for _, tt := range []struct {
		name, rows string
		want       []types.ColumnIndex
		fails      bool
	}{
		{"all", full + "," + full, []types.ColumnIndex{1, 9}, false},
		{"a cell missing", full + "," + partial, []types.ColumnIndex{1}, false},
		{"a cell missing first", partial + "," + full, []types.ColumnIndex{1}, false},
		{"a blob missing", full + ",null", nil, false},
		{"too few blobs", full, nil, true},
		{"too few cells", full + "," + row(cell("01"), proof("01")), nil, true},
		{"short cell", full + "," + row(`"0x01",`+cell("02"), proof("03")+","+proof("04")), nil, true},
	} {
		client, last := newTestClient(t, `"result":[`+tt.rows+`]`)
		columns, err := client.GetColumns(context.Background(), []types.VersionedHash{{1}, {2}}, []types.ColumnIndex{9, 1})
		var got []types.ColumnIndex
		for _, column := range columns {
			got = append(got, column.Index)
			if want := byte(column.Index/8 + 1); len(column.Column) != 2 || column.Column[0][2047] != want || column.KZGProofs[0][47] != want+2 {
				t.Errorf("%s: column %d has the cells of another", tt.name, column.Index)
			}
		}
		if (err != nil) != tt.fails || !slices.Equal(got, tt.want) {
			t.Errorf("%s: columns %v, %v, want %v", tt.name, got, err, tt.want)
		}
		if last.Method != "engine_getBlobsV4" || string(last.Params[1]) != `"0x02020000000000000000000000000000"` {
			t.Errorf("%s: %s with columns %s", tt.name, last.Method, last.Params[1])
		}
	}
}

func TestGetColumnsWhileSyncing(t *testing.T) {
	client, _ := newTestClient(t, `"result":null`)
	if columns, err := client.GetColumns(context.Background(), []types.VersionedHash{{1}}, []types.ColumnIndex{1}); err != nil || columns != nil {
		t.Errorf("%v, %v, want neither columns nor an error", columns, err)
	}
}

func TestExecutionRequests(t *testing.T) {
	c := testConfig(t)
	want := &izar.ExecutionRequests{
		Deposits:                 []izar.DepositRequest{{Amount: 1}, {Amount: 2}},
		ValidatorPQRegistrations: make([]izar.ValidatorPQRegistrationRequest, 1),
	}
	list, err := encodeRequests(c, want)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0][0] != 0 || list[1][0] != 5 {
		t.Fatalf("encoded %x, want types 0 and 5", list)
	}
	got, err := decodeRequests(c, list)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("decoded %+v, %v, want %+v", got, err, want)
	}
	for name, bad := range map[string][]data{
		"out of order":  {list[1], list[0]},
		"repeated type": {list[0], list[0]},
		"no data":       {{0}},
		"empty":         {{}},
		"unknown type":  {{7, 1}},
		"cut short":     {list[0][:len(list[0])-1]},
	} {
		if _, err := decodeRequests(c, bad); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestClientVersions(t *testing.T) {
	c, last := newTestClient(t, `"result":[{"code":"GE","name":"go-ethereum","version":"1.16.4","commit":"0x0a1b2c3d"}]`)
	own := ClientVersion{Code: "GN", Name: "gean", Version: "gean/01020304", Commit: "0x01020304"}
	got, err := c.ClientVersions(t.Context(), own)
	if want := []ClientVersion{{"GE", "go-ethereum", "1.16.4", "0x0a1b2c3d"}}; err != nil || !slices.Equal(got, want) {
		t.Errorf("versions %v, %v, want %v", got, err, want)
	}
	if want := `{"code":"GN","name":"gean","version":"gean/01020304","commit":"0x01020304"}`; last.Method != "engine_getClientVersionV1" || len(last.Params) != 1 || string(last.Params[0]) != want {
		t.Errorf("request %s %s, want %s", last.Method, last.Params, want)
	}
}

func TestWrongSecretIsRefused(t *testing.T) {
	client, _ := newTestClient(t, `"result":{"status":"VALID"}`)
	client.secret = [32]byte{9}
	_, err := client.NewPayload(context.Background(), &izar.NewPayloadRequest{})
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("err = %v, want status 401", err)
	}
}

func TestReadSecret(t *testing.T) {
	digits := strings.Repeat("ab", 32)
	for text, ok := range map[string]bool{
		digits: true, "0x" + digits + "\n": true, digits[2:]: false, "zz" + digits[2:]: false, "": false,
	} {
		path := filepath.Join(t.TempDir(), "jwt.hex")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := ReadSecret(path)
		if (err == nil) != ok || ok && got[31] != 0xab {
			t.Errorf("%q: %x, %v", text, got, err)
		}
		if err != nil && strings.Contains(err.Error(), "abab") {
			t.Errorf("error quotes the secret: %v", err)
		}
	}
}

// The spec's example of a versioned hash is the commitment's SHA-256 with its first byte set to 1.
func TestVersionedHash(t *testing.T) {
	commitment := types.KZGCommitment{0xc0}
	want := sha256.Sum256(commitment[:])
	want[0] = 1
	if got := VersionedHash(commitment); got != want {
		t.Errorf("%x, want %x", got, want)
	}
}
