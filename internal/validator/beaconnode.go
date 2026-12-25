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
	"strconv"
	"strings"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/specjson"
)

// maxAnswer is more than the answer with the largest block.
const maxAnswer = 64 << 20

// beaconNode is the Beacon API of the node that the validators follow.
type beaconNode struct {
	config *types.Config
	url    string
	client http.Client
}

func newBeaconNode(c *types.Config, address string) (*beaconNode, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("beacon node %q is not an http or https URL", address)
	}
	return &beaconNode{config: c, url: strings.TrimSuffix(address, "/")}, nil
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

// refused reports whether the node said that it did not take a request, rather than fail at an unknown point.
func refused(err error) bool {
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
func (b *beaconNode) publish(ctx context.Context, path string, headers map[string]string, container any) error {
	encoded, err := b.config.SSZ().MarshalSSZ(container)
	if err != nil {
		return err
	}
	headers["Content-Type"], headers["Eth-Consensus-Version"] = ssz, types.Izar.String()
	_, _, err = b.call(ctx, "POST", path, headers, encoded)
	return err
}

// submit sends a list of signed containers.
func submit[T any](ctx context.Context, b *beaconNode, path string, containers []*T) error {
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
	_, _, err = b.call(ctx, "POST", path, map[string]string{"Eth-Consensus-Version": types.Izar.String()}, encoded)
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
	var sync struct {
		Data struct {
			Distance *types.Slot `json:"sync_distance,string"`
			Syncing  bool        `json:"is_syncing"`
		} `json:"data"`
	}
	if err := b.json(ctx, "GET", "/eth/v1/node/syncing", nil, &sync); err != nil {
		return err
	}
	if sync.Data.Distance == nil || sync.Data.Syncing || *sync.Data.Distance > slots {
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
	Slot      types.Slot           `json:"slot,string"`
	// Committee is of attesters.
	Committee types.CommitteeIndex `json:"committee_index,string"`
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

// produceBlock has the node make a block. It comes with its payload, unless a builder reveals that. Not every node
// hands out the payload on its own afterwards.
func (b *beaconNode) produceBlock(ctx context.Context, slot types.Slot, reveal *izar.VRFProof, graffiti [32]byte, bids BidTerms) (*izar.BlockContents, error) {
	var digits strings.Builder
	for _, part := range reveal {
		fmt.Fprintf(&digits, "%x", part)
	}
	path := fmt.Sprintf("/eth/v4/validator/blocks/%d?include_payload=true&graffiti=0x%x&randao_reveal=0x%s", slot, graffiti, digits.String())
	config := fmt.Sprintf(`{"min_bid":"%d","builder_boost_factor":"%d","builders":[]}`, bids.Min, bids.Boost)
	response, data, err := b.call(ctx, "POST", path, map[string]string{"Accept": containers}, []byte(config))
	if err != nil {
		return nil, err
	}
	contents := &izar.BlockContents{Block: new(izar.BeaconBlock)}
	if response.Header.Get("Eth-Execution-Payload-Included") != "true" {
		return contents, b.decode(response, data, contents.Block)
	}
	contents.ExecutionPayloadEnvelope = new(izar.ExecutionPayloadEnvelope)
	return contents, b.decode(response, data, contents)
}
