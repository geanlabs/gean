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
- **A leaf signs once.** Two messages signed at one leaf let anyone forge signatures at it. The leaf
  is recorded on disk as used before it signs.
- **Keys are slow to derive.** Deriving one hashes every leaf of its range, all 2^32 for a full key,
  so tests derive keys over a few leaves.
