package p2p

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/libp2p/go-libp2p/core/peer"
	libp2pprotocol "github.com/libp2p/go-libp2p/core/protocol"
	"github.com/multiformats/go-multistream"

	"github.com/geanlabs/gean/internal/core/p2p/exchange"
	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// request sends a request and gives accept the fork digest and payload of each chunk of the answer, of
// which there may be maxChunks.
func (s *Service) request(ctx context.Context, id peer.ID, p *protocol, request []byte, maxChunks uint64,
	accept func(digest types.ForkDigest, payload []byte) error) error {
	return s.exchange.Request(ctx, id, p.wire(s.config), request, maxChunks, func(chunk exchange.Chunk) error {
		var digest types.ForkDigest
		copy(digest[:], chunk.Context)
		return accept(digest, chunk.Payload)
	})
}

// SharePatience returns a context whose requests, made one after the other, take no longer in all than one may.
func SharePatience(ctx context.Context) context.Context { return exchange.SharePatience(ctx) }

// Status exchanges statuses with a peer.
func (s *Service) Status(ctx context.Context, id peer.ID) (Status, error) {
	ours := s.node.Status()
	request, err := s.config.SSZ().MarshalSSZ(&ours)
	if err != nil {
		return Status{}, err
	}
	response, err := s.exchange.RequestOne(ctx, id, statusProtocol.wire(s.config), request)
	if err != nil {
		return Status{}, err
	}
	var theirs Status
	if err := s.config.SSZ().UnmarshalSSZ(&theirs, response); err != nil {
		return Status{}, exchange.Bad("status: %v", err)
	}
	return theirs, nil
}

// MetaData asks for a peer's metadata.
func (s *Service) MetaData(ctx context.Context, id peer.ID) (MetaData, error) {
	response, err := s.exchange.RequestOne(ctx, id, metaDataProtocol.wire(s.config), nil)
	if errors.Is(err, multistream.ErrNotSupported[libp2pprotocol.ID]{}) {
		return s.metaDataV3(ctx, id)
	}
	if err != nil {
		return MetaData{}, err
	}
	var metaData MetaData
	if err := s.config.SSZ().UnmarshalSSZ(&metaData, response); err != nil {
		return MetaData{}, exchange.Bad("metadata: %v", err)
	}
	return metaData, nil
}

func (s *Service) metaDataV3(ctx context.Context, id peer.ID) (MetaData, error) {
	response, err := s.exchange.RequestOne(ctx, id, metaDataV3Protocol.wire(s.config), nil)
	if err != nil {
		return MetaData{}, err
	}
	var metaData metaDataV3
	if err := s.config.SSZ().UnmarshalSSZ(&metaData, response); err != nil {
		return MetaData{}, exchange.Bad("metadata: %v", err)
	}
	return MetaData{SeqNumber: metaData.SeqNumber, Attnets: metaData.Attnets, CustodyGroupCount: metaData.CustodyGroupCount}, nil
}

// Ping tells a peer our metadata's sequence number and returns the peer's.
func (s *Service) Ping(ctx context.Context, id peer.ID) (uint64, error) {
	response, err := s.exchange.RequestOne(ctx, id, pingProtocol.wire(s.config), binary.LittleEndian.AppendUint64(nil, s.node.MetaData().SeqNumber))
	if err != nil {
		return 0, err
	}
	if len(response) != 8 {
		return 0, exchange.Bad("ping has %d bytes", len(response))
	}
	return binary.LittleEndian.Uint64(response), nil
}

// Goodbye tells a peer why it is about to be disconnected. A peer need not answer.
func (s *Service) Goodbye(ctx context.Context, id peer.ID, reason GoodbyeReason) error {
	return s.request(ctx, id, &goodbyeProtocol, binary.LittleEndian.AppendUint64(nil, uint64(reason)), 1,
		func(types.ForkDigest, []byte) error { return nil })
}

// checkDigest checks that a chunk's fork digest is that of its object's slot.
func (s *Service) checkDigest(slot types.Slot, digest types.ForkDigest) error {
	if want := s.forkDigest(slot); digest != want {
		return exchange.Bad("fork digest %x of slot %d, want %x", digest, slot, want)
	}
	return nil
}

// The requests below return what arrived before an error along with it: that much is checked to be what
// was asked for, though not to be valid.

// blocks requests blocks, each of which check allows after the ones before it.
func (s *Service) blocks(ctx context.Context, id peer.ID, p *protocol, request []byte, count uint64,
	check func(before []*versioned.Block, block *versioned.Block) error) ([]*versioned.Block, error) {
	var blocks []*versioned.Block
	err := s.request(ctx, id, p, request, count, func(digest types.ForkDigest, payload []byte) error {
		block, err := versioned.UnmarshalBlock(s.config, s.forks[digest], payload)
		if err != nil {
			return exchange.Bad("%v", err)
		}
		if err := s.checkDigest(block.Slot(), digest); err != nil {
			return err
		}
		if err := check(blocks, block); err != nil {
			return err
		}
		blocks = append(blocks, block)
		return nil
	})
	return blocks, err
}

// inRange checks that slot is one of the count slots from start, and after last if there was one.
func inRange(slot, start types.Slot, count uint64, last *types.Slot) error {
	if slot < start || uint64(slot-start) >= count || last != nil && slot <= *last {
		return exchange.Bad("slot %d is out of range or order", slot)
	}
	return nil
}

// BlocksByRange asks for the blocks of the count slots from start on the peer's chain.
func (s *Service) BlocksByRange(ctx context.Context, id peer.ID, start types.Slot, count uint64) ([]*versioned.Block, error) {
	request, err := s.config.SSZ().MarshalSSZ(&blocksByRangeRequest{start, count, 1})
	if err != nil {
		return nil, err
	}
	return s.blocks(ctx, id, &blocksByRange, request, count, func(before []*versioned.Block, block *versioned.Block) error {
		var last *types.Slot
		if len(before) > 0 {
			slot := before[len(before)-1].Slot()
			last = &slot
		}
		return inRange(block.Slot(), start, count, last)
	})
}

// BlocksByHead asks for the block of root and its ancestors, count blocks in all, newest first.
func (s *Service) BlocksByHead(ctx context.Context, id peer.ID, root types.Root, count uint64) ([]*versioned.Block, error) {
	request, err := s.config.SSZ().MarshalSSZ(&blocksByHeadRequest{root, count})
	if err != nil {
		return nil, err
	}
	want := root
	return s.blocks(ctx, id, &blocksByHead, request, count, func(_ []*versioned.Block, block *versioned.Block) error {
		got, err := s.config.SSZ().HashTreeRoot(block.Message())
		if err != nil {
			return err
		}
		if got != want {
			return exchange.Bad("block %x, want %x", got, want)
		}
		want = block.Header().ParentRoot
		return nil
	})
}

// BlocksByRoot asks for blocks by their roots. A peer leaves out those it does not have.
func (s *Service) BlocksByRoot(ctx context.Context, id peer.ID, roots []types.Root) ([]*versioned.Block, error) {
	missing := rootSet(roots)
	return s.blocks(ctx, id, &blocksByRoot, encodeRoots(roots), uint64(len(roots)), func(_ []*versioned.Block, block *versioned.Block) error {
		root, err := s.config.SSZ().HashTreeRoot(block.Message())
		if err != nil {
			return err
		}
		return missing.take(root)
	})
}

func (s *Service) envelopes(ctx context.Context, id peer.ID, p *protocol, request []byte, count uint64,
	check func(before []*versioned.Envelope, envelope *versioned.Envelope) error) ([]*versioned.Envelope, error) {
	var envelopes []*versioned.Envelope
	err := s.request(ctx, id, p, request, count, func(digest types.ForkDigest, payload []byte) error {
		envelope, err := versioned.UnmarshalEnvelope(s.config, s.forks[digest], payload)
		if err != nil {
			return exchange.Bad("%v", err)
		}
		if err := s.checkDigest(envelope.Slot(), digest); err != nil {
			return err
		}
		if err := check(envelopes, envelope); err != nil {
			return err
		}
		envelopes = append(envelopes, envelope)
		return nil
	})
	return envelopes, err
}

// EnvelopesByRange asks for the payload envelopes of the count slots from start on the peer's chain.
func (s *Service) EnvelopesByRange(ctx context.Context, id peer.ID, start types.Slot, count uint64) ([]*versioned.Envelope, error) {
	request, err := s.config.SSZ().MarshalSSZ(&envelopesByRangeRequest{start, count})
	if err != nil {
		return nil, err
	}
	return s.envelopes(ctx, id, &envelopesByRange, request, count, func(before []*versioned.Envelope, envelope *versioned.Envelope) error {
		var last *types.Slot
		if len(before) > 0 {
			slot := before[len(before)-1].Slot()
			last = &slot
		}
		return inRange(envelope.Slot(), start, count, last)
	})
}

// EnvelopesByRoot asks for payload envelopes by the roots of their beacon blocks.
func (s *Service) EnvelopesByRoot(ctx context.Context, id peer.ID, roots []types.Root) ([]*versioned.Envelope, error) {
	missing := rootSet(roots)
	return s.envelopes(ctx, id, &envelopesByRoot, encodeRoots(roots), uint64(len(roots)), func(_ []*versioned.Envelope, envelope *versioned.Envelope) error {
		return missing.take(envelope.Message().BeaconBlockRoot)
	})
}

// decodeColumn returns a column of any fork. Its block has what else those of Fulu carry, so that is left out unchecked.
func (s *Service) decodeColumn(fork types.Fork, payload []byte) (*izar.DataColumnSidecar, error) {
	switch {
	case fork < types.Fulu:
		return nil, fmt.Errorf("column of %s", fork)
	case fork == types.Fulu:
		column := new(fulu.DataColumnSidecar)
		if err := s.config.SSZ().UnmarshalSSZ(column, payload); err != nil {
			return nil, err
		}
		return da.FromFulu(s.config, column)
	}
	column := new(izar.DataColumnSidecar)
	return column, s.config.SSZ().UnmarshalSSZ(column, payload)
}

func (s *Service) columns(ctx context.Context, id peer.ID, p *protocol, request []byte, count uint64,
	check func(before []*izar.DataColumnSidecar, column *izar.DataColumnSidecar) error) ([]*izar.DataColumnSidecar, error) {
	var columns []*izar.DataColumnSidecar
	err := s.request(ctx, id, p, request, count, func(digest types.ForkDigest, payload []byte) error {
		column, err := s.decodeColumn(s.forks[digest], payload)
		if err != nil {
			return exchange.Bad("%v", err)
		}
		if err := s.checkDigest(column.Slot, digest); err != nil {
			return err
		}
		if err := check(columns, column); err != nil {
			return err
		}
		columns = append(columns, column)
		return nil
	})
	return columns, err
}

// ColumnsByRange asks for some data columns of the count slots from start on the peer's chain.
func (s *Service) ColumnsByRange(ctx context.Context, id peer.ID, start types.Slot, count uint64, wanted []types.ColumnIndex) ([]*izar.DataColumnSidecar, error) {
	request, err := s.config.SSZ().MarshalSSZ(&columnsByRangeRequest{start, count, wanted})
	if err != nil {
		return nil, err
	}
	return s.columns(ctx, id, &columnsByRange, request, count*uint64(len(wanted)), func(before []*izar.DataColumnSidecar, column *izar.DataColumnSidecar) error {
		if !slices.Contains(wanted, column.Index) {
			return exchange.Bad("column %d was not asked for", column.Index)
		}
		var last *types.Slot
		if len(before) > 0 {
			// The columns of a slot follow each other in order.
			if b := before[len(before)-1]; b.Slot != column.Slot {
				last = &b.Slot
			} else if b.Index >= column.Index || b.BeaconBlockRoot != column.BeaconBlockRoot {
				return exchange.Bad("column %d of slot %d is out of order", column.Index, column.Slot)
			}
		}
		return inRange(column.Slot, start, count, last)
	})
}

// ColumnsByRoot asks for data columns by the roots of their blocks.
func (s *Service) ColumnsByRoot(ctx context.Context, id peer.ID, ids []izar.DataColumnsByRootIdentifier) ([]*izar.DataColumnSidecar, error) {
	request, err := s.config.SSZ().MarshalSSZ(&ids)
	if err != nil {
		return nil, err
	}
	type key struct {
		root  types.Root
		index types.ColumnIndex
	}
	missing := map[key]bool{}
	for _, block := range ids {
		for _, column := range block.Columns {
			missing[key{block.BlockRoot, column}] = true
		}
	}
	return s.columns(ctx, id, &columnsByRoot, request, uint64(len(missing)), func(_ []*izar.DataColumnSidecar, column *izar.DataColumnSidecar) error {
		k := key{column.BeaconBlockRoot, column.Index}
		if !missing[k] {
			return exchange.Bad("column %d of block %x was not asked for, or came twice", column.Index, column.BeaconBlockRoot)
		}
		delete(missing, k)
		return nil
	})
}

func encodeRoots(roots []types.Root) []byte {
	encoded := make([]byte, 0, 32*len(roots))
	for _, root := range roots {
		encoded = append(encoded, root[:]...)
	}
	return encoded
}

// roots are those that a peer has yet to answer.
type rootsLeft map[types.Root]bool

func rootSet(roots []types.Root) rootsLeft {
	set := rootsLeft{}
	for _, root := range roots {
		set[root] = true
	}
	return set
}

func (l rootsLeft) take(root types.Root) error {
	if !l[root] {
		return exchange.Bad("block %x was not asked for, or came twice", root)
	}
	delete(l, root)
	return nil
}
