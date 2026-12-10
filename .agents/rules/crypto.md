---
paths:
  - "internal/core/crypto/**"
  - "internal/crypto/**"
---

# XMSS, attestation proofs and the leanVM bindings

- **One version, the devnet's.** Crypto goes through `leanvm.org/go`, pinned to the leanVM version
  the devnet runs. A bump can change the scheme and invalidate every key, so it is made by hand,
  and only then is the scheme vector recorded again:
  `go test ./internal/core/crypto/xmss -run 'TestXMSS/known_answer' -update`. A bump also checks
  the panic text `stark.LeanVM` matches, as the bindings return a panic as a plain error.
- **Native objects are closed.** Every `SecretKey` and leanVM `Aggregate` is closed once nothing
  uses it.
- **The leaf is checked.** leanVM accepts a signature at whichever leaf it carries; `xmss.Verify`
  compares it with the expected leaf first, as the spec verifies at that leaf. A leanVM proof
  binds only public keys and messages, so `stark.LeanVM` checks leaves when proving, and verifying
  cannot.
- **Invalid or unavailable.** A proof that fails to verify wraps `stark.ErrInvalidProof`, and its
  sender is at fault. A backend that cannot decide, such as leanVM after a panic, wraps
  `stark.ErrUnavailable`, and no one is.
- **Proving is slow and exclusive.** `stark.LeanVM` runs one prove or merge at a time, on all its
  threads, and each takes up to seconds, so it never runs on the node's loop.
- **Keys are slow to derive.** Deriving a key and making its first signature each take seconds,
  so tests share keys rather than deriving one per case, and derive them in parallel.
