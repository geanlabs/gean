package p2p

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"iter"
	"sync"
	"sync/atomic"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"golang.org/x/time/rate"

	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/core/p2p/host"
	"github.com/geanlabs/gean/internal/core/p2p/reqresp"
	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

const (
	// maxAnswerSize ends an answer once it has sent this many bytes. A full one could take over a
	// gigabyte, and a peer that gives up on it halfway has nothing; one that gets less asks again.
	maxAnswerSize = 16 << 20
	// serveRate and serveBurst bound the bytes a second that one peer is sent. The burst has to fit the
	// largest chunk.
	serveRate  = 8 << 20
	serveBurst = 2 * maxAnswerSize
	// requestCost is what a request counts as on top of its answer, for the work of one that finds
	// nothing.
	requestCost = 1 << 10
	// maxWaitingInbound is how many of a peer's requests of a protocol wait before more are refused. An
	// honest one may be a request ahead of us, when it has read an answer that we are still closing.
	maxWaitingInbound = 4
)

// ErrUnavailable is of a request for slots that the node does not have, though the network expects
// nodes to.
var ErrUnavailable = errors.New("resource unavailable")

// Object is an encoded block, envelope or column of a slot.
type Object struct {
	Slot types.Slot
	SSZ  []byte
}

// Objects yields an answer in the order it is sent. An error ends it.
type Objects = iter.Seq2[Object, error]

// Node is what the service needs of the node it serves. Its methods are called from many goroutines.
//
// The ranges are of the chain of the head, and a range that starts before what the node has is
// ErrUnavailable. What is asked for by root and not found is left out.
type Node interface {
	Status() Status
	MetaData() MetaData

	BlocksByRange(start types.Slot, count uint64) Objects
	// BlocksByHead goes from the block of root back through its ancestors.
	BlocksByHead(root types.Root, count uint64) Objects
	BlocksByRoot(roots []types.Root) Objects
	EnvelopesByRange(start types.Slot, count uint64) Objects
	EnvelopesByRoot(roots []types.Root) Objects
	ColumnsByRange(start types.Slot, count uint64, columns []types.ColumnIndex) Objects
	ColumnsByRoot(ids []izar.DataColumnsByRootIdentifier) Objects

	// Conflicts reports whether the chain is known to have finalized another block than root at epoch.
	Conflicts(epoch types.Epoch, root types.Root) bool
}

// Service answers and makes requests, and keeps track of the connected peers. Its methods may be called
// from any goroutine.
type Service struct {
	config      *types.Config
	host        *host.Host
	genesisRoot types.Root
	node        Node
	// epoch is the one last given to UpdateRecord.
	epoch atomic.Uint64
	// forks has the fork of each fork digest that the config leads to.
	forks map[types.ForkDigest]types.Fork

	inbound, outbound *gate

	mu       sync.Mutex
	limiters map[peer.ID]*rate.Limiter
	remotes  map[peer.ID]*remote

	timing timing
}

// New returns a service of the chain whose genesis validators root is genesisRoot, and starts to answer
// requests and to check on peers.
func New(ctx context.Context, c *types.Config, h *host.Host, genesisRoot types.Root, node Node) *Service {
	s := &Service{
		config: c, host: h, genesisRoot: genesisRoot, node: node,
		inbound: newGate(maxWaitingInbound), outbound: newGate(maxWaitingOutbound),
		limiters: map[peer.ID]*rate.Limiter{}, remotes: map[peer.ID]*remote{}, timing: defaultTiming(c),
		forks: map[types.ForkDigest]types.Fork{},
	}
	for epoch := types.Epoch(0); epoch != types.FarFutureEpoch; epoch = c.NextForkEpoch(epoch) {
		s.forks[c.ComputeForkDigest(genesisRoot, epoch)] = c.ForkAt(epoch)
	}
	for p, answer := range map[*protocol]func(peer.ID, []byte) Objects{
		&statusProtocol:     s.answerStatus,
		&goodbyeProtocol:    s.answerGoodbye,
		&pingProtocol:       s.answerPing,
		&metaDataProtocol:   s.answerMetaData,
		&metaDataV3Protocol: s.answerMetaDataV3,
		&blocksByRange:      s.answerBlocksByRange,
		&blocksByHead:       s.answerBlocksByHead,
		&blocksByRoot:       s.answerBlocksByRoot,
		&envelopesByRange:   s.answerEnvelopesByRange,
		&envelopesByRoot:    s.answerEnvelopesByRoot,
		&columnsByRange:     s.answerColumnsByRange,
		&columnsByRoot:      s.answerColumnsByRoot,
	} {
		h.HandleStream(p.id(), func(stream network.Stream) {
			if err := s.serve(ctx, stream, p, answer); err != nil {
				logger.Warn(logger.Network, "%s request of %s: %v", p.name, stream.Conn().RemotePeer(), err)
				_ = stream.Reset()
			}
		})
	}
	h.SetPeerHandler(s.keep)
	return s
}

// requestError is a request that the peer got wrong.
type requestError string

func (e requestError) Error() string { return string(e) }

func (s *Service) serve(ctx context.Context, stream network.Stream, p *protocol, answer func(peer.ID, []byte) Objects) error {
	id := stream.Conn().RemotePeer()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := s.inbound.enter(ctx, id, p); err != nil {
		return err
	}
	defer s.inbound.leave(id, p)

	limiter := s.limiter(id)
	if err := limiter.WaitN(ctx, requestCost); err != nil {
		return err
	}
	request, err := s.readRequest(stream, p)
	if err != nil {
		if reqresp.IsStreamTimeout(err) {
			return err
		}
		reqresp.WriteResponse(stream, p.name, reqresp.RespInvalidRequest, nil, []byte("malformed request"))
		return nil
	}

	sent := 0
	for object, err := range answer(id, request) {
		if err != nil {
			code, message := errorResponse(err)
			if code == reqresp.RespServerError {
				logger.Error(logger.Network, "%s request of %s: %v", p.name, id, err)
			}
			reqresp.WriteResponse(stream, p.name, code, nil, []byte(message))
			return nil
		}
		// The spec has a rate limit hold chunks back rather than refuse them.
		if err := limiter.WaitN(ctx, len(object.SSZ)); err != nil {
			return err
		}
		var digest []byte
		if p.context {
			d := s.forkDigest(object.Slot)
			digest = d[:]
		}
		if !reqresp.WriteResponse(stream, p.name, reqresp.RespSuccess, digest, object.SSZ) {
			_ = stream.Reset()
			return nil
		}
		if sent += len(object.SSZ); sent >= maxAnswerSize {
			return nil
		}
	}
	return nil
}

func errorResponse(err error) (byte, string) {
	var invalid requestError
	switch {
	case errors.As(err, &invalid):
		return reqresp.RespInvalidRequest, string(invalid)
	case errors.Is(err, ErrUnavailable):
		return reqresp.RespResourceUnavailable, ErrUnavailable.Error()
	default:
		return reqresp.RespServerError, "internal error"
	}
}

// readRequest reads the request of a stream, which has one deadline for all of it. A protocol without
// a request may send nothing, or an empty payload.
func (s *Service) readRequest(stream network.Stream, p *protocol) ([]byte, error) {
	size := p.requestSize(s.config)
	// The most that size bytes take encoded, and one more to tell a request that is over it.
	limit := size + size/6 + 64
	reqresp.ArmReadDeadline(stream)
	encoded, err := io.ReadAll(io.LimitReader(stream, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(encoded)) > limit {
		return nil, fmt.Errorf("request is over %d bytes", limit)
	}
	if size == 0 && len(encoded) == 0 {
		return nil, nil
	}
	request, err := reqresp.DecodePayload(encoded)
	if err == nil && int64(len(request)) > size {
		err = fmt.Errorf("request has %d bytes, more than %d", len(request), size)
	}
	return request, err
}

// limiter returns a peer's limiter. A full one holds nothing against its peer, so those make room.
func (s *Service) limiter(id peer.ID) *rate.Limiter {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l := s.limiters[id]; l != nil {
		return l
	}
	for other, l := range s.limiters {
		if l.TokensAt(time.Now()) >= serveBurst {
			delete(s.limiters, other)
		}
	}
	l := rate.NewLimiter(serveRate, serveBurst)
	s.limiters[id] = l
	return l
}

func (s *Service) forkDigest(slot types.Slot) types.ForkDigest {
	return s.config.ComputeForkDigest(s.genesisRoot, types.Epoch(uint64(slot)/s.config.SlotsPerEpoch))
}

func one(value []byte, err error) Objects {
	return func(yield func(Object, error) bool) { yield(Object{SSZ: value}, err) }
}

func fail(format string, args ...any) Objects {
	return one(nil, requestError(fmt.Sprintf(format, args...)))
}

func (s *Service) answerStatus(id peer.ID, request []byte) Objects {
	var status Status
	if err := s.config.SSZ().UnmarshalSSZ(&status, request); err != nil {
		return fail("malformed status")
	}
	s.told(id, status)
	ours := s.node.Status()
	return one(s.config.SSZ().MarshalSSZ(&ours))
}

func (s *Service) answerGoodbye(id peer.ID, request []byte) Objects {
	if len(request) != 8 {
		return fail("malformed goodbye")
	}
	logger.Info(logger.Network, "%s says goodbye: %d", id, binary.LittleEndian.Uint64(request))
	return func(yield func(Object, error) bool) {
		yield(Object{SSZ: request}, nil)
		_ = s.host.Disconnect(id)
	}
}

func (s *Service) answerPing(_ peer.ID, request []byte) Objects {
	if len(request) != 8 {
		return fail("malformed ping")
	}
	return one(binary.LittleEndian.AppendUint64(nil, s.node.MetaData().SeqNumber), nil)
}

func (s *Service) answerMetaData(peer.ID, []byte) Objects {
	metaData := s.node.MetaData()
	return one(s.config.SSZ().MarshalSSZ(&metaData))
}

func (s *Service) answerMetaDataV3(peer.ID, []byte) Objects {
	metaData := s.node.MetaData()
	return one(s.config.SSZ().MarshalSSZ(&metaDataV3{
		SeqNumber: metaData.SeqNumber, Attnets: metaData.Attnets, Syncnets: Syncnets(s.config, types.Epoch(s.epoch.Load())), CustodyGroupCount: metaData.CustodyGroupCount,
	}))
}

func (s *Service) answerBlocksByRange(_ peer.ID, request []byte) Objects {
	var r blocksByRangeRequest
	if err := s.config.SSZ().UnmarshalSSZ(&r, request); err != nil || r.Count == 0 || r.Step != 1 {
		return fail("count cannot be 0 and step must be 1")
	}
	return s.node.BlocksByRange(r.StartSlot, min(r.Count, s.config.MaxRequestBlocksDeneb))
}

func (s *Service) answerBlocksByHead(_ peer.ID, request []byte) Objects {
	var r blocksByHeadRequest
	if err := s.config.SSZ().UnmarshalSSZ(&r, request); err != nil || r.Count == 0 {
		return fail("count cannot be 0")
	}
	return s.node.BlocksByHead(r.BeaconRoot, min(r.Count, s.config.MaxRequestBlocksDeneb))
}

func (s *Service) answerBlocksByRoot(_ peer.ID, request []byte) Objects {
	roots, err := decodeRoots(request)
	if err != nil {
		return one(nil, err)
	}
	return s.node.BlocksByRoot(roots)
}

func (s *Service) answerEnvelopesByRange(_ peer.ID, request []byte) Objects {
	var r envelopesByRangeRequest
	if err := s.config.SSZ().UnmarshalSSZ(&r, request); err != nil || r.Count == 0 {
		return fail("count cannot be 0")
	}
	return s.node.EnvelopesByRange(r.StartSlot, min(r.Count, s.config.MaxRequestPayloads))
}

func (s *Service) answerEnvelopesByRoot(_ peer.ID, request []byte) Objects {
	roots, err := decodeRoots(request)
	if err != nil {
		return one(nil, err)
	}
	return s.node.EnvelopesByRoot(roots)
}

func (s *Service) answerColumnsByRange(_ peer.ID, request []byte) Objects {
	var r columnsByRangeRequest
	if err := s.config.SSZ().UnmarshalSSZ(&r, request); err != nil || r.Count == 0 {
		return fail("count cannot be 0")
	}
	columns, err := distinctColumns(r.Columns)
	if err != nil {
		return one(nil, err)
	}
	return s.node.ColumnsByRange(r.StartSlot, min(r.Count, s.config.MaxRequestBlocksDeneb), columns)
}

func (s *Service) answerColumnsByRoot(_ peer.ID, request []byte) Objects {
	var ids []izar.DataColumnsByRootIdentifier
	if err := s.config.SSZ().UnmarshalSSZ(&ids, request); err != nil {
		return fail("malformed identifiers")
	}
	if uint64(len(ids)) > s.config.MaxRequestBlocksDeneb {
		return fail("more than %d blocks", s.config.MaxRequestBlocksDeneb)
	}
	// Columns of a block named twice are put together, so that none is sent twice.
	index := map[types.Root]int{}
	var merged []izar.DataColumnsByRootIdentifier
	for _, id := range ids {
		n, ok := index[id.BlockRoot]
		if !ok {
			n = len(merged)
			index[id.BlockRoot] = n
			merged = append(merged, izar.DataColumnsByRootIdentifier{BlockRoot: id.BlockRoot})
		}
		merged[n].Columns = append(merged[n].Columns, id.Columns...)
	}
	for n := range merged {
		var err error
		if merged[n].Columns, err = distinctColumns(merged[n].Columns); err != nil {
			return one(nil, err)
		}
	}
	return s.node.ColumnsByRoot(merged)
}

// decodeRoots returns the roots of a request in order, each once: one named over and over would be sent
// over and over.
func decodeRoots(request []byte) ([]types.Root, error) {
	if len(request)%32 != 0 {
		return nil, requestError("malformed roots")
	}
	seen := map[types.Root]bool{}
	var roots []types.Root
	for ; len(request) > 0; request = request[32:] {
		if root := types.Root(request[:32]); !seen[root] {
			seen[root] = true
			roots = append(roots, root)
		}
	}
	return roots, nil
}

// distinctColumns returns columns in ascending order, each once.
func distinctColumns(columns []types.ColumnIndex) ([]types.ColumnIndex, error) {
	var asked [da.NumberOfColumns]bool
	for _, column := range columns {
		if column >= da.NumberOfColumns {
			return nil, requestError(fmt.Sprintf("no column %d", column))
		}
		asked[column] = true
	}
	var distinct []types.ColumnIndex
	for column, ok := range asked {
		if ok {
			distinct = append(distinct, types.ColumnIndex(column))
		}
	}
	return distinct, nil
}
