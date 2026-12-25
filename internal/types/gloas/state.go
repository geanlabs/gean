package gloas

import (
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// Eth1Data is what a proposer sees of the deposit contract. No state transition rule uses what is voted for.
type Eth1Data struct {
	DepositRoot  types.Root
	DepositCount uint64
	BlockHash    types.Hash32
}

type BeaconState struct {
	GenesisTime                   uint64                          `ssz-index:"0"`
	GenesisValidatorsRoot         types.Root                      `ssz-index:"1"`
	Slot                          types.Slot                      `ssz-index:"2"`
	Fork                          izar.Fork                       `ssz-index:"3"`
	LatestBlockHeader             izar.BeaconBlockHeader          `ssz-index:"4"`
	BlockRoots                    []types.Root                    `ssz-index:"5" ssz-size:"8192" dynssz-size:"SLOTS_PER_HISTORICAL_ROOT"`
	StateRoots                    []types.Root                    `ssz-index:"6" ssz-size:"8192" dynssz-size:"SLOTS_PER_HISTORICAL_ROOT"`
	HistoricalRoots               []types.Root                    `ssz-index:"7" ssz-max:"16777216" dynssz-max:"HISTORICAL_ROOTS_LIMIT"`
	Eth1Data                      Eth1Data                        `ssz-index:"8"`
	Eth1DataVotes                 []Eth1Data                      `ssz-index:"9" ssz-max:"2048" dynssz-max:"EPOCHS_PER_ETH1_VOTING_PERIOD*SLOTS_PER_EPOCH"`
	Eth1DepositIndex              uint64                          `ssz-index:"10"`
	Validators                    []heze.Validator                `ssz-index:"11" ssz-type:"progressive-list"`
	Balances                      []types.Gwei                    `ssz-index:"12" ssz-type:"progressive-list"`
	RandaoMixes                   [][32]byte                      `ssz-index:"13" ssz-size:"65536" dynssz-size:"EPOCHS_PER_HISTORICAL_VECTOR"`
	Slashings                     []types.Gwei                    `ssz-index:"14" ssz-size:"8192" dynssz-size:"EPOCHS_PER_SLASHINGS_VECTOR"`
	PreviousEpochParticipation    []types.ParticipationFlags      `ssz-index:"15" ssz-type:"progressive-list"`
	CurrentEpochParticipation     []types.ParticipationFlags      `ssz-index:"16" ssz-type:"progressive-list"`
	JustificationBits             [1]byte                         `ssz-index:"17" ssz-type:"bitvector" ssz-bitsize:"4"`
	PreviousJustifiedCheckpoint   izar.Checkpoint                 `ssz-index:"18"`
	CurrentJustifiedCheckpoint    izar.Checkpoint                 `ssz-index:"19"`
	FinalizedCheckpoint           izar.Checkpoint                 `ssz-index:"20"`
	InactivityScores              []uint64                        `ssz-index:"21" ssz-type:"progressive-list"`
	CurrentSyncCommittee          heze.SyncCommittee              `ssz-index:"22"`
	NextSyncCommittee             heze.SyncCommittee              `ssz-index:"23"`
	LatestBlockHash               types.Hash32                    `ssz-index:"24"`
	NextWithdrawalIndex           types.WithdrawalIndex           `ssz-index:"25"`
	NextWithdrawalValidatorIndex  types.ValidatorIndex            `ssz-index:"26"`
	HistoricalSummaries           []izar.HistoricalSummary        `ssz-index:"27" ssz-max:"16777216" dynssz-max:"HISTORICAL_ROOTS_LIMIT"`
	DepositRequestsStartIndex     uint64                          `ssz-index:"28"`
	DepositBalanceToConsume       types.Gwei                      `ssz-index:"29"`
	ExitBalanceToConsume          types.Gwei                      `ssz-index:"30"`
	EarliestExitEpoch             types.Epoch                     `ssz-index:"31"`
	ConsolidationBalanceToConsume types.Gwei                      `ssz-index:"32"`
	EarliestConsolidationEpoch    types.Epoch                     `ssz-index:"33"`
	PendingDeposits               []izar.PendingDeposit           `ssz-index:"34" ssz-type:"progressive-list"`
	PendingPartialWithdrawals     []izar.PendingPartialWithdrawal `ssz-index:"35" ssz-type:"progressive-list"`
	PendingConsolidations         []izar.PendingConsolidation     `ssz-index:"36" ssz-type:"progressive-list"`
	ProposerLookahead             []types.ValidatorIndex          `ssz-index:"37" ssz-size:"64" dynssz-size:"(MIN_SEED_LOOKAHEAD+1)*SLOTS_PER_EPOCH"`
	Builders                      []heze.Builder                  `ssz-index:"38" ssz-type:"progressive-list"`
	NextWithdrawalBuilderIndex    types.BuilderIndex              `ssz-index:"39"`
	ExecutionPayloadAvailability  []byte                          `ssz-index:"40" ssz-type:"bitvector" ssz-bitsize:"8192" dynssz-bitsize:"SLOTS_PER_HISTORICAL_ROOT"`
	BuilderPendingPayments        []izar.BuilderPendingPayment    `ssz-index:"41" ssz-size:"64" dynssz-size:"2*SLOTS_PER_EPOCH"`
	BuilderPendingWithdrawals     []izar.BuilderPendingWithdrawal `ssz-index:"42" ssz-type:"progressive-list"`
	LatestExecutionPayloadBid     izar.ExecutionPayloadBid        `ssz-index:"43"`
	PayloadExpectedWithdrawals    []izar.Withdrawal               `ssz-index:"44" ssz-type:"progressive-list" ssz-max:"16" dynssz-max:"MAX_WITHDRAWALS_PER_PAYLOAD"`
	PTCWindow                     [][]types.ValidatorIndex        `ssz-index:"45" ssz-size:"96,512" dynssz-size:"(MIN_SEED_LOOKAHEAD+2)*SLOTS_PER_EPOCH,PTC_SIZE"`
}
