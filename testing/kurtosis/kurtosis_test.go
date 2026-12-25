//go:build kurtosis

// Package kurtosis checks a running network of gean and other clients.
package kurtosis

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

const (
	slotsPerEpoch = 8
	// The first nodes of BEACON_NODES have validators, and the rest follow.
	validators     = 96
	validatorsEach = 32
	wantFinalized  = 5
)

var client = http.Client{Timeout: 10 * time.Second}

// get reads the data of an answer. It returns false if there is none.
func get(url string, data any) (bool, error) {
	response, err := client.Get(url)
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
			Proposer int `json:"proposer_index,string"`
		} `json:"message"`
	} `json:"header"`
}

type block struct {
	Message struct {
		Proposer int `json:"proposer_index,string"`
		Body     struct {
			Bid struct {
				Message struct {
					ParentHash string `json:"parent_block_hash"`
					Hash       string `json:"block_hash"`
				} `json:"message"`
			} `json:"signed_execution_payload_bid"`
		} `json:"body"`
	} `json:"message"`
}

// The nodes finalize one chain, with blocks of the validators of each that has any.
func TestNetworkFinalizes(t *testing.T) {
	var names, urls []string
	for node := range strings.SplitSeq(os.Getenv("BEACON_NODES"), ",") {
		name, url, _ := strings.Cut(node, "=")
		names, urls = append(names, name), append(urls, url)
	}
	deadline := time.Now().Add(20 * time.Minute)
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

	proposed, withheld, empty := make([]int, validators/validatorsEach), make([]int, validators/validatorsEach), 0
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
		// A block builds on the payload of its parent, if that was revealed in time.
		bid, parentBid := b.Message.Body.Bid.Message, parent.Message.Body.Bid.Message
		if parentBid.Hash != "" && bid.ParentHash != parentBid.Hash {
			t.Logf("slot %d: the payload of the block before it is missing", slot)
			withheld[parent.Message.Proposer/validatorsEach]++
		}
		parent = b
		proposed[first.Header.Message.Proposer/validatorsEach]++
	}
	if empty > wantFinalized*slotsPerEpoch/8 {
		t.Errorf("%d of %d slots have no block", empty, wantFinalized*slotsPerEpoch)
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
