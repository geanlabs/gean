package types

import (
	"crypto/sha256"
	"encoding/binary"
	"math"
	"slices"
	"strings"
)

// FarFutureEpoch is the epoch of a fork that is not scheduled.
const FarFutureEpoch = Epoch(math.MaxUint64)

// Fork is a fork of the beacon chain PQ builds on, oldest first.
type Fork int

const (
	Phase0 Fork = iota
	Altair
	Bellatrix
	Capella
	Deneb
	Electra
	Fulu
	Gloas
	EIP8483
	PQ
	forkCount
)

var forkNames = [forkCount]string{
	"phase0", "altair", "bellatrix", "capella", "deneb", "electra", "fulu", "gloas", "eip8483", "pq",
}

func (f Fork) String() string { return forkNames[f] }

// configName is the prefix of the fork's version and epoch in config.yaml. Phase0's version is
// GENESIS_FORK_VERSION, and it has no epoch: it starts at genesis.
func (f Fork) configName() string {
	if f == Phase0 {
		return "GENESIS_FORK"
	}
	return strings.ToUpper(f.String()) + "_FORK"
}

// ForkAt returns the fork in effect at epoch.
func (c *Config) ForkAt(epoch Epoch) Fork {
	fork := forkCount - 1
	for epoch < c.forks[fork].epoch {
		fork--
	}
	return fork
}

// ComputeForkVersion returns the fork version at epoch.
//
// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/_features/pq/p2p-interface.md#modified-compute_fork_version
func (c *Config) ComputeForkVersion(epoch Epoch) Version {
	return c.forks[c.ForkAt(epoch)].version
}

// GetBlobParameters returns the blob parameters at epoch.
//
// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/fulu/beacon-chain.md#new-get_blob_parameters
func (c *Config) GetBlobParameters(epoch Epoch) BlobParameters {
	for _, entry := range slices.Backward(c.blobSchedule) {
		if epoch >= entry.Epoch {
			return entry
		}
	}
	return BlobParameters{Epoch: c.forks[Electra].epoch, MaxBlobsPerBlock: c.maxBlobsPerBlockElectra}
}

// ComputeForkDigest returns the 4-byte fork digest that separates networks and forks on the wire.
//
// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/fulu/beacon-chain.md#modified-compute_fork_digest
func (c *Config) ComputeForkDigest(genesisValidatorsRoot Root, epoch Epoch) ForkDigest {
	// The hash tree root of ForkData(version, genesis_validators_root): two 32-byte chunks.
	var forkData [64]byte
	version := c.ComputeForkVersion(epoch)
	copy(forkData[:], version[:])
	copy(forkData[32:], genesisValidatorsRoot[:])
	base := sha256.Sum256(forkData[:])
	digest := ForkDigest(base[:4])
	if epoch < c.forks[Fulu].epoch {
		return digest
	}
	blobParams := c.GetBlobParameters(epoch)
	var encoded [16]byte
	binary.LittleEndian.PutUint64(encoded[:8], uint64(blobParams.Epoch))
	binary.LittleEndian.PutUint64(encoded[8:], blobParams.MaxBlobsPerBlock)
	mask := sha256.Sum256(encoded[:])
	for i := range digest {
		digest[i] ^= mask[i]
	}
	return digest
}

// NextForkEpoch returns the first epoch after epoch at which a fork starts or the blob parameters
// change, either of which changes the fork digest, or FarFutureEpoch if none is scheduled.
func (c *Config) NextForkEpoch(epoch Epoch) Epoch {
	next := FarFutureEpoch
	for _, fork := range c.forks {
		if fork.epoch > epoch && fork.epoch < next {
			next = fork.epoch
		}
	}
	for _, entry := range c.blobSchedule {
		if entry.Epoch > epoch && entry.Epoch < next {
			next = entry.Epoch
		}
	}
	return next
}
