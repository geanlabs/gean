# Lean Ethereum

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
