# gean Ethereum consensus client

<p align="center">
  <img src="docs/assets/gean-banner.svg" alt="gean: an Ethereum consensus client in Go" width="100%">
</p>

## Overview

gean is an Ethereum consensus client written in Go, becoming a client for the post-quantum beacon
chain. It follows the chain, and has no validators yet.

## Building

You need Go 1.26 and a C compiler (gcc or clang), as leanVM's Go bindings use cgo:

```sh
git clone https://github.com/geanlabs/gean.git
cd gean
make build
```

Or build a Docker image, with no toolchain installed:

```sh
docker build https://github.com/geanlabs/gean.git -t gean
```

Or pull one from `ghcr.io/geanlabs/gean`, for amd64 or arm64. `unstable` is the newest `main`,
`sha-abc1234` is that commit, and `devnet5`-style tags are the builds devnets run. To check which
commit and run built an image:

```sh
gh attestation verify oci://ghcr.io/geanlabs/gean:unstable --repo geanlabs/gean
```

Run `make help` for every target.

## Running

gean needs an execution client with the Engine API open to it, and a directory with the network's
`config.yaml` and `genesis.ssz`:

```sh
bin/gean beacon --network ./network --data-dir ./data \
  --execution-endpoint http://127.0.0.1:8551 --execution-jwt-secret ./jwt.hex
```

It serves the [Beacon API](https://github.com/ethereum/beacon-APIs) on port 5052 and metrics on 5054, both
to the local machine only. `gean beacon --help` lists the flags, among them `--checkpoint-sync-url`.

## Contact

For questions about gean, email <longs@geanlabs.com>.

## License

MIT, see [LICENSE](LICENSE). To report a vulnerability, see [SECURITY.md](SECURITY.md).
