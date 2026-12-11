---
paths:
  - "internal/types/**"
---

# SSZ types

- **Match the spec.** Field order, field types and list and vector limits are the spec container's,
  in its order. A reordered field changes every root.
- **Bottom layer.** `types` imports from gean only core, `types` and `crypto`; `make lint`
  enforces this.
- **Bounded decoding.** A length read from the wire is checked against the list's maximum before
  anything is allocated. A progressive list has no maximum, so the networking rules bound it, as
  the spec's `verify_block_body_operation_limits` does for a block's operations.
- **Generated code.** `make presets` copies the pinned presets and `make generate` writes the
  `*_ssz.go` files from the containers; CI runs both and fails if they leave a change. A size
  the spec takes from a preset carries a `dynssz-*` tag naming it, so it resolves through the
  preset's encoder.
