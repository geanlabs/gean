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
	SlotsPerEpoch                           uint64
	SlotsPerHistoricalRoot                  uint64
	EffectiveBalanceIncrement               Gwei
	MinEpochsToInactivityPenalty            uint64
	BaseRewardFactor                        uint64
	InactivityPenaltyQuotientBellatrix      uint64
	InactivityScoreBias                     uint64
	InactivityScoreRecoveryRate             uint64
	MaxSeedLookahead                        uint64
	MinActivationBalance                    Gwei
	MaxEffectiveBalanceElectra              Gwei
	ProportionalSlashingMultiplierBellatrix uint64
	EpochsPerSlashingsVector                uint64
	HysteresisQuotient                      uint64
	HysteresisDownwardMultiplier            uint64
	HysteresisUpwardMultiplier              uint64
	EjectionBalance                         Gwei
	MinValidatorWithdrawabilityDelay        uint64
	MinPerEpochChurnLimitElectra            Gwei
	ChurnLimitQuotientGloas                 uint64
	EpochsPerHistoricalVector               uint64
	MinSeedLookahead                        uint64
	ShuffleRoundCount                       uint64
	MaxWithdrawalsPerPayload                uint64
	MaxValidatorsPerWithdrawalsSweep        uint64
	MaxPendingPartialsPerWithdrawalsSweep   uint64
	MaxBuildersPerWithdrawalsSweep          uint64
	TargetCommitteeSize                     uint64
	MinAttestationInclusionDelayPQ          uint64
	PTCSize                                 uint64
	XMaxCommitteeCountPerSlot               uint64
	// XCommitteeCounts is X_COMMITTEE_COUNTS, in its order: empty, or the committee count of each
	// eight-epoch stage of a devnet's rotation.
	XCommitteeCounts []uint64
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
	var maxCommitteesPerSlot uint64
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
		{"MAX_SEED_LOOKAHEAD", &c.MaxSeedLookahead},
		{"MIN_ACTIVATION_BALANCE", (*uint64)(&c.MinActivationBalance)},
		{"MAX_EFFECTIVE_BALANCE_ELECTRA", (*uint64)(&c.MaxEffectiveBalanceElectra)},
		{"PROPORTIONAL_SLASHING_MULTIPLIER_BELLATRIX", &c.ProportionalSlashingMultiplierBellatrix},
		{"EPOCHS_PER_SLASHINGS_VECTOR", &c.EpochsPerSlashingsVector},
		{"HYSTERESIS_QUOTIENT", &c.HysteresisQuotient},
		{"HYSTERESIS_DOWNWARD_MULTIPLIER", &c.HysteresisDownwardMultiplier},
		{"HYSTERESIS_UPWARD_MULTIPLIER", &c.HysteresisUpwardMultiplier},
		{"EPOCHS_PER_HISTORICAL_VECTOR", &c.EpochsPerHistoricalVector},
		{"MIN_SEED_LOOKAHEAD", &c.MinSeedLookahead},
		{"SHUFFLE_ROUND_COUNT", &c.ShuffleRoundCount},
		{"MAX_WITHDRAWALS_PER_PAYLOAD", &c.MaxWithdrawalsPerPayload},
		{"MAX_VALIDATORS_PER_WITHDRAWALS_SWEEP", &c.MaxValidatorsPerWithdrawalsSweep},
		{"MAX_PENDING_PARTIALS_PER_WITHDRAWALS_SWEEP", &c.MaxPendingPartialsPerWithdrawalsSweep},
		{"MAX_BUILDERS_PER_WITHDRAWALS_SWEEP", &c.MaxBuildersPerWithdrawalsSweep},
		{"TARGET_COMMITTEE_SIZE", &c.TargetCommitteeSize},
		{"MIN_ATTESTATION_INCLUSION_DELAY_PQ", &c.MinAttestationInclusionDelayPQ},
		{"PTC_SIZE", &c.PTCSize},
		{"MAX_COMMITTEES_PER_SLOT_PQ", &maxCommitteesPerSlot},
	} {
		value, ok := p.values[v.name].(uint64)
		if !ok {
			return nil, fmt.Errorf("config: preset %s has no %s", presetBase, v.name)
		}
		*v.out = value
	}
	for _, v := range []struct {
		name string
		out  any
	}{
		{"INACTIVITY_SCORE_BIAS", &c.InactivityScoreBias},
		{"INACTIVITY_SCORE_RECOVERY_RATE", &c.InactivityScoreRecoveryRate},
		{"EJECTION_BALANCE", &c.EjectionBalance},
		{"MIN_VALIDATOR_WITHDRAWABILITY_DELAY", &c.MinValidatorWithdrawabilityDelay},
		{"MIN_PER_EPOCH_CHURN_LIMIT_ELECTRA", &c.MinPerEpochChurnLimitElectra},
		{"CHURN_LIMIT_QUOTIENT_GLOAS", &c.ChurnLimitQuotientGloas},
		{"X_MAX_COMMITTEE_COUNT_PER_SLOT", &c.XMaxCommitteeCountPerSlot},
		{"X_COMMITTEE_COUNTS", &c.XCommitteeCounts},
	} {
		if err := raw.decode(v.name, v.out); err != nil {
			return nil, err
		}
	}
	if err := checkCommitteeCounts(c, maxCommitteesPerSlot); err != nil {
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

// checkCommitteeCounts refuses the committee counts the spec's committee rotation rules out. The
// checks it makes before accepting an experiment's genesis belong where a genesis is accepted.
//
// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/_features/pq/beacon-chain.md#experimental-committee-rotation
func checkCommitteeCounts(c *Config, maxCommitteesPerSlot uint64) error {
	if c.XMaxCommitteeCountPerSlot < 1 || c.XMaxCommitteeCountPerSlot > maxCommitteesPerSlot {
		return fmt.Errorf("config: X_MAX_COMMITTEE_COUNT_PER_SLOT is %d, want 1 to %d",
			c.XMaxCommitteeCountPerSlot, maxCommitteesPerSlot)
	}
	for i, count := range c.XCommitteeCounts {
		if count == 0 || count&(count-1) != 0 || count > c.XMaxCommitteeCountPerSlot {
			return fmt.Errorf("config: X_COMMITTEE_COUNTS has %d, want a power of two up to %d",
				count, c.XMaxCommitteeCountPerSlot)
		}
		if slices.Contains(c.XCommitteeCounts[:i], count) {
			return fmt.Errorf("config: X_COMMITTEE_COUNTS has %d twice", count)
		}
	}
	return nil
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
	if err := refuseNullAndFloat(&node); err != nil {
		return fmt.Errorf("config: %s: %w", name, err)
	}
	if err := node.Decode(out); err != nil {
		return fmt.Errorf("config: %s: %w", name, err)
	}
	return nil
}

// refuseNullAndFloat refuses the values yaml decodes into an integer without an error but changes:
// it reads null as zero, or drops it from a list, and cuts 2.5 down to 2.
func refuseNullAndFloat(node *yaml.Node) error {
	if tag := node.ShortTag(); tag == "!!null" || tag == "!!float" {
		return fmt.Errorf("unexpected %s %q", tag, node.Value)
	}
	for _, child := range node.Content {
		if err := refuseNullAndFloat(child); err != nil {
			return err
		}
	}
	return nil
}
