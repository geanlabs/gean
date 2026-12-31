package gloas

import (
	"bytes"

	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/transition/heze"
	"github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	izartypes "github.com/geanlabs/gean/internal/types/izar"
)

// UpgradeToGloas returns the state that Gloas starts from. It shares memory with pre, which must not be used after.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork.md#upgrading-the-state
func UpgradeToGloas(c *types.Config, cache *heze.CommitteeCache, pre *fulu.BeaconState) (*gloas.BeaconState, error) {
	post, header := &gloas.BeaconState{}, &pre.LatestExecutionPayloadHeader
	types.CopyShared(post, pre)
	post.Fork = izartypes.Fork{
		PreviousVersion: pre.Fork.CurrentVersion, CurrentVersion: c.ForkVersion(types.Gloas),
		Epoch: types.Epoch(uint64(pre.Slot) / c.SlotsPerEpoch),
	}
	post.LatestBlockHash = header.BlockHash
	// Every payload up to now was in its block, but the fork's first slot has none yet.
	post.ExecutionPayloadAvailability = bytes.Repeat([]byte{0xff}, int(c.SlotsPerHistoricalRoot/8)) //nolint:gosec // a preset value
	transition.SetBit(post.ExecutionPayloadAvailability, uint64(pre.Slot)%c.SlotsPerHistoricalRoot, false)
	post.BuilderPendingPayments = make([]izartypes.BuilderPendingPayment, 2*c.SlotsPerEpoch)
	requests, err := c.SSZ().HashTreeRoot(&gloas.ExecutionRequests{})
	if err != nil {
		return nil, err
	}
	post.LatestExecutionPayloadBid = izartypes.ExecutionPayloadBid{
		ParentBlockHash: header.ParentHash, ParentBlockRoot: pre.LatestBlockHeader.ParentRoot, BlockHash: header.BlockHash,
		PrevRandao: header.PrevRandao, GasLimit: header.GasLimit, BuilderIndex: izar.BuilderIndexSelfBuild,
		Slot: pre.LatestBlockHeader.Slot, ExecutionRequestsRoot: requests,
	}
	shared := post.Heze()
	if shared.PTCWindow, err = heze.InitializePTCWindow(c, cache, shared); err != nil {
		return nil, err
	}
	if err := heze.OnboardBuilders(c, shared); err != nil {
		return nil, err
	}
	post.SetHeze(shared)
	return post, nil
}
