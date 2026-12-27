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

Then run a beacon node next to an execution client. The network directory has the network's `config.yaml` and
`genesis.ssz`:

```sh
bin/gean beacon --network ./network --data-dir ./data \
  --execution-endpoint http://127.0.0.1:8551 --execution-jwt-secret ./jwt.hex
```

The Beacon API is on port 5052 and metrics are on 5054, both for the local machine only.

## Documentation

- [Running a beacon node](docs/beacon.md): checkpoint sync, images and telemetry
- [Running validators](docs/validator.md): keys, moving them, backups and doppelganger protection. **Read it before
  you run any**: keys that sign in two places, or without their history, can be slashed.
- [Lean Ethereum](docs/lean.md)
- [Spec deviations](docs/spec_deviations.md)

## Branches

`main` is the only permanent branch. The `unstable` image is built from it, and there are no releases yet.

## Contributing

Contributors are welcome. `make help` lists what there is to run, and [AGENTS.md](AGENTS.md) explains the layout of
the code and its rules. Run `make lint` and `make test` before you open a pull request against `main`.

## Contact

Open an issue, or email <longs@geanlabs.com>. Report vulnerabilities privately, as [SECURITY.md](SECURITY.md) says.

## Whose work gean builds on

- **The rules:** the authors of the [consensus specs](https://github.com/ethereum/consensus-specs) and of
  [leanSpec](https://github.com/leanEthereum/leanSpec), whose tests also tell us when gean is wrong.
- **Other clients:** we read [Lighthouse](https://github.com/sigp/lighthouse),
  [Prysm](https://github.com/OffchainLabs/prysm), [ethlambda](https://github.com/lambdaclass/ethlambda) and
  [Silver](https://github.com/gattaca-com/silver) to see how others solved the same problems.
- **Cryptography:** [leanVM](https://github.com/leanEthereum/leanVM), [blst](https://github.com/supranational/blst) and
  [go-eth-kzg](https://github.com/crate-crypto/go-eth-kzg).
- **Libraries:** [go-ethereum](https://github.com/ethereum/go-ethereum), [go-libp2p](https://github.com/libp2p/go-libp2p),
  [Pebble](https://github.com/cockroachdb/pebble) and [dynamic-ssz](https://github.com/pk910/dynamic-ssz).
- **Test networks:** [ethereum-package](https://github.com/ethpandaops/ethereum-package) by ethPandaOps, the
  [era files](https://github.com/eth-clients/e2store-format-specs) that Nimbus hosts, and
  [eth-clients](https://github.com/eth-clients) for the configs of public networks.

Thank you to them, and to [everyone who has worked on gean](https://github.com/geanlabs/gean/graphs/contributors).

## Donations

gean is open source and free to use. If you want to support the work on it, you can send a donation to this Ethereum
address:

`0xc4cc1Fec5CA2De990029192EC12548b1708D10d7`

## License

[MIT](LICENSE)
