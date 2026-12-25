//go:build spectests

package spectest

import (
	"path/filepath"
	"testing"

	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types/heze"
)

// upgrade makes the first state of Izar of a case's last one of Heze.
func upgrade(t *testing.T, c Case) {
	config := caseConfig(t, c)
	var pre heze.BeaconState
	if err := config.SSZ().UnmarshalSSZ(&pre, readSnappy(t, filepath.Join(c.Dir, "pre.ssz_snappy"))); err != nil {
		t.Fatal(err)
	}
	post, err := transition.UpgradeToIzar(config, &pre)
	if err != nil {
		t.Fatal(err)
	}
	checkState(t, config, post, readSnappy(t, filepath.Join(c.Dir, "post.ssz_snappy")))
}
