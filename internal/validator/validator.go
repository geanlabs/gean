// Package validator is a validator client: it follows a beacon node, and proposes and attests with the keys
// it has.
package validator

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/core/httpapi"
	"github.com/geanlabs/gean/internal/core/lifecycle"
	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/crypto/keys"
	"github.com/geanlabs/gean/internal/signer"
	"github.com/geanlabs/gean/internal/telemetry"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// Config is what a validator client is started with.
type Config struct {
	// NetworkDir has the network's config.yaml.
	NetworkDir string
	// DataDir is where the signing history is, which has to stay with the keys.
	DataDir string
	// BeaconNode is the URL of the Beacon API to use.
	BeaconNode          string
	KeysDir, SecretsDir string
	// XMSSCache and VRFCache are the network's caches of the keys, or empty.
	XMSSCache, VRFCache string
	Leaves, Slots       keys.Range
	// NewKeys lets keys without a signing history start one.
	NewKeys bool
	// FirstUnusedLeaf is a leaf before which no key signs, or 0 if new keys signed nothing but their registration.
	FirstUnusedLeaf uint64
	// Doppelganger has validators sign only once no other client was seen with them.
	Doppelganger bool
	FeeRecipient types.ExecutionAddress
	GasLimit     uint64
	Graffiti     [32]byte
	Bids         BidTerms
	// MetricsAddress is where to serve metrics, or empty.
	MetricsAddress string
	// Telemetry is what to send to an OpenTelemetry collector, which the environment names, and Version names this program there.
	Telemetry telemetry.Events
	Version   string

	// Clock is the system's unless set.
	Clock clock.Clock
}

// BidTerms is when to take the payload of a builder instead of the node's.
type BidTerms struct {
	// Min is the least that a bid has to pay.
	Min types.Gwei
	// Boost is what percentage of a bid's value to compare with the value of the node's payload.
	Boost uint64
}

// SigningDir returns where the signing history is in a data directory.
func SigningDir(dataDir string) string { return filepath.Join(dataDir, "signing") }

const (
	// retry is how long to wait before asking the node again for something that it did not have.
	retry = 2 * time.Second
	// requestTime is for requests that no slot limits.
	requestTime = 10 * time.Second
)

type client struct {
	Config
	config    *types.Config
	node      *beaconNode
	signer    *signer.Signer
	metrics   *metrics
	telemetry *telemetry.Recorder
	genesisMs uint64
	// keys is by public key in hex.
	keys map[string]*keys.Key

	mu sync.Mutex
	// byIndex has the keys that are of a validator.
	byIndex map[types.ValidatorIndex]*keys.Key
	// searched is the last epoch in which the node was asked for validators.
	searched *types.Epoch
	// cannotPropose has the validators whose VRF key is not the registered one.
	cannotPropose map[types.ValidatorIndex]bool
	known         map[types.Epoch]*epochDuties
	// watched has the validators that may not sign yet.
	watched map[types.ValidatorIndex]*watch
	// looked is the last slot in which the node was asked for them.
	looked types.Slot
	// changed is closed and replaced with each event, of which seen has the latest slot by topic.
	changed chan struct{}
	seen    map[string]types.Slot

	// preferences belongs to the goroutine that refreshes the duties.
	preferences map[preference]*signedPreference
}

// Run runs a validator client until ctx is done, or until it cannot go on.
func Run(ctx context.Context, cfg Config) (err error) {
	if cfg.Clock == nil {
		cfg.Clock = clock.Real{}
	}
	text, err := os.ReadFile(filepath.Join(cfg.NetworkDir, "config.yaml"))
	if err != nil {
		return err
	}
	c := &client{
		Config: cfg, keys: map[string]*keys.Key{}, byIndex: map[types.ValidatorIndex]*keys.Key{}, cannotPropose: map[types.ValidatorIndex]bool{},
		changed: make(chan struct{}), seen: map[string]types.Slot{}, watched: map[types.ValidatorIndex]*watch{},
	}
	if c.config, err = types.ParseConfig(text); err != nil {
		return err
	}
	if c.node, err = newBeaconNode(c.config, cfg.BeaconNode); err != nil {
		return err
	}
	c.metrics = newMetrics()
	if cfg.MetricsAddress != "" {
		servers := []*httpapi.Server{httpapi.New("metrics", cfg.MetricsAddress, httpapi.MetricsHandler(c.metrics.registry), time.Second)}
		if err := httpapi.Listen(servers); err != nil {
			return err
		}
		var group lifecycle.Group
		defer group.Close()
		httpapi.Serve(servers, &group)
		defer servers[0].Shutdown()
	}
	logger.Info(logger.Validator, "loading the keys, which takes a while the first time")
	loaded, err := keys.Load(ctx, keys.Options{
		KeysDir: cfg.KeysDir, SecretsDir: cfg.SecretsDir, CacheDir: filepath.Join(cfg.DataDir, "trees"),
		XMSSCache: cfg.XMSSCache, VRFCache: cfg.VRFCache, Leaves: cfg.Leaves, Slots: cfg.Slots,
	})
	if err != nil {
		return err
	}
	defer func() {
		for _, key := range loaded {
			key.Close()
		}
	}()
	for _, key := range loaded {
		c.keys[hexString(key.PublicKey[:])] = key
	}

	genesisRoot, err := c.waitForGenesis(ctx)
	if err != nil {
		return err
	}
	if !cfg.Telemetry.None() {
		c.telemetry, err = telemetry.New(telemetry.Options{
			Validator: true, Events: cfg.Telemetry, Config: c.config, GenesisRoot: genesisRoot, GenesisTime: c.genesisMs / 1000,
			Version: cfg.Version, Registry: c.metrics.registry,
		})
		if err != nil {
			return fmt.Errorf("telemetry: %w", err)
		}
		go c.telemetry.Run()
		// The duties have ended by then.
		defer c.telemetry.Close()
	}
	c.signer, err = signer.New(signer.Options{
		Config: c.config, Dir: SigningDir(cfg.DataDir), GenesisValidatorsRoot: genesisRoot, Keys: loaded, NewKeys: cfg.NewKeys, FirstUnusedLeaf: cfg.FirstUnusedLeaf,
	})
	if errors.Is(err, signer.ErrNoHistory) {
		return fmt.Errorf("%w: import its history, or say that the keys are new if none of them ever signed, or from which leaf on they did not", err)
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, c.signer.Close()) }()
	c.metrics.serveKeys(c.signer, len(loaded))
	logger.Info(logger.Validator, "%d keys are ready", len(loaded))
	return c.run(ctx)
}

// waitForGenesis returns the genesis validators root, once the node answers.
func (c *client) waitForGenesis(ctx context.Context) (types.Root, error) {
	for {
		request, cancel := context.WithTimeout(ctx, requestTime)
		g, err := c.node.genesis(request)
		cancel()
		if err == nil {
			// Nodes differ in which they give if the chain starts with a later fork.
			configured, first := c.config.ForkVersion(types.Phase0), c.config.ComputeForkVersion(0)
			if g.ForkVersion != hexString(configured[:]) && g.ForkVersion != hexString(first[:]) {
				return types.Root{}, fmt.Errorf("the beacon node is on a network with genesis fork version %s, not %x", g.ForkVersion, first)
			}
			c.genesisMs = g.Time * 1000
			return parseRoot(g.ValidatorsRoot)
		}
		logger.Warn(logger.Validator, "ask the beacon node for the genesis: %v", err)
		if !c.sleep(ctx, retry) {
			return types.Root{}, ctx.Err()
		}
	}
}

// run does the duties of each slot, until ctx is done or another client is seen with the validators.
func (c *client) run(ctx context.Context) error {
	var group lifecycle.Group
	defer group.Close()
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	group.Go(func() { c.follow(ctx) })
	if c.Doppelganger {
		group.Go(func() {
			if err := c.watchOthers(ctx); err != nil {
				stop(err)
			}
		})
	}
	next := c.currentSlot()
	if clock.UnixMilli(c.Clock) >= c.genesisMs {
		// What is left of this slot may be too short.
		next++
	}
	refresh := func(slot types.Slot) {
		limited, cancel := c.until(ctx, c.startOf(slot+1))
		defer cancel()
		if err := c.refresh(limited, slot); err != nil && ctx.Err() == nil {
			logger.Warn(logger.Validator, "slot %d: %v", slot, err)
		}
	}
	refresh(next - min(next, 1))
	refreshes := make(chan types.Slot, 1)
	group.Go(func() {
		for {
			select {
			case slot := <-refreshes:
				// The votes of the slot are out by then, and there is time before the next.
				if !c.sleepUntil(ctx, c.dueAt(slot, 5000)) {
					return
				}
				refresh(slot)
			case <-ctx.Done():
				return
			}
		}
	})
	for slot := next; c.sleepUntil(ctx, c.startOf(slot)); slot = max(slot, c.currentSlot()) + 1 {
		select {
		case refreshes <- slot:
		default: // The last refresh is still going on.
		}
		if slot == 0 {
			continue // The genesis block is there already.
		}
		for name, duty := range map[string]func(context.Context, types.Slot) error{
			"propose": c.propose, "attest": c.attest, "attest_payload": c.votePayload,
		} {
			group.Go(func() {
				limited, cancel := c.until(ctx, c.startOf(slot+1))
				defer cancel()
				if err := duty(limited, slot); err != nil && ctx.Err() == nil {
					c.metrics.failed.WithLabelValues(name).Inc()
					logger.Error(logger.Validator, "%s in slot %d: %v", name, slot, err)
				}
			})
		}
	}
	if err := context.Cause(ctx); errors.Is(err, ErrDoppelganger) {
		return err
	}
	return nil
}

// propose makes and publishes the block of a slot, if it is the turn of one of the validators, and then its payload.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/validator.md
func (c *client) propose(ctx context.Context, slot types.Slot) error {
	duties := c.duties(c.epoch(slot))
	if duties == nil {
		return errors.New("the duties are not known")
	}
	proposer, ok := duties.proposers[slot]
	if !ok {
		return nil
	}
	c.mu.Lock()
	refused := c.cannotPropose[proposer]
	c.mu.Unlock()
	if refused {
		err := fmt.Errorf("the VRF key of validator %d is not the registered one", proposer)
		c.telemetry.ProposalEnded(slot, types.Root{}, telemetry.Construction, err)
		return err
	}
	contents, root, step, err := c.publishBlock(ctx, slot, proposer)
	c.telemetry.ProposalEnded(slot, root, step, err)
	if err != nil {
		return err
	}
	c.metrics.signed.WithLabelValues("block").Inc()
	logger.Info(logger.Validator, "validator %d proposed block %x of slot %d", proposer, root, slot)
	if contents.Block.Body.SignedExecutionPayloadBid.Message.BuilderIndex != transition.BuilderIndexSelfBuild {
		return nil // The builder reveals the payload.
	}
	return c.revealPayload(ctx, contents, root)
}

// publishBlock has the node make a block, signs it and publishes it. It returns the root of the block if it is signed,
// and the last step that it took.
func (c *client) publishBlock(ctx context.Context, slot types.Slot, proposer types.ValidatorIndex) (
	*izar.BlockContents, types.Root, telemetry.Step, error,
) {
	var none types.Root
	reveal, err := c.key(proposer).VRF.Proof(uint32(slot)) //nolint:gosec // The deadline is centuries before the last slot.
	if err != nil {
		return nil, none, telemetry.Construction, err
	}
	contents, err := c.node.produceBlock(ctx, slot, (*izar.VRFProof)(&reveal), c.Graffiti, c.Bids)
	if err != nil {
		return nil, none, telemetry.Construction, err
	}
	block := contents.Block
	if block.Slot != slot || block.ProposerIndex != proposer || block.Body.RandaoReveal != izar.VRFProof(reveal) {
		return nil, none, telemetry.Construction, fmt.Errorf("the node made a block of slot %d for validator %d, or with another reveal", block.Slot, block.ProposerIndex)
	}
	root, err := c.config.SSZ().HashTreeRoot(block)
	if err != nil {
		return nil, none, telemetry.Construction, err
	}
	signature, err := c.sign(proposer, block)
	if err != nil {
		return nil, none, telemetry.Signing, err
	}
	err = c.node.publish(ctx, "/eth/v2/beacon/blocks", map[string]string{}, &izar.SignedBeaconBlock{Message: *block, Signature: signature})
	if err != nil && !refused(err) {
		return contents, root, telemetry.Unconfirmed, err
	}
	return contents, root, telemetry.Publishing, err
}

// revealPayload publishes the payload that the node made for a block.
func (c *client) revealPayload(ctx context.Context, contents *izar.BlockContents, root types.Root) error {
	if contents.ExecutionPayloadEnvelope == nil {
		return errors.New("the node made a block without its payload")
	}
	block := contents.Block
	message, bid := contents.ExecutionPayloadEnvelope, &block.Body.SignedExecutionPayloadBid.Message
	if message.BeaconBlockRoot != root || message.Payload.BlockHash != bid.BlockHash || message.Payload.SlotNumber != uint64(block.Slot) {
		return errors.New("the node has another block's payload")
	}
	signature, err := c.sign(block.ProposerIndex, message)
	if err != nil {
		return err
	}
	signed := &izar.SignedExecutionPayloadEnvelopeContents{
		SignedExecutionPayloadEnvelope: &izar.SignedExecutionPayloadEnvelope{Message: *message, Signature: signature},
		KZGProofs:                      contents.KZGProofs, Blobs: contents.Blobs,
	}
	if err := c.node.publish(ctx, "/eth/v1/beacon/execution_payload_envelopes", map[string]string{"Eth-Blob-Data-Included": "true"}, signed); err != nil {
		return err
	}
	c.metrics.signed.WithLabelValues("payload").Inc()
	return nil
}

// attest votes for the head with the attesters of a slot, once the slot's block is there or late.
func (c *client) attest(ctx context.Context, slot types.Slot) error {
	epoch := c.epoch(slot)
	duties := c.duties(epoch)
	if duties == nil || len(duties.attesters[slot]) == 0 {
		return nil
	}
	c.await(ctx, "head", slot, c.dueAt(slot, c.config.AttestationDueBPSGloas))
	data := new(izar.AttestationData)
	if _, err := c.node.container(ctx, "GET", fmt.Sprintf("/eth/v1/validator/attestation_data?committee_index=0&slot=%d", slot), data); err != nil {
		return err
	}
	if data.Slot != slot || data.Target.Epoch != epoch {
		return fmt.Errorf("the node wants a vote of slot %d with target epoch %d", data.Slot, data.Target.Epoch)
	}
	attesters := duties.attesters[slot]
	requests := make([]signer.Request, len(attesters))
	for i, one := range attesters {
		requests[i] = signer.Request{Key: c.key(one.Validator).PublicKey, Object: data}
	}
	var votes []*izar.SingleAttestation
	var errs []error
	for i, result := range c.signer.Sign(requests...) {
		if result.Err != nil {
			errs = append(errs, fmt.Errorf("validator %d: %w", attesters[i].Validator, result.Err))
			continue
		}
		votes = append(votes, &izar.SingleAttestation{
			CommitteeIndex: attesters[i].Committee, AttesterIndex: attesters[i].Validator, Data: *data, Signature: result.Signature,
		})
	}
	if len(votes) > 0 {
		if err := submit(ctx, c.node, "/eth/v2/beacon/pool/attestations", votes); err != nil {
			errs = append(errs, err)
		} else {
			c.metrics.signed.WithLabelValues("attestation").Add(float64(len(votes)))
			logger.Info(logger.Validator, "%d validators attested to %x in slot %d", len(votes), data.BeaconBlockRoot, slot)
		}
	}
	return errors.Join(errs...)
}

// votePayload votes on whether the payload of the slot's block came, once it did or is late.
func (c *client) votePayload(ctx context.Context, slot types.Slot) error {
	duties := c.duties(c.epoch(slot))
	if duties == nil || len(duties.payload[slot]) == 0 {
		return nil
	}
	due := c.dueAt(slot, c.config.PayloadAttestationDueBPS)
	path := fmt.Sprintf("/eth/v1/validator/payload_attestation_data?slot=%d", slot)
	early := c.await(ctx, "execution_payload_available", slot, due)
	data := new(izar.PayloadAttestationData)
	ok, err := c.node.container(ctx, "GET", path, data)
	if early && (err != nil || !ok || !data.PayloadPresent || !data.BlobDataAvailable) {
		// Only a vote that all is there can be cast before the deadline.
		if !c.sleepUntil(ctx, due) {
			return ctx.Err()
		}
		data = new(izar.PayloadAttestationData)
		ok, err = c.node.container(ctx, "GET", path, data)
	}
	if err != nil || !ok {
		return err // Without a block there is nothing to vote on.
	}
	if data.Slot != slot {
		return fmt.Errorf("the node wants a payload vote of slot %d", data.Slot)
	}
	var votes []*izar.PayloadAttestationMessage
	var errs []error
	requests := make([]signer.Request, len(duties.payload[slot]))
	for i, validator := range duties.payload[slot] {
		requests[i] = signer.Request{Key: c.key(validator).PublicKey, Object: data}
	}
	for i, result := range c.signer.Sign(requests...) {
		if result.Err != nil {
			errs = append(errs, fmt.Errorf("validator %d: %w", duties.payload[slot][i], result.Err))
			continue
		}
		votes = append(votes, &izar.PayloadAttestationMessage{ValidatorIndex: duties.payload[slot][i], Data: *data, Signature: result.Signature})
	}
	if len(votes) > 0 {
		err := submit(ctx, c.node, "/eth/v1/beacon/pool/payload_attestations", votes)
		if err == nil {
			c.metrics.signed.WithLabelValues("payload_attestation").Add(float64(len(votes)))
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (c *client) sign(validator types.ValidatorIndex, object any) (xmss.Signature, error) {
	result := c.signer.Sign(signer.Request{Key: c.key(validator).PublicKey, Object: object})[0]
	return result.Signature, result.Err
}

// follow notes the node's events. Without them the duties are done at their deadlines.
func (c *client) follow(ctx context.Context) {
	for {
		err := c.node.events(ctx, func(e event) {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.seen[e.topic] = max(c.seen[e.topic], e.slot)
			close(c.changed)
			c.changed = make(chan struct{})
		})
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, io.EOF) {
			err = errors.New("the stream ended")
		}
		logger.Warn(logger.Validator, "events of the beacon node: %v", err)
		if !c.sleep(ctx, retry) {
			return
		}
	}
}

// await waits for an event of a slot, until due. It returns whether the event came.
func (c *client) await(ctx context.Context, topic string, slot types.Slot, due time.Time) bool {
	timer := c.Clock.NewTimer(due.Sub(c.Clock.Now()))
	defer timer.Stop()
	for {
		c.mu.Lock()
		seen, changed := c.seen[topic], c.changed
		c.mu.Unlock()
		if seen >= slot {
			return true
		}
		select {
		case <-changed:
		case <-timer.C():
			return false
		case <-ctx.Done():
			return false
		}
	}
}

func (c *client) startOf(slot types.Slot) time.Time { return c.dueAt(slot, 0) }

// dueAt returns the time that is some basis points into a slot.
func (c *client) dueAt(slot types.Slot, basisPoints uint64) time.Time {
	return clock.FromUnixMilli(c.genesisMs + uint64(slot)*c.config.SlotDurationMs + c.config.SlotDurationMs*basisPoints/10_000)
}

func (c *client) currentSlot() types.Slot {
	now := clock.UnixMilli(c.Clock)
	return types.Slot((now - min(now, c.genesisMs)) / c.config.SlotDurationMs)
}

// sleep returns false if ctx ended first.
func (c *client) sleep(ctx context.Context, d time.Duration) bool {
	timer := c.Clock.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C():
		return true
	case <-ctx.Done():
		return false
	}
}

func (c *client) sleepUntil(ctx context.Context, t time.Time) bool {
	return c.sleep(ctx, t.Sub(c.Clock.Now()))
}

// until returns a context that ends at a time of the client's clock.
func (c *client) until(ctx context.Context, t time.Time) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	go func() {
		if c.sleepUntil(ctx, t) {
			cancel(fmt.Errorf("the slot is over: %w", context.DeadlineExceeded))
		}
	}()
	return ctx, func() { cancel(context.Canceled) }
}

func hexString(b []byte) string { return "0x" + hex.EncodeToString(b) }

func parseRoot(text string) (root types.Root, err error) {
	digits, ok := strings.CutPrefix(text, "0x")
	b, err := hex.DecodeString(digits)
	if !ok || err != nil || len(b) != len(root) {
		return root, fmt.Errorf("%q is not a root", text)
	}
	return types.Root(b), nil
}
