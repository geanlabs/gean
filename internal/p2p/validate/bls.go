package validate

import (
	"fmt"
	"slices"

	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/transition/heze"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	hezetypes "github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// The topics of this file end with Izar.

type (
	committeeVote struct {
		data      izar.AttestationData
		committee uint64
	}
	syncVote struct {
		slot  types.Slot
		voter types.ValidatorIndex
		part  uint64
	}
	syncPart struct {
		slot  types.Slot
		block types.Root
		part  uint64
	}
	// seenBits has the voters of the aggregates that were seen of one vote.
	seenBits [][]byte
)

// covers reports whether one of the aggregates seen has all the voters of another.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/p2p-interface.md#is_non_strict_superset
func (seen seenBits) covers(voters []byte) bool {
	return slices.ContainsFunc(seen, func(prior []byte) bool {
		if len(prior) != len(voters) {
			return false
		}
		for i := range voters {
			if voters[i]&^prior[i] != 0 {
				return false
			}
		}
		return true
	})
}

// markAggregate records an aggregate and who made it, unless it adds nothing to what was seen.
func markAggregate[A, V comparable](aggregators map[A]bool, by A, aggregates map[V]seenBits, vote V, voters []byte) error {
	if aggregates[vote].covers(voters) {
		return ErrSeen
	}
	if err := mark(aggregators, by); err != nil {
		return err
	}
	aggregates[vote] = append(aggregates[vote], voters)
	return nil
}

// AggregateAndProof checks a message of the beacon_aggregate_and_proof topic.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/p2p-interface.md#modified-beacon_aggregate_and_proof
func (c *Checker) AggregateAndProof(signed *hezetypes.SignedAggregateAndProof, nowMs uint64) (*Pending, error) {
	return c.aggregateAndProof(signed, &signed.Message, nowMs)
}

// FuluAggregateAndProof is AggregateAndProof for one of Fulu.
func (c *Checker) FuluAggregateAndProof(signed *fulu.SignedAggregateAndProof, nowMs uint64) (*Pending, error) {
	return c.aggregateAndProof(signed.Heze(), &signed.Message, nowMs)
}

// aggregateAndProof takes what the aggregator signed as its fork has it.
func (c *Checker) aggregateAndProof(signed *hezetypes.SignedAggregateAndProof, message any, nowMs uint64) (*Pending, error) {
	aggregator, aggregate := signed.Message.AggregatorIndex, &signed.Message.Aggregate
	index, count := uint64(0), 0
	for i := range 8 * uint64(len(aggregate.CommitteeBits)) {
		if transition.Bit(aggregate.CommitteeBits, i) {
			index = i
			count++
		}
	}
	if count != 1 {
		return nil, reject("aggregate of %d committees", count)
	}
	data := &aggregate.Data
	key, aggregatorKey := committeeVote{*data, index}, epochVote{data.Target.Epoch, aggregator}
	if c.aggregators[aggregatorKey] || c.aggregates[key].covers(aggregate.AggregationBits) {
		return nil, ErrSeen
	}
	s, committees, err := c.committeesOf(data, false, nowMs)
	if err != nil {
		return nil, err
	}
	attestation := &versioned.Attestation{BLS: aggregate}
	if _, err := c.rules.CheckAttestation(s, attestation, nil); err != nil {
		return nil, rejection{err}
	}
	if !slices.Contains(committees[index], aggregator) {
		return nil, reject("aggregator %d is not in committee %d of slot %d", aggregator, index, data.Slot)
	}
	if !heze.IsAggregator(uint64(len(committees[index])), signed.Message.SelectionProof) {
		return nil, reject("validator %d is not selected to aggregate", aggregator)
	}
	if err := c.checkAttestedPayload(data); err != nil {
		return nil, err
	}
	return &Pending{
		Verify: func() error {
			if err := heze.VerifyAggregator(c.config, s.AsHeze(), signed, message, c.verify.BLS); err != nil {
				return err
			}
			_, err := c.rules.CheckAttestation(s, attestation, &c.verify)
			return err
		},
		Accept: func() error {
			return markAggregate(c.aggregators, aggregatorKey, c.aggregates, key, aggregate.AggregationBits)
		},
	}, nil
}

// VoluntaryExit checks a message of the voluntary_exit topic.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/electra/p2p-interface.md#modified-voluntary_exit
func (c *Checker) VoluntaryExit(signed *hezetypes.SignedVoluntaryExit, nowMs uint64) (*Pending, error) {
	index, epoch := signed.Message.ValidatorIndex, signed.Message.Epoch
	if c.exits[index] {
		return nil, ErrSeen
	}
	if !c.epochStarted(epoch, nowMs) {
		return nil, fmt.Errorf("exit of future epoch %d", epoch)
	}
	state, err := c.head(false)
	if err != nil {
		return nil, err
	}
	s := state.AsHeze()
	if uint64(index) >= uint64(len(s.Validators)) {
		return nil, reject("exit of unknown validator %d", index)
	}
	v, current := &s.Validators[index], types.Epoch(uint64(s.Slot)/c.config.SlotsPerEpoch)
	switch {
	case v.ExitEpoch != types.FarFutureEpoch:
		return nil, fmt.Errorf("validator %d is exiting already", index)
	case v.ActivationEpoch > current || uint64(current-v.ActivationEpoch) < c.config.ShardCommitteePeriod:
		return nil, reject("validator %d is not active for long enough to exit", index)
	}
	pending, err := heze.GetPendingBalanceToWithdraw(s, index)
	if err != nil {
		return nil, err
	}
	if pending != 0 {
		return nil, fmt.Errorf("validator %d has pending withdrawals", index)
	}
	return &Pending{
		Verify: func() error { return heze.VerifyVoluntaryExitSignature(c.config, s, signed, c.verify.BLS) },
		Accept: func() error { return mark(c.exits, index) },
	}, nil
}

// BLSToExecutionChange checks a message of the bls_to_execution_change topic.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/capella/p2p-interface.md#new-bls_to_execution_change
func (c *Checker) BLSToExecutionChange(signed *hezetypes.SignedBLSToExecutionChange) (*Pending, error) {
	index := signed.Message.ValidatorIndex
	if c.credentialChanges[index] {
		return nil, ErrSeen
	}
	state, err := c.head(false)
	if err != nil {
		return nil, err
	}
	s := state.AsHeze()
	if err := heze.CheckBLSToExecutionChange(s, &signed.Message); err != nil {
		return nil, rejection{err}
	}
	return &Pending{
		Verify: func() error { return heze.VerifyBLSToExecutionChangeSignature(c.config, s, signed, c.verify.BLS) },
		Accept: func() error { return mark(c.credentialChanges, index) },
	}, nil
}

// syncState returns the head's state for the check of a sync committee's message of slot.
func (c *Checker) syncState(slot types.Slot, nowMs uint64) (*hezetypes.BeaconState, error) {
	if !c.within(slot, 1, nowMs) {
		return nil, fmt.Errorf("sync committee message of slot %d is not of the current one", slot)
	}
	s, err := c.head(false)
	if err != nil {
		return nil, err
	}
	return s.AsHeze(), nil
}

// SyncCommitteeMessage checks a message of a sync_committee topic.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/altair/p2p-interface.md#new-sync_committee_subnet_id
func (c *Checker) SyncCommitteeMessage(message *hezetypes.SyncCommitteeMessage, subnet, nowMs uint64) (*Pending, error) {
	index := message.ValidatorIndex
	key := syncVote{message.Slot, index, subnet}
	if c.syncMessages[key] {
		return nil, ErrSeen
	}
	s, err := c.syncState(message.Slot, nowMs)
	if err != nil {
		return nil, err
	}
	if uint64(index) >= uint64(len(s.Validators)) {
		return nil, reject("sync committee message of unknown validator %d", index)
	}
	if !slices.Contains(heze.SyncSubcommittee(c.config, s, message.Slot, subnet), s.Validators[index].Pubkey) {
		return nil, reject("validator %d is not in part %d of the sync committee", index, subnet)
	}
	return &Pending{
		Verify: func() error { return heze.VerifySyncCommitteeMessage(c.config, s, message, c.verify.BLS) },
		Accept: func() error { return mark(c.syncMessages, key) },
	}, nil
}

// syncSubnets returns the subnets of the parts of the sync committee that a message's validator is in.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/altair/validator.md#broadcast-sync-committee-message
func (c *Checker) syncSubnets(message *hezetypes.SyncCommitteeMessage, nowMs uint64) ([]uint64, error) {
	s, err := c.syncState(message.Slot, nowMs)
	if err != nil {
		return nil, err
	}
	index := message.ValidatorIndex
	if uint64(index) >= uint64(len(s.Validators)) {
		return nil, reject("sync committee message of unknown validator %d", index)
	}
	var subnets []uint64
	for subnet := range uint64(heze.SyncCommitteeSubnetCount) {
		if slices.Contains(heze.SyncSubcommittee(c.config, s, message.Slot, subnet), s.Validators[index].Pubkey) {
			subnets = append(subnets, subnet)
		}
	}
	if len(subnets) == 0 {
		return nil, reject("validator %d is not in the sync committee", index)
	}
	return subnets, nil
}

// ContributionAndProof checks a message of the sync_committee_contribution_and_proof topic.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/altair/p2p-interface.md#new-sync_committee_contribution_and_proof
func (c *Checker) ContributionAndProof(signed *hezetypes.SignedContributionAndProof, nowMs uint64) (*Pending, error) {
	aggregator, contribution := signed.Message.AggregatorIndex, &signed.Message.Contribution
	part := contribution.SubcommitteeIndex
	key, aggregatorKey := syncPart{contribution.Slot, contribution.BeaconBlockRoot, part}, syncVote{contribution.Slot, aggregator, part}
	if c.contributionAggregators[aggregatorKey] || c.contributions[key].covers(contribution.AggregationBits) {
		return nil, ErrSeen
	}
	s, err := c.syncState(contribution.Slot, nowMs)
	if err != nil {
		return nil, err
	}
	switch {
	case part >= heze.SyncCommitteeSubnetCount:
		return nil, reject("part %d of the sync committee", part)
	case !slices.ContainsFunc(contribution.AggregationBits, func(b byte) bool { return b != 0 }):
		return nil, reject("contribution of nobody")
	case !heze.IsSyncCommitteeAggregator(c.config, signed.Message.SelectionProof):
		return nil, reject("validator %d is not selected to aggregate", aggregator)
	case uint64(aggregator) >= uint64(len(s.Validators)):
		return nil, reject("unknown aggregator %d", aggregator)
	case !slices.Contains(heze.SyncSubcommittee(c.config, s, contribution.Slot, part), s.Validators[aggregator].Pubkey):
		return nil, reject("aggregator %d is not in part %d of the sync committee", aggregator, part)
	}
	return &Pending{
		Verify: func() error { return heze.VerifyContributionAndProof(c.config, s, signed, c.verify.BLS) },
		Accept: func() error {
			return markAggregate(c.contributionAggregators, aggregatorKey, c.contributions, key, contribution.AggregationBits)
		},
	}, nil
}
