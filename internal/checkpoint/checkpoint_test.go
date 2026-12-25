package checkpoint

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/testing/testchain"
)

func encode(t *testing.T, c *types.Config, value any) []byte {
	t.Helper()
	encoded, err := c.SSZ().MarshalSSZ(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func TestGenesis(t *testing.T) {
	chain := testchain.New(t)
	c := chain.Config
	anchor, err := Genesis(c, encode(t, c, chain.Genesis.State))
	if err != nil {
		t.Fatal(err)
	}
	if root, err := c.SSZ().HashTreeRoot(&anchor.Block.Message); err != nil || root != chain.Genesis.Root {
		t.Errorf("genesis block %x, %v, want %x", root, err, chain.Genesis.Root)
	}
	if _, err := Genesis(c, encode(t, c, chain.Extend(chain.Genesis, 1)[0].State)); err == nil {
		t.Error("took a later state for genesis")
	}
	if _, err := Genesis(c, []byte("junk")); err == nil {
		t.Error("took junk for genesis")
	}
}

func TestFetch(t *testing.T) {
	chain := testchain.New(t)
	c := chain.Config
	blocks := chain.Extend(chain.Genesis, 2)
	block, state := encode(t, c, blocks[1].Signed), encode(t, c, blocks[1].State)
	otherNetwork := *chain.Genesis.State
	otherNetwork.GenesisTime++

	tests := []struct {
		name         string
		block, state []byte
		fork         string
		genesis      *izar.BeaconState
		wantErr      string
	}{
		{"good", block, state, "izar", chain.Genesis.State, ""},
		{"no fork header", block, state, "", chain.Genesis.State, ""},
		{"no block", nil, state, "izar", chain.Genesis.State, "finalized block: the server answered 404"},
		{"no state", block, nil, "izar", chain.Genesis.State, "state of slot 2: the server answered 404"},
		{"other fork", block, state, "gloas", chain.Genesis.State, `fork "gloas"`},
		{"state of another block", block, encode(t, c, blocks[0].State), "izar", chain.Genesis.State, "but its block says"},
		{"other network", block, state, "izar", &otherNetwork, "another network"},
		{"junk", []byte("junk"), state, "izar", chain.Genesis.State, "finalized block"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			answers := map[string][]byte{
				"/base/eth/v2/beacon/blocks/finalized": tt.block, "/base/eth/v2/debug/beacon/states/2": tt.state,
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				answer := answers[r.URL.Path]
				if answer == nil || r.Header.Get("Accept") != "application/octet-stream" {
					http.Error(w, "not found", http.StatusNotFound)
					return
				}
				if tt.fork != "" {
					w.Header().Set("Eth-Consensus-Version", tt.fork)
				}
				_, _ = w.Write(answer)
			}))
			defer server.Close()
			anchor, err := Fetch(t.Context(), c, server.URL+"/base/", tt.genesis)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if anchor.Block.Message.Slot != 2 || anchor.State.Slot != 2 {
				t.Errorf("block of slot %d and state of %d, want 2", anchor.Block.Message.Slot, anchor.State.Slot)
			}
		})
	}
}
