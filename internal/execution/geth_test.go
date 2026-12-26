//go:build geth

package execution

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// TestGeth has a real Geth build and check a short chain. The geth job in .github/workflows/ci.yml
// shows how to start one.
func TestGeth(t *testing.T) {
	secret, err := ReadSecret(os.Getenv("GETH_JWT"))
	if err != nil {
		t.Fatal(err)
	}
	client := NewClient(testConfig(t), os.Getenv("GETH_URL"), secret, clock.Real{})
	ctx := context.Background()

	var latest struct {
		Hash      hash     `json:"hash"`
		Number    quantity `json:"number"`
		Timestamp quantity `json:"timestamp"`
	}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(500 * time.Millisecond) {
		err := client.call(ctx, time.Second, "eth_getBlockByNumber", &latest, "latest", false)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}

	if columns, err := client.GetColumns(ctx, []types.VersionedHash{{1, 2}, {1, 3}}, []types.ColumnIndex{0, 127}); err != nil || columns != nil {
		t.Errorf("columns of unknown blobs: %v, %v", columns, err)
	}

	head := types.Hash32(latest.Hash)
	for i := range uint64(3) {
		slot := types.Slot(uint64(latest.Number) + i + 1)
		attributes := &PayloadAttributes{
			Timestamp: uint64(latest.Timestamp) + 12*(i+1), PrevRandao: [32]byte{byte(slot)},
			SuggestedFeeRecipient: types.ExecutionAddress{0xfe}, ParentBeaconBlockRoot: types.Root{byte(slot)},
			Withdrawals: []izar.Withdrawal{{Index: types.WithdrawalIndex(slot), Address: types.ExecutionAddress{0xaa}, Amount: 5}},
			SlotNumber:  slot, TargetGasLimit: 60_000_000,
		}
		status, id, err := client.ForkchoiceUpdated(ctx, ForkchoiceState{Head: head}, attributes, &[16]byte{0xff})
		if err != nil || status.Validity != Valid || id == nil {
			t.Fatalf("slot %d: status %+v, payload ID %x, %v", slot, status, id, err)
		}
		built, err := client.GetPayload(ctx, *id, attributes.SlotNumber)
		if err != nil {
			t.Fatal(err)
		}
		payload := &built.Payload
		if payload.ParentHash != head || payload.SlotNumber != uint64(slot) || payload.PrevRandao != attributes.PrevRandao ||
			len(payload.Withdrawals) != 1 || payload.Withdrawals[0] != attributes.Withdrawals[0] {
			t.Fatalf("slot %d: built %+v", slot, payload)
		}
		request := &izar.NewPayloadRequest{
			ExecutionPayload: *payload, ParentBeaconBlockRoot: attributes.ParentBeaconBlockRoot, ExecutionRequests: built.Requests,
		}
		wrong := *request
		wrong.ExecutionPayload.GasUsed++
		if status, err := client.NewPayload(ctx, &wrong); err != nil || status.Validity != Invalid {
			t.Errorf("slot %d: a payload that is not its hash's: %+v, %v", slot, status, err)
		}
		envelope := &izar.ExecutionPayloadEnvelope{
			Payload: *payload, ParentBeaconBlockRoot: request.ParentBeaconBlockRoot, ExecutionRequests: built.Requests,
		}
		if hash, err := BlockHash(client.config, envelope); err != nil || hash != payload.BlockHash {
			t.Errorf("slot %d: block hash %x, %v, want %x", slot, hash, err, payload.BlockHash)
		}
		if status, err := client.NewPayload(ctx, request); err != nil || status.Validity != Valid {
			t.Fatalf("slot %d: %+v, %v", slot, status, err)
		}
		head = payload.BlockHash
	}
	if status, _, err := client.ForkchoiceUpdated(ctx, ForkchoiceState{Head: head}, nil, nil); err != nil || status.Validity != Valid {
		t.Errorf("last head: %+v, %v", status, err)
	}
	if status, _, err := client.ForkchoiceUpdated(ctx, ForkchoiceState{Head: types.Hash32{1}}, nil, nil); err != nil || status.Validity != Unknown {
		t.Errorf("unknown head: %+v, %v, want it not judged", status, err)
	}
}
