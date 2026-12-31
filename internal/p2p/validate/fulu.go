package validate

import (
	"fmt"

	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/transition/heze"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// proposalColumn is a column of Fulu, which can come before its block.
type proposalColumn struct {
	proposal
	column types.ColumnIndex
}

// checkFuluPayload checks the payload in a block of Fulu.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/fulu/p2p-interface.md#modified-beacon_block
func (c *Checker) checkFuluPayload(signed *fulu.SignedBeaconBlock, parent *versioned.State) error {
	block := &signed.Message
	if want := parent.GenesisTime() + uint64(block.Slot)*c.config.SlotDurationMs/1000; block.Body.ExecutionPayload.Timestamp != want {
		return reject("payload of time %d in a block of time %d", block.Body.ExecutionPayload.Timestamp, want)
	}
	if count := len(block.Body.BlobKZGCommitments); uint64(count) >
		c.config.GetBlobParameters(transition.ComputeEpochAtSlot(c.config, block.Slot)).MaxBlobsPerBlock {
		return reject("block has %d blobs, over the limit", count)
	}
	return nil
}

// FuluDataColumnSidecar checks a message of a data_column_sidecar topic of Fulu.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/fulu/p2p-interface.md#new-data_column_sidecar_subnet_id
func (c *Checker) FuluDataColumnSidecar(sidecar *fulu.DataColumnSidecar, subnet, nowMs uint64) (*Pending, error) {
	header, store := &sidecar.SignedBlockHeader.Message, c.chain.ForkChoice()
	key := proposalColumn{proposal{header.Slot, header.ProposerIndex}, sidecar.Index}
	if c.proposalColumns[key] {
		return nil, ErrSeen
	}
	if epoch := transition.ComputeEpochAtSlot(c.config, header.Slot); c.config.ForkAt(epoch) != types.Fulu {
		return nil, reject("column of slot %d, which is not of Fulu", header.Slot)
	}
	column, err := da.FromFulu(c.config, sidecar)
	switch {
	case err != nil:
		return nil, rejection{err}
	case da.SubnetForColumn(c.config, sidecar.Index) != subnet:
		return nil, reject("column %d on subnet %d", sidecar.Index, subnet)
	case !c.hasStarted(header.Slot, nowMs):
		return nil, fmt.Errorf("column of future slot %d", header.Slot)
	case header.Slot <= transition.ComputeStartSlotAtEpoch(c.config, store.Finalized().Epoch):
		return nil, fmt.Errorf("column of slot %d is finalized", header.Slot)
	}
	parent, err := c.block(header.ParentRoot)
	if err != nil {
		return nil, fmt.Errorf("parent: %w", err)
	}
	if parentSlot, _ := store.Slot(header.ParentRoot); header.Slot <= parentSlot {
		return nil, reject("column of slot %d on a block of slot %d", header.Slot, parentSlot)
	}
	if !c.onFinalized(header.ParentRoot) {
		return nil, reject("the column's block does not descend from the finalized block")
	}
	return &Pending{
		Verify: func() error {
			if err := c.verifyProposer(parent, header.Slot, header.ProposerIndex, func() error {
				return heze.VerifyProposer(c.config, parent.AsHeze(), header.Slot, header.ProposerIndex, column.BeaconBlockRoot,
					sidecar.SignedBlockHeader.Signature, c.verify.BLS)
			}); err != nil {
				return err
			}
			return da.VerifyFulu(c.config, sidecar)
		},
		Accept: func() error { return mark(c.proposalColumns, key) },
	}, nil
}

// verifyProposer checks who proposed a block, given its parent's state and the check of its signature.
func (c *Checker) verifyProposer(parent *versioned.State, slot types.Slot, proposer types.ValidatorIndex, signature func() error) error {
	if err := signature(); err != nil {
		return err
	}
	if _, ok := c.rules.ProposerAt(parent, slot); ok {
		return nil
	}
	// The parent is too old to know the proposer.
	s, err := c.rules.Advance(parent, slot)
	if err != nil {
		return err
	}
	if want, _ := c.rules.ProposerAt(s, slot); proposer != want {
		return fmt.Errorf("block proposer %d, want %d", proposer, want)
	}
	return nil
}
