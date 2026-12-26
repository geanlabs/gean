package validator

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/crypto/keys"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// epochDuties is what this client's validators do in an epoch, by slot.
type epochDuties struct {
	proposers map[types.Slot]types.ValidatorIndex
	attesters map[types.Slot][]duty
	// payload is nil in Fulu, and as long as it is not known.
	payload map[types.Slot][]types.ValidatorIndex
	// sync has the members of the sync committee, which there is until Izar.
	sync []syncDuty
	// dependentRoot is the block that settled the proposers.
	dependentRoot types.Root
}

// duties returns what is known of an epoch, for the validators that may sign, or nil.
func (c *client) duties(epoch types.Epoch) *epochDuties {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.withoutWatched(c.known[epoch])
}

// account has the keys of a validator: BLS until Izar and pq from then on. One may be nil.
type account struct {
	bls *keys.BLSKey
	pq  *keys.Key
}

func (c *client) account(validator types.ValidatorIndex) account {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.byIndex[validator]
}

// signs reports whether a validator has a key here for a fork.
func (c *client) signs(validator types.ValidatorIndex, fork types.Fork) bool {
	if fork == types.Izar {
		return c.account(validator).pq != nil
	}
	return c.account(validator).bls != nil
}

// learn notes that a public key is of a validator. It returns false if it is not one of the client's. The caller holds mu.
func (c *client) learn(validator types.ValidatorIndex, publicKey string, epoch types.Epoch) bool {
	a, known := c.byIndex[validator]
	if key := c.keys[publicKey]; key != nil {
		a.pq = key
	} else if key := c.blsKeys[publicKey]; key != nil {
		a.bls = key
	} else {
		return false
	}
	c.byIndex[validator] = a
	if !known {
		c.watchNew(validator, epoch)
	}
	return true
}

// refresh learns the duties of an epoch and the next again, as a reorg may have changed them, and tells
// the node what the proposers want.
func (c *client) refresh(ctx context.Context, slot types.Slot) error {
	epoch := c.epoch(slot)
	var errs []error
	if err := c.findValidators(ctx, epoch); err != nil {
		errs = append(errs, fmt.Errorf("find the validators: %w", err))
	}
	c.mu.Lock()
	var indices []string
	var prepare []map[string]string
	for index := range c.byIndex {
		text := strconv.FormatUint(uint64(index), 10)
		indices = append(indices, text)
		prepare = append(prepare, map[string]string{"validator_index": text, "fee_recipient": hexString(c.FeeRecipient[:])})
	}
	before := c.known
	c.mu.Unlock()
	if len(indices) == 0 {
		return errors.Join(errs...)
	}

	known := map[types.Epoch]*epochDuties{}
	for _, e := range []types.Epoch{epoch, epoch + 1} {
		duties, err := c.fetch(ctx, e, indices)
		if err != nil {
			errs = append(errs, fmt.Errorf("duties of epoch %d: %w", e, err))
			// What was known is more likely right than not.
			duties = before[e]
		} else if c.config.ForkAt(e) != types.Izar {
			if duties.sync, err = c.syncDuties(ctx, e, indices); err != nil {
				errs = append(errs, fmt.Errorf("sync committee of epoch %d: %w", e, err))
				if before[e] != nil {
					duties.sync = before[e].sync
				}
			}
		}
		if duties != nil {
			known[e] = duties
		}
	}
	c.mu.Lock()
	c.known = known
	c.mu.Unlock()
	for _, e := range []types.Epoch{epoch, epoch + 1} {
		if duties := c.duties(e); duties != nil {
			c.telemetry.Scheduled(c.currentSlot(), e, duties.proposers)
		}
	}
	if _, err := c.nodes.everywhere(ctx, func(ctx context.Context, n *beaconNode) error {
		return n.json(ctx, "POST", "/eth/v1/validator/prepare_beacon_proposer", prepare, nil)
	}); err != nil {
		errs = append(errs, err)
	}
	if err := c.subscribe(ctx, slot); err != nil {
		errs = append(errs, fmt.Errorf("subnets: %w", err))
	}
	if err := c.sendPreferences(ctx, slot); err != nil {
		errs = append(errs, fmt.Errorf("proposer preferences: %w", err))
	}
	return errors.Join(errs...)
}

// findValidators learns the indices of the keys of the fork, once per epoch as long as some have none.
func (c *client) findValidators(ctx context.Context, epoch types.Epoch) error {
	c.mu.Lock()
	fork := c.config.ForkAt(epoch)
	names, missing := slices.Collect(maps.Keys(c.blsKeys)), []string{}
	if fork == types.Izar {
		names = slices.Collect(maps.Keys(c.keys))
	}
	if c.searched == nil || *c.searched != epoch {
		for _, name := range names {
			if !c.found[name] {
				missing = append(missing, name)
			}
		}
	}
	c.mu.Unlock()
	if len(missing) == 0 {
		return nil
	}
	list, err := ask(ctx, c.nodes, query{}, func(ctx context.Context, n *beaconNode) ([]registered, error) { return n.validators(ctx, missing) })
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, v := range list {
		name := v.Validator.Pubkey
		if !c.learn(v.Index, name, epoch) {
			return fmt.Errorf("the node answered with validator %d, whose key was not asked for", v.Index)
		}
		c.found[name] = true
		key := c.keys[name]
		if key == nil {
			continue
		}
		root, err := key.VRF.Root()
		if err != nil {
			return err
		}
		if v.Validator.VRFRoot != hexString(root[:]) {
			// Its blocks would be invalid, but it can attest.
			logger.Error(logger.Validator, "validator %d is registered with VRF root %s, but its key has %x: is the range of slots the network's?",
				v.Index, v.Validator.VRFRoot, root)
			c.cannotPropose[v.Index] = true
		}
	}
	// The head has the keys of Izar only once a block of it is there.
	if epoch == 0 || epoch != c.config.ForkEpoch(types.Izar) {
		c.searched = &epoch
	}
	logger.Info(logger.Validator, "%d of %d keys for %s are of validators", len(names)-len(missing)+len(list), len(names), fork)
	return nil
}

func (c *client) syncDuties(ctx context.Context, epoch types.Epoch, indices []string) ([]syncDuty, error) {
	list, err := ask(ctx, c.nodes, query{toSign: true}, func(ctx context.Context, n *beaconNode) ([]syncDuty, error) { return n.syncDuties(ctx, epoch, indices) })
	return slices.DeleteFunc(list, func(one syncDuty) bool { return !c.signs(one.Validator, c.config.ForkAt(epoch)) }), err
}

func (c *client) fetch(ctx context.Context, epoch types.Epoch, indices []string) (*epochDuties, error) {
	return ask(ctx, c.nodes, query{toSign: true}, func(ctx context.Context, n *beaconNode) (*epochDuties, error) {
		return c.fetchFrom(ctx, n, epoch, indices)
	})
}

func (c *client) fetchFrom(ctx context.Context, n *beaconNode, epoch types.Epoch, indices []string) (*epochDuties, error) {
	d := &epochDuties{
		proposers: map[types.Slot]types.ValidatorIndex{}, attesters: map[types.Slot][]duty{},
	}
	proposers, root, err := n.duties(ctx, "v2/validator/duties/proposer", epoch, nil)
	if err != nil {
		return nil, err
	}
	attesters, attesterRoot, err := n.duties(ctx, "v1/validator/duties/attester", epoch, indices)
	if err != nil {
		return nil, err
	}
	var payload []duty
	payloadRoot := root
	if c.hasPayloadDuties(epoch) {
		if payload, payloadRoot, err = n.duties(ctx, "v1/validator/duties/ptc", epoch, indices); err != nil {
			return nil, err
		}
		d.payload = map[types.Slot][]types.ValidatorIndex{}
	}
	if attesterRoot != root || payloadRoot != root {
		return nil, errors.New("the head changed between the answers")
	}
	d.dependentRoot = root
	for _, list := range [][]duty{proposers, attesters, payload} {
		for _, one := range list {
			if c.epoch(one.Slot) != epoch {
				return nil, fmt.Errorf("a duty at slot %d", one.Slot)
			}
			// The duties of Izar's first epoch are known before the head has the keys that do them.
			c.mu.Lock()
			c.learn(one.Validator, one.Pubkey, c.epoch(c.currentSlot()))
			c.mu.Unlock()
		}
	}
	fork := c.config.ForkAt(epoch)
	for _, one := range proposers {
		if c.signs(one.Validator, fork) {
			d.proposers[one.Slot] = one.Validator
		}
	}
	for _, one := range attesters {
		if c.signs(one.Validator, fork) {
			d.attesters[one.Slot] = append(d.attesters[one.Slot], one)
		}
	}
	for _, one := range payload {
		if c.signs(one.Validator, fork) {
			d.payload[one.Slot] = append(d.payload[one.Slot], one.Validator)
		}
	}
	return d, nil
}

// hasPayloadDuties reports whether an epoch's payload votes have voters that are known. Fulu has none, and those of the
// first epoch after it are chosen when that starts.
func (c *client) hasPayloadDuties(epoch types.Epoch) bool {
	return c.config.ForkAt(epoch) != types.Fulu && c.config.ForkAt(c.epoch(c.currentSlot())) != types.Fulu
}

// preference is what one message of preferences is for.
type preference struct {
	slot          types.Slot
	validator     types.ValidatorIndex
	dependentRoot types.Root
}

type signedPreference struct {
	message   izar.ProposerPreferences
	signature signature
	// sent has the nodes that took it.
	sent map[*beaconNode]bool
}

// sendPreferences tells builders what the coming proposers want of payloads. Each message is signed once,
// and sent to each node until that takes it.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/validator.md#broadcasting-signedproposerpreferences
func (c *client) sendPreferences(ctx context.Context, slot types.Slot) error {
	epoch := c.epoch(slot)
	due := map[preference]*signedPreference{}
	var errs []error
	for _, e := range []types.Epoch{epoch, epoch + 1} {
		duties, fork := c.duties(e), c.config.ForkAt(e)
		// Nobody takes them before the proposers are settled, which matters before genesis. Those of the epoch in which a
		// chain gets to Izar are settled only at its start, and send none.
		if duties == nil || fork == types.Fulu || c.Clock.Now().Before(c.startOf(transition.ComputeShufflingLookaheadStartSlot(c.config, e))) ||
			e > 0 && e == c.config.ForkEpoch(types.Izar) {
			continue
		}
		var unsigned []*signedPreference
		var requests []request
		for at, validator := range duties.proposers {
			// One for the next slot could come too late.
			if at <= slot+1 {
				continue
			}
			p := preference{at, validator, duties.dependentRoot}
			if due[p] = c.preferences[p]; due[p] == nil {
				due[p] = &signedPreference{sent: map[*beaconNode]bool{}, message: izar.ProposerPreferences{
					DependentRoot: p.dependentRoot, ProposalSlot: at, ValidatorIndex: validator, FeeRecipient: c.FeeRecipient, TargetGasLimit: c.GasLimit,
				}}
				unsigned = append(unsigned, due[p])
				requests = append(requests, request{validator, &due[p].message})
			}
		}
		for i, result := range c.sign(fork, requests...) {
			message := &unsigned[i].message
			if unsigned[i].signature = result; result.err != nil {
				errs = append(errs, fmt.Errorf("validator %d: %w", message.ValidatorIndex, result.err))
				delete(due, preference{message.ProposalSlot, message.ValidatorIndex, message.DependentRoot})
			}
		}
	}
	// Those of slots that are over, or that a reorg took away, are not needed again.
	c.preferences = due

	for _, fork := range []types.Fork{types.Gloas, types.Heze, types.Izar} {
		list := map[*signedPreference]any{}
		for p, signed := range due {
			if c.config.ForkAt(c.epoch(p.slot)) != fork {
				continue
			}
			list[signed] = &heze.SignedProposerPreferences{Message: signed.message, Signature: signed.signature.bls}
			if fork == types.Izar {
				list[signed] = &izar.SignedProposerPreferences{Message: signed.message, Signature: signed.signature.pq}
			}
		}
		if len(list) == 0 {
			continue
		}
		results, err := c.nodes.everywhere(ctx, func(ctx context.Context, n *beaconNode) error {
			var messages []any
			for signed, message := range list {
				if !signed.sent[n] {
					messages = append(messages, message)
				}
			}
			if len(messages) == 0 {
				return nil
			}
			return submit(ctx, n, "/eth/v1/validator/proposer_preferences", fork, messages)
		})
		errs = append(errs, err)
		for n, err := range results {
			for signed := range list {
				signed.sent[n] = signed.sent[n] || err == nil
			}
		}
	}
	return errors.Join(errs...)
}

func (c *client) epoch(slot types.Slot) types.Epoch {
	return transition.ComputeEpochAtSlot(c.config, slot)
}
