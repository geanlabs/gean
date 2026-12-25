package importer

import (
	"errors"
	"testing"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
)

func TestSignatures(t *testing.T) {
	verify := func(_ xmss.PublicKey, message xmss.Message, _ xmss.Signature) error {
		if message[0] == 1 {
			return errSignature
		}
		return nil
	}
	const count = 300
	for name, bad := range map[string]int{"first": 0, "middle": count / 2, "last": count - 1, "none": count} {
		var s signatures
		for n := range count {
			var message xmss.Message
			if n == bad {
				message[0] = 1
			}
			if err := s.add(xmss.PublicKey{}, message, xmss.Signature{}); err != nil {
				t.Fatal(err)
			}
		}
		if begun, err := s.verify(verify); errors.Is(err, errSignature) != (bad < count) || begun <= bad && bad < count || begun > count {
			t.Errorf("bad signature: %s: err = %v after %d", name, err, begun)
		}
	}
	if _, err := (signatures{}).verify(verify); err != nil {
		t.Errorf("no signatures: %v", err)
	}
}
