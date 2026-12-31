package checkpoint

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/network"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/versioned"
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
	if root, err := c.SSZ().HashTreeRoot(anchor.Block.Message()); err != nil || root != chain.Genesis.Root {
		t.Errorf("genesis block %x, %v, want %x", root, err, chain.Genesis.Root)
	}
	if _, err := Genesis(c, encode(t, c, chain.Extend(chain.Genesis, 1)[0].State)); err == nil {
		t.Error("took a later state for genesis")
	}
	if _, err := Genesis(c, []byte("junk")); err == nil {
		t.Error("took junk for genesis")
	}
}

// A network may start in Fulu, whose genesis block is empty.
func TestGenesisOfFulu(t *testing.T) {
	chain := testchain.NewFulu(t, 1)
	c := chain.Config
	anchor, err := Genesis(c, encode(t, c, chain.State.Fulu))
	if err != nil {
		t.Fatal(err)
	}
	if root, err := c.SSZ().HashTreeRoot(anchor.Block.Message()); err != nil || root != chain.First().Root {
		t.Errorf("genesis block %x, %v, want %x", root, err, chain.First().Root)
	}
}

// serve returns the URL of a server whose finalized block is of slot.
func serve(t *testing.T, slot types.Slot, block, state []byte) string {
	t.Helper()
	answers := map[string][]byte{
		"/base/eth/v2/beacon/blocks/finalized": block, fmt.Sprintf("/base/eth/v2/debug/beacon/states/%d", slot): state,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := answers[r.URL.Path]
		if answer == nil || r.Header.Get("Accept") != "application/octet-stream" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_, _ = w.Write(answer)
	}))
	t.Cleanup(server.Close)
	return server.URL + "/base/"
}

func TestFetchFulu(t *testing.T) {
	chain := testchain.NewFulu(t, 1)
	c := chain.Config
	server := serve(t, 0, encode(t, c, chain.Genesis.Fulu), encode(t, c, chain.State.Fulu))
	anchor, err := Fetch(t.Context(), c, server, GenesisOf(chain.State))
	if err != nil {
		t.Fatal(err)
	}
	if anchor.Block.Fulu == nil || anchor.State.Fulu == nil {
		t.Errorf("block of %s and state of %s, want fulu", anchor.Block.Fork(), anchor.State.Fork())
	}
}

func TestFetch(t *testing.T) {
	chain := testchain.New(t)
	c := chain.Config
	blocks := chain.Extend(chain.Genesis, 2)
	block, state := encode(t, c, blocks[1].Signed), encode(t, c, blocks[1].State)
	genesis := GenesisOf(&versioned.State{Izar: chain.Genesis.State})
	otherTime, otherValidators := genesis, genesis
	otherTime.Time++
	otherValidators.ValidatorsRoot[0]++

	tests := []struct {
		name         string
		block, state []byte
		genesis      network.Genesis
		wantErr      string
	}{
		{"good", block, state, genesis, ""},
		{"junk with a place for the slot", make([]byte, 200), state, genesis, "finalized block"},
		{"no block", nil, state, genesis, "finalized block: the server answered 404"},
		{"no state", block, nil, genesis, "state of slot 2: the server answered 404"},
		{"state of another block", block, encode(t, c, blocks[0].State), genesis, "but its block says"},
		{"network of another time", block, state, otherTime, "another network"},
		{"network of other validators", block, state, otherValidators, "another network"},
		{"junk", []byte("junk"), state, genesis, "finalized block"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			anchor, err := Fetch(t.Context(), c, serve(t, 2, tt.block, tt.state), tt.genesis)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if anchor.Block.Slot() != 2 || anchor.State.Slot() != 2 {
				t.Errorf("block of slot %d and state of %d, want 2", anchor.Block.Slot(), anchor.State.Slot())
			}
		})
	}
}
