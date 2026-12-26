//go:build leannode

package node

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/lean/keygen"
)

// ports returns the first of some ports in a row that are free.
func ports(t *testing.T, count int) int {
	t.Helper()
	for first := 21000 + os.Getpid()%8000; first < 32000; first += count {
		free := true
		for port := first; port < first+count && free; port++ {
			l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
			if free = err == nil; free {
				must(t, l.Close())
			}
		}
		if free {
			return first
		}
	}
	t.Fatal("no ports are free")
	return 0
}

// start runs a node, and returns what stops it.
func start(t *testing.T, cfg Config) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()
	stopped := false
	stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("node: %v", err)
			}
		case <-time.After(20 * time.Second):
			t.Error("the node does not stop")
		}
	}
	t.Cleanup(stop)
	return stop
}

type status struct {
	Syncing   bool   `json:"is_syncing"`
	Head      uint64 `json:"head_slot"`
	Finalized uint64 `json:"finalized_slot"`
}

// waitFor waits until a node's API says something, which may take a few slots.
func waitFor(t *testing.T, address, what string, ok func(status) bool) {
	t.Helper()
	var s status
	for end := time.Now().Add(90 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		response, err := http.Get("http://" + address + "/lean/v0/node/syncing") //nolint:gosec,noctx // It is this test's node.
		if err != nil {
			continue
		}
		err = json.NewDecoder(response.Body).Decode(&s)
		response.Body.Close()
		must(t, err)
		if ok(s) {
			return
		}
	}
	t.Fatalf("%s: not after 90 seconds, %+v", what, s)
}

// Nodes keep a network going together, and new ones catch up.
func TestNetwork(t *testing.T) {
	dir, port := filepath.Join(t.TempDir(), "network"), ports(t, 9)
	must(t, keygen.Run(keygen.Options{
		Dir: dir, Validators: 2, Nodes: 2, Port: port, Slots: 256, GenesisTime: uint64(time.Now().Unix()) + 3,
	}, io.Discard))
	config := func(i int) Config {
		return Config{
			NetworkDir: dir, DataDir: t.TempDir(), Port: port + i, MaxProofs: 3,
			APIAddress: fmt.Sprintf("127.0.0.1:%d", port+3+i), MetricsAddress: fmt.Sprintf("127.0.0.1:%d", port+6+i),
		}
	}
	one, two, three := config(0), config(1), config(2)
	one.Name, one.Aggregator = "node0", true
	two.Name = "node1"
	start(t, one)
	stop := start(t, two)
	// It takes both to finalize.
	finalizes := func(s status) bool { return s.Finalized > 0 }
	waitFor(t, one.APIAddress, "a block is finalized", finalizes)
	waitFor(t, two.APIAddress, "a block is finalized", finalizes)

	// This one has no validators, and none of the blocks from before.
	three.CheckpointURLs = []string{"http://" + one.APIAddress}
	start(t, three)
	stop()
	var before uint64
	waitFor(t, one.APIAddress, "the first node answers", func(s status) bool { before = s.Head; return true })
	start(t, two)
	for _, cfg := range []Config{two, three} {
		waitFor(t, cfg.APIAddress, "it follows the chain", func(s status) bool { return s.Head > before && !s.Syncing })
	}

	response, err := http.Get("http://" + three.MetricsAddress + "/metrics") //nolint:gosec,noctx // It is this test's node.
	must(t, err)
	defer response.Body.Close()
	metrics, err := io.ReadAll(response.Body)
	must(t, err)
	for _, want := range []string{"\nlean_validators_count 0\n", "\nlean_is_aggregator 0\n", "\nlean_connected_peers "} {
		if !strings.Contains(string(metrics), want) {
			t.Errorf("metrics lack %q", want)
		}
	}
}
