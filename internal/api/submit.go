package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"reflect"
	"strconv"
	"time"

	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/specjson"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// importTime is how long to wait for what was published to be imported.
const importTime = 4 * time.Second

// readBody reads a body, and whether it is SSZ and not JSON.
func readBody(r *http.Request) (data []byte, isSSZ bool, err error) {
	if data, err = io.ReadAll(r.Body); err != nil {
		return nil, false, badRequest("body: %v", err)
	}
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return data, media == "application/octet-stream", nil
}

// readContainer reads a body in SSZ or JSON into a pointer to its container.
func (a *api) readContainer(r *http.Request, into any) error {
	data, isSSZ, err := readBody(r)
	if err != nil {
		return err
	}
	if err := a.decode(data, isSSZ, into); err != nil {
		return badRequest("body: %v", err)
	}
	return nil
}

// decode reads a container into a pointer to it. JSON goes by way of SSZ, as reading that checks the limits, which
// reading JSON does not.
func (a *api) decode(data []byte, isSSZ bool, into any) error {
	if !isSSZ {
		container := reflect.New(reflect.TypeOf(into).Elem()).Interface()
		err := specjson.Unmarshal(data, container)
		if err == nil {
			data, err = a.config.SSZ().MarshalSSZ(container)
		}
		if err != nil {
			return err
		}
	}
	return a.config.SSZ().UnmarshalSSZ(into, data)
}

// forkOf returns the fork that a request says its body is of, or else today's.
func (a *api) forkOf(r *http.Request) (types.Fork, error) {
	name := r.Header.Get("Eth-Consensus-Version")
	if name == "" {
		return a.config.ForkAt(types.Epoch(uint64(a.Chain.CurrentSlot()) / a.config.SlotsPerEpoch)), nil
	}
	fork, ok := types.ForkNamed(name)
	if !ok || fork < types.Gloas {
		return 0, badRequest("Eth-Consensus-Version %q is not a fork that gean runs", name)
	}
	return fork, nil
}

// kind is a message with its containers before and from Izar on. One of them may be missing.
type kind struct{ bls, izar func() any }

func of[T any]() func() any { return func() any { return new(T) } }

// decodeKind reads a message that is likely of a fork. Its signatures have another length before Izar, so it can be read
// as only one of the containers. The preferences of proposers may be of the fork after the one that a request names.
func (a *api) decodeKind(data []byte, isSSZ bool, fork types.Fork, k kind) (any, error) {
	likely, other := k.bls, k.izar
	if fork == types.Izar {
		likely, other = other, likely
	}
	var first error
	for _, container := range []func() any{likely, other} {
		if container == nil {
			continue
		}
		message := container()
		err := a.decode(data, isSSZ, message)
		if err == nil {
			return message, nil
		}
		if first == nil {
			first = err
		}
	}
	return nil, first
}

// submit passes a message on. One that the node has seen counts as passed on: several nodes of a
// validator client may each get it.
func (a *api) submit(ctx context.Context, message any) error {
	err := a.Gossip.Submit(ctx, message)
	if errors.Is(err, validate.ErrSeen) {
		return nil
	}
	return err
}

// submitAll handles a list of messages. The good ones are passed on even if others are not.
func (a *api) submitAll(k kind) func(*http.Request) (*answer, error) {
	return func(r *http.Request) (*answer, error) {
		fork, err := a.forkOf(r)
		if err != nil {
			return nil, err
		}
		var list []json.RawMessage
		if err := body(r, &list); err != nil {
			return nil, err
		}
		refused := listError{}
		for i, item := range list {
			message, err := a.decodeKind(item, false, fork, k)
			if err == nil {
				err = a.submit(r.Context(), message)
			}
			if err != nil {
				refused[i] = err
			}
		}
		if len(refused) > 0 {
			return nil, refused
		}
		return &answer{}, nil
	}
}

// submitOne handles a message.
func (a *api) submitOne(k kind) func(*http.Request) (*answer, error) {
	return func(r *http.Request) (*answer, error) {
		fork, err := a.forkOf(r)
		if err != nil {
			return nil, err
		}
		data, isSSZ, err := readBody(r)
		if err != nil {
			return nil, err
		}
		message, err := a.decodeKind(data, isSSZ, fork, k)
		if err != nil {
			return nil, badRequest("body: %v", err)
		}
		if err := a.submit(r.Context(), message); err != nil {
			return nil, badRequest("%v", err)
		}
		return &answer{}, nil
	}
}

// imported answers how the import of what was published went.
func imported(r *http.Request, wait func(context.Context) error) (*answer, error) {
	ctx, cancel := context.WithTimeout(r.Context(), importTime)
	defer cancel()
	if err := wait(ctx); err != nil {
		return &answer{status: http.StatusAccepted}, nil //nolint:nilerr // It was published, which this status says.
	}
	return &answer{}, nil
}

func (a *api) publishBlock(r *http.Request) (*answer, error) {
	fork, err := a.forkOf(r)
	if err != nil {
		return nil, err
	}
	block, err := versioned.NewBlock(fork)
	if err != nil {
		return nil, badRequest("%v", err)
	}
	if err := a.readContainer(r, block.Value()); err != nil {
		return nil, err
	}
	if block.Gloas != nil {
		if err := block.Gloas.Message.Body.CheckLimits(); err != nil {
			return nil, badRequest("body: %v", err)
		}
	}
	switch level := r.URL.Query().Get("broadcast_validation"); level {
	case "", "gossip":
	case "consensus", "consensus_and_equivocation":
		// The gossip checks refuse a proposer's second block of a slot anyway.
		if err := a.Chain.ImportBlock(r.Context(), block); err != nil {
			return nil, badRequest("%v", err)
		}
	default:
		return nil, badRequest("invalid broadcast_validation %q", level)
	}
	if err := a.Gossip.Submit(r.Context(), block.Value()); err != nil {
		root, hashErr := a.config.SSZ().HashTreeRoot(block.Message())
		if hashErr != nil {
			return nil, hashErr
		}
		// Of a proposer's blocks, only the first may be sent again.
		known, hasErr := a.Chain.Has(r.Context(), root)
		if !errors.Is(err, validate.ErrSeen) || !known {
			return nil, badRequest("%v", errors.Join(err, hasErr))
		}
	}
	return imported(r, func(ctx context.Context) error { return a.Chain.ImportBlock(ctx, block) })
}

func (a *api) publishEnvelope(r *http.Request) (*answer, error) {
	fork, err := a.forkOf(r)
	if err != nil {
		return nil, err
	}
	envelope, err := versioned.NewEnvelope(fork)
	if err != nil {
		return nil, badRequest("%v", err)
	}
	var proofs []types.KZGProof
	var blobs [][]byte
	withBlobs, _ := strconv.ParseBool(r.Header.Get("Eth-Blob-Data-Included"))
	if withBlobs {
		envelope, proofs, blobs, err = a.readContents(r, fork)
	} else {
		err = a.readContainer(r, envelope.Value())
	}
	if err != nil {
		return nil, err
	}
	message, signed := envelope.Message(), envelope.Value()
	root := message.BeaconBlockRoot
	made := a.Chain.Made(root)
	if made != nil {
		proofs, blobs = made.Blobs.Proofs, made.Blobs.Blobs
	} else if !withBlobs {
		return nil, badRequest("this node did not make the block, so its envelope has to come with the blobs")
	}
	columns, err := da.Sidecars(types.Slot(message.Payload.SlotNumber), root, blobs, proofs)
	if err != nil {
		return nil, badRequest("blobs: %v", err)
	}
	if err := a.submit(r.Context(), signed); err != nil {
		return nil, badRequest("%v", err)
	}
	if made == nil {
		for _, column := range columns {
			if err := a.submit(r.Context(), column); err != nil {
				return nil, badRequest("column %d: %v", column.Index, err)
			}
		}
	} else {
		// The execution client of this node made these, so they need no check.
		for _, column := range columns {
			if err := a.Gossip.Publish(r.Context(), column); err != nil {
				return nil, err
			}
		}
		if err := a.Chain.AddColumns(r.Context(), columns); err != nil {
			return nil, err
		}
	}
	return imported(r, func(ctx context.Context) error { return a.Chain.ImportPayload(ctx, envelope) })
}

// readContents reads an envelope that comes with the blobs of its payload.
func (a *api) readContents(r *http.Request, fork types.Fork) (*versioned.Envelope, []types.KZGProof, [][]byte, error) {
	switch fork {
	case types.Gloas:
		c := new(gloas.SignedExecutionPayloadEnvelopeContents)
		err := a.readContainer(r, c)
		return &versioned.Envelope{Gloas: c.SignedExecutionPayloadEnvelope}, c.KZGProofs, c.Blobs, err
	case types.Heze:
		c := new(heze.SignedExecutionPayloadEnvelopeContents)
		err := a.readContainer(r, c)
		return &versioned.Envelope{Heze: c.SignedExecutionPayloadEnvelope}, c.KZGProofs, c.Blobs, err
	default:
		c := new(izar.SignedExecutionPayloadEnvelopeContents)
		err := a.readContainer(r, c)
		return &versioned.Envelope{Izar: c.SignedExecutionPayloadEnvelope}, c.KZGProofs, c.Blobs, err
	}
}
