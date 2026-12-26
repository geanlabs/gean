# gean Ethereum consensus client

<p align="center">
  <img src="docs/assets/gean-banner.svg" alt="gean: an Ethereum consensus client in Go" width="100%">
</p>

## Overview

gean is an Ethereum consensus client written in Go, becoming a client for the post-quantum beacon
chain. It follows the chain, and proposes and attests with validators.

## Building

You need Linux, Go 1.26, a C compiler (gcc or clang), and Rust by [rustup](https://rustup.rs), which
builds lean's signature library:

```sh
git clone https://github.com/geanlabs/gean.git
cd gean
make build
```

On x86-64, lean's signatures need a processor with AVX2, as Intel's have since 2013 and AMD's since 2015.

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
to the local machine only. `gean beacon --help` lists the flags, among them `--checkpoint-sync-url`. With
`--telemetry-events=cl,cl-attestation,cl-ptc,orbit` it sends the timing of blocks, payloads and votes to an
OpenTelemetry collector, in the [format that clients share](https://github.com/ethDreamer/pq-measurement-spec).
`gean validator` has the flag too, for `orbit`.

To propose and attest, run a validator client next to it. It reads keystores as
[eth2-val-tools](https://github.com/protolambda/eth2-val-tools) writes them:

```sh
bin/gean validator --network ./network --data-dir ./validator --keys-dir ./keys --secrets-dir ./secrets \
  --fee-recipient 0x... --new-keys
```

On a network that gets to Izar later, validators sign with BLS keys until then. Give the client both kinds, the
BLS keys with `--bls-keys-dir` and `--bls-secrets-dir`, and it changes over at the fork by itself.
A network without Izar needs only the BLS keys, and no `--keys-dir` and `--secrets-dir`.

`--beacon-nodes` takes several URLs, the preferred first. The client asks each once a slot how it is and uses the
first of the fittest. If that fails or takes too long, it asks the next. Nothing is signed by the word of a node that
says it is syncing or has not verified its head, and a node of another network is not used.

A key's public key depends on the range of leaves and slots it is made over, which `--xmss-leaves` and
`--vrf-slots` give as the network chose them. The first start derives each key, about 25 seconds per key
and core over 2^20 leaves, unless the network publishes its keys' caches as `eth2-val-tools pq-keys` writes
them: give the `.xmss` and `.vrf` files, as paths or URLs, with `--xmss-cache-url` and
`--vrf-state-url`, and keys start in a second.

The data directory has the history of what the keys signed. A key that signs without its history can be slashed,
and its signatures forged. So `--new-keys` is only for keys that never signed anywhere, and keys that move take
their history along, with `gean validator export-history` and `import-history`, in the EIP-8559
interchange format. That of BLS keys, which sign before Izar, is in the EIP-3076 format, and `--bls` exports it.
For XMSS keys whose history is lost, `--first-unused-leaf`
gives a leaf before which none signs. It has to be past every leaf they may have signed at, and is only as safe
as the number given. It does not know their votes and blocks either. To not be slashed, stop the keys everywhere
else, wait for the end of the epoch after the last one they signed in, and start them only on a beacon node that
is synced to the chain they voted for.

A history that was put back from a backup may lack what the keys signed since, so it is refused. If nothing newer is
left, keep the backup, stop the keys everywhere, and give `gean validator accept-copy` a leaf that none has reached and
the last epoch they may have signed in. They sign only past both, and so do keys that are added later. If the epoch
is far too high, they propose nothing until it has passed, and vote only once the chain has justified about that epoch.
An export has only the keys that are in the history, so after a move, run it on the new data directory too if some may be
missing.

gean knows a copy by the time at which its file was made, on Linux and file systems that tell it. It does not notice a
disk or virtual machine that is put back as a whole, nor a file or directory that was linked or moved away and then
moved back. `accept-copy` is for those too.

With `--enable-doppelganger-protection`, a validator signs nothing until a beacon node has seen no other client
run it for an epoch in which it had to vote, and `gean validator` stops if it sees one. It costs the duties of two
epochs or more at each start, and the node needs peers. It does not notice a client that is down at the time, or
that starts at the same time, and it does nothing in the first epoch of a chain.

### Lean Ethereum

gean also runs lean Ethereum, a small chain with post-quantum signatures only. Two nodes on one machine:

```sh
bin/gean lean keygen --output ./lean --validators 4 --nodes 2
bin/gean lean --network ./lean --node node0 --data-dir ./lean0 --aggregator
bin/gean lean --network ./lean --node node1 --data-dir ./lean1 --port 9001 --http-port 5062 --metrics-port 5064
```

The network starts a minute after its keys are made. At least one node has to be an `--aggregator`, which
turns votes into the proofs that blocks take. Making proofs needs a fast machine: a slot is 4 seconds long.
A data directory has the history of what the validators' keys signed, so never run two nodes with the same
validators, or start one again with an empty directory on the same network.

## Contact

For questions about gean, email <longs@geanlabs.com>.

## License

MIT, see [LICENSE](LICENSE). To report a vulnerability, see [SECURITY.md](SECURITY.md).
