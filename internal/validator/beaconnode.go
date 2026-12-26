package validator

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/specjson"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// maxAnswer is more than the answer with the largest block.
const maxAnswer = 64 << 20

// beaconNode is the Beacon API of a node that the validators can follow.
type beaconNode struct {
	config *types.Config
	url    string
	// name is its host and port.
	name   string
	client http.Client
	standing
	// seen has the latest slot of its events by topic. The client's mu guards it.
	seen map[string]types.Slot
}

func newBeaconNode(c *types.Config, address string) (*beaconNode, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("beacon node %q is not an http or https URL", address)
	}
	return &beaconNode{config: c, url: strings.TrimSuffix(address, "/"), name: u.Host, seen: map[string]types.Slot{}}, nil
}

const (
	ssz = "application/octet-stream"
	// containers is the Accept header of requests for containers.
	containers = ssz + ", application/json;q=0.5"
)

// send makes a request with a body in JSON, or in SSZ if that is what headers say.
func (b *beaconNode) send(ctx context.Context, method, path string, headers map[string]string, body []byte) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, b.url+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	path, _, _ = strings.Cut(path, "?")
	response, err := b.client.Do(request)
	if err != nil {
		// Its own text has the whole URL, which may be long.
		if wrapped := (*url.Error)(nil); errors.As(err, &wrapped) {
			err = wrapped.Err
		}
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		defer response.Body.Close() //nolint:errcheck // It is only read.
		text, _ := io.ReadAll(io.LimitReader(response.Body, 2000))
		return nil, &statusError{method + " " + path, response.StatusCode, string(text)}
	}
	return response, nil
}

// statusError is an answer of the node that it did not do what it was asked.
type statusError struct {
	request string
	status  int
	text    string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("%s: status %d: %s", e.request, e.status, e.text)
}

// refused reports whether every node said that it did not take a request, rather than fail at an unknown point.
func refused(err error) bool {
	if all := (nodeErrors)(nil); errors.As(err, &all) {
		return !slices.ContainsFunc(all, func(one nodeError) bool { return !refused(one.err) })
	}
	answer := (*statusError)(nil)
	return errors.As(err, &answer) && (answer.status < 500 || answer.status == http.StatusServiceUnavailable)
}

func (b *beaconNode) call(ctx context.Context, method, path string, headers map[string]string, body []byte) (*http.Response, []byte, error) {
	response, err := b.send(ctx, method, path, headers, body)
	if err != nil {
		return nil, nil, err
	}
	defer response.Body.Close() //nolint:errcheck // It is only read.
	data, err := io.ReadAll(io.LimitReader(response.Body, maxAnswer+1))
	if err == nil && len(data) > maxAnswer {
		err = fmt.Errorf("%s %s: an answer of more than %d bytes", method, path, maxAnswer)
	}
	return response, data, err
}

// json reads an answer that has no container. The body is nil if there is none to send.
func (b *beaconNode) json(ctx context.Context, method, path string, body, answer any) error {
	var encoded []byte
	if body != nil {
		var err error
		if encoded, err = json.Marshal(body); err != nil {
			return err
		}
	}
	_, data, err := b.call(ctx, method, path, nil, encoded)
	if err != nil || answer == nil {
		return err
	}
	if err := json.Unmarshal(data, answer); err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	return nil
}

// container reads a container in SSZ or JSON. It returns false if the answer is that there is none.
func (b *beaconNode) container(ctx context.Context, method, path string, into any) (bool, error) {
	response, data, err := b.call(ctx, method, path, map[string]string{"Accept": containers}, nil)
	if err != nil || response.StatusCode == http.StatusNoContent {
		return false, err
	}
	return true, b.decode(response, data, into)
}

func (b *beaconNode) decode(response *http.Response, data []byte, into any) error {
	if media, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type")); media == ssz {
		return b.config.SSZ().UnmarshalSSZ(into, data)
	}
	var answer struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		return err
	}
	return specjson.Unmarshal(answer.Data, into)
}

// publish sends a signed container of a slot.
func (b *beaconNode) publish(ctx context.Context, path string, fork types.Fork, headers map[string]string, container any) error {
	encoded, err := b.config.SSZ().MarshalSSZ(container)
	if err != nil {
		return err
	}
	headers["Content-Type"], headers["Eth-Consensus-Version"] = ssz, fork.String()
	_, _, err = b.call(ctx, "POST", path, headers, encoded)
	return err
}

// submit sends a list of signed containers.
func submit(ctx context.Context, b *beaconNode, path string, fork types.Fork, containers []any) error {
	list := make([]json.RawMessage, len(containers))
	for i, container := range containers {
		var err error
		if list[i], err = specjson.Marshal(container); err != nil {
			return err
		}
	}
	encoded, err := json.Marshal(list)
	if err != nil {
		return err
	}
	_, _, err = b.call(ctx, "POST", path, map[string]string{"Eth-Consensus-Version": fork.String()}, encoded)
	return err
}

type genesis struct {
	Time           uint64 `json:"genesis_time,string"`
	ValidatorsRoot string `json:"genesis_validators_root"`
	ForkVersion    string `json:"genesis_fork_version"`
}

func (b *beaconNode) genesis(ctx context.Context) (g genesis, err error) {
	var answer struct {
		Data *genesis `json:"data"`
	}
	if err := b.json(ctx, "GET", "/eth/v1/beacon/genesis", nil, &answer); err != nil {
		return g, err
	}
	if answer.Data == nil {
		return g, errors.New("the answer has no genesis")
	}
	return *answer.Data, nil
}

type registered struct {
	Index     types.ValidatorIndex `json:"index,string"`
	Validator struct {
		Pubkey  string `json:"pubkey"`
		VRFRoot string `json:"vrf_root"`
	} `json:"validator"`
}

func (b *beaconNode) validators(ctx context.Context, publicKeys []string) ([]registered, error) {
	var answer struct {
		Data []registered `json:"data"`
	}
	err := b.json(ctx, "POST", "/eth/v1/beacon/states/head/validators", map[string]any{"ids": publicKeys}, &answer)
	return answer.Data, err
}

// live returns which of the validators the node saw a message of in an epoch.
func (b *beaconNode) live(ctx context.Context, epoch types.Epoch, validators []string) (seen []types.ValidatorIndex, err error) {
	var answer struct {
		Data []struct {
			Index types.ValidatorIndex `json:"index,string"`
			Live  *bool                `json:"is_live"`
		} `json:"data"`
	}
	if err := b.json(ctx, "POST", fmt.Sprintf("/eth/v1/validator/liveness/%d", epoch), validators, &answer); err != nil {
		return nil, err
	}
	answered := map[string]bool{}
	for _, v := range answer.Data {
		if v.Live == nil {
			continue
		}
		answered[strconv.FormatUint(uint64(v.Index), 10)] = true
		if *v.Live {
			seen = append(seen, v.Index)
		}
	}
	for _, validator := range validators {
		if !answered[validator] {
			return seen, fmt.Errorf("the node did not say whether validator %s is live in epoch %d", validator, epoch)
		}
	}
	return seen, nil
}

// connected returns an error if the node may not see what the network sends: if it has no peers, or if its head is
// more than some slots old.
func (b *beaconNode) connected(ctx context.Context, slots types.Slot) error {
	health, err := b.health(ctx)
	if err != nil {
		return err
	}
	if health.Distance == nil || health.Syncing || *health.Distance > slots {
		return errors.New("the node is not synced")
	}
	var peers struct {
		Data struct {
			Connected uint64 `json:"connected,string"`
		} `json:"data"`
	}
	if err := b.json(ctx, "GET", "/eth/v1/node/peer_count", nil, &peers); err != nil {
		return err
	}
	if peers.Data.Connected == 0 {
		return errors.New("the node has no peers")
	}
	return nil
}

type duty struct {
	Validator types.ValidatorIndex `json:"validator_index,string"`
	Pubkey    string               `json:"pubkey"`
	Slot      types.Slot           `json:"slot,string"`
	// These are of attesters: the committee, how many members it has, and how many committees the slot has.
	Committee  types.CommitteeIndex `json:"committee_index,string"`
	Length     uint64               `json:"committee_length,string"`
	Committees uint64               `json:"committees_at_slot,string"`
}

// syncDuty is of a member of the sync committee, with its places there.
type syncDuty struct {
	Validator types.ValidatorIndex `json:"validator_index,string"`
	Places    []string             `json:"validator_sync_committee_indices"`
}

func (b *beaconNode) syncDuties(ctx context.Context, epoch types.Epoch, validators []string) ([]syncDuty, error) {
	var answer struct {
		Data []syncDuty `json:"data"`
	}
	err := b.json(ctx, "POST", fmt.Sprintf("/eth/v1/validator/duties/sync/%d", epoch), validators, &answer)
	return answer.Data, err
}

// head returns the root of the head, which has to be verified.
func (b *beaconNode) head(ctx context.Context) (types.Root, error) {
	var answer struct {
		Optimistic bool `json:"execution_optimistic"`
		Data       struct {
			Root string `json:"root"`
		} `json:"data"`
	}
	if err := b.json(ctx, "GET", "/eth/v1/beacon/blocks/head/root", nil, &answer); err != nil {
		return types.Root{}, err
	}
	if answer.Optimistic {
		return types.Root{}, errors.New("the node has not verified its head")
	}
	return parseRoot(answer.Data.Root)
}

// duties returns the duties of a kind, and the block that settled them. A nil list of validators asks for
// those of all.
func (b *beaconNode) duties(ctx context.Context, path string, epoch types.Epoch, validators []string) ([]duty, types.Root, error) {
	var answer struct {
		Data          []duty `json:"data"`
		DependentRoot string `json:"dependent_root"`
	}
	var err error
	path = fmt.Sprintf("/eth/%s/%d", path, epoch)
	if validators == nil {
		err = b.json(ctx, "GET", path, nil, &answer)
	} else {
		err = b.json(ctx, "POST", path, validators, &answer)
	}
	if err != nil {
		return nil, types.Root{}, err
	}
	root, err := parseRoot(answer.DependentRoot)
	return answer.Data, root, err
}

// event is of a block that became the head, or of a payload that is there.
type event struct {
	topic string
	slot  types.Slot
}

// events calls f with each event until the stream ends.
func (b *beaconNode) events(ctx context.Context, f func(event)) error {
	response, err := b.send(ctx, "GET", "/eth/v1/events?topics=head,execution_payload_available", nil, nil)
	if err != nil {
		return err
	}
	defer response.Body.Close() //nolint:errcheck // It is only read.
	lines := bufio.NewScanner(response.Body)
	var topic string
	for lines.Scan() {
		name, value, _ := strings.Cut(lines.Text(), ":")
		value = strings.TrimPrefix(value, " ")
		switch name {
		case "event":
			topic = value
		case "data":
			var data struct {
				Slot types.Slot `json:"slot,string"`
			}
			if err := json.Unmarshal([]byte(value), &data); err != nil {
				return fmt.Errorf("%s event: %w", topic, err)
			}
			f(event{topic, data.Slot})
		}
	}
	if err := lines.Err(); err != nil {
		return err
	}
	return io.EOF
}

// contents is a block with the payload that the node made for it, if it did.
type contents struct {
	node     *beaconNode
	block    *versioned.Block
	envelope *versioned.Envelope
	proofs   []types.KZGProof
	blobs    [][]byte
}

// produceBlock has the node make a block, for a randao reveal in hex. It comes with its payload, unless a builder reveals
// that. Not every node hands out the payload on its own afterwards.
func (b *beaconNode) produceBlock(ctx context.Context, fork types.Fork, slot types.Slot, reveal string, graffiti [32]byte, bids BidTerms) (*contents, error) {
	if fork == types.Fulu {
		return b.produceFulu(ctx, slot, reveal, graffiti)
	}
	path := fmt.Sprintf("/eth/v4/validator/blocks/%d?include_payload=true&graffiti=0x%x&randao_reveal=%s", slot, graffiti, reveal)
	config := fmt.Sprintf(`{"min_bid":"%d","builder_boost_factor":"%d","builders":[]}`, bids.Min, bids.Boost)
	headers := map[string]string{"Accept": containers, "Eth-Consensus-Version": fork.String()}
	response, data, err := b.call(ctx, "POST", path, headers, []byte(config))
	if err != nil {
		return nil, err
	}
	if version := response.Header.Get("Eth-Consensus-Version"); version != "" && version != fork.String() {
		return nil, fmt.Errorf("the node made a block of %s, not %s", version, fork)
	}
	block, err := versioned.NewBlock(fork)
	if err != nil {
		return nil, err
	}
	if response.Header.Get("Eth-Execution-Payload-Included") != "true" {
		return &contents{node: b, block: block}, b.decode(response, data, block.Message())
	}
	envelope, err := versioned.NewEnvelope(fork)
	if err != nil {
		return nil, err
	}
	made := &contents{node: b, block: block, envelope: envelope}
	switch fork {
	case types.Gloas:
		in := &gloas.BlockContents{Block: new(gloas.BeaconBlock), ExecutionPayloadEnvelope: new(gloas.ExecutionPayloadEnvelope)}
		err = b.decode(response, data, in)
		block.Gloas.Message, envelope.Gloas.Message, made.proofs, made.blobs = *in.Block, *in.ExecutionPayloadEnvelope, in.KZGProofs, in.Blobs
	case types.Heze:
		in := &heze.BlockContents{Block: new(heze.BeaconBlock), ExecutionPayloadEnvelope: new(izar.ExecutionPayloadEnvelope)}
		err = b.decode(response, data, in)
		block.Heze.Message, envelope.Heze.Message, made.proofs, made.blobs = *in.Block, *in.ExecutionPayloadEnvelope, in.KZGProofs, in.Blobs
	default:
		in := &izar.BlockContents{Block: new(izar.BeaconBlock), ExecutionPayloadEnvelope: new(izar.ExecutionPayloadEnvelope)}
		err = b.decode(response, data, in)
		block.Izar.Message, envelope.Izar.Message, made.proofs, made.blobs = *in.Block, *in.ExecutionPayloadEnvelope, in.KZGProofs, in.Blobs
	}
	return made, err
}

// produceFulu is produceBlock for a block that has its payload in it. The node is not to ask a builder for that.
func (b *beaconNode) produceFulu(ctx context.Context, slot types.Slot, reveal string, graffiti [32]byte) (*contents, error) {
	path := fmt.Sprintf("/eth/v3/validator/blocks/%d?graffiti=0x%x&randao_reveal=%s&builder_boost_factor=0", slot, graffiti, reveal)
	response, data, err := b.call(ctx, "GET", path, map[string]string{"Accept": containers}, nil)
	if err != nil {
		return nil, err
	}
	version, blinded := response.Header.Get("Eth-Consensus-Version"), response.Header.Get("Eth-Execution-Payload-Blinded")
	if version != types.Fulu.String() || blinded == "true" {
		return nil, fmt.Errorf("the node made a block of %q, blinded %q", version, blinded)
	}
	in := &fulu.BlockContents{Block: new(fulu.BeaconBlock)}
	if err := b.decode(response, data, in); err != nil {
		return nil, err
	}
	block := &versioned.Block{Fulu: &fulu.SignedBeaconBlock{Message: *in.Block}}
	return &contents{node: b, block: block, proofs: in.KZGProofs, blobs: in.Blobs}, nil
}

// reveal returns the randao reveal of the block in hex.
func (c *contents) reveal() string {
	switch {
	case c.block.Fulu != nil:
		return hexString(c.block.Fulu.Message.Body.RandaoReveal[:])
	case c.block.Gloas != nil:
		return hexString(c.block.Gloas.Message.Body.RandaoReveal[:])
	case c.block.Heze != nil:
		return hexString(c.block.Heze.Message.Body.RandaoReveal[:])
	default:
		return proofString(&c.block.Izar.Message.Body.RandaoReveal)
	}
}

func proofString(proof *izar.VRFProof) string {
	var digits strings.Builder
	digits.WriteString("0x")
	for _, part := range proof {
		fmt.Fprintf(&digits, "%x", part)
	}
	return digits.String()
}

// signed returns the block with its signature, and in Fulu with the blobs of its payload.
func (c *contents) signed(s signature) any {
	switch {
	case c.block.Fulu != nil:
		c.block.Fulu.Signature = s.bls
		return &fulu.SignedBlockContents{SignedBlock: c.block.Fulu, KZGProofs: c.proofs, Blobs: c.blobs}
	case c.block.Gloas != nil:
		c.block.Gloas.Signature = s.bls
	case c.block.Heze != nil:
		c.block.Heze.Signature = s.bls
	default:
		c.block.Izar.Signature = s.pq
	}
	return c.block.Value()
}

// signedPayload returns the payload with its signature and its blobs.
func (c *contents) signedPayload(s signature) any {
	switch envelope := c.envelope; {
	case envelope.Gloas != nil:
		envelope.Gloas.Signature = s.bls
		return &gloas.SignedExecutionPayloadEnvelopeContents{SignedExecutionPayloadEnvelope: envelope.Gloas, KZGProofs: c.proofs, Blobs: c.blobs}
	case envelope.Heze != nil:
		envelope.Heze.Signature = s.bls
		return &heze.SignedExecutionPayloadEnvelopeContents{SignedExecutionPayloadEnvelope: envelope.Heze, KZGProofs: c.proofs, Blobs: c.blobs}
	default:
		envelope.Izar.Signature = s.pq
		return &izar.SignedExecutionPayloadEnvelopeContents{SignedExecutionPayloadEnvelope: envelope.Izar, KZGProofs: c.proofs, Blobs: c.blobs}
	}
}
