package validator

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"github.com/geanlabs/gean/internal/transition/heze"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	hezetypes "github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// What is here is of the forks before Izar, where some validators aggregate the signatures of others.

// subscribe finds out which attesters aggregate the votes of their committees, and has the node join the subnets for it.
func (c *client) subscribe(ctx context.Context, slot types.Slot) error {
	epoch := c.epoch(slot)
	c.mu.Lock()
	before := c.proofs
	c.mu.Unlock()
	proofs := map[duty]types.BLSSignature{}
	var unsigned []duty
	var requests []request
	attesters, syncs := []map[string]any{}, []map[string]any{}
	for _, e := range []types.Epoch{epoch, epoch + 1} {
		duties := c.duties(e)
		if duties == nil || c.config.ForkAt(e) == types.Izar {
			continue
		}
		for _, list := range duties.attesters {
			for _, one := range list {
				if proof, ok := before[one]; ok {
					proofs[one] = proof
					continue
				}
				unsigned = append(unsigned, one)
				requests = append(requests, request{one.Validator, one.Slot})
			}
		}
		for _, one := range duties.sync {
			syncs = append(syncs, map[string]any{
				"validator_index": decimal(one.Validator), "sync_committee_indices": one.Places, "until_epoch": decimal(e + 1),
			})
		}
	}
	var errs []error
	for i, signed := range c.sign(c.config.ForkAt(epoch), requests...) {
		if signed.err != nil {
			errs = append(errs, fmt.Errorf("validator %d: %w", unsigned[i].Validator, signed.err))
			continue
		}
		proofs[unsigned[i]] = signed.bls
	}
	c.mu.Lock()
	c.proofs = proofs
	c.mu.Unlock()
	for one, proof := range proofs {
		if one.Slot > slot {
			attesters = append(attesters, map[string]any{
				"validator_index": decimal(one.Validator), "committee_index": decimal(one.Committee), "committees_at_slot": decimal(one.Committees),
				"slot": decimal(one.Slot), "is_aggregator": heze.IsAggregator(one.Length, proof),
			})
		}
	}
	everywhere := func(path string, body any) error {
		_, err := c.nodes.everywhere(ctx, func(ctx context.Context, n *beaconNode) error { return n.json(ctx, "POST", path, body, nil) })
		return err
	}
	if len(attesters) > 0 {
		errs = append(errs, everywhere("/eth/v1/validator/beacon_committee_subscriptions", attesters))
	}
	if len(syncs) > 0 {
		errs = append(errs, everywhere("/eth/v1/validator/sync_committee_subscriptions", syncs))
	}
	return errors.Join(errs...)
}

// aggregate sends the votes for data of the committees that one of the attesters aggregates for.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/validator.md#attestation-aggregation
func (c *client) aggregate(ctx context.Context, slot types.Slot, data *izar.AttestationData, attesters []duty) error {
	fork := c.config.ForkAt(c.epoch(slot))
	c.mu.Lock()
	proofs := c.proofs
	c.mu.Unlock()
	attesters = slices.DeleteFunc(slices.Clone(attesters), func(one duty) bool {
		proof, ok := proofs[one]
		return !ok || !heze.IsAggregator(one.Length, proof)
	})
	if fork == types.Izar || len(attesters) == 0 {
		return nil
	}
	if !c.sleepUntil(ctx, c.dueAt(slot, c.config.DeadlinesAt(c.epoch(slot)).Aggregate)) {
		return ctx.Err()
	}
	root, err := c.config.SSZ().HashTreeRoot(data)
	if err != nil {
		return err
	}
	var errs []error
	aggregates := map[types.CommitteeIndex]*hezetypes.Attestation{}
	var signed []*hezetypes.SignedAggregateAndProof
	var requests []request
	for _, one := range attesters {
		aggregate, asked := aggregates[one.Committee]
		if !asked {
			path := fmt.Sprintf("/eth/v2/validator/aggregate_attestation?attestation_data_root=0x%x&slot=%d&committee_index=%d", root, slot, one.Committee)
			aggregate, err = ask(ctx, c.nodes, query{toSign: true}, func(ctx context.Context, n *beaconNode) (*hezetypes.Attestation, error) {
				aggregate := new(hezetypes.Attestation)
				ok, err := n.container(ctx, "GET", path, aggregate)
				if err == nil && (!ok || aggregate.Data != *data) {
					err = &statusError{"GET " + path, http.StatusNoContent, "no aggregate of the committee"}
				}
				return aggregate, err
			})
			if err != nil {
				errs = append(errs, err)
			}
			aggregates[one.Committee] = aggregate
		}
		if aggregate == nil {
			continue
		}
		message := &hezetypes.SignedAggregateAndProof{Message: hezetypes.AggregateAndProof{
			AggregatorIndex: one.Validator, Aggregate: *aggregate, SelectionProof: proofs[one],
		}}
		var toSign any = &message.Message
		if fork == types.Fulu {
			toSign = &fulu.NewSignedAggregateAndProof(message).Message
		}
		signed, requests = append(signed, message), append(requests, request{one.Validator, toSign})
	}
	var messages []any
	for i, result := range c.sign(fork, requests...) {
		if result.err != nil {
			errs = append(errs, fmt.Errorf("aggregator %d: %w", requests[i].validator, result.err))
			continue
		}
		signed[i].Signature = result.bls
		messages = append(messages, signed[i])
	}
	return errors.Join(append(errs, c.send(ctx, "aggregate", "/eth/v2/validator/aggregate_and_proofs", fork, messages))...)
}

// signHead signs the head with the members of the sync committee, once the slot's block is there or late, and sends the
// signatures of the parts of the committee that one of the validators aggregates for.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/altair/validator.md#sync-committees
func (c *client) signHead(ctx context.Context, slot types.Slot) error {
	fork := c.config.ForkAt(c.epoch(slot))
	// The signatures are for the block of the next slot.
	duties := c.duties(c.epoch(slot + 1))
	if duties == nil || len(duties.sync) == 0 {
		return nil
	}
	wait := func(n *beaconNode) {
		c.await(ctx, n, "head", slot, c.dueAt(slot, c.config.DeadlinesAt(c.epoch(slot)).SyncMessage))
	}
	head, err := ask(ctx, c.nodes, query{toSign: true, wait: wait}, func(ctx context.Context, n *beaconNode) (types.Root, error) { return n.head(ctx) })
	if err != nil {
		return err
	}
	var errs []error
	var signed []*hezetypes.SyncCommitteeMessage
	var requests []request
	for _, one := range duties.sync {
		message := &hezetypes.SyncCommitteeMessage{Slot: slot, BeaconBlockRoot: head, ValidatorIndex: one.Validator}
		signed, requests = append(signed, message), append(requests, request{one.Validator, message})
	}
	var messages []any
	for i, result := range c.sign(fork, requests...) {
		if result.err != nil {
			errs = append(errs, fmt.Errorf("validator %d: %w", requests[i].validator, result.err))
			continue
		}
		signed[i].Signature = result.bls
		messages = append(messages, signed[i])
	}
	errs = append(errs, c.send(ctx, "sync_message", "/eth/v1/beacon/pool/sync_committees", fork, messages))
	return errors.Join(append(errs, c.contribute(ctx, slot, head, duties.sync))...)
}

func (c *client) contribute(ctx context.Context, slot types.Slot, head types.Root, members []syncDuty) error {
	fork := c.config.ForkAt(c.epoch(slot))
	var selections []request
	for _, one := range members {
		parts := map[uint64]bool{}
		for _, place := range one.Places {
			position, err := strconv.ParseUint(place, 10, 64)
			if err != nil {
				return fmt.Errorf("validator %d has place %q in the sync committee", one.Validator, place)
			}
			if part := position / (c.config.SyncCommitteeSize / heze.SyncCommitteeSubnetCount); !parts[part] {
				parts[part] = true
				selections = append(selections, request{one.Validator, &heze.SyncAggregatorSelection{Slot: slot, SubcommitteeIndex: part}})
			}
		}
	}
	var errs []error
	var chosen []*hezetypes.SignedContributionAndProof
	for i, result := range c.sign(fork, selections...) {
		if result.err != nil {
			errs = append(errs, fmt.Errorf("validator %d: %w", selections[i].validator, result.err))
			continue
		}
		if heze.IsSyncCommitteeAggregator(c.config, result.bls) {
			message := &hezetypes.SignedContributionAndProof{Message: hezetypes.ContributionAndProof{
				AggregatorIndex: selections[i].validator, SelectionProof: result.bls,
			}}
			message.Message.Contribution.SubcommitteeIndex = selections[i].object.(*heze.SyncAggregatorSelection).SubcommitteeIndex //nolint:forcetypeassert // It is made above.
			chosen = append(chosen, message)
		}
	}
	if len(chosen) == 0 {
		return errors.Join(errs...)
	}
	if !c.sleepUntil(ctx, c.dueAt(slot, c.config.DeadlinesAt(c.epoch(slot)).Contribution)) {
		return ctx.Err()
	}
	contributions := map[uint64]*hezetypes.SyncCommitteeContribution{}
	var signed []*hezetypes.SignedContributionAndProof
	var requests []request
	for _, message := range chosen {
		part := message.Message.Contribution.SubcommitteeIndex
		contribution, asked := contributions[part]
		if !asked {
			path := fmt.Sprintf("/eth/v1/validator/sync_committee_contribution?slot=%d&subcommittee_index=%d&beacon_block_root=0x%x", slot, part, head)
			var err error
			contribution, err = ask(ctx, c.nodes, query{toSign: true}, func(ctx context.Context, n *beaconNode) (*hezetypes.SyncCommitteeContribution, error) {
				contribution := new(hezetypes.SyncCommitteeContribution)
				ok, err := n.container(ctx, "GET", path, contribution)
				if err == nil && (!ok || contribution.Slot != slot || contribution.SubcommitteeIndex != part || contribution.BeaconBlockRoot != head) {
					err = &statusError{"GET " + path, http.StatusNoContent, "no contribution of the part"}
				}
				return contribution, err
			})
			if err != nil {
				errs = append(errs, err)
			}
			contributions[part] = contribution
		}
		if contribution == nil {
			continue
		}
		message.Message.Contribution = *contribution
		signed, requests = append(signed, message), append(requests, request{message.Message.AggregatorIndex, &message.Message})
	}
	var messages []any
	for i, result := range c.sign(fork, requests...) {
		if result.err != nil {
			errs = append(errs, fmt.Errorf("validator %d: %w", requests[i].validator, result.err))
			continue
		}
		signed[i].Signature = result.bls
		messages = append(messages, signed[i])
	}
	return errors.Join(append(errs, c.send(ctx, "contribution", "/eth/v1/validator/contribution_and_proofs", fork, messages))...)
}

// send submits messages of a kind, if there are any, and counts them.
func (c *client) send(ctx context.Context, kind, path string, fork types.Fork, messages []any) error {
	if len(messages) == 0 {
		return nil
	}
	if err := tell(ctx, c.nodes, query{}, func(ctx context.Context, n *beaconNode) error { return submit(ctx, n, path, fork, messages) }); err != nil {
		return err
	}
	c.metrics.signed.WithLabelValues(kind).Add(float64(len(messages)))
	return nil
}

func decimal[T ~uint64](n T) string { return strconv.FormatUint(uint64(n), 10) }
