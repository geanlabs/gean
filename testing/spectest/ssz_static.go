//go:build spectests

package spectest

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// sszStatic checks one container against a case: it decodes serialized.ssz_snappy, hashes the
// container to roots.yaml's root, and encodes it back to the same bytes. A case without a root, such
// as a list over its limit, must not decode.
func sszStatic(t *testing.T, c Case) {
	newContainer, ok := izarContainers[c.Handler]
	if !ok {
		t.Skipf("no container %s", c.Handler)
	}
	ds, err := types.Encoder(c.Preset)
	if err != nil {
		t.Fatal(err)
	}
	encoded := readSnappy(t, filepath.Join(c.Dir, "serialized.ssz_snappy"))
	container := newContainer()
	want, err := readRoot(filepath.Join(c.Dir, "roots.yaml"))
	if errors.Is(err, fs.ErrNotExist) {
		if err := ds.UnmarshalSSZ(container, encoded); err == nil {
			t.Fatal("decoded a container the case has no root for, want an error")
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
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

// izarContainers makes a zero value of each Izar container, by the spec's name for it.
var izarContainers = map[string]func() any{
	"Attestation":                    zero[izar.Attestation],
	"AttestationData":                zero[izar.AttestationData],
	"AttestingSet":                   zero[izar.AttestingSet],
	"AttesterSlashing":               zero[izar.AttesterSlashing],
	"BeaconBlock":                    zero[izar.BeaconBlock],
	"BeaconBlockBody":                zero[izar.BeaconBlockBody],
	"BeaconBlockHeader":              zero[izar.BeaconBlockHeader],
	"BeaconState":                    zero[izar.BeaconState],
	"Builder":                        zero[izar.Builder],
	"BuilderDepositRequest":          zero[izar.BuilderDepositRequest],
	"BuilderExitRequest":             zero[izar.BuilderExitRequest],
	"BuilderPQRegistrationRequest":   zero[izar.BuilderPQRegistrationRequest],
	"ValidatorPQRegistrationRequest": zero[izar.ValidatorPQRegistrationRequest],
	"BuilderPendingPayment":          zero[izar.BuilderPendingPayment],
	"BuilderPendingWithdrawal":       zero[izar.BuilderPendingWithdrawal],
	"Checkpoint":                     zero[izar.Checkpoint],
	"ConsolidationRequest":           zero[izar.ConsolidationRequest],
	"DataColumnsByRootIdentifier":    zero[izar.DataColumnsByRootIdentifier],
	"DataColumnSidecar":              zero[izar.DataColumnSidecar],
	"DepositRequest":                 zero[izar.DepositRequest],
	"Eth1Block":                      zero[izar.Eth1Block],
	"ExecutionPayload":               zero[izar.ExecutionPayload],
	"ExecutionPayloadBid":            zero[izar.ExecutionPayloadBid],
	"ExecutionPayloadEnvelope":       zero[izar.ExecutionPayloadEnvelope],
	"ExecutionRequests":              zero[izar.ExecutionRequests],
	"Fork":                           zero[izar.Fork],
	"ForkData":                       zero[izar.ForkData],
	"HistoricalSummary":              zero[izar.HistoricalSummary],
	"IndexedAttestation":             zero[izar.IndexedAttestation],
	"MatrixEntry":                    zero[izar.MatrixEntry],
	"NewPayloadRequest":              zero[izar.NewPayloadRequest],
	"PartialDataColumnGroupID":       zero[izar.PartialDataColumnGroupID],
	"PartialDataColumnPartsMetadata": zero[izar.PartialDataColumnPartsMetadata],
	"PartialDataColumnSidecar":       zero[izar.PartialDataColumnSidecar],
	"PayloadAttestationData":         zero[izar.PayloadAttestationData],
	"PayloadAttestationMessage":      zero[izar.PayloadAttestationMessage],
	"PendingConsolidation":           zero[izar.PendingConsolidation],
	"PendingDeposit":                 zero[izar.PendingDeposit],
	"PendingPartialWithdrawal":       zero[izar.PendingPartialWithdrawal],
	"PowBlock":                       zero[izar.PowBlock],
	"ProposerPreferences":            zero[izar.ProposerPreferences],
	"ProposerSlashing":               zero[izar.ProposerSlashing],
	"SignedBeaconBlock":              zero[izar.SignedBeaconBlock],
	"SignedBeaconBlockHeader":        zero[izar.SignedBeaconBlockHeader],
	"SignedExecutionPayloadBid":      zero[izar.SignedExecutionPayloadBid],
	"SignedExecutionPayloadEnvelope": zero[izar.SignedExecutionPayloadEnvelope],
	"SignedProposerPreferences":      zero[izar.SignedProposerPreferences],
	"SigningData":                    zero[izar.SigningData],
	"SingleAttestation":              zero[izar.SingleAttestation],
	"Validator":                      zero[izar.Validator],
	"Withdrawal":                     zero[izar.Withdrawal],
	"WithdrawalRequest":              zero[izar.WithdrawalRequest],
}
