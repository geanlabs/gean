# gean: Ethereum consensus client

An open-source Ethereum consensus client, written in Go and maintained by [geanlabs](https://geanlabs.com).

<p align="center">
  <img src="docs/assets/gean-banner.svg" alt="gean: an Ethereum consensus client in Go" width="100%">
</p>

[![CI](https://github.com/geanlabs/gean/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/geanlabs/gean/actions/workflows/ci.yml?query=branch%3Amain)
[![consensus-specs](https://img.shields.io/badge/dynamic/regex?url=https%3A%2F%2Fraw.githubusercontent.com%2Fgeanlabs%2Fgean%2Fmain%2Fpins.env&search=CONSENSUS_SPECS_VERSION%3D(.*)&replace=%241&label=consensus-specs&color=blue)](https://github.com/ethereum/consensus-specs/releases)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

[Documentation](#documentation)

> [!WARNING]
> gean is for test networks only. Do not run validators with it on mainnet, or give it keys that hold real ETH.

## Overview

gean is:

- A beacon node and a validator client in one program, for the Fulu, Gloas and Heze forks and for Izar, the
  post-quantum one.
- Able to run [lean Ethereum](docs/lean.md) too, a small chain with post-quantum signatures only.
- Built on the standard interfaces: the [Beacon API](https://github.com/ethereum/beacon-APIs), the Engine API,
  checkpoint sync and Prometheus metrics.
- Tested on each change with the official tests of the consensus specs.
- Tested every night in networks with Prysm, Lighthouse, Teku, Lodestar, Nimbus, ethlambda and Silver, on top of
  Geth, Nethermind, Besu, Reth, Erigon and ethrex, and on real blocks of mainnet and Hoodi. Its chain rules are
  fuzzed.
- Fully open-source, under the MIT license.

Where it knowingly departs from the spec is in [spec deviations](docs/spec_deviations.md).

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

Then follow Hoodi, a public test network, next to an execution client that does too:

```sh
bin/gean beacon --network hoodi --data-dir ./data --checkpoint-sync-url https://checkpoint-sync.hoodi.ethpandaops.io \
  --execution-endpoint http://127.0.0.1:8551 --execution-jwt-secret ./jwt.hex
```

For a network of your own, `--network` takes a directory with its `config.yaml` and `genesis.ssz`. The Beacon API
is on port 5052 and metrics are on 5054, both for the local machine only.

## Documentation

- [Running a beacon node](docs/beacon.md): networks, checkpoint sync, images and telemetry
- [Running validators](docs/validator.md): keys, moving them, backups and doppelganger protection. **Read it before
  you run any**: keys that sign in two places, or without their history, can be slashed.
- [Lean Ethereum](docs/lean.md)
- [Spec deviations](docs/spec_deviations.md)
- [Code tour](docs/architecture.md): how gean works, for those who want to change it
- [Roadmap](docs/roadmap.md): what comes next, what was decided and why, and known problems

## Branches

`main` is the only permanent branch. The `unstable` image is built from it, and there are no releases yet.

## Contributing

Contributors are welcome, also those who are new to Ethereum's consensus layer. [CONTRIBUTING.md](CONTRIBUTING.md) goes
from setting up to a merged pull request, and the
[good first issues](https://github.com/geanlabs/gean/labels/good%20first%20issue) are a place to start.

## Contact

Open an issue, or email <longs@geanlabs.com>. Report vulnerabilities privately, as [SECURITY.md](SECURITY.md) says.

## Acknowledgements

- [ethlambda](https://github.com/lambdaclass/ethlambda)
- [Lighthouse](https://github.com/sigp/lighthouse)
- [Prysm](https://github.com/OffchainLabs/prysm)
- [Ethereum](https://ethereum.org/en/)
- [LeanEthereum](https://github.com/leanEthereum)
- [Zeam](https://github.com/blockblaz/zeam)

## Donations

gean is open source and free to use. If you want to support the work on it, you can send a donation to this Ethereum
address:

`0xc4cc1Fec5CA2De990029192EC12548b1708D10d7`

## License

[MIT](LICENSE)
