// Package fulu is the Fulu fork's state transition. It runs package heze's rules on what the two forks have in common, and
// has the rest: a block has its payload in it, and the containers have other roots.
package fulu

import (
	"errors"
	"fmt"
	"slices"

	dynssz "github.com/pk910/dynamic-ssz"

	"github.com/geanlabs/gean/internal/state"
	"github.com/geanlabs/gean/internal/transition/gloas"
	"github.com/geanlabs/gean/internal/transition/heze"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/izar"
)

// ProcessSlots advances the state to slot, running epoch processing at each epoch's last slot. An error leaves the state
// partly changed. The caller must not go beyond Gloas's first slot.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#beacon-chain-state-transition-function
func ProcessSlots(c *types.Config, h *state.FuluHasher, cache *heze.CommitteeCache, s *fulu.BeaconState, slot types.Slot) error {
	if s.Slot >= slot {
		return fmt.Errorf("state at slot %d cannot advance to slot %d", s.Slot, slot)
	}
	for s.Slot < slot {
		root, err := h.Root(s)
		if err != nil {
			return err
		}
		if (uint64(s.Slot)+1)%c.SlotsPerEpoch == 0 {
			gloas.ProcessEth1DataReset(c, s.Slot, &s.Eth1DataVotes)
		}
		shared := s.Heze()
		if err := heze.ProcessSlot(c, cache, shared, root, heze.ProcessPendingDepositsOfGloas); err != nil {
			return err
		}
		s.SetHeze(shared)
	}
	return nil
}

// ApplyBlock applies a block to its parent's post state advanced to the block's slot, and checks the block's signature and
// state root. An error leaves the state partly changed. The payload is left to the execution engine.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#beacon-chain-state-transition-function
func ApplyBlock(c *types.Config, h *state.FuluHasher, cache *heze.CommitteeCache, s *fulu.BeaconState,
	signed *fulu.SignedBeaconBlock, verify heze.SignatureVerifier) error {
	block := &signed.Message
	root, err := c.SSZ().HashTreeRoot(block)
	if err != nil {
		return err
	}
	shared := s.Heze()
	p, err := heze.NewBlockProcessor(c, cache, shared, verify)
	if err != nil {
		return err
	}
	if err := p.VerifyBlockSignature(block.ProposerIndex, root, signed.Signature); err != nil {
		return err
	}
	if err := processBlock(c, p, s, block); err != nil {
		return err
	}
	s.SetHeze(shared)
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
func Seal(c *types.Config, h *state.FuluHasher, cache *heze.CommitteeCache, s *fulu.BeaconState, block *fulu.BeaconBlock,
	verify heze.SignatureVerifier) error {
	if _, err := ProcessUnsigned(c, cache, s, block, verify); err != nil {
		return err
	}
	var err error
	block.StateRoot, err = h.Root(s)
	return err
}

// ProcessUnsigned is process_block, for a block without a signature. It returns what processed it.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/beacon-chain.md#block-processing
func ProcessUnsigned(c *types.Config, cache *heze.CommitteeCache, s *fulu.BeaconState, block *fulu.BeaconBlock,
	verify heze.SignatureVerifier) (*heze.BlockProcessor, error) {
	shared := s.Heze()
	p, err := heze.NewBlockProcessor(c, cache, shared, verify)
	if err != nil {
		return nil, err
	}
	if err := processBlock(c, p, s, block); err != nil {
		return nil, err
	}
	s.SetHeze(shared)
	return p, nil
}

// processBlock changes what p's state has in p's, and the rest in s.
func processBlock(c *types.Config, p *heze.BlockProcessor, s *fulu.BeaconState, block *fulu.BeaconBlock) error {
	body, shared := &block.Body, block.Heze()
	if err := body.CheckLimits(); err != nil {
		return err
	}
	root, err := c.SSZ().HashTreeRoot(body)
	if err != nil {
		return err
	}
	if err := p.ProcessBlockHeader(shared, root); err != nil {
		return err
	}
	if err := ProcessWithdrawals(p, &body.ExecutionPayload); err != nil {
		return fmt.Errorf("withdrawals: %w", err)
	}
	if err := ProcessExecutionPayload(c, s, body); err != nil {
		return fmt.Errorf("execution payload: %w", err)
	}
	if err := p.ProcessRandao(&shared.Body); err != nil {
		return err
	}
	gloas.ProcessEth1Data(c, &s.Eth1Data, &s.Eth1DataVotes, body.Eth1Data)
	if err := p.ProcessOperations(&shared.Body, 0); err != nil {
		return err
	}
	if err := p.ProcessExecutionRequests(body.ExecutionRequests.Izar()); err != nil {
		return fmt.Errorf("execution requests: %w", err)
	}
	if err := p.ProcessSyncAggregate(&body.SyncAggregate); err != nil {
		return fmt.Errorf("sync aggregate: %w", err)
	}
	return nil
}

// ProcessWithdrawals makes the withdrawals that the payload has to have, and checks that it has them.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#modified-process_withdrawals
func ProcessWithdrawals(p *heze.BlockProcessor, payload *fulu.ExecutionPayload) error {
	expected, err := p.Withdraw()
	if err != nil {
		return err
	}
	if !slices.Equal(payload.Withdrawals, expected) {
		return fmt.Errorf("payload has withdrawals %v, want %v", payload.Withdrawals, expected)
	}
	return nil
}

// ProcessExecutionPayload checks the payload against the state from before the block's randao reveal, and leaves its
// execution to the execution engine.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/beacon-chain.md#modified-process_execution_payload
func ProcessExecutionPayload(c *types.Config, s *fulu.BeaconState, body *fulu.BeaconBlockBody) error {
	payload, epoch := &body.ExecutionPayload, types.Epoch(uint64(s.Slot)/c.SlotsPerEpoch)
	switch {
	case payload.ParentHash != s.LatestExecutionPayloadHeader.BlockHash:
		return fmt.Errorf("parent hash %x, want %x", payload.ParentHash, s.LatestExecutionPayloadHeader.BlockHash)
	case payload.PrevRandao != s.RandaoMixes[uint64(epoch)%c.EpochsPerHistoricalVector]:
		return errors.New("prev_randao is not the epoch's mix")
	case payload.Timestamp != s.GenesisTime+uint64(s.Slot)*c.SlotDurationMs/1000:
		return fmt.Errorf("timestamp %d is not that of slot %d", payload.Timestamp, s.Slot)
	case uint64(len(body.BlobKZGCommitments)) > c.GetBlobParameters(epoch).MaxBlobsPerBlock:
		return fmt.Errorf("block has %d blobs, over the limit", len(body.BlobKZGCommitments))
	}
	header, err := PayloadHeader(c, payload)
	if err != nil {
		return err
	}
	s.LatestExecutionPayloadHeader = *header
	return nil
}

// The SSZ types of a payload's lists, to hash one on its own.
type (
	transactions = dynssz.TypeWrapper[struct {
		Data [][]byte `ssz-max:"1048576,1073741824" dynssz-max:"MAX_TRANSACTIONS_PER_PAYLOAD,MAX_BYTES_PER_TRANSACTION"`
	}, [][]byte]
	withdrawals = dynssz.TypeWrapper[struct {
		Data []izar.Withdrawal `ssz-max:"16" dynssz-max:"MAX_WITHDRAWALS_PER_PAYLOAD"`
	}, []izar.Withdrawal]
)

// PayloadHeader returns what a state keeps of a payload.
func PayloadHeader(c *types.Config, payload *fulu.ExecutionPayload) (*fulu.ExecutionPayloadHeader, error) {
	header := &fulu.ExecutionPayloadHeader{}
	types.CopyShared(header, payload)
	// The state outlives the block, so it takes its own copy of the one slice.
	header.ExtraData = slices.Clone(payload.ExtraData)
	var err error
	if header.TransactionsRoot, err = c.SSZ().HashTreeRoot(&transactions{Data: payload.Transactions}); err != nil {
		return nil, err
	}
	header.WithdrawalsRoot, err = c.SSZ().HashTreeRoot(&withdrawals{Data: payload.Withdrawals})
	return header, err
}
