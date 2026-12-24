package izar

import "github.com/geanlabs/gean/internal/types"

type Validator struct {
	Version                    uint8                  `ssz-index:"0"`
	Pubkey                     XMSSPubkey             `ssz-index:"1"`
	VRFRoot                    VRFRoot                `ssz-index:"2"`
	ExecutionAddress           types.ExecutionAddress `ssz-index:"3"`
	MaxEffectiveBalance        types.Gwei             `ssz-index:"4"`
	EffectiveBalance           types.Gwei             `ssz-index:"5"`
	Slashed                    bool                   `ssz-index:"6"`
	ActivationEligibilityEpoch types.Epoch            `ssz-index:"7"`
	ActivationEpoch            types.Epoch            `ssz-index:"8"`
	ExitEpoch                  types.Epoch            `ssz-index:"9"`
	WithdrawableEpoch          types.Epoch            `ssz-index:"10"`
}

type Builder struct {
	Pubkey            XMSSPubkey
	Version           uint8
	ExecutionAddress  types.ExecutionAddress
	Balance           types.Gwei
	DepositEpoch      types.Epoch
	WithdrawableEpoch types.Epoch
}

type HistoricalSummary struct {
	BlockSummaryRoot types.Root
	StateSummaryRoot types.Root
}

// PendingDeposit's public key and signature have the layout of a DepositRequest's.
type PendingDeposit struct {
	Pubkey                [48]byte
	WithdrawalCredentials [32]byte
	Amount                types.Gwei
	Signature             [96]byte
	Slot                  types.Slot
}

type PendingPartialWithdrawal struct {
	ValidatorIndex    types.ValidatorIndex
	Amount            types.Gwei
	WithdrawableEpoch types.Epoch
}

type PendingConsolidation struct {
	SourceIndex types.ValidatorIndex
	TargetIndex types.ValidatorIndex
}

type BuilderPendingWithdrawal struct {
	FeeRecipient types.ExecutionAddress
	Amount       types.Gwei
	BuilderIndex types.BuilderIndex
}

type BuilderPendingPayment struct {
	Weight        types.Gwei
	Withdrawal    BuilderPendingWithdrawal
	ProposerIndex types.ValidatorIndex
}

// AttestingSet is the validators that attest in Epoch: Core in core rank order, best first, and
// Orbit in index order, drawn from OrbitCandidateCount candidates.
type AttestingSet struct {
	Epoch               types.Epoch
	Core                []types.ValidatorIndex `ssz-type:"progressive-list" ssz-max:"16384" dynssz-max:"ATTESTING_SET_LIMIT"`
	Orbit               []types.ValidatorIndex `ssz-type:"progressive-list" ssz-max:"16384" dynssz-max:"ATTESTING_SET_LIMIT"`
	OrbitCandidateCount uint64
}

// BeaconState's gaps are the removed Eth1 data (8 to 10), sync committees (22 and 23), deposit
// requests start index (28) and PQ registrations (46 and 47).
type BeaconState struct {
	GenesisTime                   uint64                     `ssz-index:"0"`
	GenesisValidatorsRoot         types.Root                 `ssz-index:"1"`
	Slot                          types.Slot                 `ssz-index:"2"`
	Fork                          Fork                       `ssz-index:"3"`
	LatestBlockHeader             BeaconBlockHeader          `ssz-index:"4"`
	BlockRoots                    []types.Root               `ssz-index:"5" ssz-size:"8192" dynssz-size:"SLOTS_PER_HISTORICAL_ROOT"`
	StateRoots                    []types.Root               `ssz-index:"6" ssz-size:"8192" dynssz-size:"SLOTS_PER_HISTORICAL_ROOT"`
	HistoricalRoots               []types.Root               `ssz-index:"7" ssz-max:"16777216" dynssz-max:"HISTORICAL_ROOTS_LIMIT"`
	Validators                    []Validator                `ssz-index:"11" ssz-type:"progressive-list"`
	Balances                      []types.Gwei               `ssz-index:"12" ssz-type:"progressive-list"`
	RandaoMixes                   [][32]byte                 `ssz-index:"13" ssz-size:"65536" dynssz-size:"EPOCHS_PER_HISTORICAL_VECTOR"`
	Slashings                     []types.Gwei               `ssz-index:"14" ssz-size:"8192" dynssz-size:"EPOCHS_PER_SLASHINGS_VECTOR"`
	PreviousEpochParticipation    []types.ParticipationFlags `ssz-index:"15" ssz-type:"progressive-list"`
	CurrentEpochParticipation     []types.ParticipationFlags `ssz-index:"16" ssz-type:"progressive-list"`
	JustificationBits             [1]byte                    `ssz-index:"17" ssz-type:"bitvector" ssz-bitsize:"4"`
	PreviousJustifiedCheckpoint   Checkpoint                 `ssz-index:"18"`
	CurrentJustifiedCheckpoint    Checkpoint                 `ssz-index:"19"`
	FinalizedCheckpoint           Checkpoint                 `ssz-index:"20"`
	InactivityScores              []uint64                   `ssz-index:"21" ssz-type:"progressive-list"`
	LatestBlockHash               types.Hash32               `ssz-index:"24"`
	NextWithdrawalIndex           types.WithdrawalIndex      `ssz-index:"25"`
	NextWithdrawalValidatorIndex  types.ValidatorIndex       `ssz-index:"26"`
	HistoricalSummaries           []HistoricalSummary        `ssz-index:"27" ssz-max:"16777216" dynssz-max:"HISTORICAL_ROOTS_LIMIT"`
	DepositBalanceToConsume       types.Gwei                 `ssz-index:"29"`
	ExitBalanceToConsume          types.Gwei                 `ssz-index:"30"`
	EarliestExitEpoch             types.Epoch                `ssz-index:"31"`
	ConsolidationBalanceToConsume types.Gwei                 `ssz-index:"32"`
	EarliestConsolidationEpoch    types.Epoch                `ssz-index:"33"`
	PendingDeposits               []PendingDeposit           `ssz-index:"34" ssz-type:"progressive-list"`
	PendingPartialWithdrawals     []PendingPartialWithdrawal `ssz-index:"35" ssz-type:"progressive-list"`
	PendingConsolidations         []PendingConsolidation     `ssz-index:"36" ssz-type:"progressive-list"`
	ProposerLookahead             []types.ValidatorIndex     `ssz-index:"37" ssz-size:"64" dynssz-size:"(MIN_SEED_LOOKAHEAD+1)*SLOTS_PER_EPOCH"`
	Builders                      []Builder                  `ssz-index:"38" ssz-type:"progressive-list"`
	NextWithdrawalBuilderIndex    types.BuilderIndex         `ssz-index:"39"`
	ExecutionPayloadAvailability  []byte                     `ssz-index:"40" ssz-type:"bitvector" ssz-bitsize:"8192" dynssz-bitsize:"SLOTS_PER_HISTORICAL_ROOT"`
	BuilderPendingPayments        []BuilderPendingPayment    `ssz-index:"41" ssz-size:"64" dynssz-size:"2*SLOTS_PER_EPOCH"`
	BuilderPendingWithdrawals     []BuilderPendingWithdrawal `ssz-index:"42" ssz-type:"progressive-list"`
	LatestExecutionPayloadBid     ExecutionPayloadBid        `ssz-index:"43"`
	PayloadExpectedWithdrawals    []Withdrawal               `ssz-index:"44" ssz-type:"progressive-list" ssz-max:"16" dynssz-max:"MAX_WITHDRAWALS_PER_PAYLOAD"`
	PTCWindow                     [][]types.ValidatorIndex   `ssz-index:"45" ssz-size:"96,32" dynssz-size:"(MIN_SEED_LOOKAHEAD+2)*SLOTS_PER_EPOCH,PTC_SIZE_IZAR"`
	AttestingSets                 []AttestingSet             `ssz-index:"48" ssz-size:"3" dynssz-size:"ATTESTING_SET_EPOCHS"`
	CoreEntryBalance              types.Gwei                 `ssz-index:"49"`
}
