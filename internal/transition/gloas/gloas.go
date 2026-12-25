// Package gloas is the Gloas fork's state transition. Heze changed little of it, so it runs package heze's rules on what
// the two have in common, and has only the rest: the containers' roots, and what is left of the Eth1 votes.
package gloas

import (
	"fmt"

	"github.com/geanlabs/gean/internal/state"
	"github.com/geanlabs/gean/internal/transition/heze"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/gloas"
)

// ProcessSlots advances the state to slot, running epoch processing at each epoch's last slot. An error leaves the state
// partly changed. The caller must not go beyond Heze's first slot.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#beacon-chain-state-transition-function
func ProcessSlots(c *types.Config, h *state.GloasHasher, cache *heze.CommitteeCache, s *gloas.BeaconState, slot types.Slot) error {
	if s.Slot >= slot {
		return fmt.Errorf("state at slot %d cannot advance to slot %d", s.Slot, slot)
	}
	for s.Slot < slot {
		root, err := h.Root(s)
		if err != nil {
			return err
		}
		if (uint64(s.Slot)+1)%c.SlotsPerEpoch == 0 {
			ProcessEth1DataReset(c, s)
		}
		shared := s.Heze()
		if err := heze.ProcessSlot(c, cache, shared, root, heze.ProcessPendingDepositsOfGloas); err != nil {
			return err
		}
		s.SetHeze(shared)
	}
	return nil
}

// ProcessEth1DataReset starts a new voting period with the next epoch. No other rule of an epoch reads the votes.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#eth1-data-votes-updates
func ProcessEth1DataReset(c *types.Config, s *gloas.BeaconState) {
	if (uint64(s.Slot)/c.SlotsPerEpoch+1)%c.EpochsPerEth1VotingPeriod == 0 {
		s.Eth1DataVotes = nil
	}
}

// ApplyBlock applies a block to its parent's post state advanced to the block's slot, and checks the block's signature and
// state root. An error leaves the state partly changed.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#beacon-chain-state-transition-function
func ApplyBlock(c *types.Config, h *state.GloasHasher, cache *heze.CommitteeCache, s *gloas.BeaconState,
	signed *gloas.SignedBeaconBlock, verify heze.SignatureVerifier) error {
	block := &signed.Message
	if err := block.Body.CheckLimits(); err != nil {
		return err
	}
	root, err := c.SSZ().HashTreeRoot(block)
	if err != nil {
		return err
	}
	body, err := c.SSZ().HashTreeRoot(&block.Body)
	if err != nil {
		return err
	}
	shared := s.Heze()
	p, err := heze.NewBlockProcessor(c, cache, shared, verify)
	if err != nil {
		return err
	}
	if err := p.ProcessBlock(block.Heze(), root, body, signed.Signature); err != nil {
		return err
	}
	s.SetHeze(shared)
	processEth1Data(c, s, block.Body.Eth1Data)
	post, err := h.Root(s)
	if err != nil {
		return err
	}
	if block.StateRoot != post {
		return fmt.Errorf("block state root %x, want %x", block.StateRoot, post)
	}
	return nil
}

// Seal applies a block that has no signature yet to its parent's post state advanced to the block's slot, and gives the
// block its state root.
func Seal(c *types.Config, h *state.GloasHasher, cache *heze.CommitteeCache, s *gloas.BeaconState, block *gloas.BeaconBlock,
	verify heze.SignatureVerifier) error {
	body, err := c.SSZ().HashTreeRoot(&block.Body)
	if err != nil {
		return err
	}
	shared := s.Heze()
	p, err := heze.NewBlockProcessor(c, cache, shared, verify)
	if err != nil {
		return err
	}
	if err := p.ProcessUnsigned(block.Heze(), body); err != nil {
		return err
	}
	s.SetHeze(shared)
	processEth1Data(c, s, block.Body.Eth1Data)
	block.StateRoot, err = h.Root(s)
	return err
}

// processEth1Data runs after the rest of the block, as nothing else in a block reads what it changes.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#eth1-data
func processEth1Data(c *types.Config, s *gloas.BeaconState, vote gloas.Eth1Data) {
	s.Eth1DataVotes = append(s.Eth1DataVotes, vote)
	count := uint64(0)
	for _, v := range s.Eth1DataVotes {
		if v == vote {
			count++
		}
	}
	if count*2 > c.EpochsPerEth1VotingPeriod*c.SlotsPerEpoch {
		s.Eth1Data = vote
	}
}
