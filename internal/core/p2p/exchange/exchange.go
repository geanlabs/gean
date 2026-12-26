// Package exchange is how nodes ask each other for things: a request, and an answer of any number of
// chunks. It holds what each peer may ask for and send within bounds. The protocols and what they carry are
// the chain's.
package exchange

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"golang.org/x/time/rate"

	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/core/p2p/host"
	"github.com/geanlabs/gean/internal/core/p2p/reqresp"
)

const (
	// maxAnswerSize ends an answer once it has sent this many bytes. A full one could take over a
	// gigabyte, and a peer that gives up on it halfway has nothing; one that gets less asks again.
	maxAnswerSize = 16 << 20
	// maxReadSize ends the reading of an answer. It is over what gean sends, as others may send more, and
	// keeps a peer from filling the memory with chunks that are each allowed.
	maxReadSize = 4 * maxAnswerSize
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
	// maxWaitingOutbound is how many requests of a protocol wait for a peer.
	maxWaitingOutbound = 64
)

var (
	// ErrUnavailable is of a request for what the node does not have, though the network expects nodes to.
	ErrUnavailable = errors.New("resource unavailable")
	// ErrBadResponse is of a response that breaks the protocol, which is the peer's fault.
	ErrBadResponse = errors.New("bad response")
)

// Bad returns an ErrBadResponse that says what is wrong.
func Bad(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrBadResponse, fmt.Sprintf(format, args...))
}

// InvalidRequest is an error of a request that the peer got wrong. The peer is told.
type InvalidRequest string

func (e InvalidRequest) Error() string { return string(e) }

// ResponseError is an error that a peer answered with.
type ResponseError struct {
	Code    byte
	Message string
}

func (e *ResponseError) Error() string { return fmt.Sprintf("peer answered %d: %q", e.Code, e.Message) }

// Protocol is a request protocol.
type Protocol struct {
	ID          string
	Name        string // for logs and metrics
	RequestSize int64  // the most bytes that its request takes
	ContextSize int    // how many bytes come before the payload of each chunk
}

// Chunk is a part of an answer.
type Chunk struct {
	Context, Payload []byte
}

// Answer yields chunks in the order they are sent. An error ends it.
type Answer = iter.Seq2[Chunk, error]

// Exchange answers and makes requests. Its methods may be called from any goroutine.
type Exchange struct {
	host *host.Host
	// Patience is how long a peer has to answer a request, on top of a second for each Rate bytes that it
	// sends. They are not to change once there are requests.
	Patience time.Duration
	Rate     int

	inbound, outbound *gate

	mu       sync.Mutex
	limiters map[peer.ID]*rate.Limiter
}

func New(h *host.Host) *Exchange {
	return &Exchange{
		host: h, Patience: reqresp.Timeout, Rate: 256 << 10,
		inbound: newGate(maxWaitingInbound), outbound: newGate(maxWaitingOutbound), limiters: map[peer.ID]*rate.Limiter{},
	}
}

// Handle has answer answer the requests of a protocol, until ctx is done.
func (e *Exchange) Handle(ctx context.Context, p *Protocol, answer func(id peer.ID, request []byte) Answer) {
	e.host.HandleStream(p.ID, func(stream network.Stream) {
		if err := e.serve(ctx, stream, p, answer); err != nil {
			logger.Warn(logger.Network, "%s request of %s: %v", p.Name, stream.Conn().RemotePeer(), err)
			_ = stream.Reset()
		}
	})
}

func (e *Exchange) serve(ctx context.Context, stream network.Stream, p *Protocol, answer func(peer.ID, []byte) Answer) error {
	id := stream.Conn().RemotePeer()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := e.inbound.enter(ctx, id, p); err != nil {
		return err
	}
	defer e.inbound.leave(id, p)

	limiter := e.limiter(id)
	if err := limiter.WaitN(ctx, requestCost); err != nil {
		return err
	}
	request, err := readRequest(stream, p)
	if err != nil {
		if reqresp.IsStreamTimeout(err) {
			return err
		}
		reqresp.WriteResponse(stream, p.Name, reqresp.RespInvalidRequest, nil, []byte("malformed request"))
		return nil
	}

	sent := 0
	for chunk, err := range answer(id, request) {
		if err != nil {
			code, message := errorResponse(err)
			if code == reqresp.RespServerError {
				logger.Error(logger.Network, "%s request of %s: %v", p.Name, id, err)
			}
			reqresp.WriteResponse(stream, p.Name, code, nil, []byte(message))
			return nil
		}
		// The spec has a rate limit hold chunks back rather than refuse them.
		if err := limiter.WaitN(ctx, len(chunk.Payload)); err != nil {
			return err
		}
		if !reqresp.WriteResponse(stream, p.Name, reqresp.RespSuccess, chunk.Context, chunk.Payload) {
			_ = stream.Reset()
			return nil
		}
		if sent += len(chunk.Payload); sent >= maxAnswerSize {
			return nil
		}
	}
	return nil
}

func errorResponse(err error) (byte, string) {
	var invalid InvalidRequest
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
func readRequest(stream network.Stream, p *Protocol) ([]byte, error) {
	// The most that a request takes encoded, and one more to tell one that is over it.
	limit := p.RequestSize + p.RequestSize/6 + 64
	reqresp.ArmReadDeadline(stream)
	encoded, err := io.ReadAll(io.LimitReader(stream, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(encoded)) > limit {
		return nil, fmt.Errorf("request is over %d bytes", limit)
	}
	if p.RequestSize == 0 && len(encoded) == 0 {
		return nil, nil
	}
	request, err := reqresp.DecodePayload(encoded)
	if err == nil && int64(len(request)) > p.RequestSize {
		err = fmt.Errorf("request has %d bytes, more than %d", len(request), p.RequestSize)
	}
	return request, err
}

// limiter returns a peer's limiter. A full one holds nothing against its peer, so those make room.
func (e *Exchange) limiter(id peer.ID) *rate.Limiter {
	e.mu.Lock()
	defer e.mu.Unlock()
	if l := e.limiters[id]; l != nil {
		return l
	}
	for other, l := range e.limiters {
		if l.TokensAt(time.Now()) >= serveBurst {
			delete(e.limiters, other)
		}
	}
	l := rate.NewLimiter(serveRate, serveBurst)
	e.limiters[id] = l
	return l
}

// Request sends a request and gives accept each chunk of the answer, of which there may be maxChunks. The
// context of a chunk is only good until accept returns.
func (e *Exchange) Request(ctx context.Context, id peer.ID, p *Protocol, request []byte, maxChunks uint64, accept func(Chunk) error) (err error) {
	if err := e.outbound.enter(ctx, id, p); err != nil {
		return err
	}
	defer e.outbound.leave(id, p)

	open, cancel := context.WithTimeout(ctx, reqresp.Timeout)
	defer cancel()
	stream, err := e.host.NewStream(open, id, p.ID)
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

	if p.RequestSize == 0 {
		err = stream.CloseWrite()
	} else {
		err = reqresp.WriteRequest(stream, p.Name, request)
	}
	if err != nil {
		return err
	}

	chunkContext := make([]byte, p.ContextSize)
	reader := bufio.NewReader(stream)
	deadline := time.Now().Add(e.Patience)
	for chunks, size := uint64(0), 0; chunks < maxChunks && size < maxReadSize; chunks++ {
		if err := stream.SetReadDeadline(deadline); err != nil {
			return err
		}
		if _, err := reader.Peek(1); err == io.EOF {
			return nil
		}
		code, payload, err := reqresp.ReadChunk(reader, p.Name, chunkContext, reqresp.MaxPayloadSize)
		if err != nil {
			return err
		}
		if code != reqresp.RespSuccess {
			return &ResponseError{Code: code, Message: string(payload)}
		}
		if err := accept(Chunk{chunkContext, payload}); err != nil {
			return err
		}
		size += len(payload)
		deadline = deadline.Add(time.Duration(len(payload)) * time.Second / time.Duration(e.Rate))
	}
	return nil
}

// RequestOne sends a request that is answered with one chunk, and returns its payload.
func (e *Exchange) RequestOne(ctx context.Context, id peer.ID, p *Protocol, request []byte) ([]byte, error) {
	var response []byte
	err := e.Request(ctx, id, p, request, 1, func(chunk Chunk) error {
		response = chunk.Payload
		return nil
	})
	if err == nil && response == nil {
		err = Bad("no chunk")
	}
	return response, err
}
