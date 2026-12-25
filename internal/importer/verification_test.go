package importer_test

import (
	"errors"
	"sync/atomic"
	"testing"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
)

// The signatures of the attestations are told apart from the block's others.
func TestVerification(t *testing.T) {
	blocks := testchain.New(t)
	first := blocks.Extend(blocks.Genesis, 1)[0]
	signed := *blocks.Build(first, 2, testchain.Options{Empty: true}).Signed
	signed.Signature[0] = 1
	votes := 0
	for i := range signed.Message.Body.Attestations {
		votes += len(signed.Message.Body.Attestations[i].Signature)
	}
	if votes == 0 {
		t.Fatal("no votes")
	}
	for name, bad := range map[string]bool{"good": false, "bad vote": true} {
		var checked atomic.Int64
		i, err := importer.New(blocks.Config, store.New(blocks.Config, storage.NewInMemoryBackend()),
			&versioned.Block{Izar: blocks.Genesis.Signed}, &versioned.State{Izar: blocks.Genesis.State}, testchain.AnySignature)
		if err == nil {
			err = i.OnTick(blocks.Genesis.State.GenesisTime*1000 + 3*blocks.Config.SlotDurationMs)
		}
		if err == nil {
			err = i.OnBlock(&versioned.Block{Izar: first.Signed})
		}
		if err != nil {
			t.Fatal(err)
		}
		i.SetVerifier(func(_ xmss.PublicKey, _ xmss.Message, signature xmss.Signature) error {
			if signature[0] == 1 {
				return nil // It is the proposer's.
			}
			if checked.Add(1); bad {
				return errors.New("bad signature")
			}
			return nil
		})
		for _, again := range []bool{false, true} {
			before := checked.Load()
			pending, err := i.CheckBlock(&versioned.Block{Izar: &signed})
			if err != nil {
				t.Fatal(err)
			}
			err = pending.Transition()
			v, fresh := pending.Verification, checked.Load()-before
			if (err != nil) != bad || (v.Err != nil) != bad || v.Started.IsZero() || v.Finished.Before(v.Started) || int64(v.Fresh) != fresh ||
				!bad && v.Fresh+v.Known != votes || (v.Known > 0) != (again && !bad) {
				t.Errorf("%s, again %t: %v, %+v after %d of %d votes", name, again, err, v, fresh, votes)
			}
		}
	}
}
