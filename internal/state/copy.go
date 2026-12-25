package state

import (
	"slices"

	"github.com/geanlabs/gean/internal/types/izar"
)

// Copy returns a state that the transition can change without changing s. The two share what the
// transition replaces but never writes into: each attesting set's members, each payload timeliness
// committee and the latest bid's commitments.
func Copy(s *izar.BeaconState) *izar.BeaconState {
	c := *s
	c.BlockRoots = slices.Clone(s.BlockRoots)
	c.StateRoots = slices.Clone(s.StateRoots)
	c.HistoricalRoots = slices.Clone(s.HistoricalRoots)
	c.Validators = slices.Clone(s.Validators)
	c.Balances = slices.Clone(s.Balances)
	c.RandaoMixes = slices.Clone(s.RandaoMixes)
	c.Slashings = slices.Clone(s.Slashings)
	c.PreviousEpochParticipation = slices.Clone(s.PreviousEpochParticipation)
	c.CurrentEpochParticipation = slices.Clone(s.CurrentEpochParticipation)
	c.InactivityScores = slices.Clone(s.InactivityScores)
	c.HistoricalSummaries = slices.Clone(s.HistoricalSummaries)
	c.PendingDeposits = slices.Clone(s.PendingDeposits)
	c.PendingPartialWithdrawals = slices.Clone(s.PendingPartialWithdrawals)
	c.PendingConsolidations = slices.Clone(s.PendingConsolidations)
	c.ProposerLookahead = slices.Clone(s.ProposerLookahead)
	c.Builders = slices.Clone(s.Builders)
	c.ExecutionPayloadAvailability = slices.Clone(s.ExecutionPayloadAvailability)
	c.BuilderPendingPayments = slices.Clone(s.BuilderPendingPayments)
	c.BuilderPendingWithdrawals = slices.Clone(s.BuilderPendingWithdrawals)
	c.PayloadExpectedWithdrawals = slices.Clone(s.PayloadExpectedWithdrawals)
	c.PTCWindow = slices.Clone(s.PTCWindow)
	c.AttestingSets = slices.Clone(s.AttestingSets)
	return &c
}
