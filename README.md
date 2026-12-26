# gean: an Ethereum consensus client in Go

<p align="center">
  <img src="docs/assets/gean-banner.svg" alt="gean: an Ethereum consensus client in Go" width="100%">
</p>

[![CI](https://github.com/geanlabs/gean/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/geanlabs/gean/actions/workflows/ci.yml?query=branch%3Amain)
[![consensus-specs](https://img.shields.io/badge/dynamic/regex?url=https%3A%2F%2Fraw.githubusercontent.com%2Fgeanlabs%2Fgean%2Fmain%2Fpins.env&search=CONSENSUS_SPECS_VERSION%3D(.*)&replace=%241&label=consensus-specs&color=blue)](https://github.com/ethereum/consensus-specs/releases)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

gean is a beacon node and a validator client in one program. It follows Ethereum's beacon chain, and is
being built for the fork that makes it post-quantum.

> [!WARNING]
> gean is for development networks only. Do not use it on mainnet, or with keys that hold real ETH.

## What it does

- **Forks:** Fulu, Gloas, Heze and Izar, the post-quantum fork, and the change from each to the next.
- **Validators:** proposes, attests and aggregates, with a slashing protection history and failover between
  beacon nodes.
- **Standard interfaces:** the [Beacon API](https://github.com/ethereum/beacon-APIs), the Engine API,
  checkpoint sync and Prometheus metrics.
- **Lean Ethereum:** also runs [lean](docs/lean.md), a small chain with post-quantum signatures only.

## How it is tested

- The official consensus-spec tests run on each change.
- Every night, gean runs in networks with Prysm, Lighthouse, Teku, Lodestar, Nimbus, ethlambda and Silver, and
  on top of Geth, Nethermind, Besu, Reth, Erigon and ethrex.
- Every night, the chain rules are fuzzed.

Where gean knowingly departs from the spec is in [spec deviations](docs/spec_deviations.md).

## Quick start

Pull the image, for amd64 or arm64:

```sh
docker pull ghcr.io/geanlabs/gean:unstable
```

Or build from source. You need Linux, Go 1.26, a C compiler and [Rust](https://rustup.rs). On x86-64 the
processor needs AVX2.

```sh
git clone https://github.com/geanlabs/gean.git
cd gean
make build
```

Then run a beacon node next to an execution client. The network directory has the network's `config.yaml` and
`genesis.ssz`:

```sh
bin/gean beacon --network ./network --data-dir ./data \
  --execution-endpoint http://127.0.0.1:8551 --execution-jwt-secret ./jwt.hex
```

The Beacon API is on port 5052 and metrics are on 5054, both for the local machine only.
`gean beacon --help` lists all flags.

To run validators, **read [Running validators](docs/validator.md) first**: keys that sign in two places, or
without their history, can be slashed.

## Documentation

- [Running a beacon node](docs/beacon.md): images, checkpoint sync and telemetry
- [Running validators](docs/validator.md): keys, moving them, backups and doppelganger protection
- [Lean Ethereum](docs/lean.md)
- [Spec deviations](docs/spec_deviations.md)

## Contributing

`make help` lists what there is to run, and [AGENTS.md](AGENTS.md) explains the layout of the code and its rules.
Run `make lint` and `make test` before you open a pull request.

Report vulnerabilities privately, as [SECURITY.md](SECURITY.md) says. For anything else, open an issue or email
<longs@geanlabs.com>.

## License

[MIT](LICENSE)
