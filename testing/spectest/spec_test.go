//go:build spectests

package spectest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/state"
	"github.com/geanlabs/gean/internal/transition/heze"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	hezetypes "github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// supported is what gean runs. A case with no handler here skips as not implemented.
var supported = registry{
	forks: map[string]handlers{
		"altair": {
			"bls/eth_aggregate_pubkeys":     blsAggregatePubkeys,
			"bls/eth_fast_aggregate_verify": blsFastAggregateVerify,
		},
		"heze": {
			"ssz_static": sszStatic,
			"epoch_processing/justification_and_finalization": processing(heze.ProcessJustificationAndFinalization),
			"epoch_processing/inactivity_updates":             processing(heze.ProcessInactivityUpdates),
			"epoch_processing/rewards_and_penalties":          processing(heze.ProcessRewardsAndPenalties),
			"epoch_processing/registry_updates":               processing(heze.ProcessRegistryUpdates),
			"epoch_processing/slashings":                      processing(heze.ProcessSlashings),
			"epoch_processing/pending_deposits":               processing(heze.ProcessPendingDeposits),
			"epoch_processing/pending_deposits_churn":         processing(heze.ProcessPendingDeposits),
			"epoch_processing/pending_consolidations":         processing(heze.ProcessPendingConsolidations),
			"epoch_processing/builder_pending_payments":       processing(heze.ProcessBuilderPendingPayments),
			"epoch_processing/effective_balance_updates":      processing(heze.ProcessEffectiveBalanceUpdates),
			"epoch_processing/slashings_reset":                processing(heze.ProcessSlashingsReset),
			"epoch_processing/randao_mixes_reset":             processing(heze.ProcessRandaoMixesReset),
			"epoch_processing/historical_summaries_update":    processing(heze.ProcessHistoricalSummariesUpdate),
			"epoch_processing/participation_flag_updates":     processing(heze.ProcessParticipationFlagUpdates),
			"epoch_processing/sync_committee_updates":         processing(heze.ProcessSyncCommitteeUpdates),
			"epoch_processing/proposer_lookahead":             processing(heze.ProcessProposerLookahead),
			"epoch_processing/ptc_window": processing(func(c *types.Config, s *hezetypes.BeaconState) error {
				return heze.ProcessPTCWindow(c, new(heze.CommitteeCache), s)
			}),
			"sanity/slots": slots(func(c *types.Config, s *hezetypes.BeaconState, count types.Slot) error {
				return heze.ProcessSlots(c, state.NewHezeHasher(c), new(heze.CommitteeCache), s, s.Slot+count)
			}),
			"operations/attestation":                       hezeAttestation,
			"operations/withdrawals":                       processing(heze.ProcessWithdrawals),
			"operations/block_header":                      hezeOperation("block.ssz_snappy", (*heze.BlockProcessor).ProcessBlockHeader),
			"operations/proposer_slashing":                 hezeOperation("proposer_slashing.ssz_snappy", (*heze.BlockProcessor).ProcessProposerSlashing),
			"operations/attester_slashing":                 hezeOperation("attester_slashing.ssz_snappy", (*heze.BlockProcessor).ProcessAttesterSlashing),
			"operations/voluntary_exit":                    hezeOperation("voluntary_exit.ssz_snappy", (*heze.BlockProcessor).ProcessVoluntaryExit),
			"operations/voluntary_exit_churn":              hezeOperation("voluntary_exit.ssz_snappy", (*heze.BlockProcessor).ProcessVoluntaryExit),
			"operations/bls_to_execution_change":           hezeOperation("address_change.ssz_snappy", (*heze.BlockProcessor).ProcessBLSToExecutionChange),
			"operations/payload_attestation":               hezeOperation("payload_attestation.ssz_snappy", (*heze.BlockProcessor).ProcessPayloadAttestation),
			"operations/sync_aggregate":                    hezeOperation("sync_aggregate.ssz_snappy", (*heze.BlockProcessor).ProcessSyncAggregate),
			"operations/execution_payload_bid":             hezeOperation("execution_payload_bid.ssz_snappy", (*heze.BlockProcessor).ProcessExecutionPayloadBid),
			"operations/parent_execution_payload":          hezeOperation("block.ssz_snappy", (*heze.BlockProcessor).ProcessParentExecutionPayload),
			"operations/deposit_request":                   hezeOperation("deposit_request.ssz_snappy", (*heze.BlockProcessor).ProcessDepositRequest),
			"operations/withdrawal_request":                hezeOperation("withdrawal_request.ssz_snappy", (*heze.BlockProcessor).ProcessWithdrawalRequest),
			"operations/consolidation_request":             hezeOperation("consolidation_request.ssz_snappy", (*heze.BlockProcessor).ProcessConsolidationRequest),
			"operations/builder_deposit_request":           hezeOperation("builder_deposit_request.ssz_snappy", (*heze.BlockProcessor).ProcessBuilderDepositRequest),
			"operations/builder_exit_request":              hezeOperation("builder_exit_request.ssz_snappy", (*heze.BlockProcessor).ProcessBuilderExitRequest),
			"operations/validator_pq_registration_request": hezeOperation("validator_pq_registration_request.ssz_snappy", (*heze.BlockProcessor).ProcessValidatorPQRegistrationRequest),
			"operations/builder_pq_registration_request":   hezeOperation("builder_pq_registration_request.ssz_snappy", (*heze.BlockProcessor).ProcessBuilderPQRegistrationRequest),
			"sanity/blocks":                                blocks(hezeBlocks),
			"finality":                                     blocks(hezeBlocks),
			"random":                                       blocks(hezeBlocks),
			"rewards":                                      rewards(heze.GetFlagIndexDeltas, heze.GetInactivityPenaltyDeltas),
		},
		"izar": {
			"ssz_static": sszStatic,
			"fork":       upgrade,
			"transition": transitionToIzar,
			"epoch_processing/justification_and_finalization": processing(
				transition.ProcessJustificationAndFinalization),
			"epoch_processing/inactivity_updates":    processing(transition.ProcessInactivityUpdates),
			"epoch_processing/rewards_and_penalties": processing(transition.ProcessRewardsAndPenalties),
			"epoch_processing/participation_flag_updates": processing(
				transition.ProcessParticipationFlagUpdates),
			"epoch_processing/registry_updates":            processing(transition.ProcessRegistryUpdates),
			"epoch_processing/slashings":                   processing(transition.ProcessSlashings),
			"epoch_processing/effective_balance_updates":   processing(transition.ProcessEffectiveBalanceUpdates),
			"epoch_processing/slashings_reset":             processing(transition.ProcessSlashingsReset),
			"epoch_processing/randao_mixes_reset":          processing(transition.ProcessRandaoMixesReset),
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
			"operations/proposer_slashing":                 signedOperation("proposer_slashing.ssz_snappy", transition.ProcessProposerSlashing),
			"operations/attester_slashing":                 signedOperation("attester_slashing.ssz_snappy", transition.ProcessAttesterSlashing),
			"operations/execution_payload_bid":             signedOperation("execution_payload_bid.ssz_snappy", transition.ProcessExecutionPayloadBid),
			"operations/randao":                            operation("body.ssz_snappy", transition.ProcessRandao),
			"operations/parent_execution_payload":          operation("block.ssz_snappy", transition.ProcessParentExecutionPayload),
			"operations/deposit_request":                   operation("deposit_request.ssz_snappy", transition.ProcessDepositRequest),
			"operations/withdrawal_request":                operation("withdrawal_request.ssz_snappy", transition.ProcessWithdrawalRequest),
			"operations/consolidation_request":             operation("consolidation_request.ssz_snappy", transition.ProcessConsolidationRequest),
			"operations/builder_deposit_request":           operation("builder_deposit_request.ssz_snappy", transition.ProcessBuilderDepositRequest),
			"operations/builder_exit_request":              operation("builder_exit_request.ssz_snappy", transition.ProcessBuilderExitRequest),
			"sanity/blocks":                                blocks(izarBlocks),
			"sanity/slots": slots(func(c *types.Config, s *izar.BeaconState, count types.Slot) error {
				return transition.ProcessSlots(c, state.NewHasher(c), s, s.Slot+count)
			}),
			"fork_choice":                                  forkChoice,
			"networking/get_custody_groups":                custodyGroups,
			"networking/compute_columns_for_custody_group": custodyColumns,
			"networking/gossip_beacon_block": gossip(func(v *validate.Checker, m *izar.SignedBeaconBlock, at arrival) (*validate.Pending, error) {
				return v.BeaconBlock(m, at.timeMs)
			}),
			"networking/gossip_execution_payload_envelope": gossip(func(v *validate.Checker, m *izar.SignedExecutionPayloadEnvelope, _ arrival) (*validate.Pending, error) {
				return v.ExecutionPayloadEnvelope(m)
			}),
			"networking/gossip_data_column_sidecar": gossip(func(v *validate.Checker, m *izar.DataColumnSidecar, at arrival) (*validate.Pending, error) {
				return v.DataColumnSidecar(m, at.subnet, at.timeMs)
			}),
			"networking/gossip_beacon_attestation": gossip(func(v *validate.Checker, m *izar.SingleAttestation, at arrival) (*validate.Pending, error) {
				return v.Attestation(m, at.subnet, at.timeMs)
			}),
			"networking/gossip_payload_attestation_message": gossip(func(v *validate.Checker, m *izar.PayloadAttestationMessage, at arrival) (*validate.Pending, error) {
				return v.PayloadAttestationMessage(m, at.timeMs)
			}),
			"networking/gossip_execution_payload_bid": gossip(func(v *validate.Checker, m *izar.SignedExecutionPayloadBid, at arrival) (*validate.Pending, error) {
				return v.ExecutionPayloadBid(m, at.timeMs)
			}),
			"networking/gossip_proposer_preferences": gossip(func(v *validate.Checker, m *izar.SignedProposerPreferences, at arrival) (*validate.Pending, error) {
				return v.ProposerPreferences(m, at.timeMs)
			}),
			"networking/gossip_proposer_slashing": gossip(func(v *validate.Checker, m *izar.ProposerSlashing, _ arrival) (*validate.Pending, error) {
				return v.ProposerSlashing(m)
			}),
			"networking/gossip_attester_slashing": gossip(func(v *validate.Checker, m *izar.AttesterSlashing, _ arrival) (*validate.Pending, error) {
				return v.AttesterSlashing(m)
			}),
			"finality": blocks(izarBlocks),
			"random":   blocks(izarBlocks),
			"rewards":  rewards(transition.GetFlagIndexDeltas, transition.GetInactivityPenaltyDeltas),
		}},
	excluded: map[string]string{
		"networking/gossip_partial_data_column_sidecar": "gean does not take part in the partial column extension",
	},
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
