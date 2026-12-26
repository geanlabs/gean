package testchain

import (
	"context"
	"encoding/binary"
	"errors"
	"math/big"
	"slices"
	"sync"

	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// Engine stands in for an execution client. It judges every payload valid, and builds payloads without
// transactions.
type Engine struct {
	config *types.Config

	mu     sync.Mutex
	builds []engineBuild
	// blobs is how many the payloads have, and value what they pay.
	blobs int
	value int64
	// requests are of the next payload that is started.
	requests izar.ExecutionRequests
}

type engineBuild struct {
	parent     types.Hash32
	attributes execution.PayloadAttributes
	requests   izar.ExecutionRequests
}

// NewEngine returns an execution client.
func NewEngine(c *types.Config) *Engine { return &Engine{config: c} }

// SetBlobs sets how many blobs the payloads have.
func (e *Engine) SetBlobs(count int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.blobs = count
}

// SetValue sets what the payloads pay, in wei.
func (e *Engine) SetValue(wei int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.value = wei
}

// SetRequests sets the requests of the next payload that is started.
func (e *Engine) SetRequests(requests izar.ExecutionRequests) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.requests = requests
}

// Builds returns the attributes of the payloads that were started.
func (e *Engine) Builds() []execution.PayloadAttributes {
	e.mu.Lock()
	defer e.mu.Unlock()
	var all []execution.PayloadAttributes
	for _, b := range e.builds {
		all = append(all, b.attributes)
	}
	return all
}

// NewPayload is engine_newPayload.
func (*Engine) NewPayload(context.Context, *izar.NewPayloadRequest) (execution.PayloadStatus, error) {
	return execution.PayloadStatus{Validity: execution.Valid}, nil
}

// ForkchoiceUpdated is engine_forkchoiceUpdated.
func (e *Engine) ForkchoiceUpdated(_ context.Context, state execution.ForkchoiceState, attributes *execution.PayloadAttributes,
	_ *[16]byte) (execution.PayloadStatus, *execution.PayloadID, error) {
	status := execution.PayloadStatus{Validity: execution.Valid}
	if attributes == nil {
		return status, nil, nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.builds = append(e.builds, engineBuild{state.Head, *attributes, e.requests})
	e.requests = izar.ExecutionRequests{}
	var id execution.PayloadID
	binary.BigEndian.PutUint64(id[:], uint64(len(e.builds)))
	return status, &id, nil
}

// GetColumns is engine_getBlobs. No transaction was public before its payload.
func (*Engine) GetColumns(context.Context, []types.VersionedHash, []types.ColumnIndex) ([]*izar.DataColumnSidecar, error) {
	return nil, nil
}

// GetBlobs is engine_getBlobs of Fulu.
func (*Engine) GetBlobs(context.Context, []types.VersionedHash) (blobs [][]byte, proofs []types.KZGProof, err error) {
	return nil, nil, nil
}

// GetPayload is engine_getPayload.
func (e *Engine) GetPayload(_ context.Context, id execution.PayloadID, _ types.Slot) (*execution.BuiltPayload, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := binary.BigEndian.Uint64(id[:])
	if n == 0 || n > uint64(len(e.builds)) {
		return nil, errors.New("unknown payload")
	}
	build := &e.builds[n-1]
	a := &build.attributes
	built := &execution.BuiltPayload{Value: big.NewInt(e.value), Requests: build.requests, Payload: izar.ExecutionPayload{
		ParentHash: build.parent, FeeRecipient: a.SuggestedFeeRecipient, PrevRandao: a.PrevRandao, GasLimit: a.TargetGasLimit,
		SlotNumber: uint64(a.SlotNumber), BlockNumber: uint64(a.SlotNumber), Timestamp: a.Timestamp, Withdrawals: a.Withdrawals,
	}}
	for range e.blobs {
		built.Blobs.Commitments = append(built.Blobs.Commitments, types.KZGCommitment{0xc0})
		built.Blobs.Blobs = append(built.Blobs.Blobs, make([]byte, 131072))
	}
	built.Blobs.Proofs = slices.Repeat([]types.KZGProof{{0xc0}}, e.blobs*da.NumberOfColumns)
	var err error
	built.Payload.BlockHash, err = execution.BlockHash(e.config, &izar.ExecutionPayloadEnvelope{
		Payload: built.Payload, ExecutionRequests: built.Requests, ParentBeaconBlockRoot: a.ParentBeaconBlockRoot,
	})
	return built, err
}
