//go:build spectests

package spectest

import (
	"os"
	"path/filepath"
	"testing"

	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// supported is what gean runs. A case with no handler here skips as not implemented.
var supported = registry{
	forks: []string{"izar"},
	handlers: map[string]func(*testing.T, Case){
		"ssz_static": sszStatic,
		"epoch_processing/justification_and_finalization": processing(
			transition.ProcessJustificationAndFinalization),
		"epoch_processing/inactivity_updates":    processing(transition.ProcessInactivityUpdates),
		"epoch_processing/rewards_and_penalties": processing(transition.ProcessRewardsAndPenalties),
		"epoch_processing/participation_flag_updates": processing(
			func(_ *types.Config, s *izar.BeaconState) error {
				transition.ProcessParticipationFlagUpdates(s)
				return nil
			}),
		"epoch_processing/registry_updates":            processing(transition.ProcessRegistryUpdates),
		"epoch_processing/slashings":                   processing(transition.ProcessSlashings),
		"epoch_processing/effective_balance_updates":   processing(transition.ProcessEffectiveBalanceUpdates),
		"epoch_processing/slashings_reset":             processing(infallible(transition.ProcessSlashingsReset)),
		"epoch_processing/randao_mixes_reset":          processing(infallible(transition.ProcessRandaoMixesReset)),
		"epoch_processing/historical_summaries_update": processing(transition.ProcessHistoricalSummariesUpdate),
		"epoch_processing/proposer_lookahead":          processing(transition.ProcessProposerLookahead),
		"epoch_processing/builder_pending_payments":    processing(transition.ProcessBuilderPendingPayments),
		"epoch_processing/ptc_window":                  processing(transition.ProcessPTCWindow),
		"epoch_processing/attesting_set_update":        processing(transition.ProcessAttestingSetUpdate),
		"epoch_processing/pending_deposits":            processing(transition.ProcessPendingDeposits),
		"epoch_processing/pending_deposits_churn":      processing(transition.ProcessPendingDeposits),
		"operations/attestation":                       attestation,
		"operations/block_header":                      operation("block.ssz_snappy", transition.ProcessBlockHeader),
		"operations/withdrawals":                       processing(transition.ProcessWithdrawals),
		"rewards":                                      rewards,
	},
}

// infallible adapts a step that cannot fail to processing.
func infallible(step func(*types.Config, *izar.BeaconState)) func(*types.Config, *izar.BeaconState) error {
	return func(c *types.Config, s *izar.BeaconState) error {
		step(c, s)
		return nil
	}
}

// TestSpec runs the reference tests in spectests/, which make spec-tests downloads and stamps with the
// pinned commit, or in GEAN_SPEC_TESTS_DIR, which is taken as it is.
func TestSpec(t *testing.T) {
	root := os.Getenv("GEAN_SPEC_TESTS_DIR")
	stamp := ""
	if root == "" {
		commit, err := pin(filepath.Join("..", "..", "pins.env"), "CONSENSUS_SPECS_COMMIT")
		if err != nil {
			t.Fatal(err)
		}
		root, stamp = filepath.Join("..", "..", "spectests"), commit
	}
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	if problem := fixturesProblem(root, stamp); problem != "" {
		skipOrFail(t, problem)
	}
	supported.run(t, root, os.Stdout)
}
