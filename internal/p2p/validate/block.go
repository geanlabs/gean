package validate

import (
	"errors"
	"fmt"
	"math/bits"
	"slices"

	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/execution"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// BeaconBlock checks a message of the beacon_block topic.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/p2p-interface.md#modified-beacon_block
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/p2p-interface.md#modified-beacon_block
func (c *Checker) BeaconBlock(signed *versioned.Block, nowMs uint64) (*Pending, error) {
	block := signed.Header()
	store := c.chain.ForkChoice()
	key := proposal{block.Slot, block.ProposerIndex}
	epoch := transition.ComputeEpochAtSlot(c.config, block.Slot)
	switch {
	case c.blocks[key] != (types.Root{}):
		return nil, ErrSeen
	case signed.Izar == nil && epoch >= c.config.AttesterSlashingsDisabledEpoch && len(signed.AttesterSlashings()) > 0:
		return nil, reject("block has attester slashings, which are disabled")
	case !c.hasStarted(block.Slot, nowMs):
		return nil, fmt.Errorf("block of future slot %d", block.Slot)
	case block.Slot <= transition.ComputeStartSlotAtEpoch(c.config, store.Finalized().Epoch):
		return nil, fmt.Errorf("block slot %d is finalized", block.Slot)
	}
	if signed.Izar != nil {
		if err := c.checkSignatureCounts(&signed.Izar.Message.Body); err != nil {
			return nil, err
		}
	}
	parent, err := c.block(block.ParentRoot)
	if err != nil {
		return nil, fmt.Errorf("parent: %w", err)
	}
	parentSlot, _ := store.Slot(block.ParentRoot)
	switch {
	case block.Slot <= parentSlot:
		return nil, reject("block of slot %d on a block of slot %d", block.Slot, parentSlot)
	case !c.onFinalized(block.ParentRoot):
		return nil, reject("block does not descend from the finalized block")
	case parent.Fulu != nil && store.PayloadInvalid(block.ParentRoot):
		return nil, errors.New("the parent's payload is invalid")
	}
	if signed.Fulu != nil {
		err = c.checkFuluPayload(signed.Fulu, parent)
	} else {
		err = c.checkBid(signed, parent)
	}
	if err != nil {
		return nil, err
	}
	var root types.Root
	return &Pending{
		Verify: func() (err error) {
			if root, err = c.config.SSZ().HashTreeRoot(signed.Message()); err != nil {
				return err
			}
			return c.verifyProposer(parent, block.Slot, block.ProposerIndex, func() error { return c.rules.VerifyProposer(parent, signed, c.verify) })
		},
		Accept: func() error {
			if c.blocks[key] != (types.Root{}) {
				return ErrSeen
			}
			c.blocks[key] = root
			return nil
		},
	}, nil
}

// IsFirst reports whether a block is the one of its proposer and slot that was accepted. Another is ErrSeen too.
func (c *Checker) IsFirst(slot types.Slot, proposer types.ValidatorIndex, root types.Root) bool {
	return c.blocks[proposal{slot, proposer}] == root
}

// checkBid checks the bid in a block against the state of its parent.
func (c *Checker) checkBid(signed *versioned.Block, parent *versioned.State) error {
	block, bid := signed.Header(), signed.Bid()
	// A parent of Fulu has its payload in it.
	parentFull := bid.ParentBlockHash == parent.LatestBlockHash()
	if parent.Fulu == nil {
		parentFull = bid.ParentBlockHash == parent.LatestBid().BlockHash
	}
	switch {
	case uint64(len(bid.BlobKZGCommitments)) > c.config.GetBlobParameters(transition.ComputeEpochAtSlot(c.config, block.Slot)).MaxBlobsPerBlock:
		return reject("block has %d blobs, over the limit", len(bid.BlobKZGCommitments))
	case bid.ParentBlockRoot != block.ParentRoot:
		return reject("bid's parent is not the block's")
	case !parentFull && bid.ParentBlockHash != parent.LatestBlockHash():
		return reject("bid does not build on a payload of the parent's chain")
	case parentFull && !c.chain.ForkChoice().PayloadVerified(block.ParentRoot):
		return &Missing{Block: block.ParentRoot, Payload: true}
	}
	return nil
}

func (c *Checker) checkSignatureCounts(body *izar.BeaconBlockBody) error {
	if err := transition.CheckSignatureCounts(c.config, body); err != nil {
		return rejection{err}
	}
	for i := range body.Attestations {
		attestation := &body.Attestations[i]
		// A bitlist ends with one bit more, which marks its length.
		attesters := -1
		for _, b := range attestation.AggregationBits {
			attesters += bits.OnesCount8(b)
		}
		if len(attestation.Signature) != attesters {
			return reject("attestation has %d signatures for %d attesters", len(attestation.Signature), attesters)
		}
	}
	for i := range body.AttesterSlashings {
		slashing := &body.AttesterSlashings[i]
		for _, indexed := range []*izar.IndexedAttestation{&slashing.Attestation1, &slashing.Attestation2} {
			if len(indexed.Signature) != len(indexed.AttestingIndices) {
				return reject("attester slashing has %d signatures for %d attesters",
					len(indexed.Signature), len(indexed.AttestingIndices))
			}
		}
	}
	return nil
}

// ExecutionPayloadEnvelope checks a message of the execution_payload topic.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/p2p-interface.md#new-execution_payload
func (c *Checker) ExecutionPayloadEnvelope(signed *versioned.Envelope) (*Pending, error) {
	envelope := signed.Message()
	payload, root := &envelope.Payload, envelope.BeaconBlockRoot
	// A block's bid names one builder, so the envelopes of a block need no key by builder.
	if c.envelopes[root] {
		return nil, ErrSeen
	}
	s, err := c.block(root)
	if err != nil {
		return nil, err
	}
	if finalized := c.chain.ForkChoice().Finalized().Epoch; types.Slot(payload.SlotNumber) <
		transition.ComputeStartSlotAtEpoch(c.config, finalized) {
		return nil, fmt.Errorf("payload of slot %d is finalized", payload.SlotNumber)
	}
	if err := c.rules.CheckEnvelope(s, signed, nil); err != nil {
		return nil, rejection{err}
	}
	gasLimit, err := c.maxGasLimit(root)
	if err != nil {
		return nil, err
	}
	if limit := gasLimit / c.config.MinTransactionGas; uint64(len(payload.Transactions)) > limit {
		return nil, reject("payload has %d transactions, over the %d its gas can hold", len(payload.Transactions), limit)
	}
	if slices.ContainsFunc(payload.Transactions, func(tx []byte) bool { return len(tx) == 0 }) {
		return nil, reject("payload has an empty transaction")
	}
	return &Pending{
		Verify: func() error {
			// Signed by the builder, so that nobody else can have gean hash a payload.
			if err := c.rules.CheckEnvelope(s, signed, &c.verify); err != nil {
				return err
			}
			hash, err := execution.BlockHash(c.config, envelope)
			if err != nil {
				return err
			}
			if hash != payload.BlockHash {
				return fmt.Errorf("payload's block hash is %x, not %x", hash, payload.BlockHash)
			}
			return nil
		},
		Accept: func() error { return mark(c.envelopes, root) },
	}, nil
}

// maxGasLimit returns the highest gas limit that the payload of a block may have.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/p2p-interface.md#new-get_max_payload_gas_limit
func (c *Checker) maxGasLimit(root types.Root) (uint64, error) {
	parent, ok := c.chain.ForkChoice().PayloadParent(root)
	if !ok {
		parent = root
	}
	s, err := c.chain.State(parent)
	if err != nil {
		return 0, err
	}
	// The payload is imported, so its gas limit is what its block says.
	limit := s.GasLimit()
	if !ok {
		return limit, nil
	}
	return limit + maxGasLimitChange(limit), nil
}

func maxGasLimitChange(parent uint64) uint64 { return max(parent/1024, 1) - 1 }

// DataColumnSidecar checks a message of a data_column_sidecar topic.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/p2p-interface.md#modified-data_column_sidecar_subnet_id
func (c *Checker) DataColumnSidecar(sidecar *izar.DataColumnSidecar, subnet, nowMs uint64) (*Pending, error) {
	key := blockColumn{sidecar.BeaconBlockRoot, sidecar.Index}
	switch {
	case c.columns[key]:
		return nil, ErrSeen
	case da.SubnetForColumn(c.config, sidecar.Index) != subnet:
		return nil, reject("column %d on subnet %d", sidecar.Index, subnet)
	case !c.hasStarted(sidecar.Slot, nowMs):
		return nil, fmt.Errorf("column of future slot %d", sidecar.Slot)
	case sidecar.Slot <= transition.ComputeStartSlotAtEpoch(c.config, c.chain.ForkChoice().Finalized().Epoch):
		return nil, fmt.Errorf("column of slot %d is finalized", sidecar.Slot)
	}
	s, err := c.block(sidecar.BeaconBlockRoot)
	if err != nil {
		return nil, err
	}
	if slot, _ := c.chain.ForkChoice().Slot(sidecar.BeaconBlockRoot); sidecar.Slot != slot {
		return nil, reject("column of slot %d for a block of slot %d", sidecar.Slot, slot)
	}
	if s.Fulu != nil {
		return nil, reject("column of a later fork for a block of Fulu")
	}
	commitments := s.LatestBid().BlobKZGCommitments
	if err := da.CheckSidecar(sidecar, commitments); err != nil {
		return nil, rejection{err}
	}
	return &Pending{
		Verify: func() error { return da.VerifySidecar(sidecar, commitments) },
		Accept: func() error { return mark(c.columns, key) },
	}, nil
}
