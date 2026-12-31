package api

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
)

// The blobs come from the first half of the columns, or from any half of them.
func TestBlobs(t *testing.T) {
	t.Parallel()
	if err := da.LoadSetup(); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t)
	made := f.chain.Build(f.blocks[40], 43, testchain.Options{Blobs: 2})
	if err := f.node.ImportBlock(t.Context(), &versioned.Block{Izar: made.Signed}); err != nil {
		t.Fatal(err)
	}
	blobs := [][]byte{make([]byte, 131072), make([]byte, 131072)}
	blobs[0][31], blobs[1][131071] = 1, 2
	sidecars, err := da.Sidecars(43, made.Root, blobs, make([]types.KZGProof, 2*da.NumberOfColumns))
	if err != nil {
		t.Fatal(err)
	}
	store := func(first, end int) {
		if err := f.node.Store.PutColumns(sidecars[first:end]); err != nil {
			t.Fatal(err)
		}
	}
	read := func(want ...[]byte) {
		t.Helper()
		response := f.do("GET", "/eth/v1/beacon/blobs/43", "application/octet-stream", "")
		if response.Code != 200 || !bytes.Equal(response.Body.Bytes(), bytes.Join(want, nil)) {
			t.Errorf("status %d with %d bytes, want %d blobs", response.Code, response.Body.Len(), len(want))
		}
	}
	store(65, 128)
	if code, _ := f.get("GET", "/eth/v1/beacon/blobs/43", ""); code != 404 {
		t.Errorf("status %d with 63 columns, want 404", code)
	}
	store(3, 4)
	read(blobs...)
	store(0, 64)
	read(blobs...)

	// Both blobs have the same commitment.
	hash := execution.VersionedHash(made.Signed.Message.Body.SignedExecutionPayloadBid.Message.BlobKZGCommitments[0])
	for query, want := range map[string]int{fmt.Sprintf("0x%x", hash): 1, "0x" + fmt.Sprintf("%064x", 5): 0} {
		code, got := f.get("GET", "/eth/v1/beacon/blobs/43?versioned_hashes="+query, "")
		if list, _ := at(t, got, "data").([]any); code != 200 || len(list) != want || want == 1 && list[0] != fmt.Sprintf("0x%x", blobs[0]) {
			t.Errorf("status %d with %d blobs of hash %s, want %d", code, len(list), query, want)
		}
	}
	code, got := f.get("GET", "/eth/v1/debug/beacon/data_column_sidecars/43?indices=70,3,64,3", "")
	if list, _ := at(t, got, "data").([]any); code != 200 || len(list) != 2 || at(t, list[0], "index") != "3" || at(t, list[1], "index") != "70" {
		t.Errorf("status %d with %d columns, want 3 and 70 as 64 is not here", code, len(list))
	}
	want, err := f.config.SSZ().MarshalSSZ(sidecars[3:5])
	if err != nil {
		t.Fatal(err)
	}
	if response := f.do("GET", "/eth/v1/debug/beacon/data_column_sidecars/43?indices=4,3", "application/octet-stream", ""); !bytes.Equal(response.Body.Bytes(), want) {
		t.Errorf("%d bytes of columns, want %d", response.Body.Len(), len(want))
	}
}

func TestBuilders(t *testing.T) {
	t.Parallel()
	blocks := testchain.New(t)
	genesis := blocks.Genesis
	genesis.State.FinalizedCheckpoint.Epoch = 3
	genesis.State.Builders = []izar.Builder{
		{Pubkey: izar.XMSSPubkey{1}, DepositEpoch: 2, WithdrawableEpoch: types.FarFutureEpoch},
		{Pubkey: izar.XMSSPubkey{2}, DepositEpoch: 3, WithdrawableEpoch: types.FarFutureEpoch},
		{Pubkey: izar.XMSSPubkey{3}, DepositEpoch: 1, WithdrawableEpoch: 9},
	}
	root, err := blocks.Config.SSZ().HashTreeRoot(genesis.State)
	if err != nil {
		t.Fatal(err)
	}
	genesis.Signed.Message.StateRoot = root
	f := newFixtureOn(t, blocks.Config, &versioned.Block{Izar: genesis.Signed}, &versioned.State{Izar: genesis.State}, 0)
	for _, tt := range []struct {
		body   string
		status int
		want   string
	}{
		{``, 200, "0 active, 1 pending, 2 exited, "},
		{`{"statuses":["exited","active"]}`, 200, "0 active, 2 exited, "},
		{fmt.Sprintf(`{"ids":["2","0x%x","7"]}`, izar.XMSSPubkey{2}), 200, "1 pending, 2 exited, "},
		{`{"ids":["0x12"]}`, 400, ""},
		{`{"statuses":["gone"]}`, 400, ""},
	} {
		code, got := f.get("POST", "/eth/v1/beacon/states/head/builders", tt.body)
		text := ""
		if code == 200 {
			for _, b := range at(t, got, "data").([]any) {
				text += fmt.Sprintf("%v %v, ", at(t, b, "index"), at(t, b, "status"))
			}
		}
		if code != tt.status || text != tt.want {
			t.Errorf("%s: status %d, %s, want %d, %s", tt.body, code, text, tt.status, tt.want)
		}
	}
}
