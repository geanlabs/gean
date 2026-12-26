//go:build spectests

package spectest

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	dynssz "github.com/pk910/dynamic-ssz"
	"gopkg.in/yaml.v3"

	hezerules "github.com/geanlabs/gean/internal/transition/heze"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/specjson"
)

// sszStatic checks one container against a case: it decodes serialized.ssz_snappy, hashes the
// container to roots.yaml's root, and encodes it back to the same bytes. A case without a root, such
// as a list over its limit, must not decode.
func sszStatic(t *testing.T, c Case) {
	newContainer, ok := containers[c.Fork][c.Handler]
	if list, isList := lists[c.Fork][c.Handler]; isList && !ok {
		sszList(t, c, list)
		return
	}
	if !ok {
		t.Fatalf("no container %s", c.Handler)
	}
	ds, err := types.Encoder(c.Preset)
	if err != nil {
		t.Fatal(err)
	}
	encoded := readSnappy(t, filepath.Join(c.Dir, "serialized.ssz_snappy"))
	container := newContainer()
	want, err := readRoot(filepath.Join(c.Dir, "roots.yaml"))
	if errors.Is(err, fs.ErrNotExist) {
		err := ds.UnmarshalSSZ(container, encoded)
		if limited, ok := container.(interface{ CheckLimits() error }); ok && err == nil {
			err = limited.CheckLimits()
		}
		if err == nil {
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
	// The names and forms are the same in both presets, and mainnet's states are slow to read.
	if c.Preset == "minimal" {
		checkJSON(t, ds, container, encoded, filepath.Join(c.Dir, "value.yaml"))
	}
}

// checkJSON checks a container's JSON against the value in a YAML file, and that it is read back.
func checkJSON(t *testing.T, ds *dynssz.DynSsz, container any, encoded []byte, path string) {
	t.Helper()
	text, err := specjson.Marshal(container)
	if err != nil {
		t.Fatalf("JSON: %v", err)
	}
	read := reflect.New(reflect.TypeOf(container).Elem()).Interface()
	if err := specjson.Unmarshal(text, read); err != nil {
		t.Fatalf("read JSON: %v", err)
	}
	if again, err := ds.MarshalSSZ(read); err != nil || !bytes.Equal(again, encoded) {
		t.Errorf("read from JSON, it encodes to %.200x, %v, want %.200x", again, err, encoded)
	}
	var got any
	if err := json.Unmarshal(text, &got); err != nil {
		t.Fatalf("JSON: %v", err)
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return // A case with a list at its limit has no value, as that would be large.
	}
	if err != nil {
		t.Fatal(err)
	}
	var want yaml.Node
	if err := yaml.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	if want := jsonForm(want.Content[0]); !reflect.DeepEqual(got, want) {
		t.Errorf("JSON %.2000v, want %.2000v", got, want)
	}
}

// jsonForm returns a YAML value as it decodes from the spec's JSON, which has numbers in strings.
func jsonForm(n *yaml.Node) any {
	switch n.Kind {
	case yaml.MappingNode:
		object := map[string]any{}
		for i := 0; i < len(n.Content); i += 2 {
			object[n.Content[i].Value] = jsonForm(n.Content[i+1])
		}
		return object
	case yaml.SequenceNode:
		list := []any{}
		for _, item := range n.Content {
			list = append(list, jsonForm(item))
		}
		return list
	}
	if n.Tag == "!!bool" {
		return n.Value == "true"
	}
	return n.Value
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

// containers makes a zero value of each container of a fork, by the spec's name for it.
var containers = map[string]map[string]func() any{
	"fulu": fuluContainers(), "gloas": gloasContainers(), "heze": hezeContainers, "izar": izarContainers,
}

// fuluContainers has Gloas's for those that are the same in both forks.
func fuluContainers() map[string]func() any {
	containers := gloasContainers()
	// These are not the same, and gean has no use for them.
	for _, name := range []string{
		"PartialDataColumnGroupID",
		"PartialDataColumnPartsMetadata", "PartialDataColumnSidecar",
	} {
		delete(containers, name)
	}
	maps.Copy(containers, map[string]func() any{
		"AggregateAndProof":           zero[fulu.AggregateAndProof],
		"SignedAggregateAndProof":     zero[fulu.SignedAggregateAndProof],
		"Attestation":                 zero[fulu.Attestation],
		"AttesterSlashing":            zero[fulu.AttesterSlashing],
		"BeaconBlock":                 zero[fulu.BeaconBlock],
		"BeaconBlockBody":             zero[fulu.BeaconBlockBody],
		"BeaconState":                 zero[fulu.BeaconState],
		"DataColumnSidecar":           zero[fulu.DataColumnSidecar],
		"ExecutionPayload":            zero[fulu.ExecutionPayload],
		"ExecutionPayloadHeader":      zero[fulu.ExecutionPayloadHeader],
		"ExecutionRequests":           zero[fulu.ExecutionRequests],
		"IndexedAttestation":          zero[fulu.IndexedAttestation],
		"LightClientBootstrap":        zero[fulu.LightClientBootstrap],
		"LightClientFinalityUpdate":   zero[fulu.LightClientFinalityUpdate],
		"LightClientHeader":           zero[fulu.LightClientHeader],
		"LightClientOptimisticUpdate": zero[fulu.LightClientOptimisticUpdate],
		"LightClientUpdate":           zero[fulu.LightClientUpdate],
		"NewPayloadRequest":           zero[fulu.NewPayloadRequest],
		"SignedBeaconBlock":           zero[fulu.SignedBeaconBlock],
	})
	return containers
}

// gloasContainers has Heze's for those that are the same in both forks.
func gloasContainers() map[string]func() any {
	containers := maps.Clone(hezeContainers)
	maps.Copy(containers, map[string]func() any{
		"BeaconBlock":                    zero[gloas.BeaconBlock],
		"BeaconBlockBody":                zero[gloas.BeaconBlockBody],
		"BeaconState":                    zero[gloas.BeaconState],
		"Deposit":                        zero[gloas.Deposit],
		"DepositData":                    zero[gloas.DepositData],
		"Eth1Data":                       zero[gloas.Eth1Data],
		"ExecutionPayloadEnvelope":       zero[gloas.ExecutionPayloadEnvelope],
		"ExecutionRequests":              zero[gloas.ExecutionRequests],
		"NewPayloadRequest":              zero[gloas.NewPayloadRequest],
		"SignedBeaconBlock":              zero[gloas.SignedBeaconBlock],
		"SignedExecutionPayloadEnvelope": zero[gloas.SignedExecutionPayloadEnvelope],
	})
	return containers
}

// hezeContainers has Izar's for those that are the same in both forks.
var hezeContainers = map[string]func() any{
	"LightClientBootstrap":           zero[gloas.LightClientBootstrap],
	"LightClientFinalityUpdate":      zero[gloas.LightClientFinalityUpdate],
	"LightClientHeader":              zero[gloas.LightClientHeader],
	"LightClientOptimisticUpdate":    zero[gloas.LightClientOptimisticUpdate],
	"LightClientUpdate":              zero[gloas.LightClientUpdate],
	"AggregateAndProof":              zero[heze.AggregateAndProof],
	"Attestation":                    zero[heze.Attestation],
	"AttestationData":                zero[izar.AttestationData],
	"AttesterSlashing":               zero[heze.AttesterSlashing],
	"BeaconBlock":                    zero[heze.BeaconBlock],
	"BeaconBlockBody":                zero[heze.BeaconBlockBody],
	"BeaconBlockHeader":              zero[izar.BeaconBlockHeader],
	"BeaconState":                    zero[heze.BeaconState],
	"BLSToExecutionChange":           zero[heze.BLSToExecutionChange],
	"Builder":                        zero[heze.Builder],
	"BuilderDepositRequest":          zero[izar.BuilderDepositRequest],
	"BuilderExitRequest":             zero[izar.BuilderExitRequest],
	"BuilderPendingPayment":          zero[izar.BuilderPendingPayment],
	"BuilderPendingWithdrawal":       zero[izar.BuilderPendingWithdrawal],
	"BuilderPQRegistration":          zero[heze.BuilderPQRegistration],
	"BuilderPQRegistrationRequest":   zero[izar.BuilderPQRegistrationRequest],
	"Checkpoint":                     zero[izar.Checkpoint],
	"ConsolidationRequest":           zero[izar.ConsolidationRequest],
	"ContributionAndProof":           zero[heze.ContributionAndProof],
	"DataColumnsByRootIdentifier":    zero[izar.DataColumnsByRootIdentifier],
	"DataColumnSidecar":              zero[izar.DataColumnSidecar],
	"DepositMessage":                 zero[heze.DepositMessage],
	"DepositRequest":                 zero[izar.DepositRequest],
	"Eth1Block":                      zero[izar.Eth1Block],
	"ExecutionPayload":               zero[izar.ExecutionPayload],
	"ExecutionPayloadBid":            zero[izar.ExecutionPayloadBid],
	"ExecutionPayloadEnvelope":       zero[izar.ExecutionPayloadEnvelope],
	"ExecutionRequests":              zero[izar.ExecutionRequests],
	"Fork":                           zero[izar.Fork],
	"ForkData":                       zero[izar.ForkData],
	"HistoricalSummary":              zero[izar.HistoricalSummary],
	"IndexedAttestation":             zero[heze.IndexedAttestation],
	"IndexedPayloadAttestation":      zero[heze.IndexedPayloadAttestation],
	"MatrixEntry":                    zero[izar.MatrixEntry],
	"NewPayloadRequest":              zero[izar.NewPayloadRequest],
	"PartialDataColumnGroupID":       zero[izar.PartialDataColumnGroupID],
	"PartialDataColumnPartsMetadata": zero[izar.PartialDataColumnPartsMetadata],
	"PartialDataColumnSidecar":       zero[izar.PartialDataColumnSidecar],
	"PayloadAttestation":             zero[heze.PayloadAttestation],
	"PayloadAttestationData":         zero[izar.PayloadAttestationData],
	"PayloadAttestationMessage":      zero[heze.PayloadAttestationMessage],
	"PendingConsolidation":           zero[izar.PendingConsolidation],
	"PendingDeposit":                 zero[izar.PendingDeposit],
	"PendingPartialWithdrawal":       zero[izar.PendingPartialWithdrawal],
	"PowBlock":                       zero[izar.PowBlock],
	"ProposerPreferences":            zero[izar.ProposerPreferences],
	"ProposerSlashing":               zero[heze.ProposerSlashing],
	"SignedAggregateAndProof":        zero[heze.SignedAggregateAndProof],
	"SignedBeaconBlock":              zero[heze.SignedBeaconBlock],
	"SyncAggregatorSelectionData":    zero[hezerules.SyncAggregatorSelection],
	"SignedBeaconBlockHeader":        zero[heze.SignedBeaconBlockHeader],
	"SignedBLSToExecutionChange":     zero[heze.SignedBLSToExecutionChange],
	"SignedContributionAndProof":     zero[heze.SignedContributionAndProof],
	"SignedExecutionPayloadBid":      zero[heze.SignedExecutionPayloadBid],
	"SignedExecutionPayloadEnvelope": zero[heze.SignedExecutionPayloadEnvelope],
	"SignedProposerPreferences":      zero[heze.SignedProposerPreferences],
	"SignedVoluntaryExit":            zero[heze.SignedVoluntaryExit],
	"SigningData":                    zero[izar.SigningData],
	"SingleAttestation":              zero[heze.SingleAttestation],
	"SyncAggregate":                  zero[heze.SyncAggregate],
	"SyncCommittee":                  zero[heze.SyncCommittee],
	"SyncCommitteeContribution":      zero[heze.SyncCommitteeContribution],
	"SyncCommitteeMessage":           zero[heze.SyncCommitteeMessage],
	"Validator":                      zero[heze.Validator],
	"ValidatorPQRegistration":        zero[heze.ValidatorPQRegistration],
	"ValidatorPQRegistrationRequest": zero[izar.ValidatorPQRegistrationRequest],
	"VoluntaryExit":                  zero[heze.VoluntaryExit],
	"Withdrawal":                     zero[izar.Withdrawal],
	"WithdrawalRequest":              zero[izar.WithdrawalRequest],
}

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
