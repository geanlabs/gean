# Running validators

To propose and attest, run a validator client next to a [beacon node](beacon.md). It reads keystores as
[eth2-val-tools](https://github.com/protolambda/eth2-val-tools) writes them:

```sh
bin/gean validator --network ./network --data-dir ./validator --keys-dir ./keys --secrets-dir ./secrets \
  --fee-recipient 0x... --new-keys
```

On a network that gets to Izar later, validators sign with BLS keys until then. Give the client both kinds, the
BLS keys with `--bls-keys-dir` and `--bls-secrets-dir`, and it changes over at the fork by itself.
A network without Izar needs only the BLS keys, and no `--keys-dir` and `--secrets-dir`.
For Hoodi, `--network hoodi` stands in for the directory.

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
