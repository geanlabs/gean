package types

import (
	"cmp"
	"errors"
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
	spec                    map[string]any
	// ssz is PRESET_BASE's encoder.
	ssz *dynssz.DynSsz

	// The preset and config values the state transition reads, named as the spec names them.
	SlotsPerEpoch                             uint64
	SlotsPerHistoricalRoot                    uint64
	EffectiveBalanceIncrement                 Gwei
	MinEpochsToInactivityPenalty              uint64
	BaseRewardFactor                          uint64
	InactivityPenaltyQuotientBellatrix        uint64
	InactivityScoreBias                       uint64
	InactivityScoreRecoveryRate               uint64
	MaxSeedLookahead                          uint64
	MinActivationBalance                      Gwei
	MaxEffectiveBalanceElectra                Gwei
	MaxEffectiveBalanceIzar                   Gwei
	ProportionalSlashingMultiplierBellatrix   uint64
	EpochsPerSlashingsVector                  uint64
	HysteresisQuotient                        uint64
	HysteresisDownwardMultiplier              uint64
	HysteresisUpwardMultiplier                uint64
	EjectionBalance                           Gwei
	MinValidatorWithdrawabilityDelay          uint64
	UnregisteredValidatorWithdrawabilityDelay uint64
	MinPerEpochChurnLimitElectra              Gwei
	ChurnLimitQuotient                        uint64 // up to Fulu
	ChurnLimitQuotientGloas                   uint64
	EpochsPerHistoricalVector                 uint64
	MinSeedLookahead                          uint64
	ShuffleRoundCount                         uint64
	MaxWithdrawalsPerPayload                  uint64
	MaxValidatorsPerWithdrawalsSweep          uint64
	MaxPendingPartialsPerWithdrawalsSweep     uint64
	MaxBuildersPerWithdrawalsSweep            uint64
	TargetCommitteeSize                       uint64
	MaxCommitteesPerSlot                      uint64
	MinAttestationInclusionDelay              uint64
	MaxPendingDepositsPerEpoch                uint64
	MaxPerEpochActivationExitChurnLimit       Gwei // up to Fulu
	MaxPerEpochActivationChurnLimitGloas      Gwei
	PTCSize                                   uint64
	PTCSizeIzar                               uint64
	SyncCommitteeSize                         uint64
	EpochsPerSyncCommitteePeriod              uint64
	EpochsPerEth1VotingPeriod                 uint64
	MinDepositAmount                          Gwei
	MinSlashingPenaltyQuotientElectra         uint64
	WhistleblowerRewardQuotientElectra        uint64
	PendingPartialWithdrawalsLimit            uint64
	PendingConsolidationsLimit                uint64
	MaxAttestationSignaturesPerBlock          uint64
	MaxAttesterSlashingSignaturesPerBlock     uint64
	MaxOrbitAttestationSignaturesPerBlock     uint64
	MaxAttestationsIzar                       uint64
	MaxAttesterSlashingsIzar                  uint64
	MaxProposerSlashings                      uint64
	MaxAttestationsElectra                    uint64
	MaxAttesterSlashingsElectra               uint64
	MaxVoluntaryExits                         uint64
	MaxBLSToExecutionChanges                  uint64
	MaxPayloadAttestations                    uint64
	ShardCommitteePeriod                      uint64
	MinBuilderWithdrawabilityDelay            uint64
	ConsolidationChurnLimitQuotient           uint64
	SlotDurationMs                            uint64
	AttestationDueBPS                         uint64 // This and the next three are up to Fulu.
	AggregateDueBPS                           uint64
	SyncMessageDueBPS                         uint64
	ContributionDueBPS                        uint64
	AttestationDueBPSGloas                    uint64
	AggregateDueBPSGloas                      uint64
	SyncMessageDueBPSGloas                    uint64
	ContributionDueBPSGloas                   uint64
	PayloadDueBPS                             uint64
	PayloadAttestationDueBPS                  uint64
	ProposerReorgCutoffBPS                    uint64
	ProposerScoreBoost                        uint64
	ConfirmationByzantineThreshold            uint64
	ReorgHeadWeightThreshold                  uint64
	ReorgParentWeightThreshold                uint64
	ReorgMaxEpochsSinceFinalization           uint64
	CoreSize                                  uint64
	OrbitSize                                 uint64
	AttestingSetEpochs                        uint64
	NumberOfCustodyGroups                     uint64
	DataColumnSidecarSubnetCount              uint64
	SamplesPerSlot                            uint64
	CustodyRequirement                        uint64
	ValidatorCustodyRequirement               uint64
	BalancePerAdditionalCustodyGroup          Gwei
	MaximumGossipClockDisparity               uint64
	AttestationSubnetCountIzar                uint64
	MinTransactionGas                         uint64
	MaxRequestBlocksDeneb                     uint64
	MaxRequestPayloads                        uint64
	MinEpochsForDataColumnSidecarsRequests    Epoch

	// AttesterSlashingsDisabledEpoch is FarFutureEpoch on a network that does not set it.
	AttesterSlashingsDisabledEpoch Epoch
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
	c := &Config{ssz: p.encoder, spec: map[string]any{}}
	for name, value := range p.values {
		c.spec[name] = fmt.Sprint(value)
	}
	for name, value := range raw {
		c.spec[name] = specForm(&value)
	}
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
		{"MAX_EFFECTIVE_BALANCE_IZAR", (*uint64)(&c.MaxEffectiveBalanceIzar)},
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
		{"MAX_COMMITTEES_PER_SLOT", &c.MaxCommitteesPerSlot},
		{"MIN_ATTESTATION_INCLUSION_DELAY", &c.MinAttestationInclusionDelay},
		{"MAX_PENDING_DEPOSITS_PER_EPOCH", &c.MaxPendingDepositsPerEpoch},
		{"PTC_SIZE", &c.PTCSize},
		{"PTC_SIZE_IZAR", &c.PTCSizeIzar},
		{"SYNC_COMMITTEE_SIZE", &c.SyncCommitteeSize},
		{"EPOCHS_PER_SYNC_COMMITTEE_PERIOD", &c.EpochsPerSyncCommitteePeriod},
		{"EPOCHS_PER_ETH1_VOTING_PERIOD", &c.EpochsPerEth1VotingPeriod},
		{"ATTESTING_SET_EPOCHS", &c.AttestingSetEpochs},
		{"MIN_DEPOSIT_AMOUNT", (*uint64)(&c.MinDepositAmount)},
		{"MIN_SLASHING_PENALTY_QUOTIENT_ELECTRA", &c.MinSlashingPenaltyQuotientElectra},
		{"WHISTLEBLOWER_REWARD_QUOTIENT_ELECTRA", &c.WhistleblowerRewardQuotientElectra},
		{"PENDING_PARTIAL_WITHDRAWALS_LIMIT", &c.PendingPartialWithdrawalsLimit},
		{"PENDING_CONSOLIDATIONS_LIMIT", &c.PendingConsolidationsLimit},
		{"MAX_ATTESTATION_SIGNATURES_PER_BLOCK", &c.MaxAttestationSignaturesPerBlock},
		{"MAX_ATTESTER_SLASHING_SIGNATURES_PER_BLOCK", &c.MaxAttesterSlashingSignaturesPerBlock},
		{"MAX_ORBIT_ATTESTATION_SIGNATURES_PER_BLOCK", &c.MaxOrbitAttestationSignaturesPerBlock},
		{"MAX_ATTESTATIONS_IZAR", &c.MaxAttestationsIzar},
		{"MAX_ATTESTER_SLASHINGS_IZAR", &c.MaxAttesterSlashingsIzar},
		{"MAX_PROPOSER_SLASHINGS", &c.MaxProposerSlashings},
		{"MAX_ATTESTATIONS_ELECTRA", &c.MaxAttestationsElectra},
		{"MAX_ATTESTER_SLASHINGS_ELECTRA", &c.MaxAttesterSlashingsElectra},
		{"MAX_VOLUNTARY_EXITS", &c.MaxVoluntaryExits},
		{"MAX_BLS_TO_EXECUTION_CHANGES", &c.MaxBLSToExecutionChanges},
		{"MAX_PAYLOAD_ATTESTATIONS", &c.MaxPayloadAttestations},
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
		{"MAX_PER_EPOCH_ACTIVATION_CHURN_LIMIT_GLOAS", &c.MaxPerEpochActivationChurnLimitGloas},
		{"SHARD_COMMITTEE_PERIOD", &c.ShardCommitteePeriod},
		{"MIN_BUILDER_WITHDRAWABILITY_DELAY", &c.MinBuilderWithdrawabilityDelay},
		{"CONSOLIDATION_CHURN_LIMIT_QUOTIENT", &c.ConsolidationChurnLimitQuotient},
		{"SLOT_DURATION_MS", &c.SlotDurationMs},
		{"ATTESTATION_DUE_BPS_GLOAS", &c.AttestationDueBPSGloas},
		{"PAYLOAD_DUE_BPS", &c.PayloadDueBPS},
		{"PAYLOAD_ATTESTATION_DUE_BPS", &c.PayloadAttestationDueBPS},
		{"PROPOSER_REORG_CUTOFF_BPS", &c.ProposerReorgCutoffBPS},
		{"PROPOSER_SCORE_BOOST", &c.ProposerScoreBoost},
		{"REORG_HEAD_WEIGHT_THRESHOLD", &c.ReorgHeadWeightThreshold},
		{"REORG_PARENT_WEIGHT_THRESHOLD", &c.ReorgParentWeightThreshold},
		{"REORG_MAX_EPOCHS_SINCE_FINALIZATION", &c.ReorgMaxEpochsSinceFinalization},
		{"NUMBER_OF_CUSTODY_GROUPS", &c.NumberOfCustodyGroups},
		{"DATA_COLUMN_SIDECAR_SUBNET_COUNT", &c.DataColumnSidecarSubnetCount},
		{"SAMPLES_PER_SLOT", &c.SamplesPerSlot},
		{"CUSTODY_REQUIREMENT", &c.CustodyRequirement},
		{"VALIDATOR_CUSTODY_REQUIREMENT", &c.ValidatorCustodyRequirement},
		{"BALANCE_PER_ADDITIONAL_CUSTODY_GROUP", &c.BalancePerAdditionalCustodyGroup},
		{"MAXIMUM_GOSSIP_CLOCK_DISPARITY", &c.MaximumGossipClockDisparity},
		{"MIN_TRANSACTION_GAS", &c.MinTransactionGas},
		{"MAX_REQUEST_BLOCKS_DENEB", &c.MaxRequestBlocksDeneb},
		{"MIN_EPOCHS_FOR_DATA_COLUMN_SIDECARS_REQUESTS", &c.MinEpochsForDataColumnSidecarsRequests},
		{"MAX_REQUEST_PAYLOADS", &c.MaxRequestPayloads},
	} {
		if err := raw.decode(v.name, v.out); err != nil {
			return nil, err
		}
	}
	if c.NumberOfCustodyGroups == 0 || c.DataColumnSidecarSubnetCount == 0 || c.BalancePerAdditionalCustodyGroup == 0 || c.MinTransactionGas == 0 {
		return nil, errors.New("config: NUMBER_OF_CUSTODY_GROUPS, DATA_COLUMN_SIDECAR_SUBNET_COUNT, " +
			"BALANCE_PER_ADDITIONAL_CUSTODY_GROUP and MIN_TRANSACTION_GAS cannot be 0")
	}
	c.AttesterSlashingsDisabledEpoch = FarFutureEpoch
	const disabled = "ATTESTER_SLASHINGS_DISABLED_EPOCH"
	if _, ok := raw[disabled]; ok {
		if err := raw.decode(disabled, &c.AttesterSlashingsDisabledEpoch); err != nil {
			return nil, err
		}
	}
	// The configs of networks that start with Izar lack what it does not have, and older ones the threshold.
	const maxByzantineThreshold = 25
	c.ConfirmationByzantineThreshold = maxByzantineThreshold
	c.AggregateDueBPSGloas, c.SyncMessageDueBPSGloas, c.ContributionDueBPSGloas = 5000, 2500, 5000
	for name, out := range map[string]*uint64{
		"AGGREGATE_DUE_BPS_GLOAS": &c.AggregateDueBPSGloas, "SYNC_MESSAGE_DUE_BPS_GLOAS": &c.SyncMessageDueBPSGloas,
		"CONTRIBUTION_DUE_BPS_GLOAS": &c.ContributionDueBPSGloas, "CONFIRMATION_BYZANTINE_THRESHOLD": &c.ConfirmationByzantineThreshold,
	} {
		if _, ok := raw[name]; ok {
			if err := raw.decode(name, out); err != nil {
				return nil, err
			}
		}
	}
	if c.ConfirmationByzantineThreshold > maxByzantineThreshold {
		return nil, fmt.Errorf("config: CONFIRMATION_BYZANTINE_THRESHOLD is %d, more than %d", c.ConfirmationByzantineThreshold, maxByzantineThreshold)
	}
	// An unscheduled fork is skipped in the order check, as a devnet may leave out a fork
	// between two it runs.
	previous := Phase0
	for fork := range forkCount {
		// A network that does not know of a late fork has neither of its values.
		_, hasVersion := raw[fork.configName()+"_VERSION"]
		_, hasEpoch := raw[fork.configName()+"_EPOCH"]
		if fork > Gloas && !hasVersion && !hasEpoch {
			c.forks[fork].epoch = FarFutureEpoch
			continue
		}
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
	// The configs of networks without Izar may lack these.
	withIzar := c.forks[Izar].epoch != FarFutureEpoch
	for _, v := range []struct {
		name string
		out  *uint64
	}{
		{"UNREGISTERED_VALIDATOR_WITHDRAWABILITY_DELAY", &c.UnregisteredValidatorWithdrawabilityDelay},
		{"CORE_SIZE", &c.CoreSize},
		{"ORBIT_SIZE", &c.OrbitSize},
		{"ATTESTATION_SUBNET_COUNT_IZAR", &c.AttestationSubnetCountIzar},
	} {
		if _, ok := raw[v.name]; !ok && !withIzar {
			continue
		}
		if err := raw.decode(v.name, v.out); err != nil {
			return nil, err
		}
	}
	if withIzar && c.AttestationSubnetCountIzar == 0 {
		return nil, errors.New("config: ATTESTATION_SUBNET_COUNT_IZAR cannot be 0")
	}
	// The configs of networks that start later may lack these.
	if c.ForkAt(0) < Gloas {
		for _, v := range []struct {
			name string
			out  any
		}{
			{"CHURN_LIMIT_QUOTIENT", &c.ChurnLimitQuotient},
			{"MAX_PER_EPOCH_ACTIVATION_EXIT_CHURN_LIMIT", &c.MaxPerEpochActivationExitChurnLimit},
			{"ATTESTATION_DUE_BPS", &c.AttestationDueBPS},
			{"AGGREGATE_DUE_BPS", &c.AggregateDueBPS},
			{"SYNC_MESSAGE_DUE_BPS", &c.SyncMessageDueBPS},
			{"CONTRIBUTION_DUE_BPS", &c.ContributionDueBPS},
		} {
			if err := raw.decode(v.name, v.out); err != nil {
				return nil, err
			}
		}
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
	most, ok := p.values["MAX_BLOB_COMMITMENTS_PER_BLOCK"].(uint64)
	if !ok {
		return nil, fmt.Errorf("config: preset %s has no MAX_BLOB_COMMITMENTS_PER_BLOCK", presetBase)
	}
	// The spec forbids all three. With an epoch twice, which entry get_blob_parameters returns would
	// depend on sort order; an entry before Fulu would make NextForkEpoch report a digest change
	// that compute_fork_digest does not make.
	for i, entry := range c.blobSchedule {
		if entry.MaxBlobsPerBlock > most {
			return nil, fmt.Errorf("config: BLOB_SCHEDULE has %d blobs per block, more than %d", entry.MaxBlobsPerBlock, most)
		}
		if entry.Epoch < c.forks[Fulu].epoch {
			return nil, fmt.Errorf("config: BLOB_SCHEDULE has epoch %d, before Fulu", entry.Epoch)
		}
		if i > 0 && entry.Epoch == c.blobSchedule[i-1].Epoch {
			return nil, fmt.Errorf("config: BLOB_SCHEDULE has epoch %d twice", entry.Epoch)
		}
	}
	return c, nil
}

// Spec returns the values of the preset and of config.yaml by name, those that gean does not use
// included. As in the Beacon API, each is a string or a list of objects.
func (c *Config) Spec() map[string]any { return c.spec }

func specForm(n *yaml.Node) any {
	switch n.Kind {
	case yaml.MappingNode:
		object := map[string]any{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			object[n.Content[i].Value] = specForm(n.Content[i+1])
		}
		return object
	case yaml.SequenceNode:
		list := []any{}
		for _, item := range n.Content {
			list = append(list, specForm(item))
		}
		return list
	}
	return n.Value
}

// ScheduledFork is a fork that the network runs from an epoch on.
type ScheduledFork struct {
	Previous, Version Version
	Epoch             Epoch
}

// ForkSchedule returns the forks that have an epoch, in order.
func (c *Config) ForkSchedule() []ScheduledFork {
	previous := c.forks[Phase0].version
	schedule := []ScheduledFork{{previous, previous, 0}}
	for _, fork := range c.forks[Altair:] {
		if fork.epoch != FarFutureEpoch {
			schedule = append(schedule, ScheduledFork{previous, fork.version, fork.epoch})
			previous = fork.version
		}
	}
	return schedule
}

// SSZ encodes and decodes containers with the sizes of the network's preset.
func (c *Config) SSZ() *dynssz.DynSsz {
	return c.ssz
}

// ForkVersion is fork's version on the network.
func (c *Config) ForkVersion(fork Fork) Version {
	return c.forks[fork].version
}

// ForkEpoch is the epoch in which the network starts fork.
func (c *Config) ForkEpoch(fork Fork) Epoch {
	return c.forks[fork].epoch
}

// MinEpochsForBlockRequests returns how many epochs back a node must serve blocks and payloads.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/p2p-interface.md#modified-compute_min_epochs_for_block_requests
func (c *Config) MinEpochsForBlockRequests() Epoch {
	numerator := 3 * c.ChurnLimitQuotientGloas * c.ConsolidationChurnLimitQuotient
	denominator := 2*c.ConsolidationChurnLimitQuotient + 3*c.ChurnLimitQuotientGloas
	return Epoch(c.MinValidatorWithdrawabilityDelay + numerator/denominator/2)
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
