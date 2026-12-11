---
paths:
  - "**/*_test.go"
  - "testing/**"
---

# Testing

- **Standard library only.** Tests use `testing` and `t.Fatalf`/`t.Errorf`; no assertion libraries.
- **Fewer, broader tests.** Cases that differ only in inputs share one table-driven test with
  `t.Run`. Before adding a test, extend an existing one if it covers the same code.
- **Regression tests** fail without the fix.
- **No timing guesses.** Wait on a condition with a deadline (a polling helper, a channel, a fake
  clock), never a fixed sleep that assumes work has finished. Tests pass with `-count=1`
  repeatedly and under `-race`, as CI runs them.
- **The `spectests` build tag** selects the consensus-specs reference tests (`make spectest`). A
  case runs once `testing/spectest`'s registry maps its runner or handler to code, and skips with
  its reason until then. `make spec-pq` downloads the reference tests into `spectests/`, and
  `make devnet-pq` downloads pq-devnet-3's genesis state into `devnets/`. Without them, or with
  ones from an earlier pin, the run skips, and `GEAN_REQUIRE_SPEC_TESTS=1` (as CI sets) makes that
  a failure.
- **What to run:** the `prep-commit` skill's table maps changed packages to make targets.
