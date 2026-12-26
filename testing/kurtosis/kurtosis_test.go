//go:build kurtosis

// Package kurtosis checks a running network of gean and other clients.
package kurtosis

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/bits"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// slotsPerEpoch is that of the network's preset.
var slotsPerEpoch int

// wantFinalized has enough slots that each node with validators proposes in them.
var wantFinalized = number("EPOCHS")

func number(name string) int {
	n, err := strconv.Atoi(os.Getenv(name))
	if err != nil {
		panic(fmt.Errorf("%s: %w", name, err))
	}
	return n
}

// withBlobs is set if transactions with blobs are sent to the network.
var withBlobs = os.Getenv("BLOBS") == "true"

// validators has the number of validators of each of the first nodes of BEACON_NODES, in order, as VALIDATORS gives them.
// The rest follow.
var validators = func() (counts []int) {
	for text := range strings.SplitSeq(os.Getenv("VALIDATORS"), ",") {
		n, err := strconv.Atoi(text)
		if err != nil {
			panic(err)
		}
		counts = append(counts, n)
	}
	return counts
}()

// node returns the index in BEACON_NODES of the node of a validator.
func node(validator int) int {
	i := 0
	for ; validator >= validators[i]; i++ {
		validator -= validators[i]
	}
	return i
}

var client = http.Client{Timeout: 10 * time.Second}

// get reads the data of an answer. It returns false if there is none.
func get(url string, data any) (bool, error) {
	response, err := client.Get(url)
	return read(url, response, err, data)
}

func read(url string, response *http.Response, err error, data any) (bool, error) {
	if err != nil {
		return false, err
	}
	defer response.Body.Close() //nolint:errcheck // It is only read.
	if response.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if response.StatusCode != http.StatusOK {
		return false, fmt.Errorf("%s: status %d", url, response.StatusCode)
	}
	return true, json.NewDecoder(response.Body).Decode(&struct {
		Data any `json:"data"`
	}{data})
}

type header struct {
	Root   string `json:"root"`
	Header struct {
		Message struct {
			Slot     int `json:"slot,string"`
			Proposer int `json:"proposer_index,string"`
		} `json:"message"`
	} `json:"header"`
}

type block struct {
	Message struct {
		Proposer int `json:"proposer_index,string"`
		Body     struct {
			// SyncAggregate is there until Izar.
			SyncAggregate *struct {
				Bits string `json:"sync_committee_bits"`
			} `json:"sync_aggregate"`
			Bid struct {
				Message struct {
					ParentHash string `json:"parent_block_hash"`
					Hash       string `json:"block_hash"`
					// Commitments are there from Gloas on.
					Commitments []string `json:"blob_kzg_commitments"`
				} `json:"message"`
			} `json:"signed_execution_payload_bid"`
			// Commitments are there in Fulu.
			Commitments []string `json:"blob_kzg_commitments"`
			// Payload is there in Fulu, in place of the bid.
			Payload *struct {
				ParentHash string `json:"parent_hash"`
				Hash       string `json:"block_hash"`
			} `json:"execution_payload"`
		} `json:"body"`
	} `json:"message"`
}

// payload returns the hashes of the payload that a block has or commits to, and of the one before it.
func (b *block) payload() (hash, parent string) {
	if p := b.Message.Body.Payload; p != nil {
		return p.Hash, p.ParentHash
	}
	bid := &b.Message.Body.Bid.Message
	return bid.Hash, bid.ParentHash
}

// checkBlobs checks that a node has the blobs that a block commits to, and returns how many there are.
func checkBlobs(t *testing.T, url, root string, b *block) int {
	t.Helper()
	want := len(b.Message.Body.Commitments) + len(b.Message.Body.Bid.Message.Commitments)
	if want == 0 {
		return 0
	}
	var blobs []string
	if ok, err := get(fmt.Sprintf("%s/eth/v1/beacon/blobs/%s", url, root), &blobs); err != nil || !ok || len(blobs) != want {
		t.Errorf("block %s: %d blobs, %v, want %d", root, len(blobs), err, want)
	}
	return want
}

// checkVotes checks that most validators of each node have votes in the chain.
func checkVotes(t *testing.T, names []string, url string) {
	t.Helper()
	var head header
	if _, err := get(url+"/eth/v1/beacon/headers/head", &head); err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, n := range validators {
		total += n
	}
	indices := make([]string, total)
	for i := range indices {
		indices[i] = strconv.Itoa(i)
	}
	body, err := json.Marshal(indices)
	if err != nil {
		t.Fatal(err)
	}
	var answers []struct {
		Index int  `json:"index,string"`
		Live  bool `json:"is_live"`
	}
	address := fmt.Sprintf("%s/eth/v1/validator/liveness/%d", url, head.Header.Message.Slot/slotsPerEpoch-1)
	response, err := client.Post(address, "application/json", bytes.NewReader(body))
	if ok, err := read(address, response, err, &answers); err != nil || !ok {
		t.Fatalf("no answer to which validators voted: %v", err)
	}
	voted := make([]int, len(validators))
	for _, answer := range answers {
		if answer.Live {
			voted[node(answer.Index)]++
		}
	}
	for i, n := range voted {
		t.Logf("%d of the %d validators of %s voted", n, validators[i], names[i])
		if n <= validators[i]/2 {
			t.Errorf("only %d of the %d validators of %s voted", n, validators[i], names[i])
		}
	}
}

// checkPeers checks that the nodes of gean are connected to all others.
func checkPeers(t *testing.T, names, urls []string) {
	t.Helper()
	for i, name := range names {
		if !strings.HasPrefix(name, "gean") {
			continue
		}
		var peers struct {
			Connected int `json:"connected,string"`
		}
		if _, err := get(urls[i]+"/eth/v1/node/peer_count", &peers); err != nil {
			t.Fatal(err)
		}
		if want := len(names) - 1; peers.Connected != want {
			t.Errorf("%s has %d peers, want %d", name, peers.Connected, want)
		}
	}
}

// checkCustody checks that a node, which was not told to keep more columns than all have to, does so for its validators,
// of 32 ETH or more each.
func checkCustody(t *testing.T, name, url string, validators int) {
	t.Helper()
	var identity struct {
		MetaData struct {
			Groups int `json:"custody_group_count,string"`
		} `json:"metadata"`
	}
	if _, err := get(url+"/eth/v1/node/identity", &identity); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s keeps %d custody groups for %d validators", name, identity.MetaData.Groups, validators)
	if identity.MetaData.Groups < validators || identity.MetaData.Groups == 128 {
		t.Errorf("%s keeps %d custody groups for %d validators", name, identity.MetaData.Groups, validators)
	}
}

// The nodes finalize one chain, with blocks and votes of the validators of each that has any.
func TestNetworkFinalizes(t *testing.T) {
	var names, urls []string
	for node := range strings.SplitSeq(os.Getenv("BEACON_NODES"), ",") {
		name, url, _ := strings.Cut(node, "=")
		names, urls = append(names, name), append(urls, url)
	}
	deadline := time.Now().Add(time.Duration(number("MINUTES")) * time.Minute)
	for i := 0; i < len(urls); {
		var checkpoints struct {
			Finalized struct {
				Epoch int `json:"epoch,string"`
			} `json:"finalized"`
		}
		_, err := get(urls[i]+"/eth/v1/beacon/states/head/finality_checkpoints", &checkpoints)
		if err == nil && checkpoints.Finalized.Epoch >= wantFinalized {
			i++
			continue
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s finalized epoch %d, want %d (%v)", names[i], checkpoints.Finalized.Epoch, wantFinalized, err)
		}
		t.Logf("%s finalized epoch %d (%v)", names[i], checkpoints.Finalized.Epoch, err)
		time.Sleep(15 * time.Second)
	}

	var spec struct {
		SlotsPerEpoch int    `json:"SLOTS_PER_EPOCH,string"`
		Gloas         uint64 `json:"GLOAS_FORK_EPOCH,string"`
		GloasVersion  string `json:"GLOAS_FORK_VERSION"`
		Heze          uint64 `json:"HEZE_FORK_EPOCH,string"`
		HezeVersion   string `json:"HEZE_FORK_VERSION"`
		Izar          uint64 `json:"IZAR_FORK_EPOCH,string"`
		IzarVersion   string `json:"IZAR_FORK_VERSION"`
	}
	if _, err := get(urls[1]+"/eth/v1/config/spec", &spec); err != nil {
		t.Fatal(err)
	}
	slotsPerEpoch = spec.SlotsPerEpoch

	checkVotes(t, names, urls[0])
	checkPeers(t, names, urls)
	checkCustody(t, names[1], urls[1], validators[1])

	// The network is past the forks that do not come after the test.
	version := spec.GloasVersion
	if spec.Heze <= uint64(wantFinalized) {
		version = spec.HezeVersion
	}
	if spec.Izar <= uint64(wantFinalized) {
		version = spec.IzarVersion
	}
	for i, url := range urls {
		var fork struct {
			Version string `json:"current_version"`
		}
		if _, err := get(url+"/eth/v1/beacon/states/head/fork", &fork); err != nil || fork.Version != version {
			t.Errorf("%s is at fork version %s, want %s (%v)", names[i], fork.Version, version, err)
		}
	}
	// signers has how many of the sync committee signed, and members how many could have.
	signers, members := 0, 0
	proposed, withheld, empty := make([]int, len(validators)), make([]int, len(validators)), 0
	// blobs has how many the blocks of each fork have. The node that keeps all columns has to have them.
	blobs, keeper := map[bool]int{}, slices.IndexFunc(names, func(name string) bool { return strings.HasPrefix(name, "gean-supernode") })
	var parent block
	for slot := 1; slot <= wantFinalized*slotsPerEpoch; slot++ {
		var first header
		for i, url := range urls {
			var h header
			if _, err := get(fmt.Sprintf("%s/eth/v1/beacon/headers/%d", url, slot), &h); err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				first = h
			} else if h != first {
				t.Errorf("slot %d: %s has block %q and %s %q", slot, names[0], first.Root, names[i], h.Root)
			}
		}
		if first.Root == "" {
			t.Logf("slot %d has no block", slot)
			empty++
			continue
		}
		var b block
		if _, err := get(fmt.Sprintf("%s/eth/v2/beacon/blocks/%s", urls[0], first.Root), &b); err != nil {
			t.Fatal(err)
		}
		sync := b.Message.Body.SyncAggregate
		epoch := uint64(slot / slotsPerEpoch)
		if isFulu := epoch < spec.Gloas; isFulu != (b.Message.Body.Payload != nil) {
			t.Errorf("slot %d: a block of Fulu: %t, want %t", slot, !isFulu, isFulu)
		}
		if isIzar := epoch >= spec.Izar; isIzar != (sync == nil) {
			t.Errorf("slot %d: a block of Izar: %t, want %t", slot, sync == nil, isIzar)
		}
		if sync != nil {
			signed, err := hex.DecodeString(strings.TrimPrefix(sync.Bits, "0x"))
			if err != nil {
				t.Fatal(err)
			}
			members += 8 * len(signed)
			for _, eight := range signed {
				signers += bits.OnesCount8(eight)
			}
		}
		// A block builds on the payload of its parent, if that was revealed in time.
		parentHash, _ := parent.payload()
		if _, on := b.payload(); parentHash != "" && on != parentHash {
			t.Logf("slot %d: the payload of the block before it is missing", slot)
			withheld[node(parent.Message.Proposer)]++
		}
		if withBlobs {
			blobs[epoch < spec.Gloas] += checkBlobs(t, urls[keeper], first.Root, &b)
		}
		parent = b
		proposed[node(first.Header.Message.Proposer)]++
	}
	if empty > wantFinalized*slotsPerEpoch/8 {
		t.Errorf("%d of %d slots have no block", empty, wantFinalized*slotsPerEpoch)
	}
	if withBlobs {
		t.Logf("%d blobs in Fulu, and %d after it", blobs[true], blobs[false])
		if spec.Gloas > 0 && blobs[true] == 0 || blobs[false] == 0 {
			t.Error("a fork has no blobs")
		}
	}
	if spec.Izar > 0 {
		t.Logf("%d of %d signatures of sync committees are in blocks", signers, members)
		if signers <= members/2 {
			t.Errorf("only %d of %d signatures of sync committees are in blocks", signers, members)
		}
	}
	for i, n := range proposed {
		t.Logf("%s proposed %d of %d blocks", names[i], n, wantFinalized*slotsPerEpoch)
		if n == 0 {
			t.Errorf("no block of %s", names[i])
		}
		if withheld[i] > n/4 {
			t.Errorf("%d of the %d blocks of %s have no payload", withheld[i], n, names[i])
		}
	}
}
