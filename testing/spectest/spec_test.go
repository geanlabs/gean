//go:build spectests

package spectest

import (
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/geanlabs/gean/internal/transition/fulu"
	"github.com/geanlabs/gean/internal/transition/gloas"
	"github.com/geanlabs/gean/internal/transition/heze"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	fulutypes "github.com/geanlabs/gean/internal/types/fulu"
	gloastypes "github.com/geanlabs/gean/internal/types/gloas"
	hezetypes "github.com/geanlabs/gean/internal/types/heze"
)

// supported is what gean runs. A case with no handler here skips as not implemented.
var supported = registry{
	forks: map[string]handlers{
		"altair": {
			"bls/eth_aggregate_pubkeys":     blsAggregatePubkeys,
			"bls/eth_fast_aggregate_verify": blsFastAggregateVerify,
		},
		"fulu": {
			"fork_choice":       forkChoice,
			"fast_confirmation": forkChoice,
			"sync/optimistic":   forkChoice,
			"ssz_static":        sszStatic,
			"epoch_processing/eth1_data_reset": processing(func(c *types.Config, s *fulutypes.BeaconState) error {
				gloas.ProcessEth1DataReset(c, s.Slot, &s.Eth1DataVotes)
				return nil
			}),
			"epoch_processing/justification_and_finalization": fuluProcessing(heze.ProcessJustificationAndFinalization),
			"epoch_processing/inactivity_updates":             fuluProcessing(heze.ProcessInactivityUpdates),
			"epoch_processing/rewards_and_penalties":          fuluProcessing(heze.ProcessRewardsAndPenalties),
			"epoch_processing/registry_updates":               fuluProcessing(heze.ProcessRegistryUpdates),
			"epoch_processing/slashings":                      fuluProcessing(heze.ProcessSlashings),
			"epoch_processing/pending_deposits":               fuluProcessing(heze.ProcessPendingDeposits),
			"epoch_processing/pending_consolidations":         fuluProcessing(heze.ProcessPendingConsolidations),
			"epoch_processing/effective_balance_updates":      fuluProcessing(heze.ProcessEffectiveBalanceUpdates),
			"epoch_processing/slashings_reset":                fuluProcessing(heze.ProcessSlashingsReset),
			"epoch_processing/randao_mixes_reset":             fuluProcessing(heze.ProcessRandaoMixesReset),
			"epoch_processing/historical_summaries_update":    fuluProcessing(heze.ProcessHistoricalSummariesUpdate),
			"epoch_processing/participation_flag_updates":     fuluProcessing(heze.ProcessParticipationFlagUpdates),
			"epoch_processing/sync_committee_updates":         fuluProcessing(heze.ProcessSyncCommitteeUpdates),
			"epoch_processing/proposer_lookahead":             fuluProcessing(heze.ProcessProposerLookahead),
			"sanity/slots":                                    slots,
			"operations/attestation": fuluOperation("attestation.ssz_snappy", func(p *heze.BlockProcessor, a *fulutypes.Attestation) error {
				vote := hezetypes.Attestation(*a)
				return p.ProcessAttestation(&vote, 0)
			}),
			"operations/withdrawals":       fuluOperation("execution_payload.ssz_snappy", fulu.ProcessWithdrawals),
			"operations/execution_payload": executionPayload,
			"operations/block_header":      blockHeader(func(b *fulutypes.BeaconBlock) (*hezetypes.BeaconBlock, any) { return b.Heze(), &b.Body }, sharedOfFulu),
			"operations/proposer_slashing": fuluOperation("proposer_slashing.ssz_snappy", (*heze.BlockProcessor).ProcessProposerSlashing),
			"operations/attester_slashing": fuluOperation("attester_slashing.ssz_snappy", func(p *heze.BlockProcessor, s *fulutypes.AttesterSlashing) error {
				return p.ProcessAttesterSlashing(s.Heze())
			}),
			"operations/voluntary_exit":          fuluOperation("voluntary_exit.ssz_snappy", (*heze.BlockProcessor).ProcessVoluntaryExit),
			"operations/bls_to_execution_change": fuluOperation("address_change.ssz_snappy", (*heze.BlockProcessor).ProcessBLSToExecutionChange),
			"operations/sync_aggregate":          fuluOperation("sync_aggregate.ssz_snappy", (*heze.BlockProcessor).ProcessSyncAggregate),
			"operations/deposit_request":         fuluOperation("deposit_request.ssz_snappy", (*heze.BlockProcessor).ProcessDepositRequest),
			"operations/withdrawal_request":      fuluOperation("withdrawal_request.ssz_snappy", (*heze.BlockProcessor).ProcessWithdrawalRequest),
			"operations/consolidation_request":   fuluOperation("consolidation_request.ssz_snappy", (*heze.BlockProcessor).ProcessConsolidationRequest),
			"sanity/blocks":                      blocks,
			"finality":                           blocks,
			"random":                             blocks,
			"rewards": rewards(func(c *types.Config, s *fulutypes.BeaconState, flag int) (rewards, penalties []types.Gwei, err error) {
				return heze.GetFlagIndexDeltas(c, s.Heze(), flag)
			}, func(c *types.Config, s *fulutypes.BeaconState) (rewards, penalties []types.Gwei, err error) {
				return heze.GetInactivityPenaltyDeltas(c, s.Heze())
			}),
		},
		"gloas": {
			"ssz_static": sszStatic,
			"fork":       upgrade(upgradeToGloas),
			"transition": transitionTo(types.Gloas),
			"epoch_processing/eth1_data_reset": processing(func(c *types.Config, s *gloastypes.BeaconState) error {
				gloas.ProcessEth1DataReset(c, s.Slot, &s.Eth1DataVotes)
				return nil
			}),
			"epoch_processing/justification_and_finalization": gloasProcessing(heze.ProcessJustificationAndFinalization),
			"epoch_processing/inactivity_updates":             gloasProcessing(heze.ProcessInactivityUpdates),
			"epoch_processing/rewards_and_penalties":          gloasProcessing(heze.ProcessRewardsAndPenalties),
			"epoch_processing/registry_updates":               gloasProcessing(heze.ProcessRegistryUpdates),
			"epoch_processing/slashings":                      gloasProcessing(heze.ProcessSlashings),
			"epoch_processing/pending_deposits":               gloasProcessing(heze.ProcessPendingDeposits),
			"epoch_processing/pending_deposits_churn":         gloasProcessing(heze.ProcessPendingDeposits),
			"epoch_processing/pending_consolidations":         gloasProcessing(heze.ProcessPendingConsolidations),
			"epoch_processing/builder_pending_payments":       gloasProcessing(heze.ProcessBuilderPendingPayments),
			"epoch_processing/effective_balance_updates":      gloasProcessing(heze.ProcessEffectiveBalanceUpdates),
			"epoch_processing/slashings_reset":                gloasProcessing(heze.ProcessSlashingsReset),
			"epoch_processing/randao_mixes_reset":             gloasProcessing(heze.ProcessRandaoMixesReset),
			"epoch_processing/historical_summaries_update":    gloasProcessing(heze.ProcessHistoricalSummariesUpdate),
			"epoch_processing/participation_flag_updates":     gloasProcessing(heze.ProcessParticipationFlagUpdates),
			"epoch_processing/sync_committee_updates":         gloasProcessing(heze.ProcessSyncCommitteeUpdates),
			"epoch_processing/proposer_lookahead":             gloasProcessing(heze.ProcessProposerLookahead),
			"epoch_processing/ptc_window": gloasProcessing(func(c *types.Config, s *hezetypes.BeaconState) error {
				return heze.ProcessPTCWindow(c, new(heze.CommitteeCache), s)
			}),
			"sanity/slots":                       slots,
			"operations/attestation":             voteOperation(gloasOperation),
			"operations/withdrawals":             gloasProcessing(heze.ProcessWithdrawals),
			"operations/block_header":            blockHeader(func(b *gloastypes.BeaconBlock) (*hezetypes.BeaconBlock, any) { return b.Heze(), &b.Body }, sharedOfGloas),
			"operations/proposer_slashing":       gloasOperation("proposer_slashing.ssz_snappy", (*heze.BlockProcessor).ProcessProposerSlashing),
			"operations/attester_slashing":       gloasOperation("attester_slashing.ssz_snappy", (*heze.BlockProcessor).ProcessAttesterSlashing),
			"operations/voluntary_exit":          gloasOperation("voluntary_exit.ssz_snappy", (*heze.BlockProcessor).ProcessVoluntaryExit),
			"operations/voluntary_exit_churn":    gloasOperation("voluntary_exit.ssz_snappy", (*heze.BlockProcessor).ProcessVoluntaryExit),
			"operations/bls_to_execution_change": gloasOperation("address_change.ssz_snappy", (*heze.BlockProcessor).ProcessBLSToExecutionChange),
			"operations/payload_attestation":     gloasOperation("payload_attestation.ssz_snappy", (*heze.BlockProcessor).ProcessPayloadAttestation),
			"operations/sync_aggregate":          gloasOperation("sync_aggregate.ssz_snappy", (*heze.BlockProcessor).ProcessSyncAggregate),
			"operations/execution_payload_bid":   gloasOperation("execution_payload_bid.ssz_snappy", (*heze.BlockProcessor).ProcessExecutionPayloadBid),
			"operations/parent_execution_payload": gloasOperation("block.ssz_snappy", func(p *heze.BlockProcessor, b *gloastypes.BeaconBlock) error {
				return p.ProcessParentExecutionPayload(b.Heze())
			}),
			"operations/deposit_request":         gloasOperation("deposit_request.ssz_snappy", (*heze.BlockProcessor).ProcessDepositRequest),
			"operations/withdrawal_request":      gloasOperation("withdrawal_request.ssz_snappy", (*heze.BlockProcessor).ProcessWithdrawalRequest),
			"operations/consolidation_request":   gloasOperation("consolidation_request.ssz_snappy", (*heze.BlockProcessor).ProcessConsolidationRequest),
			"operations/builder_deposit_request": gloasOperation("builder_deposit_request.ssz_snappy", (*heze.BlockProcessor).ProcessBuilderDepositRequest),
			"operations/builder_exit_request":    gloasOperation("builder_exit_request.ssz_snappy", (*heze.BlockProcessor).ProcessBuilderExitRequest),
			"sanity/blocks":                      blocks,
			"finality":                           blocks,
			"random":                             blocks,
			"fork_choice":                        forkChoice,
			"fast_confirmation":                  forkChoice,
			"rewards": rewards(func(c *types.Config, s *gloastypes.BeaconState, flag int) (rewards, penalties []types.Gwei, err error) {
				return heze.GetFlagIndexDeltas(c, s.Heze(), flag)
			}, func(c *types.Config, s *gloastypes.BeaconState) (rewards, penalties []types.Gwei, err error) {
				return heze.GetInactivityPenaltyDeltas(c, s.Heze())
			}),
		},
		"heze": {
			"ssz_static": sszStatic,
			"fork":       upgrade(upgradeToHeze),
			"transition": transitionTo(types.Heze),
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
			"sanity/slots":                                 slots,
			"operations/attestation":                       voteOperation(hezeOperation),
			"operations/withdrawals":                       processing(heze.ProcessWithdrawals),
			"operations/block_header":                      blockHeader(func(b *hezetypes.BeaconBlock) (*hezetypes.BeaconBlock, any) { return b, &b.Body }, sharedOfHeze),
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
			"sanity/blocks":                                blocks,
			"finality":                                     blocks,
			"random":                                       blocks,
			"fork_choice":                                  forkChoice,
			"fast_confirmation":                            forkChoice,
			"rewards":                                      rewards(heze.GetFlagIndexDeltas, heze.GetInactivityPenaltyDeltas),
		},
		"izar": {
			"ssz_static": sszStatic,
			"fork":       upgrade(transition.UpgradeToIzar),
			"transition": transitionTo(types.Izar),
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
			"operations/proposer_slashing":                 paidOperation("proposer_slashing.ssz_snappy", transition.ProcessProposerSlashing),
			"operations/attester_slashing":                 paidOperation("attester_slashing.ssz_snappy", transition.ProcessAttesterSlashing),
			"operations/execution_payload_bid":             signedOperation("execution_payload_bid.ssz_snappy", transition.ProcessExecutionPayloadBid),
			"operations/randao":                            operation("body.ssz_snappy", transition.ProcessRandao),
			"operations/parent_execution_payload":          operation("block.ssz_snappy", transition.ProcessParentExecutionPayload),
			"operations/deposit_request":                   operation("deposit_request.ssz_snappy", transition.ProcessDepositRequest),
			"operations/withdrawal_request":                operation("withdrawal_request.ssz_snappy", transition.ProcessWithdrawalRequest),
			"operations/consolidation_request":             operation("consolidation_request.ssz_snappy", transition.ProcessConsolidationRequest),
			"operations/builder_deposit_request":           operation("builder_deposit_request.ssz_snappy", transition.ProcessBuilderDepositRequest),
			"operations/builder_exit_request":              operation("builder_exit_request.ssz_snappy", transition.ProcessBuilderExitRequest),
			"sanity/blocks":                                blocks,
			"sanity/slots":                                 slots,
			"fork_choice":                                  forkChoice,
			"fast_confirmation":                            forkChoice,
			"finality":                                     blocks,
			"random":                                       blocks,
			"rewards":                                      rewards(transition.GetFlagIndexDeltas, transition.GetInactivityPenaltyDeltas),
		}},
	excluded: map[string]string{
		"light_client/sync":                              "gean serves light clients, and is not one itself",
		"networking/gossip_partial_data_column_sidecar":  "gean does not take part in the partial column extension",
		"fulu ssz_static/PartialDataColumnGroupID":       "gean does not take part in the partial column extension",
		"fulu ssz_static/PartialDataColumnHeader":        "gean does not take part in the partial column extension",
		"fulu ssz_static/PartialDataColumnPartsMetadata": "gean does not take part in the partial column extension",
		"fulu ssz_static/PartialDataColumnSidecar":       "gean does not take part in the partial column extension",
		"heze ssz_static/DepositData":                    "no deposits in blocks from Heze on",
		"izar ssz_static/DepositData":                    "no deposits in blocks from Heze on",
		"izar ssz_static/DepositMessage":                 "nobody signs one in Izar",
		"fulu fork":                                      "gean has no fork before Fulu",
		"fulu transition":                                "gean has no fork before Fulu",
		"fulu networking/gossip_beacon_block/gossip_beacon_block__reject_finalized_checkpoint_not_ancestor":               prunedBranch,
		"gloas networking/gossip_beacon_block/gossip_beacon_block__reject_finalized_checkpoint_not_ancestor":              prunedBranch,
		"heze networking/gossip_beacon_block/gossip_beacon_block__reject_finalized_checkpoint_not_ancestor":               prunedBranch,
		"fulu networking/gossip_data_column_sidecar/gossip_data_column_sidecar__reject_non_ancestor_finalized_checkpoint": prunedBranch,
		"izar networking/gossip_execution_payload_bid/gossip_execution_payload_bid__ignore_parent_block_hash_unknown":     "gean has the later rule, which wants the payload verified",
	},
}

// prunedBranch is why gean does not reject what builds on a branch that finality ruled out.
const prunedBranch = "gean drops such a branch, so its blocks are unknown and what builds on them is ignored"

func init() {
	for fork := types.Fulu; fork <= types.Izar; fork++ {
		maps.Copy(supported.forks[fork.String()], networking(fork))
	}
	maps.Copy(supported.forks["fulu"], lightClient)
	supported.forks["fulu"]["merkle_proof/single_merkle_proof"] = commitmentsProof
	maps.Copy(supported.forks["gloas"], lightClient)
	maps.Copy(supported.forks["heze"], lightClient)
}

// TestSpec runs the reference tests in spectests/, which make spec-tests downloads and stamps with the
// pinned commits, or in GEAN_SPEC_TESTS_DIR, which is taken as it is.
func TestSpec(t *testing.T) {
	root := os.Getenv("GEAN_SPEC_TESTS_DIR")
	stamp := ""
	if root == "" {
		pins := filepath.Join("..", "..", "pins.env")
		commit, err := pin(pins, "CONSENSUS_SPECS_COMMIT")
		if err != nil {
			t.Fatal(err)
		}
		izar, err := pin(pins, "IZAR_SPECS_COMMIT")
		if err != nil {
			t.Fatal(err)
		}
		root, stamp = filepath.Join("..", "..", "spectests"), commit+"-"+izar
	}
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	if problem := fixturesProblem(root, stamp); problem != "" {
		skipOrFail(t, problem)
	}
	supported.run(t, root, os.Stdout)
}
