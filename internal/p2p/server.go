package p2p

import (
	"context"
	"encoding/binary"
	"fmt"
	"iter"
	"sync"
	"sync/atomic"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/core/p2p/exchange"
	"github.com/geanlabs/gean/internal/core/p2p/host"
	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// limits end an answer early, as a full one could take over a gigabyte, and a peer that gives up on it
// halfway has nothing. One that gets less asks again.
var limits = exchange.Limits{Answer: 16 << 20, Rate: 8 << 20, Burst: 32 << 20}

var (
	// ErrUnavailable is of a request for slots that the node does not have, though the network expects nodes to.
	ErrUnavailable = exchange.ErrUnavailable
	// ErrBadResponse is of a response that breaks the protocol, which is the peer's fault.
	ErrBadResponse = exchange.ErrBadResponse
)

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
	genesis     time.Time
	node        Node
	// epoch is the one last given to UpdateRecord.
	epoch atomic.Uint64
	// forks has the fork of each fork digest that the config leads to.
	forks map[types.ForkDigest]types.Fork

	exchange *exchange.Exchange

	mu      sync.Mutex
	remotes map[peer.ID]*remote

	timing timing
}

// New returns a service of the chain that starts at genesis and whose genesis validators root is genesisRoot,
// and starts to answer requests and to check on peers.
func New(ctx context.Context, c *types.Config, h *host.Host, genesisRoot types.Root, genesis time.Time, node Node) *Service {
	s := &Service{
		config: c, host: h, genesisRoot: genesisRoot, genesis: genesis, node: node,
		exchange: exchange.New(h, limits), remotes: map[peer.ID]*remote{}, timing: defaultTiming(c),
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
		s.exchange.Handle(ctx, p.wire(c), func(id peer.ID, request []byte) exchange.Answer {
			return s.chunks(p, answer(id, request))
		})
	}
	h.SetPeerHandler(s.keep)
	return s
}

// chunks returns how objects are sent, with the fork digest of each if the protocol has that.
func (s *Service) chunks(p *protocol, objects Objects) exchange.Answer {
	return func(yield func(exchange.Chunk, error) bool) {
		for object, err := range objects {
			chunk := exchange.Chunk{Payload: object.SSZ}
			if p.context && err == nil {
				digest := s.forkDigest(object.Slot)
				chunk.Context = digest[:]
			}
			if !yield(chunk, err) {
				return
			}
		}
	}
}

func (s *Service) forkDigest(slot types.Slot) types.ForkDigest {
	return s.config.ComputeForkDigest(s.genesisRoot, types.Epoch(uint64(slot)/s.config.SlotsPerEpoch))
}

func one(value []byte, err error) Objects {
	return func(yield func(Object, error) bool) { yield(Object{SSZ: value}, err) }
}

func fail(format string, args ...any) Objects {
	return one(nil, exchange.InvalidRequest(fmt.Sprintf(format, args...)))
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
		return nil, exchange.InvalidRequest("malformed roots")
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
			return nil, exchange.InvalidRequest(fmt.Sprintf("no column %d", column))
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
