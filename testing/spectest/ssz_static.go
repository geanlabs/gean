//go:build spectests

package spectest

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/golang/snappy"
	dynssz "github.com/pk910/dynamic-ssz"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/pq"
)

// sszStatic checks one container against a case: it decodes serialized.ssz_snappy, hashes the
// container to roots.yaml's root, and encodes it back to the same bytes.
func sszStatic(t *testing.T, c Case) {
	newContainer, ok := pqContainers[c.Handler]
	if !ok {
		t.Skipf("no container %s", c.Handler)
	}
	encoders, err := loadEncoders()
	if err != nil {
		t.Fatal(err)
	}
	ds, ok := encoders[c.Preset]
	if !ok {
		t.Fatalf("no preset %s", c.Preset)
	}
	compressed, err := os.ReadFile(filepath.Join(c.Dir, "serialized.ssz_snappy"))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := snappy.Decode(nil, compressed)
	if err != nil {
		t.Fatal(err)
	}
	want, err := readRoot(filepath.Join(c.Dir, "roots.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	container := newContainer()
	if err := ds.UnmarshalSSZ(container, encoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	got, err := ds.HashTreeRoot(container)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if got != want {
		t.Errorf("root %x, want %x", got, want)
	}
	again, err := ds.MarshalSSZ(container)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if !bytes.Equal(again, encoded) {
		t.Errorf("encodes to %x, want %x", again, encoded)
	}
}

// loadEncoders builds one encoder per preset, once, as each caches what it learns about the types.
var loadEncoders = sync.OnceValues(func() (map[string]*dynssz.DynSsz, error) {
	encoders := map[string]*dynssz.DynSsz{}
	for _, name := range []string{"minimal", "mainnet"} {
		preset, err := types.LoadPreset(name)
		if err != nil {
			return nil, err
		}
		encoders[name] = dynssz.NewDynSsz(preset)
	}
	return encoders, nil
})

// readRoot reads roots.yaml, which holds root: '0x...'.
func readRoot(path string) ([32]byte, error) {
	var r [32]byte
	data, err := os.ReadFile(path)
	if err != nil {
		return r, err
	}
	s := strings.TrimSpace(string(data))
	s, hasPrefix := strings.CutPrefix(s, "root: '0x")
	s, hasSuffix := strings.CutSuffix(s, "'")
	if !hasPrefix || !hasSuffix || len(s) != hex.EncodedLen(len(r)) {
		return r, fmt.Errorf("%s: not root: '0x' and 32 bytes of hex", path)
	}
	if _, err := hex.Decode(r[:], []byte(s)); err != nil {
		return r, fmt.Errorf("%s: %w", path, err)
	}
	return r, nil
}

func zero[T any]() any { return new(T) }

// pqContainers makes a zero value of each PQ container, by the spec's name for it.
var pqContainers = map[string]func() any{
	"AggregateAndProof":               zero[pq.AggregateAndProof],
	"Attestation":                     zero[pq.Attestation],
	"AttestationData":                 zero[pq.AttestationData],
	"AttesterSlashing":                zero[pq.AttesterSlashing],
	"BeaconBlock":                     zero[pq.BeaconBlock],
	"BeaconBlockBody":                 zero[pq.BeaconBlockBody],
	"BeaconBlockHeader":               zero[pq.BeaconBlockHeader],
	"BeaconState":                     zero[pq.BeaconState],
	"Builder":                         zero[pq.Builder],
	"BuilderDepositRequest":           zero[pq.BuilderDepositRequest],
	"BuilderExitRequest":              zero[pq.BuilderExitRequest],
	"BuilderPendingPayment":           zero[pq.BuilderPendingPayment],
	"BuilderPendingWithdrawal":        zero[pq.BuilderPendingWithdrawal],
	"BuilderPreregistration":          zero[pq.BuilderPreregistration],
	"BuilderPreregistrationRequest":   zero[pq.BuilderPreregistrationRequest],
	"Checkpoint":                      zero[pq.Checkpoint],
	"ConsolidationRequest":            zero[pq.ConsolidationRequest],
	"DataColumnsByRootIdentifier":     zero[pq.DataColumnsByRootIdentifier],
	"DataColumnSidecar":               zero[pq.DataColumnSidecar],
	"Deposit":                         zero[pq.Deposit],
	"DepositData":                     zero[pq.DepositData],
	"DepositMessage":                  zero[pq.DepositMessage],
	"DepositRequest":                  zero[pq.DepositRequest],
	"Eth1Block":                       zero[pq.Eth1Block],
	"Eth1Data":                        zero[pq.Eth1Data],
	"ExecutionPayload":                zero[pq.ExecutionPayload],
	"ExecutionPayloadBid":             zero[pq.ExecutionPayloadBid],
	"ExecutionPayloadEnvelope":        zero[pq.ExecutionPayloadEnvelope],
	"ExecutionRequests":               zero[pq.ExecutionRequests],
	"Fork":                            zero[pq.Fork],
	"ForkData":                        zero[pq.ForkData],
	"HistoricalSummary":               zero[pq.HistoricalSummary],
	"IndexedAttestation":              zero[pq.IndexedAttestation],
	"MatrixEntry":                     zero[pq.MatrixEntry],
	"NewPayloadRequest":               zero[pq.NewPayloadRequest],
	"PartialDataColumnGroupID":        zero[pq.PartialDataColumnGroupID],
	"PartialDataColumnPartsMetadata":  zero[pq.PartialDataColumnPartsMetadata],
	"PartialDataColumnSidecar":        zero[pq.PartialDataColumnSidecar],
	"PayloadAttestationData":          zero[pq.PayloadAttestationData],
	"PayloadAttestationMessage":       zero[pq.PayloadAttestationMessage],
	"PendingConsolidation":            zero[pq.PendingConsolidation],
	"PendingDeposit":                  zero[pq.PendingDeposit],
	"PendingPartialWithdrawal":        zero[pq.PendingPartialWithdrawal],
	"PowBlock":                        zero[pq.PowBlock],
	"ProposerPreferences":             zero[pq.ProposerPreferences],
	"ProposerSlashing":                zero[pq.ProposerSlashing],
	"SignedAggregateAndProof":         zero[pq.SignedAggregateAndProof],
	"SignedBeaconBlock":               zero[pq.SignedBeaconBlock],
	"SignedBeaconBlockHeader":         zero[pq.SignedBeaconBlockHeader],
	"SignedExecutionPayloadBid":       zero[pq.SignedExecutionPayloadBid],
	"SignedExecutionPayloadEnvelope":  zero[pq.SignedExecutionPayloadEnvelope],
	"SignedProposerPreferences":       zero[pq.SignedProposerPreferences],
	"SigningData":                     zero[pq.SigningData],
	"SingleAttestation":               zero[pq.SingleAttestation],
	"Validator":                       zero[pq.Validator],
	"ValidatorPreregistration":        zero[pq.ValidatorPreregistration],
	"ValidatorPreregistrationRequest": zero[pq.ValidatorPreregistrationRequest],
	"VoluntaryExitRequest":            zero[pq.VoluntaryExitRequest],
	"Withdrawal":                      zero[pq.Withdrawal],
	"WithdrawalRequest":               zero[pq.WithdrawalRequest],
}
