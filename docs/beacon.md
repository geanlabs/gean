# Running a beacon node

gean needs an execution client with the Engine API open to it, and a directory with the network's
`config.yaml` and `genesis.ssz`:

```sh
bin/gean beacon --network ./network --data-dir ./data \
  --execution-endpoint http://127.0.0.1:8551 --execution-jwt-secret ./jwt.hex
```

It serves the [Beacon API](https://github.com/ethereum/beacon-APIs) on port 5052 and metrics on 5054, both
to the local machine only. `gean beacon --help` lists the flags. With `--checkpoint-sync-url`, an empty data
directory starts from the finalized block of a trusted beacon node instead of genesis.

## Images

`ghcr.io/geanlabs/gean` has images for amd64 and arm64. `unstable` is the newest `main`, `sha-abc1234` is that
commit, and `devnet5`-style tags are the builds devnets run. To check which commit and run built an image:

```sh
gh attestation verify oci://ghcr.io/geanlabs/gean:unstable --repo geanlabs/gean
```

To build one yourself, with no toolchain installed:

```sh
docker build https://github.com/geanlabs/gean.git -t gean
```

## Telemetry

With `--telemetry-events=cl,cl-attestation,cl-ptc,orbit`, gean sends the timing of blocks, payloads and votes to an
OpenTelemetry collector, in the [format that clients share](https://github.com/ethDreamer/pq-measurement-spec).
`gean validator` has the flag too, for `orbit`.
