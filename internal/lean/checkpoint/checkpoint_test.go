package checkpoint

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/lean/genesis"
	"github.com/geanlabs/gean/internal/lean/types"
)

func serve(t *testing.T, answer http.HandlerFunc) string {
	server := httptest.NewServer(answer)
	t.Cleanup(server.Close)
	return server.URL
}

func TestFetch(t *testing.T) {
	pause = time.Millisecond
	network := &genesis.Config{GenesisTime: 5, SlotMs: types.DefaultSlotMs, Validators: []types.Validator{{AttestationPubkey: types.Pubkey{1}}}}
	good := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/lean/v0/states/finalized" {
			http.NotFound(w, r)
			return
		}
		state, _ := network.State()
		state.Slot = 7
		encoded, _ := state.MarshalSSZ()
		_, _ = w.Write(encoded)
	}
	missing := serve(t, http.NotFound)
	asked := 0
	late := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if asked++; asked < attempts {
			http.NotFound(w, r)
			return
		}
		good(w, r)
	})
	for name, servers := range map[string][]string{
		"the first": {serve(t, good), missing},
		// As people write it.
		"the second": {missing, serve(t, good) + "/"},
		"at last":    {late},
	} {
		if state, err := Fetch(t.Context(), servers, network); err != nil || state.Slot != 7 {
			t.Errorf("%s: %v", name, err)
		}
	}

	other := *network
	other.GenesisTime++
	for want, test := range map[string]struct {
		server  string
		network *genesis.Config
	}{
		"answered 404":      {missing, network},
		"genesis at 5":      {serve(t, good), &other},
		"state of":          {serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("hello")) }), network},
		"URL is malformed":  {"http://[", network},
		"unsupported proto": {"localhost:5052", network},
	} {
		if _, err := Fetch(t.Context(), []string{test.server}, test.network); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %q", err, want)
		}
	}
}
