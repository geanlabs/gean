//go:build spectests

package spectest

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/geanlabs/gean/internal/core/crypto/bls"
)

// blsAggregatePubkeys adds up a case's keys. A case without an output has a key that is not valid, or none.
func blsAggregatePubkeys(t *testing.T, c Case) {
	var data struct {
		Input  []string
		Output *string
	}
	readBLS(t, c, &data)
	var got [48]byte
	keys, err := blsKeys(t, data.Input)
	if err == nil {
		got, err = bls.AggregatePublicKeys(keys)
	}
	if (err == nil) != (data.Output != nil) {
		t.Fatalf("error %v, but the output is %v", err, data.Output)
	}
	if err == nil && got != [48]byte(fromHex(t, *data.Output)) {
		t.Fatalf("aggregate %x, want %s", got, *data.Output)
	}
}

func blsFastAggregateVerify(t *testing.T, c Case) {
	var data struct {
		Input struct {
			Pubkeys            []string
			Message, Signature string
		}
		Output bool
	}
	readBLS(t, c, &data)
	keys, err := blsKeys(t, data.Input.Pubkeys)
	if err == nil {
		err = bls.VerifySyncAggregate(keys, [32]byte(fromHex(t, data.Input.Message)), [96]byte(fromHex(t, data.Input.Signature)))
	}
	if (err == nil) != data.Output {
		t.Fatalf("error %v, but the output is %v", err, data.Output)
	}
}

func readBLS(t *testing.T, c Case, data any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(c.Dir, "data.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(raw, data); err != nil {
		t.Fatal(err)
	}
}

func blsKeys(t *testing.T, compressed []string) ([]*bls.PublicKey, error) {
	t.Helper()
	var keys []*bls.PublicKey
	for _, s := range compressed {
		key, err := bls.ParsePublicKey([48]byte(fromHex(t, s)))
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, nil
}

func fromHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(strings.TrimPrefix(s, "0x"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}
