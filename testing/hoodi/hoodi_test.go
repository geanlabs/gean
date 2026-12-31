//go:build hoodi

// Package hoodi has gean follow Hoodi, a public test network.
package hoodi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	slotsPerEpoch = 32
	// maxDistance is how many slots the head may be old. Some slots of Hoodi have no block.
	maxDistance = 4
	api         = "http://127.0.0.1:5052"
)

// syncingClient answers as an execution client that is still syncing, which can judge no payload. A real one would need
// more disk space than CI has.
func syncingClient(w http.ResponseWriter, r *http.Request) {
	var request struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	answer := map[string]any{"jsonrpc": "2.0", "id": request.ID}
	status := map[string]any{"status": "SYNCING", "latestValidHash": nil, "validationError": nil}
	switch {
	case strings.HasPrefix(request.Method, "engine_newPayload"):
		answer["result"] = status
	case strings.HasPrefix(request.Method, "engine_forkchoiceUpdated"):
		answer["result"] = map[string]any{"payloadStatus": status, "payloadId": nil}
	case strings.HasPrefix(request.Method, "engine_getBlobs"):
		answer["result"] = nil
	default:
		answer["error"] = map[string]any{"code": -32601, "message": "method not found"}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}

var client = http.Client{Timeout: 20 * time.Second}

// get reads the data of an answer of a Beacon API.
func get(url string, data any) error {
	response, err := client.Get(url)
	if err != nil {
		return err
	}
	defer response.Body.Close() //nolint:errcheck // It is only read.
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: status %d", url, response.StatusCode)
	}
	return json.NewDecoder(response.Body).Decode(&struct {
		Data any `json:"data"`
	}{data})
}

type syncing struct {
	Head       uint64 `json:"head_slot,string"`
	Distance   uint64 `json:"sync_distance,string"`
	Optimistic bool   `json:"is_optimistic"`
}

type checkpoint struct {
	Epoch uint64 `json:"epoch,string"`
	Root  string `json:"root"`
}

// finalized returns the checkpoint that a server has finalized.
func finalized(server, state string) (checkpoint, error) {
	var data struct {
		Finalized checkpoint `json:"finalized"`
	}
	err := get(server+"/eth/v1/beacon/states/"+state+"/finality_checkpoints", &data)
	return data.Finalized, err
}

// memory returns the MiB of memory that a process has, or that it had at most.
func memory(pid int, field string) (int, error) {
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0, err
	}
	match := regexp.MustCompile(field + `:\s+(\d+) kB`).FindSubmatch(status)
	if match == nil {
		return 0, fmt.Errorf("process %d has no %s", pid, field)
	}
	kib, err := strconv.Atoi(string(match[1]))
	return kib >> 10, err
}

// TestFollow has the program GEAN follow Hoodi for the time FOLLOW, once it has caught up from the finalized block of the
// server CHECKPOINT_URL. That server also says what is finalized. The program's log goes to the file LOG, and it may
// take MAX_MEMORY_MIB.
func TestFollow(t *testing.T) {
	follow, err := time.ParseDuration(os.Getenv("FOLLOW"))
	if err != nil {
		t.Fatal(err)
	}
	// In less than three epochs, there may be none more that is finalized.
	if least := 3 * slotsPerEpoch * 12 * time.Second; follow < least {
		t.Fatalf("FOLLOW is %s, want at least %s", follow, least)
	}
	maxMemory, err := strconv.Atoi(os.Getenv("MAX_MEMORY_MIB"))
	if err != nil {
		t.Fatal(err)
	}
	server := os.Getenv("CHECKPOINT_URL")
	execution := httptest.NewServer(http.HandlerFunc(syncingClient))
	defer execution.Close()
	log, err := os.Create(os.Getenv("LOG"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close() //nolint:errcheck // The program writes it.
	dir := t.TempDir()
	secret := filepath.Join(dir, "jwt.hex")
	if err := os.WriteFile(secret, []byte(strings.Repeat("00", 32)), 0o600); err != nil {
		t.Fatal(err)
	}

	gean := exec.Command(os.Getenv("GEAN"), "beacon", "--network", "hoodi", "--data-dir", filepath.Join(dir, "data"),
		"--checkpoint-sync-url", server, "--execution-endpoint", execution.URL, "--execution-jwt-secret", secret)
	gean.Stdout, gean.Stderr = log, log
	if err := gean.Start(); err != nil {
		t.Fatal(err)
	}
	var ended error
	exited := make(chan struct{})
	go func() {
		ended = gean.Wait()
		close(exited)
	}()
	defer func() {
		_ = gean.Process.Kill()
		<-exited
	}()
	// wait returns once it is time for the next look at the program.
	wait := func(d time.Duration) {
		select {
		case <-exited:
			t.Fatalf("it ended: %v", ended)
		case <-time.After(d):
		}
	}

	started := time.Now()
	var now syncing
	for deadline := started.Add(20 * time.Minute); ; wait(5 * time.Second) {
		if err = get(api+"/eth/v1/node/syncing", &now); err == nil && now.Distance <= maxDistance {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not caught up after %s: %+v, %v", time.Since(started), now, err)
		}
	}
	first, err := finalized(api, "head")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("caught up with slot %d after %s", now.Head, time.Since(started).Round(time.Second))

	behind, confirmed := 0, uint64(0)
	var peers []int
	for end := time.Now().Add(follow); time.Now().Before(end); wait(time.Minute) {
		var count struct {
			Connected int `json:"connected,string"`
		}
		if err := get(api+"/eth/v1/node/syncing", &now); err != nil {
			t.Fatal(err)
		}
		if err := get(api+"/eth/v1/node/peer_count", &count); err != nil {
			t.Fatal(err)
		}
		own, err := finalized(api, "head")
		if err != nil {
			t.Fatal(err)
		}
		used, err := memory(gean.Process.Pid, "VmRSS")
		if err != nil {
			t.Fatal(err)
		}
		peers = append(peers, count.Connected)
		if now.Distance > maxDistance {
			behind++
		}
		// The server may be down for a while, or an epoch ahead or behind.
		theirs, err := finalized(server, "finalized")
		if err == nil && theirs.Epoch == own.Epoch {
			if theirs.Root != own.Root {
				t.Fatalf("epoch %d: %s is finalized, but %s by %s", own.Epoch, own.Root, theirs.Root, server)
			}
			confirmed = own.Epoch
		}
		t.Logf("slot %d, %d behind, %d peers, finalized %d (%s: %d, %v), %d MiB, optimistic %t", now.Head, now.Distance,
			count.Connected, own.Epoch, server, theirs.Epoch, err, used, now.Optimistic)
	}

	if behind*10 > len(peers) {
		t.Errorf("behind in %d of %d looks", behind, len(peers))
	}
	if slices.Sort(peers); peers[len(peers)/2] < 5 {
		t.Errorf("mostly %d peers", peers[len(peers)/2])
	}
	if confirmed <= first.Epoch {
		t.Errorf("nothing after epoch %d was finalized as %s says", first.Epoch, server)
	}
	if peak, err := memory(gean.Process.Pid, "VmHWM"); err != nil || peak > maxMemory {
		t.Errorf("%d MiB of memory at most, want up to %d: %v", peak, maxMemory, err)
	}
	if err := gean.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
		if ended != nil {
			t.Error(ended)
		}
	case <-time.After(time.Minute):
		t.Error("it does not stop")
	}
}
