package types

import (
	"cmp"
	"fmt"
	"slices"

	dynssz "github.com/pk910/dynamic-ssz"
	"gopkg.in/yaml.v3"
)

// Config holds the config.yaml and preset values that gean uses, and the encoder for its preset.
// Every value it reads must be set: a missing fork epoch would otherwise read as zero and start
// that fork at genesis.
type Config struct {
	forks [forkCount]scheduledFork
	// blobSchedule is BLOB_SCHEDULE, oldest entry first.
	blobSchedule            []BlobParameters
	maxBlobsPerBlockElectra uint64
	// ssz is PRESET_BASE's encoder.
	ssz *dynssz.DynSsz

	// The preset and config values the state transition reads, named as the spec names them.
	SlotsPerEpoch                      uint64
	SlotsPerHistoricalRoot             uint64
	EffectiveBalanceIncrement          Gwei
	MinEpochsToInactivityPenalty       uint64
	BaseRewardFactor                   uint64
	InactivityPenaltyQuotientBellatrix uint64
	InactivityScoreBias                uint64
	InactivityScoreRecoveryRate        uint64
}

type scheduledFork struct {
	version Version
	epoch   Epoch
}

// BlobParameters is an entry of BLOB_SCHEDULE: from Epoch on, a block holds at most
// MaxBlobsPerBlock blobs.
type BlobParameters struct {
	Epoch            Epoch  `yaml:"EPOCH"`
	MaxBlobsPerBlock uint64 `yaml:"MAX_BLOBS_PER_BLOCK"`
}

// ParseConfig reads a config.yaml, ignoring the values gean does not use. It refuses a scheduled
// fork set to start before one it builds on, and a BLOB_SCHEDULE entry the spec forbids.
func ParseConfig(data []byte) (*Config, error) {
	var raw configValues
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	var presetBase string
	if err := raw.decode("PRESET_BASE", &presetBase); err != nil {
		return nil, err
	}
	p, err := lookupPreset(presetBase)
	if err != nil {
		return nil, fmt.Errorf("config: PRESET_BASE: %w", err)
	}
	c := &Config{ssz: p.encoder}
	for _, v := range []struct {
		name string
		out  *uint64
	}{
		{"SLOTS_PER_EPOCH", &c.SlotsPerEpoch},
		{"SLOTS_PER_HISTORICAL_ROOT", &c.SlotsPerHistoricalRoot},
		{"EFFECTIVE_BALANCE_INCREMENT", (*uint64)(&c.EffectiveBalanceIncrement)},
		{"MIN_EPOCHS_TO_INACTIVITY_PENALTY", &c.MinEpochsToInactivityPenalty},
		{"BASE_REWARD_FACTOR", &c.BaseRewardFactor},
		{"INACTIVITY_PENALTY_QUOTIENT_BELLATRIX", &c.InactivityPenaltyQuotientBellatrix},
	} {
		value, ok := p.values[v.name].(uint64)
		if !ok {
			return nil, fmt.Errorf("config: preset %s has no %s", presetBase, v.name)
		}
		*v.out = value
	}
	if err := raw.decode("INACTIVITY_SCORE_BIAS", &c.InactivityScoreBias); err != nil {
		return nil, err
	}
	if err := raw.decode("INACTIVITY_SCORE_RECOVERY_RATE", &c.InactivityScoreRecoveryRate); err != nil {
		return nil, err
	}
	// An unscheduled fork is skipped in the order check, as a devnet may leave out a fork
	// between two it runs.
	previous := Phase0
	for fork := range forkCount {
		if err := raw.decode(fork.configName()+"_VERSION", &c.forks[fork].version); err != nil {
			return nil, err
		}
		if fork == Phase0 {
			continue
		}
		epoch := &c.forks[fork].epoch
		if err := raw.decode(fork.configName()+"_EPOCH", epoch); err != nil {
			return nil, err
		}
		if *epoch == FarFutureEpoch {
			continue
		}
		if *epoch < c.forks[previous].epoch {
			return nil, fmt.Errorf("config: %s starts at epoch %d, before %s at %d",
				fork, *epoch, previous, c.forks[previous].epoch)
		}
		previous = fork
	}
	if err := raw.decode("MAX_BLOBS_PER_BLOCK_ELECTRA", &c.maxBlobsPerBlockElectra); err != nil {
		return nil, err
	}
	if err := raw.decode("BLOB_SCHEDULE", &c.blobSchedule); err != nil {
		return nil, err
	}
	slices.SortFunc(c.blobSchedule, func(a, b BlobParameters) int {
		return cmp.Compare(a.Epoch, b.Epoch)
	})
	// The spec forbids both. With an epoch twice, which entry get_blob_parameters returns would
	// depend on sort order; an entry before Fulu would make NextForkEpoch report a digest change
	// that compute_fork_digest does not make.
	for i, entry := range c.blobSchedule {
		if entry.Epoch < c.forks[Fulu].epoch {
			return nil, fmt.Errorf("config: BLOB_SCHEDULE has epoch %d, before Fulu", entry.Epoch)
		}
		if i > 0 && entry.Epoch == c.blobSchedule[i-1].Epoch {
			return nil, fmt.Errorf("config: BLOB_SCHEDULE has epoch %d twice", entry.Epoch)
		}
	}
	return c, nil
}

// SSZ encodes and decodes containers with the sizes of the network's preset.
func (c *Config) SSZ() *dynssz.DynSsz {
	return c.ssz
}

// ForkVersion is fork's version on the network.
func (c *Config) ForkVersion(fork Fork) Version {
	return c.forks[fork].version
}

// configValues is a config.yaml's top-level values, read only as gean asks for them.
type configValues map[string]yaml.Node

func (v configValues) decode(name string, out any) error {
	node, ok := v[name]
	if !ok {
		return fmt.Errorf("config: %s is not set", name)
	}
	if err := node.Decode(out); err != nil {
		return fmt.Errorf("config: %s: %w", name, err)
	}
	return nil
}
