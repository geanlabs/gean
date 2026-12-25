//go:build geth

package chain

import (
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/testing/testchain"
)

// latestBlock returns the hash of Geth's head, once Geth is up.
func latestBlock(t *testing.T) (latest types.Hash32) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(500 * time.Millisecond) {
		response, err := http.Post(os.Getenv("GETH_HTTP_URL"), "application/json",
			strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"eth_getBlockByNumber","params":["latest",false]}`))
		if err == nil {
			var answer struct{ Result struct{ Hash string } }
			err = json.NewDecoder(response.Body).Decode(&answer)
			_ = response.Body.Close()
			if n, decodeErr := hex.Decode(latest[:], []byte(strings.TrimPrefix(answer.Result.Hash, "0x"))); decodeErr == nil && n == 32 {
				return latest
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("Geth has no head: %v", err)
		}
	}
}

// TestGethBuildsTheChain has a real Geth build the payloads of a chain of this node's blocks. The geth
// job in .github/workflows/ci.yml shows how to start one.
func TestGethBuildsTheChain(t *testing.T) {
	blocks := testchain.NewOn(t, latestBlock(t))
	secret, err := execution.ReadSecret(os.Getenv("GETH_JWT"))
	if err != nil {
		t.Fatal(err)
	}
	client := execution.NewClient(blocks.Config, os.Getenv("GETH_URL"), secret, clock.Real{})
	n := newNodeWith(t, blocks, 1, client, testchain.AnySignature)
	var made []*Produced
	for slot := types.Slot(1); slot <= 10; slot++ {
		p, err := n.produce(slot)
		if err != nil {
			t.Fatalf("slot %d: %v", slot, err)
		}
		if err := n.publish(p); err != nil {
			t.Fatalf("slot %d: %v", slot, err)
		}
		n.eventually("the block is the valid head", func() bool {
			s := n.Summary()
			return s.Head == p.Root && !s.Optimistic
		})
		made = append(made, p)
		n.nextSlot()
	}
	if got := made[9].Envelope.Message().Payload.BlockNumber; got != 10 {
		t.Errorf("the last payload is block %d, want 10", got)
	}

	// A proposer may leave out the last payload and build on the one before.
	last, before := &made[9].Envelope.Message().Payload, &made[8].Envelope.Message().Payload
	_, id, err := client.ForkchoiceUpdated(t.Context(), execution.ForkchoiceState{Head: before.BlockHash}, &execution.PayloadAttributes{
		Timestamp: last.Timestamp + 6, SlotNumber: types.Slot(last.SlotNumber + 1), TargetGasLimit: last.GasLimit,
	}, nil)
	if err != nil || id == nil {
		t.Errorf("a payload on the last but one: ID %v, %v", id, err)
	}
}
