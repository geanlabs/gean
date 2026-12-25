// Package sim tests whole nodes in one process.
package sim

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	libp2pcrypto "github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/node"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/testing/testchain"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// engine answers the Engine API as an execution client that takes every payload for valid.
func engine(w http.ResponseWriter, r *http.Request) {
	var request struct {
		ID     json.RawMessage
		Method string
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	result := `{"status":"VALID","latestValidHash":null,"validationError":null}`
	if strings.HasPrefix(request.Method, "engine_forkchoiceUpdated") {
		result = `{"payloadStatus":` + result + `,"payloadId":null}`
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, request.ID, result)
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	check(t, err)
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// start runs a node, and returns what stops it.
func start(t *testing.T, cfg node.Config) (stop func()) {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- node.Run(ctx, cfg) }()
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

// waitForMetric waits until a node's metrics have a line.
func waitForMetric(t *testing.T, address, line string) {
	t.Helper()
	var body string
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		response, err := http.Get("http://" + address + "/metrics") //nolint:gosec,noctx // It is this test's node.
		if err != nil {
			continue
		}
		text, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if body = string(text); strings.Contains(body, "\n"+line+"\n") {
			return
		}
	}
	t.Fatalf("waited in vain for %q in:\n%s", line, body)
}

// waitForBlock waits until a node's API has a block at a slot.
func waitForBlock(t *testing.T, address, slot, root string) {
	t.Helper()
	var body []byte
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		response, err := http.Get("http://" + address + "/eth/v1/beacon/blocks/" + slot + "/root") //nolint:gosec,noctx // It is this test's node.
		if err != nil {
			continue
		}
		body, _ = io.ReadAll(response.Body)
		response.Body.Close()
		if strings.Contains(string(body), root) {
			return
		}
	}
	t.Fatalf("waited in vain for block %s of slot %s, last %s", root, slot, body)
}

// A node with nothing but the network's files gets the chain from another over real sockets, and has it
// after a restart.
func TestNodesSync(t *testing.T) {
	chain := testchain.New(t)
	c := chain.Config
	blocks := chain.Extend(chain.Genesis, 60)
	dir := t.TempDir()
	file := func(name, content string) string {
		path := filepath.Join(dir, name)
		check(t, os.MkdirAll(filepath.Dir(path), 0o700))
		check(t, os.WriteFile(path, []byte(content), 0o600))
		return path
	}
	genesis, err := c.SSZ().MarshalSSZ(chain.Genesis.State)
	check(t, err)
	file("network/config.yaml", string(testchain.ConfigYAML(t)))
	file("network/genesis.ssz", string(genesis))
	secret := file("jwt", strings.Repeat("ab", 32))
	executionClient := httptest.NewServer(http.HandlerFunc(engine))
	defer executionClient.Close()
	now := clock.NewFake(clock.FromUnixMilli(chain.Genesis.State.GenesisTime*1000 + 61*c.SlotDurationMs))

	// The first node's store has the chain.
	backend, err := storage.NewPebbleBackend(filepath.Join(dir, "a", "chain"))
	check(t, err)
	i, err := importer.New(c, store.New(c, backend), chain.Genesis.Signed, chain.Genesis.State, testchain.AnySignature)
	check(t, err)
	check(t, i.OnTick(clock.UnixMilli(now)))
	for _, b := range blocks {
		check(t, i.OnBlock(b.Signed))
		check(t, i.OnPayloadStatus(b.Envelope, execution.PayloadStatus{Validity: execution.Valid}))
	}
	check(t, backend.Close())
	key := strings.Repeat("0a", 32)
	file("a/node.key", key)
	raw, err := hex.DecodeString(key)
	check(t, err)
	private, err := libp2pcrypto.UnmarshalSecp256k1PrivateKey(raw)
	check(t, err)
	id, err := peer.IDFromPrivateKey(private)
	check(t, err)

	config := func(name string) node.Config {
		return node.Config{
			NetworkDir: filepath.Join(dir, "network"), DataDir: filepath.Join(dir, name),
			ExecutionURL: executionClient.URL, JWTSecretFile: secret, Port: freePort(t), AdvertiseIP: net.IPv4(127, 0, 0, 1),
			APIAddress: fmt.Sprintf("127.0.0.1:%d", freePort(t)), MetricsAddress: fmt.Sprintf("127.0.0.1:%d", freePort(t)), Clock: now, Verify: testchain.AnySignature,
		}
	}
	a, b := config("a"), config("b")
	stopA := start(t, a)
	waitForMetric(t, a.MetricsAddress, "beacon_head_slot 60")
	b.Bootnodes = []string{fmt.Sprintf("/ip4/127.0.0.1/udp/%d/quic-v1/p2p/%s", a.Port, id)}
	stopB := start(t, b)
	waitForMetric(t, b.MetricsAddress, "beacon_head_slot 60")
	waitForMetric(t, b.MetricsAddress, "libp2p_peers 1")
	// A third starts from the finalized block of the first, and gets those before it too.
	d := config("d")
	d.CheckpointURL, d.Bootnodes = "http://"+a.APIAddress, b.Bootnodes
	start(t, d)
	waitForMetric(t, d.MetricsAddress, "beacon_head_slot 60")
	waitForBlock(t, d.APIAddress, "1", fmt.Sprintf("0x%x", blocks[0].Root))
	stopA()
	stopB()
	start(t, b)
	waitForMetric(t, b.MetricsAddress, "beacon_head_slot 60")
}
