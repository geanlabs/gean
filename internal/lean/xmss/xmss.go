// Package xmss is lean Ethereum's signatures: XMSS as leanVM has it, and proofs that stand for many of
// them. The package rust does the work, and `make lean-xmss` builds it.
//
// The beacon chain's signatures come from a later leanVM, in core/crypto/xmss. Neither verifies the
// other's.
package xmss

// #cgo LDFLAGS: -L${SRCDIR}/lib -llean_xmss -lm -ldl -lpthread
//
// #include <stdbool.h>
// #include <stddef.h>
// #include <stdint.h>
//
// bool lean_setup(bool arena);
// void *lean_key_new(const uint8_t *seed, uint32_t first, uint32_t last);
// void *lean_key_decode(const uint8_t *data, size_t len);
// int64_t lean_key_encode(const void *key, uint8_t *out, size_t cap);
// void lean_key_free(void *key);
// void lean_key_info(const void *key, uint8_t *public, uint32_t *slots);
// bool lean_key_prepare(const void *key, uint32_t slot);
// bool lean_key_sign(const void *key, uint32_t slot, const uint8_t *message, uint8_t *signature);
// bool lean_verify(const uint8_t *public, uint32_t slot, const uint8_t *message, const uint8_t *signature);
// int64_t lean_prove(const uint8_t *request, size_t len, uint8_t *out, size_t cap);
// bool lean_verify_proof(const uint8_t *claims, size_t claims_len, const uint8_t *proof, size_t len);
import "C"

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"runtime"
	"unsafe"

	"golang.org/x/sys/cpu"

	"github.com/geanlabs/gean/internal/lean/types"
)

// MaxProofSize is the most that a container holds of a proof.
const MaxProofSize = 1 << 19

// maxKeySize is more than the encoding of a key for all 2^32 slots takes.
const maxKeySize = 4 << 20

// ErrSlot is a slot that no key can sign at: a signature has 32 bits for it.
var ErrSlot = errors.New("slot is too large for a signature")

// Setup prepares leanVM. It takes about a second, and must come before the first proof is made or
// verified. With arena, the prover keeps the memory it has used, which makes the next proof faster.
func Setup(arena bool) error {
	if err := checkCPU(); err != nil {
		return err
	}
	if !C.lean_setup(C.bool(arena)) {
		return errors.New("leanVM did not start")
	}
	return nil
}

// checkCPU returns an error if the processor lacks instructions that the library is built with. Calling it
// would kill the program.
func checkCPU() error {
	x86, arm := &cpu.X86, &cpu.ARM64
	switch {
	case runtime.GOARCH == "amd64" && (!x86.HasAVX2 || !x86.HasBMI1 || !x86.HasBMI2 || !x86.HasFMA || !x86.HasPCLMULQDQ):
		return errors.New("lean's signatures need a processor with AVX2, BMI2, FMA and PCLMULQDQ, as Intel's have since 2013")
	case runtime.GOARCH == "arm64" && (!arm.HasAES || !arm.HasPMULL):
		return errors.New("lean's signatures need a processor with the AES and PMULL instructions")
	}
	return nil
}

// Key is a secret key, which signs once at each of its slots. Signing two messages at one slot gives the
// key away; signing one twice gives the same signature and is safe. A Key is safe for concurrent use.
type Key struct {
	handle      unsafe.Pointer
	public      types.Pubkey
	first, last types.Slot
}

// NewKey makes the key for slots first to last that comes from seed, which is all there is secret in it.
func NewKey(seed [32]byte, first, last uint32) (*Key, error) {
	if err := checkCPU(); err != nil {
		return nil, err
	}
	return newKey(C.lean_key_new(ptr(seed[:]), C.uint32_t(first), C.uint32_t(last)))
}

// DecodeKey reads a key from a key file, which Encode writes.
func DecodeKey(data []byte) (*Key, error) {
	if len(data) == 0 {
		return nil, errors.New("key file is empty")
	}
	if err := checkCPU(); err != nil {
		return nil, err
	}
	return newKey(C.lean_key_decode(ptr(data), C.size_t(len(data))))
}

func newKey(handle unsafe.Pointer) (*Key, error) {
	if handle == nil {
		return nil, errors.New("not a key of this leanVM")
	}
	k := &Key{handle: handle}
	var slots [2]C.uint32_t
	C.lean_key_info(handle, ptr(k.public[:]), &slots[0])
	k.first, k.last = types.Slot(slots[0]), types.Slot(slots[1])
	runtime.AddCleanup(k, func(handle unsafe.Pointer) { C.lean_key_free(handle) }, handle)
	return k, nil
}

func (k *Key) Encode() ([]byte, error) {
	defer runtime.KeepAlive(k)
	return reply(maxKeySize, func(out *C.uint8_t, size C.size_t) C.int64_t { return C.lean_key_encode(k.handle, out, size) })
}

func (k *Key) Public() types.Pubkey { return k.public }

// Slots returns the first and the last slot that k can sign at.
func (k *Key) Slots() (first, last types.Slot) { return k.first, k.last }

// Prepare makes signing at slot faster, by doing the slow part of it now. A key remembers one slot and
// those near it.
func (k *Key) Prepare(slot types.Slot) error {
	defer runtime.KeepAlive(k)
	if slot < k.first || slot > k.last || !C.lean_key_prepare(k.handle, C.uint32_t(slot)) {
		return k.outside(slot)
	}
	return nil
}

func (k *Key) Sign(slot types.Slot, message types.Root) (signature types.Signature, err error) {
	defer runtime.KeepAlive(k)
	if slot < k.first || slot > k.last ||
		!C.lean_key_sign(k.handle, C.uint32_t(slot), ptr(message[:]), ptr(signature[:])) {
		return signature, k.outside(slot)
	}
	return signature, nil
}

func (k *Key) outside(slot types.Slot) error {
	return fmt.Errorf("key cannot sign at slot %d: it has slots %d to %d", slot, k.first, k.last)
}

// Signature is one validator's signature, with what it signs.
type Signature struct {
	Slot      types.Slot
	Message   types.Root
	Signature types.Signature
	Key       types.Pubkey
}

func (s *Signature) Verify() bool {
	return s.Slot <= math.MaxUint32 &&
		bool(C.lean_verify(ptr(s.Key[:]), C.uint32_t(s.Slot), ptr(s.Message[:]), ptr(s.Signature[:])))
}

// Claim is that every one of Keys signed Message at Slot.
type Claim struct {
	Slot    types.Slot
	Message types.Root
	Keys    []types.Pubkey
}

// Proof proves its claims. The bytes do not say what they prove, so with other claims they do not verify.
type Proof struct {
	Claims []Claim
	Data   []byte
}

func (p *Proof) Verify() error {
	claims, err := appendClaims(nil, p.Claims)
	if err != nil {
		return err
	}
	if len(p.Claims) == 0 || len(p.Data) == 0 || !C.lean_verify_proof(ptr(claims), C.size_t(len(claims)), ptr(p.Data), C.size_t(len(p.Data))) {
		return errors.New("proof does not verify")
	}
	return nil
}

// Prove makes one proof of all that signatures and proofs show, or of what only claims of it, if that is
// not empty. The signatures must be valid. It makes one proof at a time, and takes most of the machine
// for a second or more.
func Prove(signatures []Signature, proofs []Proof, only []Claim) ([]byte, error) {
	request := appendNumber(nil, len(signatures))
	for i := range signatures {
		s := &signatures[i]
		if s.Slot > math.MaxUint32 {
			return nil, fmt.Errorf("%w: %d", ErrSlot, s.Slot)
		}
		request = binary.LittleEndian.AppendUint32(request, uint32(s.Slot))
		request = append(request, s.Message[:]...)
		request = append(request, s.Signature[:]...)
		request = append(request, s.Key[:]...)
	}
	request = appendNumber(request, len(proofs))
	for i := range proofs {
		var err error
		if request, err = appendClaims(request, proofs[i].Claims); err != nil {
			return nil, err
		}
		request = appendNumber(request, len(proofs[i].Data))
		request = append(request, proofs[i].Data...)
	}
	request, err := appendClaims(request, only)
	if err != nil {
		return nil, err
	}
	proof, err := reply(MaxProofSize, func(out *C.uint8_t, size C.size_t) C.int64_t {
		return C.lean_prove(ptr(request), C.size_t(len(request)), out, size)
	})
	if err != nil {
		return nil, fmt.Errorf("prove: %w", err)
	}
	return proof, nil
}

func appendClaims(b []byte, claims []Claim) ([]byte, error) {
	b = appendNumber(b, len(claims))
	for i := range claims {
		c := &claims[i]
		if c.Slot > math.MaxUint32 {
			return nil, fmt.Errorf("%w: %d", ErrSlot, c.Slot)
		}
		b = binary.LittleEndian.AppendUint32(b, uint32(c.Slot))
		b = append(b, c.Message[:]...)
		b = appendNumber(b, len(c.Keys))
		for _, key := range c.Keys {
			b = append(b, key[:]...)
		}
	}
	return b, nil
}

func appendNumber(b []byte, n int) []byte {
	return binary.LittleEndian.AppendUint32(b, uint32(n)) //nolint:gosec // no list here is that long
}

// reply calls f with room for size bytes. f returns how many it wrote, negated if they are an error's text.
func reply(size int, f func(out *C.uint8_t, size C.size_t) C.int64_t) ([]byte, error) {
	out := make([]byte, size)
	n := f(ptr(out), C.size_t(size))
	if n < 0 {
		return nil, errors.New(string(out[:-n]))
	}
	return append([]byte(nil), out[:n]...), nil
}

// ptr is a pointer to the first byte of b, which must not be empty.
func ptr(b []byte) *C.uint8_t { return (*C.uint8_t)(unsafe.Pointer(&b[0])) }
