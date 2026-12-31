// Package execution speaks the Engine API to the execution client: it has payloads checked and
// built, and tells it the chain's head.
package execution

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// How long each method may take, as the Engine API sets them. It sets none for getPayload.
const (
	newPayloadTimeout        = 6 * time.Second
	forkchoiceUpdatedTimeout = 8 * time.Second
	getPayloadTimeout        = time.Second
	getBlobsTimeout          = time.Second
	clientVersionTimeout     = time.Second
)

// maxResponseBytes bounds what is read of a response. The largest, a built payload, carries its
// blobs, which hex doubles.
const maxResponseBytes = 256 << 20

// Client calls one execution client over HTTP. It is safe for concurrent use.
type Client struct {
	config *types.Config
	url    string
	secret [32]byte
	clock  clock.Clock
	http   http.Client
	id     atomic.Uint64
}

// NewClient returns a client for the authenticated endpoint at url.
func NewClient(c *types.Config, url string, secret [32]byte, clk clock.Clock) *Client {
	return &Client{config: c, url: url, secret: secret, clock: clk}
}

// ReadSecret reads the hex-encoded 32-byte key that both clients are given as a file.
func ReadSecret(path string) (secret [32]byte, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return secret, err
	}
	text := strings.TrimPrefix(strings.TrimSpace(string(data)), "0x")
	if len(text) != hex.EncodedLen(len(secret)) {
		return secret, fmt.Errorf("%s: the JWT secret is %d characters, want 64 of hex", path, len(text))
	}
	if _, err := hex.Decode(secret[:], []byte(text)); err != nil {
		// The error would quote a character of the secret.
		return secret, fmt.Errorf("%s: the JWT secret is not hex", path)
	}
	return secret, nil
}

// token returns a JWT issued now, which the execution client accepts for a minute.
//
// https://github.com/ethereum/execution-apis/blob/main/src/engine/authentication.md#jwt-specifications
func (c *Client) token() string {
	encode := base64.RawURLEncoding.EncodeToString
	claims := fmt.Sprintf(`{"iat":%d}`, c.clock.Now().Unix())
	unsigned := encode([]byte(`{"alg":"HS256","typ":"JWT"}`)) + "." + encode([]byte(claims))
	mac := hmac.New(sha256.New, c.secret[:])
	mac.Write([]byte(unsigned))
	return unsigned + "." + encode(mac.Sum(nil))
}

// Error is an error the execution client answered with.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return fmt.Sprintf("execution client: %s (%d)", e.Message, e.Code) }

var errNoResult = errors.New("no result")

// call sends one request and decodes its result.
func (c *Client) call(ctx context.Context, timeout time.Duration, method string, result any, params ...any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": c.id.Add(1), "method": method, "params": params,
	})
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+c.token())
	response, err := c.http.Do(request)
	if err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		text, _ := io.ReadAll(io.LimitReader(response.Body, 200))
		return fmt.Errorf("%s: HTTP status %d: %s", method, response.StatusCode, bytes.TrimSpace(text))
	}
	var answer struct {
		Result json.RawMessage `json:"result"`
		Error  *Error          `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, maxResponseBytes)).Decode(&answer); err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	if answer.Error != nil {
		return fmt.Errorf("%s: %w", method, answer.Error)
	}
	if len(answer.Result) == 0 || string(answer.Result) == "null" {
		return fmt.Errorf("%s: %w", method, errNoResult)
	}
	if err := json.Unmarshal(answer.Result, result); err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	return nil
}

// ClientVersion names a client and its build.
//
// https://github.com/ethereum/execution-apis/blob/main/src/engine/identification.md#clientversionv1
type ClientVersion struct {
	Code    string `json:"code"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Commit  string `json:"commit"`
}

// ClientVersions returns the execution client's version, or several if it stands for more clients. It is told the
// version of this one.
//
// https://github.com/ethereum/execution-apis/blob/main/src/engine/identification.md#engine_getclientversionv1
func (c *Client) ClientVersions(ctx context.Context, own ClientVersion) (versions []ClientVersion, err error) {
	return versions, c.call(ctx, clientVersionTimeout, "engine_getClientVersionV1", &versions, own)
}

// Validity is what the execution client makes of a payload.
type Validity int

const (
	// Unknown is a payload the client cannot judge yet, as it is still syncing or the payload is on
	// a branch it does not follow.
	Unknown Validity = iota
	Valid
	Invalid
)

// PayloadStatus is the execution client's judgement of a payload.
//
// https://github.com/ethereum/execution-apis/blob/main/src/engine/paris.md#payloadstatusv1
type PayloadStatus struct {
	// Status is the client's own word, if it was asked.
	Status   string
	Validity Validity
	// LatestValidHash is, for an invalid payload, its last valid ancestor if the client knows it.
	LatestValidHash *types.Hash32
	// Reason says why a payload is invalid.
	Reason string
}

type payloadStatusJSON struct {
	Status          string  `json:"status"`
	LatestValidHash *hash   `json:"latestValidHash"`
	ValidationError *string `json:"validationError"`
}

func (j *payloadStatusJSON) status() (PayloadStatus, error) {
	s := PayloadStatus{Status: j.Status}
	switch j.Status {
	case "VALID":
		s.Validity = Valid
	case "INVALID", "INVALID_BLOCK_HASH":
		s.Validity = Invalid
	case "SYNCING", "ACCEPTED":
		s.Validity = Unknown
	default:
		return s, fmt.Errorf("unknown payload status %q", j.Status)
	}
	if j.LatestValidHash != nil {
		h := types.Hash32(*j.LatestValidHash)
		s.LatestValidHash = &h
	}
	if j.ValidationError != nil {
		s.Reason = *j.ValidationError
	}
	return s, nil
}

// ofFulu reports whether a slot's payload is of Fulu, which has the Engine API of Osaka. Later forks have that of Amsterdam.
func ofFulu(c *types.Config, slot types.Slot) bool {
	return c.ForkAt(types.Epoch(uint64(slot)/c.SlotsPerEpoch)) == types.Fulu
}

// NewPayload has a payload executed and checked against what its block committed to.
//
// https://github.com/ethereum/execution-apis/blob/main/src/engine/prague.md#engine_newpayloadv4
// https://github.com/ethereum/execution-apis/blob/main/src/engine/amsterdam.md#engine_newpayloadv5
func (c *Client) NewPayload(ctx context.Context, request *izar.NewPayloadRequest) (PayloadStatus, error) {
	requests, err := encodeRequests(c.config, &request.ExecutionRequests)
	if err != nil {
		return PayloadStatus{}, err
	}
	hashes := make([]hash, len(request.VersionedHashes))
	for i, h := range request.VersionedHashes {
		hashes[i] = hash(h)
	}
	var status payloadStatusJSON
	var payload any = payloadToJSON(&request.ExecutionPayload)
	method := "engine_newPayloadV5"
	if ofFulu(c.config, types.Slot(request.ExecutionPayload.SlotNumber)) {
		payload, method = &payloadV3JSON{payloadJSON: payloadToJSON(&request.ExecutionPayload)}, "engine_newPayloadV4"
	}
	if err := c.call(ctx, newPayloadTimeout, method, &status, payload, hashes, hash(request.ParentBeaconBlockRoot), requests); err != nil {
		return PayloadStatus{}, err
	}
	return status.status()
}

// ForkchoiceState names the blocks the execution client is to follow.
type ForkchoiceState struct {
	Head, Safe, Finalized types.Hash32
	// Slot is that of the head, whose fork says which call the client gets.
	Slot types.Slot
}

// PayloadAttributes describes a payload to build on the head.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#modified-payloadattributes
type PayloadAttributes struct {
	Timestamp             uint64
	PrevRandao            [32]byte
	SuggestedFeeRecipient types.ExecutionAddress
	Withdrawals           []izar.Withdrawal
	ParentBeaconBlockRoot types.Root
	SlotNumber            types.Slot
	TargetGasLimit        uint64
}

// PayloadID names a payload the execution client is building.
type PayloadID [8]byte

// ForkchoiceUpdated tells the execution client the chain's head and, given attributes, has it start
// a payload. The returned ID is nil if it started none. Given custody columns, it also samples blob
// transactions by them.
//
// https://github.com/ethereum/execution-apis/blob/main/src/engine/cancun.md#engine_forkchoiceupdatedv3
// https://github.com/ethereum/execution-apis/blob/main/src/engine/amsterdam.md#engine_forkchoiceupdatedv4
func (c *Client) ForkchoiceUpdated(ctx context.Context, state ForkchoiceState, attributes *PayloadAttributes,
	custodyColumns *[16]byte) (PayloadStatus, *PayloadID, error) {
	slot := state.Slot
	if attributes != nil {
		slot = attributes.SlotNumber
	}
	older := ofFulu(c.config, slot)
	var attributesParam, custodyParam any
	if attributes != nil {
		fields := map[string]any{
			"timestamp":             quantity(attributes.Timestamp),
			"prevRandao":            hash(attributes.PrevRandao),
			"suggestedFeeRecipient": data(attributes.SuggestedFeeRecipient[:]),
			"withdrawals":           withdrawalsToJSON(attributes.Withdrawals),
			"parentBeaconBlockRoot": hash(attributes.ParentBeaconBlockRoot),
		}
		if !older {
			fields["slotNumber"], fields["targetGasLimit"] = quantity(attributes.SlotNumber), quantity(attributes.TargetGasLimit)
		}
		attributesParam = fields
	}
	if custodyColumns != nil {
		custodyParam = data(custodyColumns[:])
	}
	var result struct {
		PayloadStatus payloadStatusJSON `json:"payloadStatus"`
		PayloadID     *data             `json:"payloadId"`
	}
	method, params := "engine_forkchoiceUpdatedV4", []any{map[string]hash{
		"headBlockHash":      hash(state.Head),
		"safeBlockHash":      hash(state.Safe),
		"finalizedBlockHash": hash(state.Finalized),
	}, attributesParam, custodyParam}
	if older {
		method, params = "engine_forkchoiceUpdatedV3", params[:2]
	}
	if err := c.call(ctx, forkchoiceUpdatedTimeout, method, &result, params...); err != nil {
		return PayloadStatus{}, nil, err
	}
	status, err := result.PayloadStatus.status()
	if err != nil || result.PayloadID == nil {
		return status, nil, err
	}
	if len(*result.PayloadID) != len(PayloadID{}) {
		return status, nil, fmt.Errorf("payload ID of %d bytes", len(*result.PayloadID))
	}
	id := PayloadID(*result.PayloadID)
	return status, &id, nil
}

// BlobsBundle holds the blobs of a built payload, with the proof of each of their cells.
type BlobsBundle struct {
	Commitments []types.KZGCommitment
	Proofs      []types.KZGProof
	Blobs       [][]byte
}

// BuiltPayload is a payload the execution client built.
type BuiltPayload struct {
	Payload  izar.ExecutionPayload
	Requests izar.ExecutionRequests
	Blobs    BlobsBundle
	// Value is what the payload pays its fee recipient, in wei.
	Value *big.Int
	// OverrideBuilder is set if the client advises to take this payload whatever builders bid, as they seem to censor.
	OverrideBuilder bool
}

// GetPayload returns the payload of a slot that a ForkchoiceUpdated started, as far as it has been built.
//
// https://github.com/ethereum/execution-apis/blob/main/src/engine/osaka.md#engine_getpayloadv5
// https://github.com/ethereum/execution-apis/blob/main/src/engine/amsterdam.md#engine_getpayloadv6
func (c *Client) GetPayload(ctx context.Context, id PayloadID, slot types.Slot) (*BuiltPayload, error) {
	var result struct {
		ExecutionPayload *payloadJSON `json:"executionPayload"`
		BlockValue       *uint256     `json:"blockValue"`
		OverrideBuilder  bool         `json:"shouldOverrideBuilder"`
		BlobsBundle      struct {
			Commitments []data `json:"commitments"`
			Proofs      []data `json:"proofs"`
			Blobs       []data `json:"blobs"`
		} `json:"blobsBundle"`
		ExecutionRequests []data `json:"executionRequests"`
	}
	method, older := "engine_getPayloadV6", ofFulu(c.config, slot)
	if older {
		method = "engine_getPayloadV5"
	}
	if err := c.call(ctx, getPayloadTimeout, method, &result, data(id[:])); err != nil {
		return nil, err
	}
	if result.ExecutionPayload == nil || result.BlockValue == nil {
		return nil, fmt.Errorf("%s: no payload, or none with its value", method)
	}
	if older {
		// What a payload of Fulu lacks.
		number := quantity(slot)
		result.ExecutionPayload.BlockAccessList, result.ExecutionPayload.SlotNumber = data{}, &number
	}
	payload, err := result.ExecutionPayload.payload()
	if err != nil {
		return nil, err
	}
	requests, err := decodeRequests(c.config, result.ExecutionRequests)
	if err != nil {
		return nil, err
	}
	built := &BuiltPayload{Payload: *payload, Requests: *requests, Value: result.BlockValue.int(), OverrideBuilder: result.OverrideBuilder}
	bundle := &result.BlobsBundle
	if built.Blobs.Commitments, err = fixed[types.KZGCommitment](bundle.Commitments); err != nil {
		return nil, fmt.Errorf("blob commitments: %w", err)
	}
	if built.Blobs.Proofs, err = fixed[types.KZGProof](bundle.Proofs); err != nil {
		return nil, fmt.Errorf("cell proofs: %w", err)
	}
	for _, blob := range bundle.Blobs {
		built.Blobs.Blobs = append(built.Blobs.Blobs, blob)
	}
	if len(built.Blobs.Blobs) != len(built.Blobs.Commitments) {
		return nil, fmt.Errorf("%d blobs with %d commitments", len(built.Blobs.Blobs), len(built.Blobs.Commitments))
	}
	return built, nil
}

// ColumnMask returns a set of columns as the Engine API has it.
func ColumnMask(columns []types.ColumnIndex) *[16]byte {
	var mask [16]byte
	for _, column := range columns {
		mask[column/8] |= 1 << (column % 8)
	}
	return &mask
}

// GetColumns returns those of the asked columns of a block's blobs that the execution client has every cell of, from
// transactions that it knew before the payload. They lack their slot and block. The client holds only the cells of the
// custody columns that it was given, so it could not return the blobs.
//
// https://github.com/ethereum/execution-apis/blob/main/src/engine/amsterdam.md#engine_getblobsv4
func (c *Client) GetColumns(ctx context.Context, blobs []types.VersionedHash, columns []types.ColumnIndex) ([]*izar.DataColumnSidecar, error) {
	hashes := make([]hash, len(blobs))
	for i, blob := range blobs {
		hashes[i] = hash(blob)
	}
	var rows []*struct {
		Cells  []*data `json:"blob_cells"`
		Proofs []*data `json:"proofs"`
	}
	if err := c.call(ctx, getBlobsTimeout, "engine_getBlobsV4", &rows, hashes, data(ColumnMask(columns)[:])); errors.Is(err, errNoResult) {
		return nil, nil // It is syncing.
	} else if err != nil {
		return nil, err
	}
	if len(rows) != len(blobs) {
		return nil, fmt.Errorf("%d answers for %d blobs", len(rows), len(blobs))
	}
	var complete []*izar.DataColumnSidecar
	for i, column := range slices.Sorted(slices.Values(columns)) {
		sidecar := &izar.DataColumnSidecar{Index: column}
		for _, row := range rows {
			if row == nil {
				return nil, nil
			}
			if len(row.Cells) != len(columns) || len(row.Proofs) != len(columns) {
				return nil, fmt.Errorf("%d cells and %d proofs for %d columns", len(row.Cells), len(row.Proofs), len(columns))
			}
			cell, proof := row.Cells[i], row.Proofs[i]
			if cell == nil || proof == nil {
				break
			}
			if len(*cell) != len(izar.Cell{}) || len(*proof) != len(types.KZGProof{}) {
				return nil, fmt.Errorf("cell of %d bytes with a proof of %d", len(*cell), len(*proof))
			}
			sidecar.Column = append(sidecar.Column, izar.Cell(*cell))
			sidecar.KZGProofs = append(sidecar.KZGProofs, types.KZGProof(*proof))
		}
		if len(sidecar.Column) == len(blobs) {
			complete = append(complete, sidecar)
		}
	}
	return complete, nil
}

// GetBlobs returns the blobs of a block of Fulu with the proof of each of their cells, blob by blob, if the execution client
// has them all from transactions that it knew before the payload.
//
// https://github.com/ethereum/execution-apis/blob/main/src/engine/osaka.md#engine_getblobsv2
func (c *Client) GetBlobs(ctx context.Context, hashes []types.VersionedHash) (blobs [][]byte, proofs []types.KZGProof, err error) {
	asked := make([]hash, len(hashes))
	for i, h := range hashes {
		asked[i] = hash(h)
	}
	var rows []*struct {
		Blob   data   `json:"blob"`
		Proofs []data `json:"proofs"`
	}
	if err := c.call(ctx, getBlobsTimeout, "engine_getBlobsV2", &rows, asked); errors.Is(err, errNoResult) {
		return nil, nil, nil
	} else if err != nil {
		return nil, nil, err
	}
	if len(rows) != len(hashes) {
		return nil, nil, fmt.Errorf("%d answers for %d blobs", len(rows), len(hashes))
	}
	for _, row := range rows {
		if row == nil {
			return nil, nil, nil
		}
		of, err := fixed[types.KZGProof](row.Proofs)
		if err != nil {
			return nil, nil, fmt.Errorf("cell proofs: %w", err)
		}
		if len(of) != cellsPerBlob {
			return nil, nil, fmt.Errorf("blob with %d cell proofs", len(of))
		}
		blobs, proofs = append(blobs, row.Blob), append(proofs, of...)
	}
	return blobs, proofs, nil
}

// cellsPerBlob is CELLS_PER_EXT_BLOB, which both presets share.
const cellsPerBlob = 128

// VersionedHash returns the hash by which the execution chain names a blob commitment.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/deneb/beacon-chain.md#kzg_commitment_to_versioned_hash
func VersionedHash(commitment types.KZGCommitment) types.VersionedHash {
	const versionedHashVersionKZG = 0x01
	h := sha256.Sum256(commitment[:])
	h[0] = versionedHashVersionKZG
	return h
}
