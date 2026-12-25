package validator

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/crypto/keys"
	"github.com/geanlabs/gean/internal/signer"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// epochDuties is what this client's validators do in an epoch, by slot.
type epochDuties struct {
	proposers map[types.Slot]types.ValidatorIndex
	attesters map[types.Slot][]duty
	payload   map[types.Slot][]types.ValidatorIndex
	// dependentRoot is the block that settled the proposers.
	dependentRoot types.Root
}

// duties returns what is known of an epoch, for the validators that may sign, or nil.
func (c *client) duties(epoch types.Epoch) *epochDuties {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.withoutWatched(c.known[epoch])
}

func (c *client) key(validator types.ValidatorIndex) *keys.Key {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.byIndex[validator]
}

// refresh learns the duties of an epoch and the next again, as a reorg may have changed them, and tells
// the node what the proposers want.
func (c *client) refresh(ctx context.Context, slot types.Slot) error {
	epoch := c.epoch(slot)
	if err := c.findValidators(ctx, epoch); err != nil {
		return fmt.Errorf("find the validators: %w", err)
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
		return nil
	}

	var errs []error
	known := map[types.Epoch]*epochDuties{}
	for _, e := range []types.Epoch{epoch, epoch + 1} {
		duties, err := c.fetch(ctx, e, indices)
		if err != nil {
			errs = append(errs, fmt.Errorf("duties of epoch %d: %w", e, err))
			// What was known is more likely right than not.
			duties = before[e]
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
	if err := c.node.json(ctx, "POST", "/eth/v1/validator/prepare_beacon_proposer", prepare, nil); err != nil {
		errs = append(errs, err)
	}
	if err := c.sendPreferences(ctx, slot); err != nil {
		errs = append(errs, fmt.Errorf("proposer preferences: %w", err))
	}
	return errors.Join(errs...)
}

// findValidators learns the indices of the keys, once per epoch as long as some have none.
func (c *client) findValidators(ctx context.Context, epoch types.Epoch) error {
	c.mu.Lock()
	var missing []string
	if c.searched == nil || *c.searched != epoch {
		found := map[*keys.Key]bool{}
		for _, key := range c.byIndex {
			found[key] = true
		}
		for _, key := range c.keys {
			if !found[key] {
				missing = append(missing, hexString(key.PublicKey[:]))
			}
		}
	}
	c.mu.Unlock()
	if len(missing) == 0 {
		return nil
	}
	list, err := c.node.validators(ctx, missing)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, v := range list {
		key := c.keys[v.Validator.Pubkey]
		if key == nil {
			return fmt.Errorf("the node answered with validator %d, whose key was not asked for", v.Index)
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
		c.byIndex[v.Index] = key
		c.watchNew(v.Index, epoch)
	}
	c.searched = &epoch
	logger.Info(logger.Validator, "%d of %d keys are of validators", len(c.byIndex), len(c.keys))
	return nil
}

func (c *client) fetch(ctx context.Context, epoch types.Epoch, indices []string) (*epochDuties, error) {
	d := &epochDuties{
		proposers: map[types.Slot]types.ValidatorIndex{}, attesters: map[types.Slot][]duty{}, payload: map[types.Slot][]types.ValidatorIndex{},
	}
	proposers, root, err := c.node.duties(ctx, "v2/validator/duties/proposer", epoch, nil)
	if err != nil {
		return nil, err
	}
	attesters, attesterRoot, err := c.node.duties(ctx, "v1/validator/duties/attester", epoch, indices)
	if err != nil {
		return nil, err
	}
	payload, payloadRoot, err := c.node.duties(ctx, "v1/validator/duties/ptc", epoch, indices)
	if err != nil {
		return nil, err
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
		}
	}
	for _, one := range proposers {
		if c.key(one.Validator) != nil {
			d.proposers[one.Slot] = one.Validator
		}
	}
	for _, one := range attesters {
		if c.key(one.Validator) != nil {
			d.attesters[one.Slot] = append(d.attesters[one.Slot], one)
		}
	}
	for _, one := range payload {
		if c.key(one.Validator) != nil {
			d.payload[one.Slot] = append(d.payload[one.Slot], one.Validator)
		}
	}
	return d, nil
}

// preference is what one message of preferences is for.
type preference struct {
	slot          types.Slot
	validator     types.ValidatorIndex
	dependentRoot types.Root
}

type signedPreference struct {
	message izar.SignedProposerPreferences
	sent    bool
}

// sendPreferences tells builders what the coming proposers want of payloads. Each message is signed once,
// and sent until the node takes it.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/validator.md#broadcasting-signedproposerpreferences
func (c *client) sendPreferences(ctx context.Context, slot types.Slot) error {
	epoch := c.epoch(slot)
	due := map[preference]*signedPreference{}
	var unsigned []*signedPreference
	var requests []signer.Request
	for _, e := range []types.Epoch{epoch, epoch + 1} {
		duties := c.duties(e)
		// Nobody takes them before the proposers are settled, which matters before genesis.
		if duties == nil || c.Clock.Now().Before(c.startOf(transition.ComputeShufflingLookaheadStartSlot(c.config, e))) {
			continue
		}
		for at, validator := range duties.proposers {
			// One for the next slot could come too late.
			if at <= slot+1 {
				continue
			}
			p := preference{at, validator, duties.dependentRoot}
			if due[p] = c.preferences[p]; due[p] == nil {
				due[p] = &signedPreference{message: izar.SignedProposerPreferences{Message: izar.ProposerPreferences{
					DependentRoot: p.dependentRoot, ProposalSlot: at, ValidatorIndex: validator, FeeRecipient: c.FeeRecipient, TargetGasLimit: c.GasLimit,
				}}}
				unsigned = append(unsigned, due[p])
				requests = append(requests, signer.Request{Key: c.key(validator).PublicKey, Object: &due[p].message.Message})
			}
		}
	}
	var errs []error
	for i, result := range c.signer.Sign(requests...) {
		message := &unsigned[i].message
		if message.Signature = result.Signature; result.Err != nil {
			errs = append(errs, fmt.Errorf("validator %d: %w", message.Message.ValidatorIndex, result.Err))
			delete(due, preference{message.Message.ProposalSlot, message.Message.ValidatorIndex, message.Message.DependentRoot})
		}
	}
	// Those of slots that are over, or that a reorg took away, are not needed again.
	c.preferences = due

	var messages []*izar.SignedProposerPreferences
	for _, signed := range due {
		if !signed.sent {
			messages = append(messages, &signed.message)
		}
	}
	if len(messages) == 0 {
		return errors.Join(errs...)
	}
	if err := submit(ctx, c.node, "/eth/v1/validator/proposer_preferences", messages); err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, signed := range due {
		signed.sent = true
	}
	return errors.Join(errs...)
}

func (c *client) epoch(slot types.Slot) types.Epoch {
	return transition.ComputeEpochAtSlot(c.config, slot)
}
