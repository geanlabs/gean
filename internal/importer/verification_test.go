package importer_test

import (
	"errors"
	"sync/atomic"
	"testing"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/store"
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
	errBad := errors.New("bad signature")
	for name, tt := range map[string]struct {
		// verify is told whether it is the proposer's signature, and how many it was given of the kind.
		verify  func(proposer bool, count int64) error
		reached bool
	}{
		"good":                       {func(bool, int64) error { return nil }, true},
		"bad vote":                   {func(proposer bool, _ int64) error { return badUnless(proposer, errBad) }, true},
		"proposer bad the last time": {func(proposer bool, count int64) error { return badUnless(!proposer || count < 2, errBad) }, false},
	} {
		var counts [2]atomic.Int64
		verify := func(_ xmss.PublicKey, _ xmss.Message, signature xmss.Signature) error {
			proposer := signature[0] == 1
			kind := 0
			if proposer {
				kind = 1
			}
			return tt.verify(proposer, counts[kind].Add(1))
		}
		i, err := importer.New(blocks.Config, store.New(blocks.Config, storage.NewInMemoryBackend()), blocks.Genesis.Signed, blocks.Genesis.State, testchain.AnySignature)
		if err == nil {
			err = i.OnTick(blocks.Genesis.State.GenesisTime*1000 + 3*blocks.Config.SlotDurationMs)
		}
		if err == nil {
			err = i.OnBlock(first.Signed)
		}
		if err != nil {
			t.Fatal(err)
		}
		i.SetVerifier(verify)
		pending, err := i.CheckBlock(&signed)
		if err != nil {
			t.Fatal(err)
		}
		err = pending.Transition()
		v := pending.Verification
		if (err == nil) != (name == "good") || v.Started.IsZero() == tt.reached || v.Finished.Before(v.Started) ||
			int64(v.Begun) != counts[0].Load() || name == "good" && v.Begun != votes {
			t.Errorf("%s: %v, %+v after %d of %d votes", name, err, v, counts[0].Load(), votes)
		}
	}
}

func badUnless(good bool, err error) error {
	if good {
		return nil
	}
	return err
}
