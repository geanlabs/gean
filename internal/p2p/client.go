package p2p

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	libp2pprotocol "github.com/libp2p/go-libp2p/core/protocol"
	"github.com/multiformats/go-multistream"

	"github.com/geanlabs/gean/internal/core/p2p/reqresp"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

const (
	// maxReadSize ends the reading of an answer. It is over what gean sends, as others may send more, and
	// keeps a peer from filling the memory with chunks that are each allowed.
	maxReadSize = 4 * maxAnswerSize
	// maxWaitingOutbound is how many requests of a protocol wait for a peer.
	maxWaitingOutbound = 64
)

// ErrBadResponse is of a response that breaks the protocol, which is the peer's fault.
var ErrBadResponse = errors.New("bad response")

func bad(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrBadResponse, fmt.Sprintf(format, args...))
}

// ResponseError is an error that a peer answered with.
type ResponseError struct {
	Code    byte
	Message string
}

func (e *ResponseError) Error() string { return fmt.Sprintf("peer answered %d: %q", e.Code, e.Message) }

// request sends a request and gives accept the fork digest and payload of each chunk of the answer, of
// which there may be maxChunks.
func (s *Service) request(ctx context.Context, id peer.ID, p *protocol, request []byte, maxChunks uint64,
	accept func(digest types.ForkDigest, payload []byte) error) (err error) {
	if err := s.outbound.enter(ctx, id, p); err != nil {
		return err
	}
	defer s.outbound.leave(id, p)

	open, cancel := context.WithTimeout(ctx, reqresp.Timeout)
	defer cancel()
	stream, err := s.host.NewStream(open, id, p.id())
	if err != nil {
		return err
	}
	// A peer may count a reset against us, so one is only for an answer cut short by an error.
	defer func() {
		if err != nil {
			_ = stream.Reset()
		} else {
			_ = stream.Close()
		}
	}()
	defer context.AfterFunc(ctx, func() { _ = stream.Reset() })()

	if p.requestSize(s.config) == 0 {
		err = stream.CloseWrite()
	} else {
		err = reqresp.WriteRequest(stream, p.name, request)
	}
	if err != nil {
		return err
	}

	var digest types.ForkDigest
	var chunkContext []byte
	if p.context {
		chunkContext = digest[:]
	}
	reader := bufio.NewReader(stream)
	deadline := time.Now().Add(s.timing.answer)
	for chunks, size := uint64(0), 0; chunks < maxChunks && size < maxReadSize; chunks++ {
		if err := stream.SetReadDeadline(deadline); err != nil {
			return err
		}
		if _, err := reader.Peek(1); err == io.EOF {
			return nil
		}
		code, payload, err := reqresp.ReadChunk(reader, p.name, chunkContext, reqresp.MaxPayloadSize)
		if err != nil {
			return err
		}
		if code != reqresp.RespSuccess {
			return &ResponseError{Code: code, Message: string(payload)}
		}
		if err := accept(digest, payload); err != nil {
			return err
		}
		size += len(payload)
		deadline = deadline.Add(time.Duration(len(payload)) * time.Second / time.Duration(s.timing.answerRate))
	}
	return nil
}

// requestOne sends a request that is answered with one chunk.
func (s *Service) requestOne(ctx context.Context, id peer.ID, p *protocol, request []byte) ([]byte, error) {
	var response []byte
	err := s.request(ctx, id, p, request, 1, func(_ types.ForkDigest, payload []byte) error {
		response = payload
		return nil
	})
	if err == nil && response == nil {
		err = bad("no chunk")
	}
	return response, err
}

// Status exchanges statuses with a peer.
func (s *Service) Status(ctx context.Context, id peer.ID) (Status, error) {
	ours := s.node.Status()
	request, err := s.config.SSZ().MarshalSSZ(&ours)
	if err != nil {
		return Status{}, err
	}
	response, err := s.requestOne(ctx, id, &statusProtocol, request)
	if err != nil {
		return Status{}, err
	}
	var theirs Status
	if err := s.config.SSZ().UnmarshalSSZ(&theirs, response); err != nil {
		return Status{}, bad("status: %v", err)
	}
	return theirs, nil
}

// MetaData asks for a peer's metadata.
func (s *Service) MetaData(ctx context.Context, id peer.ID) (MetaData, error) {
	response, err := s.requestOne(ctx, id, &metaDataProtocol, nil)
	if errors.Is(err, multistream.ErrNotSupported[libp2pprotocol.ID]{}) {
		return s.metaDataV3(ctx, id)
	}
	if err != nil {
		return MetaData{}, err
	}
	var metaData MetaData
	if err := s.config.SSZ().UnmarshalSSZ(&metaData, response); err != nil {
		return MetaData{}, bad("metadata: %v", err)
	}
	return metaData, nil
}

func (s *Service) metaDataV3(ctx context.Context, id peer.ID) (MetaData, error) {
	response, err := s.requestOne(ctx, id, &metaDataV3Protocol, nil)
	if err != nil {
		return MetaData{}, err
	}
	var metaData metaDataV3
	if err := s.config.SSZ().UnmarshalSSZ(&metaData, response); err != nil {
		return MetaData{}, bad("metadata: %v", err)
	}
	return MetaData{SeqNumber: metaData.SeqNumber, Attnets: metaData.Attnets, CustodyGroupCount: metaData.CustodyGroupCount}, nil
}

// Ping tells a peer our metadata's sequence number and returns the peer's.
func (s *Service) Ping(ctx context.Context, id peer.ID) (uint64, error) {
	response, err := s.requestOne(ctx, id, &pingProtocol, binary.LittleEndian.AppendUint64(nil, s.node.MetaData().SeqNumber))
	if err != nil {
		return 0, err
	}
	if len(response) != 8 {
		return 0, bad("ping has %d bytes", len(response))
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
		return bad("fork digest %x of slot %d, want %x", digest, slot, want)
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
			return bad("%v", err)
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
		return bad("slot %d is out of range or order", slot)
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
			return bad("block %x, want %x", got, want)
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
			return bad("%v", err)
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

func (s *Service) columns(ctx context.Context, id peer.ID, p *protocol, request []byte, count uint64,
	check func(before []*izar.DataColumnSidecar, column *izar.DataColumnSidecar) error) ([]*izar.DataColumnSidecar, error) {
	var columns []*izar.DataColumnSidecar
	err := s.request(ctx, id, p, request, count, func(digest types.ForkDigest, payload []byte) error {
		if fork := s.forks[digest]; fork < types.Gloas {
			return bad("column of %s", fork)
		}
		column := new(izar.DataColumnSidecar)
		if err := s.config.SSZ().UnmarshalSSZ(column, payload); err != nil {
			return bad("%v", err)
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
			return bad("column %d was not asked for", column.Index)
		}
		var last *types.Slot
		if len(before) > 0 {
			// The columns of a slot follow each other in order.
			if b := before[len(before)-1]; b.Slot != column.Slot {
				last = &b.Slot
			} else if b.Index >= column.Index || b.BeaconBlockRoot != column.BeaconBlockRoot {
				return bad("column %d of slot %d is out of order", column.Index, column.Slot)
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
			return bad("column %d of block %x was not asked for, or came twice", column.Index, column.BeaconBlockRoot)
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
		return bad("block %x was not asked for, or came twice", root)
	}
	delete(l, root)
	return nil
}
