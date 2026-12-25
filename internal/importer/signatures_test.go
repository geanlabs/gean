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
		v := newVerifier(verify)
		if fresh, known, err := s.verify(v); errors.Is(err, errSignature) != (bad < count) || fresh+known > count || bad == count && fresh+known != count {
			t.Errorf("bad signature: %s: err = %v after %d and %d", name, err, fresh, known)
		}
	}
	if _, _, err := (signatures{}).verify(newVerifier(verify)); err != nil {
		t.Errorf("no signatures: %v", err)
	}
}

// Only a good signature is remembered, and only as it was.
func TestVerifierRemembers(t *testing.T) {
	calls := 0
	v := newVerifier(func(_ xmss.PublicKey, message xmss.Message, _ xmss.Signature) error {
		if calls++; message[0] == 1 {
			return errSignature
		}
		return nil
	})
	good := signature{message: xmss.Message{2}}
	otherKey, otherSignature, bad := good, good, signature{message: xmss.Message{1}}
	otherKey.key[39], otherSignature.signature[len(good.signature)-1] = 1, 1
	for _, tt := range []struct {
		name      string
		signature signature
		known     bool
		err       error
	}{
		{"new", good, false, nil}, {"again", good, true, nil}, {"another key", otherKey, false, nil},
		{"another signature", otherSignature, false, nil}, {"bad", bad, false, errSignature}, {"bad again", bad, false, errSignature},
	} {
		before := calls
		known, err := v.check(&tt.signature)
		if known != tt.known || !errors.Is(err, tt.err) || (calls == before) != tt.known {
			t.Errorf("%s: known %t, %v, after %d calls", tt.name, known, err, calls-before)
		}
	}
	// Two times as many as it remembers of the recent ones push it out.
	for n := range 2 * remembered {
		if _, err := v.check(&signature{message: xmss.Message{3, byte(n), byte(n >> 8), byte(n >> 16)}}); err != nil {
			t.Fatal(err)
		}
	}
	if known, _ := v.check(&good); known || len(v.recent)+len(v.older) > 2*remembered {
		t.Errorf("known %t among %d", known, len(v.recent)+len(v.older))
	}
}
