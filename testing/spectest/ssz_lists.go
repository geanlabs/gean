//go:build spectests

package spectest

import (
	"bytes"
	"errors"
	"io/fs"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// field is where gean has a list that the spec has a name for.
type field struct {
	container any
	name      string
}

// lists has the fields by fork. Fulu has no cases of them.
var lists = map[string]map[string]field{
	"gloas": listsOf(gloas.BeaconBlockBody{}, heze.Attestation{}, heze.IndexedAttestation{}, gloas.ExecutionRequests{}),
	"heze":  listsOf(heze.BeaconBlockBody{}, heze.Attestation{}, heze.IndexedAttestation{}, izar.ExecutionRequests{}),
	"izar":  listsOf(izar.BeaconBlockBody{}, izar.Attestation{}, izar.IndexedAttestation{}, izar.ExecutionRequests{}),
}

func listsOf(body, attestation, indexed, requests any) map[string]field {
	return map[string]field{
		"AggregationBits":                 {attestation, "AggregationBits"},
		"Attestations":                    {body, "Attestations"},
		"AttesterSlashings":               {body, "AttesterSlashings"},
		"AttestingIndices":                {indexed, "AttestingIndices"},
		"AttestingSetIndices":             {izar.AttestingSet{}, "Core"},
		"BLSToExecutionChanges":           {body, "BLSToExecutionChanges"},
		"BlobKZGCommitments":              {izar.ExecutionPayloadBid{}, "BlobKZGCommitments"},
		"BuilderDepositRequests":          {requests, "BuilderDeposits"},
		"BuilderExitRequests":             {requests, "BuilderExits"},
		"BuilderPQRegistrationRequests":   {requests, "BuilderPQRegistrations"},
		"CellsBitList":                    {izar.PartialDataColumnSidecar{}, "CellsPresentBitmap"},
		"ConsolidationRequests":           {requests, "Consolidations"},
		"Deposits":                        {body, "Deposits"},
		"DataColumn":                      {izar.DataColumnSidecar{}, "Column"},
		"KZGProofs":                       {izar.DataColumnSidecar{}, "KZGProofs"},
		"PayloadAttestations":             {body, "PayloadAttestations"},
		"ProposerSlashings":               {body, "ProposerSlashings"},
		"Transactions":                    {izar.ExecutionPayload{}, "Transactions"},
		"ValidatorPQRegistrationRequests": {requests, "ValidatorPQRegistrations"},
		"VoluntaryExits":                  {body, "VoluntaryExits"},
		"WithdrawalRequests":              {requests, "Withdrawals"},
		"Withdrawals":                     {izar.ExecutionPayload{}, "Withdrawals"},
	}
}

// sszList checks one list against a case as sszStatic does a container. The list is alone in a container, which has its
// root, and its encoding after the offset of that.
func sszList(t *testing.T, c Case, of field) {
	f, ok := reflect.TypeOf(of.container).FieldByName(of.name)
	if !ok {
		t.Fatalf("%T has no %s", of.container, of.name)
	}
	var tag reflect.StructTag
	for _, key := range []string{"ssz-type", "ssz-size", "dynssz-size", "ssz-max", "dynssz-max"} {
		if value, ok := f.Tag.Lookup(key); ok {
			tag += reflect.StructTag(key + `:"` + value + `" `)
		}
	}
	container := reflect.New(reflect.StructOf([]reflect.StructField{{Name: f.Name, Type: f.Type, Tag: tag}})).Interface()
	ds, err := types.Encoder(c.Preset)
	if err != nil {
		t.Fatal(err)
	}
	encoded := append([]byte{4, 0, 0, 0}, readSnappy(t, filepath.Join(c.Dir, "serialized.ssz_snappy"))...)
	err = ds.UnmarshalSSZ(container, encoded)
	// What the encoder does not know of a limit, the list's own container does.
	whole := reflect.New(reflect.TypeOf(of.container))
	whole.Elem().FieldByName(of.name).Set(reflect.ValueOf(container).Elem().Field(0))
	if limited, ok := whole.Interface().(interface{ CheckLimits() error }); ok && err == nil {
		err = limited.CheckLimits()
	}
	want, rootErr := readRoot(filepath.Join(c.Dir, "roots.yaml"))
	if errors.Is(rootErr, fs.ErrNotExist) {
		if err == nil {
			t.Fatal("decoded a list over its limit, want an error")
		}
		return
	}
	if err := errors.Join(err, rootErr); err != nil {
		t.Fatal(err)
	}
	got, err := ds.HashTreeRoot(container)
	if err != nil || got != want {
		t.Errorf("root %x, %v, want %x", got, err, want)
	}
	if again, err := ds.MarshalSSZ(container); err != nil || !bytes.Equal(again, encoded) {
		t.Errorf("encodes to %.200x, %v, want %.200x", again, err, encoded)
	}
}
