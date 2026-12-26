package fulu

import (
	"os"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/state"
	"github.com/geanlabs/gean/internal/transition/heze"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	hezetypes "github.com/geanlabs/gean/internal/types/heze"
)

// testConfig has Fulu from genesis on.
func testConfig(t *testing.T) *types.Config {
	t.Helper()
	data, err := os.ReadFile("../../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// A later fork's epoch is replaced by itself, so the last pair does not reach it.
	const never = "_FORK_EPOCH: 18446744073709551615"
	config := strings.NewReplacer("\nGLOAS"+never, "\nGLOAS"+never, "\nHEZE"+never, "\nHEZE"+never, "\nIZAR"+never, "\nIZAR"+never,
		never, "_FORK_EPOCH: 0").Replace(string(data))
	c, err := types.ParseConfig([]byte(config))
	if err != nil {
		t.Fatal(err)
	}
	if fork := c.ForkAt(0); fork != types.Fulu {
		t.Fatalf("genesis is of %s", fork)
	}
	return c
}

func TestBlobLimit(t *testing.T) {
	c := testConfig(t)
	limit := int(c.GetBlobParameters(0).MaxBlobsPerBlock) //nolint:gosec // a config value
	for blobs, valid := range map[int]bool{0: true, limit: true, limit + 1: false} {
		s := &fulu.BeaconState{RandaoMixes: make([][32]byte, c.EpochsPerHistoricalVector)}
		body := &fulu.BeaconBlockBody{BlobKZGCommitments: make([]types.KZGCommitment, blobs)}
		body.ExecutionPayload.BlockHash[0] = 1
		err := ProcessExecutionPayload(c, s, body)
		if (err == nil) != valid {
			t.Errorf("%d blobs, with a limit of %d: %v", blobs, limit, err)
		}
		if took := s.LatestExecutionPayloadHeader.BlockHash == body.ExecutionPayload.BlockHash; took != valid {
			t.Errorf("%d blobs: the state has the payload: %t", blobs, took)
		}
	}
}

func TestDepositsAreRefused(t *testing.T) {
	c := testConfig(t)
	s := &fulu.BeaconState{Slot: 1, Validators: make([]hezetypes.Validator, 1)}
	signed := &fulu.SignedBeaconBlock{Message: fulu.BeaconBlock{Slot: 1, Body: fulu.BeaconBlockBody{Deposits: make([]gloas.Deposit, 1)}}}
	verify := func([]types.BLSPubkey, types.Root, types.BLSSignature) error { return nil }
	err := ApplyBlock(c, state.NewFuluHasher(c), new(heze.CommitteeCache), s, signed, verify)
	if err == nil || !strings.Contains(err.Error(), "deposits") {
		t.Errorf("a block with a deposit: %v", err)
	}
}
