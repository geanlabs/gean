//go:build leannet

// Package leannet runs lean networks of gean and another client, which have to finalize together.
package leannet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/lean/keygen"
	"github.com/geanlabs/gean/internal/lean/node"
	"github.com/geanlabs/gean/internal/lean/types"
)

// image is the other client, of a version that has the same signatures as gean.
const image = "ghcr.io/lambdaclass/ethlambda:sha-6c886e7@sha256:9c53a806c649716e26ee2dbb30f7dcd297937d547cd1d3163bee30580984e5b5"

const (
	validators = 4
	port       = 19000 // for peers; each node has the next, as it does of those below
	apiPort    = 15052
	metrics    = 15152
	// slot is long, as the clients share one machine and each proof uses all of it. A block of ethlambda
	// with 3 proofs takes 11 seconds there, in which it handles no messages. In slots of 4 seconds it can
	// fall behind for good.
	slot = 12 * time.Second
	// target is how far finality has to get.
	target = 6
)

type checkpoint struct {
	Slot types.Slot
	Root string
}

// forkChoice is what a node's API says of its chain.
type forkChoice struct {
	Nodes []struct {
		Slot     types.Slot
		Proposer int `json:"proposer_index"`
	}
	Finalized checkpoint
}

func ask(address string) (c forkChoice, err error) {
	client := http.Client{Timeout: 5 * time.Second}
	response, err := client.Get("http://" + address + "/lean/v0/fork_choice")
	if err != nil {
		return c, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return c, fmt.Errorf("status %d", response.StatusCode)
	}
	return c, json.NewDecoder(response.Body).Decode(&c)
}

func api(i int) string { return fmt.Sprintf("127.0.0.1:%d", apiPort+i) }

// startGean runs a node of gean, with the validators of the one with this name.
func startGean(t *testing.T, i int, name string, cfg node.Config) {
	t.Helper()
	cfg.Name, cfg.DataDir, cfg.Port, cfg.MaxProofs = name, t.TempDir(), port+i, 3
	cfg.APIAddress, cfg.MetricsAddress = api(i), fmt.Sprintf("127.0.0.1:%d", metrics+i)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- node.Run(ctx, cfg) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("gean: %v", err)
		}
	})
}

// startOther runs a node of the other client, whose log goes to logs.
func startOther(t *testing.T, i int, network, name, logs string, flags ...string) {
	t.Helper()
	container := "leannet-" + name
	args := append([]string{
		"run", "--rm", "--name", container, "--network", "host", "--volume", network + ":/network:ro", image,
		"node", "--genesis", "/network/" + keygen.ConfigFile, "--validators", "/network/" + keygen.ValidatorsFile,
		"--validator-config", "/network/" + keygen.NamesFile, "--hash-sig-keys-dir", "/network/" + keygen.KeysDir,
		"--node-id", name, "--node-key", "/network/" + name + ".key", "--bootnodes", "/network/" + keygen.NodesFile, "--data-dir", "/data",
		"--gossipsub-port", fmt.Sprint(port + i), "--api-port", fmt.Sprint(apiPort + i), "--metrics-port", fmt.Sprint(metrics + i),
	}, flags...)
	log, err := os.Create(filepath.Join(logs, filepath.Base(t.Name())+"-"+name+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	run := exec.Command("docker", args...)
	run.Stdout, run.Stderr = log, log
	if err := run.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = exec.Command("docker", "stop", "--time", "5", container).Run()
		_ = run.Wait()
		_ = log.Close()
	})
}

// TestNetwork has a test for each client, in which that one proves the votes.
func TestNetwork(t *testing.T) {
	logs := os.Getenv("LEANNET_LOGS")
	if logs == "" {
		logs = t.TempDir()
	}
	// Before the clock of a network runs.
	if out, err := exec.Command("docker", "pull", "--quiet", image).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, geanProves := range []bool{true, false} {
		name := "gean"
		if !geanProves {
			name = "other"
		}
		t.Run(name, func(t *testing.T) { testNetwork(t, geanProves, logs) })
	}
}

func testNetwork(t *testing.T, geanProves bool, logs string) {
	network := filepath.Join(t.TempDir(), "network")
	genesis := time.Now().Add(15 * time.Second)
	if err := keygen.Run(keygen.Options{
		Dir: network, Validators: validators, Nodes: 2, Port: port, Slots: 4096, GenesisTime: uint64(genesis.Unix()),
	}, io.Discard); err != nil {
		t.Fatal(err)
	}
	config, err := os.OpenFile(filepath.Join(network, keygen.ConfigFile), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fmt.Fprintf(config, "MILLISECONDS_PER_SLOT: %d\n", slot.Milliseconds())
	if err := errors.Join(err, config.Close()); err != nil {
		t.Fatal(err)
	}
	startGean(t, 0, "node0", node.Config{NetworkDir: network, Aggregator: geanProves})
	if geanProves {
		startOther(t, 1, network, "node1", logs)
	} else {
		// It comes late, and has to get gean's first blocks by itself.
		time.Sleep(time.Until(genesis.Add(5 * slot)))
		startOther(t, 1, network, "node1", logs, "--is-aggregator")
	}

	// Each node has half of the votes, so nothing is finalized without both.
	proposers := map[int]bool{}
	agreed := func(nodes ...int) func() string {
		return func() string {
			var finalized []checkpoint
			for _, i := range nodes {
				c, err := ask(api(i))
				if err != nil {
					return fmt.Sprintf("node %d: %v", i, err)
				}
				for _, b := range c.Nodes {
					if b.Slot > 0 {
						proposers[b.Proposer] = true
					}
				}
				finalized = append(finalized, c.Finalized)
			}
			if finalized[0].Slot < target || slices.ContainsFunc(finalized, func(c checkpoint) bool { return c != finalized[0] }) {
				return fmt.Sprintf("finalized %+v", finalized)
			}
			return ""
		}
	}
	eventually(t, "both finalize the same block", agreed(0, 1))
	if len(proposers) != validators {
		t.Errorf("blocks of validators %v alone", proposers)
	}

	// A node starts from the state of the other client.
	startGean(t, 2, "", node.Config{NetworkDir: network, CheckpointURLs: []string{"http://" + api(1)}})
	eventually(t, "a new node follows", agreed(0, 1, 2))
}

// eventually waits until there is nothing wrong any more.
func eventually(t *testing.T, what string, wrong func() string) {
	t.Helper()
	why := ""
	const wait = 25 * slot
	for end := time.Now().Add(wait); time.Now().Before(end); time.Sleep(250 * time.Millisecond) {
		if why = wrong(); why == "" {
			return
		}
	}
	t.Fatalf("%s: not after %v: %s", what, wait, why)
}
