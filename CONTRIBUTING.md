# Contributing to gean

This is for people who know Go. You don't have to know Ethereum's consensus layer yet: start with the
[code tour](docs/architecture.md), which explains the words as they come up. What there is to do is in the
[issues](https://github.com/geanlabs/gean/issues), and why, in the [roadmap](docs/roadmap.md).

## Set up

You need Linux, Go 1.26, a C compiler, [Rust](https://rustup.rs) and
[golangci-lint](https://golangci-lint.run/docs/welcome/install/), in the version that
[`ci.yml`](.github/workflows/ci.yml) names. On x86-64 the processor needs AVX2.

```sh
git clone https://github.com/geanlabs/gean.git
cd gean
make build
make test
make lint
```

If these pass, you are ready. `make help` lists the other commands. The first build takes longer than later ones, as
it compiles a signature library in Rust.

## Make a change

1. Pick an issue, and comment on it that you are on it. The ones labeled
   [`good first issue`](https://github.com/geanlabs/gean/labels/good%20first%20issue) need the least background.
2. Branch from `main`.
3. Read [AGENTS.md](AGENTS.md), and the file in [`.agents/rules/`](.agents/rules/) for the code you touch. They are
   written for AI agents and people alike, and are short.
4. Make the smallest change that does it. A bug fix comes with a test that fails without it.
5. Run `make fmt`, `make lint` and the tests of the packages you changed: `go test ./internal/forkchoice/`.
6. Sign your commits. GitHub explains
   [how](https://docs.github.com/en/authentication/managing-commit-signature-verification).
7. Open a pull request against `main`. Its title is `<type>: <subject>`, such as `fix: refuse a bid from the
   past`. AGENTS.md lists the types. Say what changed and why.

It can be merged once CI is green and every conversation on it is resolved. Never merge on red: if a check looks
unrelated, find out why before you run it again.

## What CI checks

On every pull request:

| Workflow | What it does |
|---|---|
| `ci` | Lint, unit tests, the official tests of the consensus specs, a real Geth, a lean network in one process, and the image |
| `titles` | The titles of commits and pull requests |
| `audit`, `actionlint`, `zizmor` | Dependencies and workflows, when these change, and the first and last every Monday |

Every night, on `main`:

| Workflow | What it does | If it fails |
|---|---|---|
| `kurtosis` | Runs networks of gean and other clients until they finalize | See the known problems in the [roadmap](docs/roadmap.md#known-problems) |
| `leannet` | The same for lean Ethereum | |
| `history` | Imports real blocks of mainnet and Hoodi, within limits of time and memory | A limit that is just passed means that something got slower |
| `hoodi` | Follows Hoodi, a public test network | Hoodi itself may have had trouble: look at a block explorer first |
| `nightly` | Fuzzes every fuzz target for a while | It keeps the input that failed: add it to the target's `testdata` with the fix |

All but `nightly` also run on a pull request that changes their own files, and `leannet` on any change to `internal/lean`.

Someone should look at these each morning. They find what the tests on pull requests cannot.

## The official tests

The consensus specs come with thousands of tests that every client has to pass. `make spec-tests` downloads those of
the versions in [`pins.env`](pins.env), and `make spectest` runs them. They take several gigabytes of disk space and
much memory, so on a small laptop, leave them to CI.

When one fails, look at the spec and at the test before you change gean.

## Follow a new version of the spec

1. Read what changed between the two versions, in the specs of every fork that gean runs, and the changes to the tests.
2. Set the version, commit and checksums in `pins.env`: `IZAR_SPECS_*` for Izar, and `CONSENSUS_SPECS_*` for the
   forks before it. A checksum is the `sha256sum` of the archive with that release's tests.
3. Change the links in the comments to the new commit, and run `make spec-links`. It finds links to parts that moved.
4. Run `make presets` and `make generate`. They copy the constants, and write the encoding of the types again.
5. Make each rule change with a test of its own where the official ones have none.
6. Check whether [spec deviations](docs/spec_deviations.md) is still right.

With an AI agent, the skills [`devnet-spec-diff`](.agents/skills/devnet-spec-diff/SKILL.md) and
[`spec-review`](.agents/skills/spec-review/SKILL.md) help with 1 and 5.

## Code of other clients

Read other clients to learn how they solve something, but mind their licenses. gean is under the MIT license.
**Never copy code from Prysm or Grandine**, which are under the GPL. Code from ethlambda (MIT) and
Lighthouse (Apache 2.0) can be used if their notice comes along.

## Release

`main` is the only permanent branch, and a release is a tag on it.

1. Check that the last night's workflows passed on the commit.
2. Tag it as a candidate, `v0.2.0-rc.1`, and publish it as a pre-release on GitHub.
3. Run the `image` workflow on the tag, with the version as its `tags` input.
4. Once it has run well for a while, tag the same commit `v0.2.0`.
