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
	"sync/atomic"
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
	"github.com/geanlabs/gean/internal/types/versioned"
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

// lastPort is the last port that freePort returned.
var lastPort atomic.Int64

// freePort returns a port for a node to listen on. It is below those that systems give to outgoing connections, as one of
// these could take it before the node does.
func freePort(t *testing.T) int {
	t.Helper()
	lastPort.CompareAndSwap(0, 20000+int64(os.Getpid()%10000))
	for range 1000 {
		port := int(lastPort.Add(1))
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			check(t, l.Close())
			return port
		}
	}
	t.Fatal("no port is free")
	return 0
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

// network has the files of a chain's network, and an execution client.
type network struct {
	t            *testing.T
	dir          string
	secret       string
	executionURL string
	now          clock.Clock
}

func newNetwork(t *testing.T, chain *testchain.Chain, now clock.Clock) *network {
	t.Helper()
	n := &network{t: t, dir: t.TempDir(), now: now}
	genesis, err := chain.Config.SSZ().MarshalSSZ(chain.Genesis.State)
	check(t, err)
	n.file("network/config.yaml", string(testchain.ConfigYAML(t)))
	n.file("network/genesis.ssz", string(genesis))
	n.secret = n.file("jwt", strings.Repeat("ab", 32))
	executionClient := httptest.NewServer(http.HandlerFunc(engine))
	t.Cleanup(executionClient.Close)
	n.executionURL = executionClient.URL
	return n
}

func (n *network) file(name, content string) string {
	n.t.Helper()
	path := filepath.Join(n.dir, name)
	check(n.t, os.MkdirAll(filepath.Dir(path), 0o700))
	check(n.t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

// config returns the configuration of the node of a name.
func (n *network) config(name string) node.Config {
	n.t.Helper()
	return node.Config{
		Network: filepath.Join(n.dir, "network"), DataDir: filepath.Join(n.dir, name),
		ExecutionURL: n.executionURL, JWTSecretFile: n.secret, Port: freePort(n.t), AdvertiseIP: net.IPv4(127, 0, 0, 1),
		APIAddress: fmt.Sprintf("127.0.0.1:%d", freePort(n.t)), MetricsAddress: fmt.Sprintf("127.0.0.1:%d", freePort(n.t)),
		Clock: n.now, Verify: testchain.AnySignature,
	}
}

// address returns what a peer dials the node of a configuration at. It gives the node its key.
func (n *network) address(cfg node.Config) string {
	n.t.Helper()
	key := strings.Repeat("0a", 32)
	n.file(filepath.Base(cfg.DataDir)+"/node.key", key)
	raw, err := hex.DecodeString(key)
	check(n.t, err)
	private, err := libp2pcrypto.UnmarshalSecp256k1PrivateKey(raw)
	check(n.t, err)
	id, err := peer.IDFromPrivateKey(private)
	check(n.t, err)
	return fmt.Sprintf("/ip4/127.0.0.1/udp/%d/quic-v1/p2p/%s", cfg.Port, id)
}

// A node with nothing but the network's files gets the chain from another over real sockets, and has it
// after a restart.
func TestNodesSync(t *testing.T) {
	chain := testchain.New(t)
	c := chain.Config
	blocks := chain.Extend(chain.Genesis, 60)
	now := clock.NewFake(clock.FromUnixMilli(chain.Genesis.State.GenesisTime*1000 + 61*c.SlotDurationMs))
	n := newNetwork(t, chain, now)

	// The first node's store has the chain.
	backend, err := storage.NewPebbleBackend(filepath.Join(n.dir, "a", "chain"))
	check(t, err)
	st := store.New(c, backend)
	i, err := importer.New(c, st, &versioned.Block{Izar: chain.Genesis.Signed}, &versioned.State{Izar: chain.Genesis.State}, testchain.AnySignature)
	check(t, err)
	check(t, i.OnTick(clock.UnixMilli(now)))
	for _, b := range blocks {
		check(t, i.OnBlock(&versioned.Block{Izar: b.Signed}))
		check(t, i.OnPayloadStatus(&versioned.Envelope{Izar: b.Envelope}, execution.PayloadStatus{Validity: execution.Valid}))
	}
	st.Wait()
	check(t, backend.Close())

	a, b := n.config("a"), n.config("b")
	b.Bootnodes = []string{n.address(a)}
	stopA := start(t, a)
	waitForMetric(t, a.MetricsAddress, "beacon_head_slot 60")
	stopB := start(t, b)
	waitForMetric(t, b.MetricsAddress, "beacon_head_slot 60")
	waitForMetric(t, b.MetricsAddress, "libp2p_peers 1")
	// A third starts from the finalized block of the first, and gets those before it too.
	d := n.config("d")
	d.CheckpointURL, d.Bootnodes = "http://"+a.APIAddress, b.Bootnodes
	start(t, d)
	waitForMetric(t, d.MetricsAddress, "beacon_head_slot 60")
	waitForBlock(t, d.APIAddress, "1", fmt.Sprintf("0x%x", blocks[0].Root))
	stopA()
	stopB()
	start(t, b)
	waitForMetric(t, b.MetricsAddress, "beacon_head_slot 60")
}

// A node that is told to stop while it still starts ends without an error.
func TestStopWhileStarting(t *testing.T) {
	chain := testchain.New(t)
	n := newNetwork(t, chain, clock.NewFake(clock.FromUnixMilli(chain.Genesis.State.GenesisTime*1000)))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := node.Run(ctx, n.config("a")); err != nil {
		t.Errorf("node: %v", err)
	}
}

// gean cannot read the genesis state of a public network, so a new node has to get a later one.
func TestPublicNetworkNeedsCheckpoint(t *testing.T) {
	n := &network{t: t, dir: t.TempDir()}
	cfg := node.Config{Network: "hoodi", DataDir: filepath.Join(n.dir, "a"), JWTSecretFile: n.file("jwt", strings.Repeat("ab", 32))}
	if err := node.Run(t.Context(), cfg); err == nil || !strings.Contains(err.Error(), "--checkpoint-sync-url") {
		t.Errorf("error %v, want one that asks for a checkpoint", err)
	}
}
