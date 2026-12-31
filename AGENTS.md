# AGENTS.md

Guidance for AI coding agents working in gean. `CLAUDE.md` is a symlink to this file.

## Project

gean is an Ethereum consensus client in Go, becoming a client for the post-quantum beacon chain
(the Izar fork: XMSS signatures and an attesting set of a core and an orbit). It follows the chain, also of
public networks, and runs validators on test networks only.

```
cmd/gean/              CLI: subcommands and flags
internal/core/         chain-agnostic: clock, crypto/xmss (leanVM bindings), crypto/bls, httpapi, lifecycle,
                       logger, p2p, pending, storage, version
internal/crypto/       vrf, keys, kzg
internal/types/        config, presets, the fork table, containers and their JSON: a package for each fork, and
                       versioned for a container of any of them
internal/state/        the beacon state
internal/transition/   slot, epoch and block processing: a package for each fork, what they share, and rules,
                       which runs those of the fork that a state is of
internal/forkchoice/   fork choice
internal/store/        the chain's tables on core/storage
internal/execution/    the Engine API client
internal/da/           data availability: PeerDAS columns and sampling
internal/importer/     block, envelope and column import
internal/p2p/          topics, protocols and message handling
internal/chain/        the goroutine that owns the chain, and what it answers peers
internal/lightclient/  what light clients follow the chain with
internal/pool/         operations from gossip, kept for the blocks this node builds
internal/syncer/       range and by-root sync
internal/network/      the files of a network, with those of the public ones built in
internal/checkpoint/   the block that an empty store starts from
internal/api/          the Beacon API
internal/signer/       signs with validators' keys, and keeps the history of what they signed
internal/telemetry/    measurements for an OpenTelemetry collector, in the events that clients share
internal/validator/    the validator client, which talks to a node by the Beacon API only
internal/node/         wires the node together; only cmd/gean imports it
internal/lean/         lean Ethereum, a chain of its own that shares only core with the rest: types, transition,
                       forkchoice, chain (head, votes and blocks), store (chain on disk), importer (what peers
                       send, in order), p2p, syncer, duties (votes, blocks and proofs of votes, when they are
                       due), checkpoint, api, node (wires it together), xmss (its own leanVM, in Rust),
                       genesis, keys, keygen, and leantest (networks for tests)
testing/spectest/      consensus-spec reference tests
testing/spectest/lean/ leanSpec reference tests
testing/commithook/    tests the hook that wants a change prepared before a commit
testing/speclinks/     checks the links into the consensus specs
testing/testchain/     makes valid chains for tests
testing/testcollector/ takes telemetry for tests
testing/testkeys/      writes validator keys for tests
testing/sim/           multi-node tests in one process on core/p2p/memnet
testing/leannet/       lean networks of gean and another client in Docker; CI runs them on changes to lean
testing/kurtosis/      a network with other clients in Docker; CI runs it every night
testing/replay/        imports the blocks of real networks from era files; CI does it every night
testing/hoodi/         follows a public network without a real execution client; CI does it every night
testing/rulesfuzz/     fuzzes the chain rules
```

A package appears with its first code. Where a package's rules differ by fork, each fork is a
subpackage (`transition/izar`) and the parent package holds what forks share; the fork table in
`types` picks the fork for an epoch.

## Commands

```bash
make build            # bin/gean, and first lean's signature library, which needs Rust
make test             # unit tests
make lint             # go vet and golangci-lint
make fmt              # gofmt
make loc              # lines of code per package; BASE=origin/main compares
make spec-tests       # download the reference tests for the pin
make spectest         # run them
make spec-links       # check the links into the consensus specs
go test ./internal/forkchoice/ -run TestName -count=1   # one test
```

## Rules

- **Correctness first, then the reviewer's time.** Keep diffs minimal and focused: no drive-by
  renames, reformatting or comment rewrites in code you aren't changing.
- **Reduce rather than add.** When several changes would work, prefer the one that removes code,
  then one that adds code without touching existing code, and only then one that rewrites it.
  Deleted code can't break. If a change leaves code unused, delete that too.
- **The spec is the reference.** A divergence from the pinned consensus spec (`pins.env`) is a
  bug, even if nothing crashes, unless `docs/spec_deviations.md` lists it with its reason. When a
  spec test fails, check the fixtures and the spec before changing the client.
- **`internal/core` holds no chain-specific logic** and imports nothing from gean outside core.
  Above it, `types` and `crypto` import only core and each other, and `state`, `transition` and
  `forkchoice` add only each other. `.golangci.yml` enforces the imports; `make lint` fails on a
  violation.
- **Only `cmd/gean` starts `internal/node` and `internal/lean/node`.** Nothing else under
  `internal/` imports them; tests under `testing/` may.
- **No backward compatibility.** gean is devnet-only: remove old flags, formats and code paths
  instead of keeping aliases, default subcommands or fallbacks.
- **Every bug fix comes with a regression test**, written like the tests around it.
- **Comments explain why**, not what. No references to plans, phases or the current session in code,
  comments, commit messages or config.

## Area rules

Rules for each area live in `.agents/rules/`; read the ones a task touches.
`.claude/rules/<name>.md` is a relative symlink to each, never a copy, loaded by its `paths:`
frontmatter.

- [`consensus`](.agents/rules/consensus.md): state, transition, fork choice, import, store.
- [`ssz-types`](.agents/rules/ssz-types.md): `types`: containers that match the spec.
- [`concurrency`](.agents/rules/concurrency.md): the node's dispatch loop, workers, goroutines.
- [`p2p`](.agents/rules/p2p.md): networking, the API and hostile peer input.
- [`crypto`](.agents/rules/crypto.md): XMSS and the leanVM bindings.
- [`storage`](.agents/rules/storage.md): Pebble and the chain store.
- [`testing`](.agents/rules/testing.md): test style and the spectests build tag.
- [`ci-workflows`](.agents/rules/ci-workflows.md): `.github` workflows.

## Commits and pull requests

- Before every commit, run the [`prep-commit`](.agents/skills/prep-commit/SKILL.md) skill instead of
  the built-in `/simplify` (skip it when only Markdown changed).
- Commit and PR titles are `<type>: <subject>` with a lowercase subject: `feat`, `fix`, `perf`,
  `refactor`, `test`, `docs`, `build`, `deps` or `chore`; the `titles` workflow checks them. The
  body says what changed and why.
- Commits must be signed.
- When reviewing, comment; never block a PR with "request changes".

## Skills

Skills live in `.agents/skills/<name>/SKILL.md`. `.claude/skills/<name>` is a relative symlink to
each one (`../../.agents/skills/<name>`), never a copy.

- [`prep-commit`](.agents/skills/prep-commit/SKILL.md): before a commit, report cleanups (reuse,
  over-engineering, unused code, test bloat, AI slop, Go idioms), apply the ones approved, then
  format, lint, build and test the change.
- [`review`](.agents/skills/review/SKILL.md): a deep review of a change or pull request.
- [`spec-review`](.agents/skills/spec-review/SKILL.md): check a consensus change against the pinned
  consensus-specs, marker by marker.
- [`devnet-spec-diff`](.agents/skills/devnet-spec-diff/SKILL.md): find a PQ devnet's spec pin,
  compare it with `pins.env`, and report what changed and which gean code it touches.
- [`verify-report`](.agents/skills/verify-report/SKILL.md): re-check an earlier answer or review,
  claim by claim, and correct it.
- [`split-into-commits`](.agents/skills/split-into-commits/SKILL.md): split a large uncommitted
  change into small, independently passing units, staged one at a time.
