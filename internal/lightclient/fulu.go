package lightclient

import (
	"fmt"

	transition "github.com/geanlabs/gean/internal/transition/fulu"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/izar"
)

// How much shorter the branches to the sync committees and to the finalized root are in Fulu.
const (
	fuluPad         = len(gloas.LightClientBootstrap{}.CurrentSyncCommitteeBranch) - len(fulu.LightClientBootstrap{}.CurrentSyncCommitteeBranch)
	fuluFinalityPad = len(gloas.LightClientUpdate{}.FinalityBranch) - len(fulu.LightClientUpdate{}.FinalityBranch)
)

// OfItsFork returns light client data in the containers of the fork of its block, the attested one if it has two. The
// keeper has all of it in Gloas's, brought forward as the fork says, and so has to look up what these lack of Fulu's
// payloads. It returns nil if a block of Fulu is no longer stored.
func (k *Keeper) OfItsFork(data any) (any, error) {
	c := converter{k: k}
	switch d := data.(type) {
	case *gloas.LightClientBootstrap:
		if !k.isFulu(&d.Header) {
			return d, nil
		}
		b := &fulu.LightClientBootstrap{Header: c.header(&d.Header), CurrentSyncCommittee: d.CurrentSyncCommittee}
		copy(b.CurrentSyncCommitteeBranch[:], d.CurrentSyncCommitteeBranch[fuluPad:])
		return c.done(b)
	case *gloas.LightClientUpdate:
		if !k.isFulu(&d.AttestedHeader) {
			return d, nil
		}
		u := &fulu.LightClientUpdate{
			AttestedHeader: c.header(&d.AttestedHeader), FinalizedHeader: c.header(&d.FinalizedHeader), FinalityBranch: finality(d.FinalityBranch),
			NextSyncCommittee: d.NextSyncCommittee, SyncAggregate: d.SyncAggregate, SignatureSlot: d.SignatureSlot,
		}
		copy(u.NextSyncCommitteeBranch[:], d.NextSyncCommitteeBranch[fuluPad:])
		return c.done(u)
	case *gloas.LightClientFinalityUpdate:
		if !k.isFulu(&d.AttestedHeader) {
			return d, nil
		}
		return c.done(&fulu.LightClientFinalityUpdate{
			AttestedHeader: c.header(&d.AttestedHeader), FinalizedHeader: c.header(&d.FinalizedHeader), FinalityBranch: finality(d.FinalityBranch),
			SyncAggregate: d.SyncAggregate, SignatureSlot: d.SignatureSlot,
		})
	case *gloas.LightClientOptimisticUpdate:
		if !k.isFulu(&d.AttestedHeader) {
			return d, nil
		}
		return c.done(&fulu.LightClientOptimisticUpdate{
			AttestedHeader: c.header(&d.AttestedHeader), SyncAggregate: d.SyncAggregate, SignatureSlot: d.SignatureSlot,
		})
	}
	return nil, fmt.Errorf("%T is no light client data", data)
}

func (k *Keeper) isFulu(h *gloas.LightClientHeader) bool {
	return k.config.ForkAt(types.Epoch(uint64(h.Beacon.Slot)/k.config.SlotsPerEpoch)) == types.Fulu
}

func finality(branch [9]types.Root) (short [7]types.Root) {
	copy(short[:], branch[fuluFinalityPad:])
	return short
}

// converter makes headers of Fulu, until one fails.
type converter struct {
	k    *Keeper
	gone bool
	err  error
}

func (c *converter) done(data any) (any, error) {
	if c.gone || c.err != nil {
		return nil, c.err
	}
	return data, nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/capella/light-client/full-node.md#modified-block_to_light_client_header
func (c *converter) header(h *gloas.LightClientHeader) (short fulu.LightClientHeader) {
	// There is no finalized header before the first.
	if c.gone || c.err != nil || h.Beacon == (izar.BeaconBlockHeader{}) {
		return short
	}
	root, err := c.k.config.SSZ().HashTreeRoot(&h.Beacon)
	if err != nil {
		c.err = err
		return short
	}
	b, err := c.k.store.Block(root)
	if err != nil || b == nil || b.Fulu == nil {
		c.gone, c.err = true, err
		return short
	}
	execution, err := transition.PayloadHeader(c.k.config, &b.Fulu.Message.Body.ExecutionPayload)
	if err != nil {
		c.err = err
		return short
	}
	short.Beacon, short.Execution = h.Beacon, *execution
	// The branch to the payload is the end of that to its hash.
	copy(short.ExecutionBranch[:], h.ExecutionBranch[len(h.ExecutionBranch)-len(short.ExecutionBranch):])
	return short
}
