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
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/specjson"
)

// importTime is how long to wait for what was published to be imported.
const importTime = 4 * time.Second

// readContainer reads a body in SSZ or JSON into a pointer to its container.
func (a *api) readContainer(r *http.Request, into any) error {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return badRequest("body: %v", err)
	}
	if media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); media != "application/octet-stream" {
		if data, err = a.jsonToSSZ(data, into); err != nil {
			return badRequest("body: %v", err)
		}
	}
	if err := a.config.SSZ().UnmarshalSSZ(into, data); err != nil {
		return badRequest("body: %v", err)
	}
	return nil
}

// jsonToSSZ returns the SSZ of a container like the one that example points to. Reading that checks the
// limits, which reading JSON does not.
func (a *api) jsonToSSZ(data []byte, example any) ([]byte, error) {
	container := reflect.New(reflect.TypeOf(example).Elem()).Interface()
	if err := specjson.Unmarshal(data, container); err != nil {
		return nil, err
	}
	return a.config.SSZ().MarshalSSZ(container)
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
func submitAll[T any](a *api) func(*http.Request) (*answer, error) {
	return func(r *http.Request) (*answer, error) {
		var list []json.RawMessage
		if err := body(r, &list); err != nil {
			return nil, err
		}
		refused := listError{}
		for i, item := range list {
			message := new(T)
			encoded, err := a.jsonToSSZ(item, message)
			if err == nil {
				err = a.config.SSZ().UnmarshalSSZ(message, encoded)
			}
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

// submitOne handles a message like example.
func (a *api) submitOne(example any) func(*http.Request) (*answer, error) {
	return func(r *http.Request) (*answer, error) {
		message := reflect.New(reflect.TypeOf(example).Elem()).Interface()
		if err := a.readContainer(r, message); err != nil {
			return nil, err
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
	signed := new(izar.SignedBeaconBlock)
	if err := a.readContainer(r, signed); err != nil {
		return nil, err
	}
	switch level := r.URL.Query().Get("broadcast_validation"); level {
	case "", "gossip":
	case "consensus", "consensus_and_equivocation":
		// The gossip checks refuse a proposer's second block of a slot anyway.
		if err := a.Chain.ImportBlock(r.Context(), signed); err != nil {
			return nil, badRequest("%v", err)
		}
	default:
		return nil, badRequest("invalid broadcast_validation %q", level)
	}
	if err := a.Gossip.Submit(r.Context(), signed); err != nil {
		root, hashErr := a.config.SSZ().HashTreeRoot(&signed.Message)
		if hashErr != nil {
			return nil, hashErr
		}
		// Of a proposer's blocks, only the first may be sent again.
		known, hasErr := a.Chain.Has(r.Context(), root)
		if !errors.Is(err, validate.ErrSeen) || !known {
			return nil, badRequest("%v", errors.Join(err, hasErr))
		}
	}
	return imported(r, func(ctx context.Context) error { return a.Chain.ImportBlock(ctx, signed) })
}

// signedEnvelopeContents is a signed envelope with the blobs of its payload.
//
// https://github.com/ethereum/beacon-APIs
type signedEnvelopeContents struct {
	SignedExecutionPayloadEnvelope *izar.SignedExecutionPayloadEnvelope
	KZGProofs                      []types.KZGProof `ssz-max:"524288"`
	Blobs                          [][]byte         `ssz-size:"?,131072" ssz-max:"4096"`
}

func (a *api) publishEnvelope(r *http.Request) (*answer, error) {
	contents := &signedEnvelopeContents{SignedExecutionPayloadEnvelope: new(izar.SignedExecutionPayloadEnvelope)}
	signed := contents.SignedExecutionPayloadEnvelope
	withBlobs, _ := strconv.ParseBool(r.Header.Get("Eth-Blob-Data-Included"))
	if withBlobs {
		if err := a.readContainer(r, contents); err != nil {
			return nil, err
		}
		signed = contents.SignedExecutionPayloadEnvelope
	} else {
		if err := a.readContainer(r, signed); err != nil {
			return nil, err
		}
		made := a.Chain.Made(signed.Message.BeaconBlockRoot)
		if made == nil {
			return nil, badRequest("this node did not make the block, so its envelope has to come with the blobs")
		}
		contents.KZGProofs, contents.Blobs = made.Blobs.Proofs, made.Blobs.Blobs
	}
	root := signed.Message.BeaconBlockRoot
	columns, err := da.Sidecars(types.Slot(signed.Message.Payload.SlotNumber), root, contents.Blobs, contents.KZGProofs)
	if err != nil {
		return nil, badRequest("blobs: %v", err)
	}
	if err := a.submit(r.Context(), signed); err != nil {
		return nil, badRequest("%v", err)
	}
	if withBlobs {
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
	return imported(r, func(ctx context.Context) error { return a.Chain.ImportPayload(ctx, signed) })
}
