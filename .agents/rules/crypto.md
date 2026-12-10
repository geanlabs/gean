---
paths:
  - "internal/core/crypto/**"
  - "internal/crypto/**"
---

# XMSS and the leanVM bindings

- **One version, the devnet's.** Crypto goes through `leanvm.org/go`, pinned to the leanVM version
  the devnet runs. A bump can change the scheme and invalidate every key, so it is made by hand,
  and only then is the scheme vector recorded again:
  `go test ./internal/core/crypto/xmss -run 'TestXMSS/known_answer' -update`.
- **Native objects are closed.** Every `SecretKey` is closed once nothing uses it.
- **The leaf is checked.** leanVM accepts a signature at whichever leaf it carries; `xmss.Verify`
  compares it with the expected leaf first, as the spec verifies at that leaf.
- **Keys are slow to derive.** Deriving a key takes seconds, so tests share keys rather than
  deriving one per case.
