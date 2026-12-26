package fulu

import (
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

type BeaconState struct {
	GenesisTime                   uint64
	GenesisValidatorsRoot         types.Root
	Slot                          types.Slot
	Fork                          izar.Fork
	LatestBlockHeader             izar.BeaconBlockHeader
	BlockRoots                    []types.Root `ssz-size:"8192" dynssz-size:"SLOTS_PER_HISTORICAL_ROOT"`
	StateRoots                    []types.Root `ssz-size:"8192" dynssz-size:"SLOTS_PER_HISTORICAL_ROOT"`
	HistoricalRoots               []types.Root `ssz-max:"16777216" dynssz-max:"HISTORICAL_ROOTS_LIMIT"`
	Eth1Data                      gloas.Eth1Data
	Eth1DataVotes                 []gloas.Eth1Data `ssz-max:"2048" dynssz-max:"EPOCHS_PER_ETH1_VOTING_PERIOD*SLOTS_PER_EPOCH"`
	Eth1DepositIndex              uint64
	Validators                    []heze.Validator           `ssz-max:"1099511627776" dynssz-max:"VALIDATOR_REGISTRY_LIMIT"`
	Balances                      []types.Gwei               `ssz-max:"1099511627776" dynssz-max:"VALIDATOR_REGISTRY_LIMIT"`
	RandaoMixes                   [][32]byte                 `ssz-size:"65536" dynssz-size:"EPOCHS_PER_HISTORICAL_VECTOR"`
	Slashings                     []types.Gwei               `ssz-size:"8192" dynssz-size:"EPOCHS_PER_SLASHINGS_VECTOR"`
	PreviousEpochParticipation    []types.ParticipationFlags `ssz-max:"1099511627776" dynssz-max:"VALIDATOR_REGISTRY_LIMIT"`
	CurrentEpochParticipation     []types.ParticipationFlags `ssz-max:"1099511627776" dynssz-max:"VALIDATOR_REGISTRY_LIMIT"`
	JustificationBits             [1]byte                    `ssz-type:"bitvector" ssz-bitsize:"4"`
	PreviousJustifiedCheckpoint   izar.Checkpoint
	CurrentJustifiedCheckpoint    izar.Checkpoint
	FinalizedCheckpoint           izar.Checkpoint
	InactivityScores              []uint64 `ssz-max:"1099511627776" dynssz-max:"VALIDATOR_REGISTRY_LIMIT"`
	CurrentSyncCommittee          heze.SyncCommittee
	NextSyncCommittee             heze.SyncCommittee
	LatestExecutionPayloadHeader  ExecutionPayloadHeader
	NextWithdrawalIndex           types.WithdrawalIndex
	NextWithdrawalValidatorIndex  types.ValidatorIndex
	HistoricalSummaries           []izar.HistoricalSummary `ssz-max:"16777216" dynssz-max:"HISTORICAL_ROOTS_LIMIT"`
	DepositRequestsStartIndex     uint64
	DepositBalanceToConsume       types.Gwei
	ExitBalanceToConsume          types.Gwei
	EarliestExitEpoch             types.Epoch
	ConsolidationBalanceToConsume types.Gwei
	EarliestConsolidationEpoch    types.Epoch
	PendingDeposits               []izar.PendingDeposit           `ssz-max:"134217728" dynssz-max:"PENDING_DEPOSITS_LIMIT"`
	PendingPartialWithdrawals     []izar.PendingPartialWithdrawal `ssz-max:"134217728" dynssz-max:"PENDING_PARTIAL_WITHDRAWALS_LIMIT"`
	PendingConsolidations         []izar.PendingConsolidation     `ssz-max:"262144" dynssz-max:"PENDING_CONSOLIDATIONS_LIMIT"`
	ProposerLookahead             []types.ValidatorIndex          `ssz-size:"64" dynssz-size:"(MIN_SEED_LOOKAHEAD+1)*SLOTS_PER_EPOCH"`
}
