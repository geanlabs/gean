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
	"slices"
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
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// Config is what a validator client is started with.
type Config struct {
	// NetworkDir has the network's config.yaml.
	NetworkDir string
	// DataDir is where the signing history is, which has to stay with the keys.
	DataDir string
	// BeaconNodes has the URLs of the Beacon APIs to use, the preferred first.
	BeaconNodes []string
	// KeysDir and SecretsDir have the keys that sign from Izar on, or are empty.
	KeysDir, SecretsDir string
	// BLSKeysDir and BLSSecretsDir have the keys that sign before Izar, or are empty.
	BLSKeysDir, BLSSecretsDir string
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
	nodes     *beaconNodes
	signer    *signer.Signer
	metrics   *metrics
	telemetry *telemetry.Recorder
	genesisMs uint64
	// keys and blsKeys are by public key in hex.
	keys    map[string]*keys.Key
	blsKeys map[string]*keys.BLSKey

	mu      sync.Mutex
	byIndex map[types.ValidatorIndex]account
	// found has the public keys that the node said are of a validator.
	found map[string]bool
	// searched is the last epoch in which the node was asked for validators.
	searched *types.Epoch
	// cannotPropose has the validators whose VRF key is not the registered one.
	cannotPropose map[types.ValidatorIndex]bool
	known         map[types.Epoch]*epochDuties
	// proofs are what selects attesters to aggregate, or not.
	proofs map[duty]types.BLSSignature
	// watched has the validators that may not sign yet.
	watched map[types.ValidatorIndex]*watch
	// looked is the last slot in which the node was asked for them.
	looked types.Slot
	// witness is the node whose word on them counts.
	witness *beaconNode
	// changed is closed and replaced with each event of a node.
	changed chan struct{}

	// preferences belongs to refresh, which is not called twice at once.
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
		Config: cfg, keys: map[string]*keys.Key{}, blsKeys: map[string]*keys.BLSKey{}, byIndex: map[types.ValidatorIndex]account{},
		found: map[string]bool{}, cannotPropose: map[types.ValidatorIndex]bool{},
		changed: make(chan struct{}), watched: map[types.ValidatorIndex]*watch{},
	}
	if c.config, err = types.ParseConfig(text); err != nil {
		return err
	}
	if c.nodes, err = newBeaconNodes(c.config, cfg.BeaconNodes, cfg.Clock); err != nil {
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
	var loaded []*keys.Key
	if cfg.KeysDir != "" {
		if loaded, err = keys.Load(ctx, keys.Options{
			KeysDir: cfg.KeysDir, SecretsDir: cfg.SecretsDir, CacheDir: filepath.Join(cfg.DataDir, "trees"),
			XMSSCache: cfg.XMSSCache, VRFCache: cfg.VRFCache, Leaves: cfg.Leaves, Slots: cfg.Slots,
		}); err != nil {
			return err
		}
	} else if c.config.ForkEpoch(types.Izar) != types.FarFutureEpoch {
		logger.Warn(logger.Validator, "without keys for Izar, nothing is signed from epoch %d on", c.config.ForkEpoch(types.Izar))
	}
	defer func() {
		for _, key := range loaded {
			key.Close()
		}
	}()
	for _, key := range loaded {
		c.keys[hexString(key.PublicKey[:])] = key
	}
	var loadedBLS []*keys.BLSKey
	if cfg.BLSKeysDir != "" {
		if loadedBLS, err = keys.LoadBLS(ctx, cfg.BLSKeysDir, cfg.BLSSecretsDir); err != nil {
			return err
		}
	}
	for _, key := range loadedBLS {
		c.blsKeys[hexString(key.PublicKey[:])] = key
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
		Config: c.config, Dir: SigningDir(cfg.DataDir), GenesisValidatorsRoot: genesisRoot, Keys: loaded, BLSKeys: loadedBLS,
		NewKeys: cfg.NewKeys, FirstUnusedLeaf: cfg.FirstUnusedLeaf,
	})
	if errors.Is(err, signer.ErrNoHistory) {
		return fmt.Errorf("%w: import its history, or say that the keys are new if none of them ever signed, or from which leaf on they did not", err)
	}
	if errors.Is(err, signer.ErrCopied) {
		return fmt.Errorf("%w: to move keys, export their history where they signed last. If this is all that is left of it, see gean validator accept-copy", err)
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, c.signer.Close()) }()
	c.metrics.serveKeys(c.signer, len(loaded)+len(loadedBLS))
	logger.Info(logger.Validator, "%d keys are ready, and %d BLS keys", len(loaded), len(loadedBLS))
	if len(loadedBLS) == 0 && c.config.ForkAt(c.epoch(c.currentSlot())) != types.Izar {
		logger.Warn(logger.Validator, "there are no BLS keys, so nothing is signed before Izar, in epoch %d", c.config.ForkEpoch(types.Izar))
	}
	return c.run(ctx)
}

// waitForGenesis returns the genesis validators root, once a node of the network answers.
func (c *client) waitForGenesis(ctx context.Context) (types.Root, error) {
	for {
		var failed nodeErrors
		others := 0
		for _, n := range c.nodes.list {
			request, cancel := context.WithTimeout(ctx, requestTime)
			g, err := n.genesis(request)
			cancel()
			if err == nil && !slices.Contains(c.nodes.forkVersions, g.ForkVersion) {
				others++
				err = fmt.Errorf("the node is on a network with genesis fork version %s, not %s", g.ForkVersion, c.nodes.forkVersions[0])
			}
			if err == nil {
				c.nodes.genesis, c.genesisMs = g, g.Time*1000
				return parseRoot(g.ValidatorsRoot)
			}
			failed = append(failed, nodeError{n, err})
		}
		if others == len(c.nodes.list) {
			return types.Root{}, failed
		}
		logger.Warn(logger.Validator, "ask for the genesis: %v", failed)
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
	var checks sync.WaitGroup
	for _, n := range c.nodes.list {
		checks.Go(func() { c.nodes.check(ctx, n) })
	}
	checks.Wait()
	for _, n := range c.nodes.list {
		group.Go(func() { c.follow(ctx, n) })
		group.Go(func() {
			// The duties of the slot are done by then, and there is time to answer before the next.
			const late = 8333
			for slot := c.currentSlot(); c.sleepUntil(ctx, c.dueAt(slot, late)); slot = max(slot, c.currentSlot()) + 1 {
				c.nodes.check(ctx, n)
			}
		})
	}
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
	var refreshing sync.Mutex
	refresh := func(slot types.Slot) {
		refreshing.Lock()
		defer refreshing.Unlock()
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
		// Some nodes have no duties of a new fork before it starts.
		votePayload := c.votePayload
		if d := c.duties(c.epoch(slot)); d == nil {
			refresh(slot)
		} else if d.payload == nil && c.config.ForkAt(c.epoch(slot)) != types.Fulu {
			// The other duties of the slot are known, and do not wait for these.
			votePayload = func(ctx context.Context, slot types.Slot) error {
				refresh(slot)
				return c.votePayload(ctx, slot)
			}
		}
		select {
		case refreshes <- slot:
		default: // The last refresh is still going on.
		}
		if slot == 0 {
			continue // The genesis block is there already.
		}
		for name, duty := range map[string]func(context.Context, types.Slot) error{
			"propose": c.propose, "attest": c.attest, "attest_payload": votePayload, "sync_committee": c.signHead,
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
	if refused && c.config.ForkAt(c.epoch(slot)) == types.Izar {
		err := fmt.Errorf("the VRF key of validator %d is not the registered one", proposer)
		c.telemetry.ProposalEnded(slot, types.Root{}, telemetry.Construction, err)
		return err
	}
	made, root, step, err := c.publishBlock(ctx, slot, proposer)
	c.telemetry.ProposalEnded(slot, root, step, err)
	if err != nil {
		return err
	}
	c.metrics.signed.WithLabelValues("block").Inc()
	logger.Info(logger.Validator, "validator %d proposed block %x of slot %d", proposer, root, slot)
	if made.block.Fulu != nil {
		return nil // The payload is in it.
	}
	if made.block.Bid().BuilderIndex != transition.BuilderIndexSelfBuild {
		return nil // The builder reveals the payload.
	}
	return c.revealPayload(ctx, made, root)
}

// publishBlock has the node make a block, signs it and publishes it. It returns the root of the block if it is signed,
// and the last step that it took.
func (c *client) publishBlock(ctx context.Context, slot types.Slot, proposer types.ValidatorIndex) (*contents, types.Root, telemetry.Step, error) {
	var none types.Root
	fork := c.config.ForkAt(c.epoch(slot))
	reveal, err := c.reveal(slot, proposer)
	if err != nil {
		return nil, none, telemetry.Construction, err
	}
	made, err := ask(ctx, c.nodes, query{toSign: true}, func(ctx context.Context, n *beaconNode) (*contents, error) {
		made, err := n.produceBlock(ctx, fork, slot, reveal, c.Graffiti, c.Bids)
		if err != nil {
			return nil, err
		}
		if header := made.block.Header(); header.Slot != slot || header.ProposerIndex != proposer || made.reveal() != reveal {
			return nil, fmt.Errorf("the node made a block of slot %d for validator %d, or with another reveal", header.Slot, header.ProposerIndex)
		}
		return made, nil
	})
	if err != nil {
		return nil, none, telemetry.Construction, err
	}
	root, err := c.config.SSZ().HashTreeRoot(made.block.Message())
	if err != nil {
		return nil, none, telemetry.Construction, err
	}
	signed := c.sign(fork, request{proposer, made.block.Message()})[0]
	if signed.err != nil {
		return nil, none, telemetry.Signing, signed.err
	}
	block := made.signed(signed)
	err = tell(ctx, c.nodes, query{first: made.node}, func(ctx context.Context, n *beaconNode) error {
		return n.publish(ctx, "/eth/v2/beacon/blocks", fork, map[string]string{}, block)
	})
	if err != nil && !refused(err) {
		return made, root, telemetry.Unconfirmed, err
	}
	return made, root, telemetry.Publishing, err
}

// reveal returns the randao reveal of a proposer in hex.
func (c *client) reveal(slot types.Slot, proposer types.ValidatorIndex) (string, error) {
	epoch := c.epoch(slot)
	fork := c.config.ForkAt(epoch)
	if fork != types.Izar {
		signed := c.sign(fork, request{proposer, epoch})[0]
		return hexString(signed.bls[:]), signed.err
	}
	proof, err := c.account(proposer).pq.VRF.Proof(uint32(slot)) //nolint:gosec // The deadline is centuries before the last slot.
	return proofString((*izar.VRFProof)(&proof)), err
}

// revealPayload publishes the payload that the node made for a block.
func (c *client) revealPayload(ctx context.Context, made *contents, root types.Root) error {
	if made.envelope == nil {
		return errors.New("the node made a block without its payload")
	}
	header, message := made.block.Header(), made.envelope.Message()
	if message.BeaconBlockRoot != root || message.Payload.BlockHash != made.block.Bid().BlockHash || made.envelope.Slot() != header.Slot {
		return errors.New("the node has another block's payload")
	}
	fork := made.block.Fork()
	signed := c.sign(fork, request{header.ProposerIndex, made.envelope.Unsigned()})[0]
	if signed.err != nil {
		return signed.err
	}
	payload := made.signedPayload(signed)
	// The node that made the block is the surest to have it.
	if err := tell(ctx, c.nodes, query{first: made.node}, func(ctx context.Context, n *beaconNode) error {
		return n.publish(ctx, "/eth/v1/beacon/execution_payload_envelopes", fork, map[string]string{"Eth-Blob-Data-Included": "true"}, payload)
	}); err != nil {
		return err
	}
	c.metrics.signed.WithLabelValues("payload").Inc()
	return nil
}

// attest votes for the head with the attesters of a slot, once the slot's block is there or late, and then aggregates.
func (c *client) attest(ctx context.Context, slot types.Slot) error {
	epoch := c.epoch(slot)
	duties := c.duties(epoch)
	if duties == nil || len(duties.attesters[slot]) == 0 {
		return nil
	}
	wait := func(n *beaconNode) {
		c.await(ctx, n, "head", slot, c.dueAt(slot, c.config.DeadlinesAt(epoch).Attestation))
	}
	data, err := ask(ctx, c.nodes, query{toSign: true, wait: wait}, func(ctx context.Context, n *beaconNode) (*izar.AttestationData, error) {
		data := new(izar.AttestationData)
		if _, err := n.container(ctx, "GET", fmt.Sprintf("/eth/v1/validator/attestation_data?committee_index=0&slot=%d", slot), data); err != nil {
			return nil, err
		}
		if data.Slot != slot || data.Target.Epoch != epoch {
			return nil, fmt.Errorf("the node wants a vote of slot %d with target epoch %d", data.Slot, data.Target.Epoch)
		}
		return data, nil
	})
	if err != nil {
		return err
	}
	attesters := duties.attesters[slot]
	requests := make([]request, len(attesters))
	for i, one := range attesters {
		requests[i] = request{one.Validator, data}
	}
	fork := c.config.ForkAt(epoch)
	var votes []any
	var errs []error
	for i, result := range c.sign(fork, requests...) {
		one := attesters[i]
		if result.err != nil {
			errs = append(errs, fmt.Errorf("validator %d: %w", one.Validator, result.err))
			continue
		}
		if fork == types.Izar {
			votes = append(votes, &izar.SingleAttestation{CommitteeIndex: one.Committee, AttesterIndex: one.Validator, Data: *data, Signature: result.pq})
		} else {
			votes = append(votes, &heze.SingleAttestation{CommitteeIndex: one.Committee, AttesterIndex: one.Validator, Data: *data, Signature: result.bls})
		}
	}
	if err := c.send(ctx, "attestation", "/eth/v2/beacon/pool/attestations", fork, votes); err != nil {
		errs = append(errs, err)
	} else if len(votes) > 0 {
		logger.Info(logger.Validator, "%d validators attested to %x in slot %d", len(votes), data.BeaconBlockRoot, slot)
	}
	return errors.Join(append(errs, c.aggregate(ctx, slot, data, attesters))...)
}

// votePayload votes on whether the payload of the slot's block came, once it did or is late.
func (c *client) votePayload(ctx context.Context, slot types.Slot) error {
	duties := c.duties(c.epoch(slot))
	if duties == nil || len(duties.payload[slot]) == 0 {
		return nil
	}
	due := c.dueAt(slot, c.config.PayloadAttestationDueBPS)
	path := fmt.Sprintf("/eth/v1/validator/payload_attestation_data?slot=%d", slot)
	early := false
	wait := func(n *beaconNode) { early = c.await(ctx, n, "execution_payload_available", slot, due) }
	// A node has nothing if it has no block.
	read := func(ctx context.Context, n *beaconNode) (*izar.PayloadAttestationData, error) {
		data := new(izar.PayloadAttestationData)
		if ok, err := n.container(ctx, "GET", path, data); err != nil {
			return nil, err
		} else if !ok {
			return nil, errNothing
		}
		if data.Slot != slot {
			return nil, fmt.Errorf("the node wants a payload vote of slot %d", data.Slot)
		}
		return data, nil
	}
	data, err := ask(ctx, c.nodes, query{toSign: true, wait: wait}, read)
	if early && (err != nil || !data.PayloadPresent || !data.BlobDataAvailable) {
		// Only a vote that all is there can be cast before the deadline.
		if !c.sleepUntil(ctx, due) {
			return ctx.Err()
		}
		data, err = ask(ctx, c.nodes, query{toSign: true}, read)
	}
	if errors.Is(err, errNothing) {
		return nil
	}
	if err != nil {
		return err
	}
	fork := c.config.ForkAt(c.epoch(slot))
	var votes []any
	var errs []error
	requests := make([]request, len(duties.payload[slot]))
	for i, validator := range duties.payload[slot] {
		requests[i] = request{validator, data}
	}
	for i, result := range c.sign(fork, requests...) {
		validator := duties.payload[slot][i]
		if result.err != nil {
			errs = append(errs, fmt.Errorf("validator %d: %w", validator, result.err))
			continue
		}
		if fork == types.Izar {
			votes = append(votes, &izar.PayloadAttestationMessage{ValidatorIndex: validator, Data: *data, Signature: result.pq})
		} else {
			votes = append(votes, &heze.PayloadAttestationMessage{ValidatorIndex: validator, Data: *data, Signature: result.bls})
		}
	}
	return errors.Join(append(errs, c.send(ctx, "payload_attestation", "/eth/v1/beacon/pool/payload_attestations", fork, votes))...)
}

// request asks for a validator's signature of an object, in the form that the signer takes.
type request struct {
	validator types.ValidatorIndex
	object    any
}

// signature has the signature of one of the schemes, or the error.
type signature struct {
	bls types.BLSSignature
	pq  xmss.Signature
	err error
}

// sign answers requests, in their order, with the keys of a fork. The validators have to have them.
func (c *client) sign(fork types.Fork, requests ...request) []signature {
	signed := make([]signature, len(requests))
	if fork == types.Izar {
		list := make([]signer.Request, len(requests))
		for i, r := range requests {
			list[i] = signer.Request{Key: c.account(r.validator).pq.PublicKey, Object: r.object}
		}
		for i, result := range c.signer.Sign(list...) {
			signed[i].pq, signed[i].err = result.Signature, result.Err
		}
		return signed
	}
	list := make([]signer.BLSRequest, len(requests))
	for i, r := range requests {
		list[i] = signer.BLSRequest{Key: c.account(r.validator).bls.PublicKey, Object: r.object}
	}
	for i, result := range c.signer.SignBLS(list...) {
		signed[i].bls, signed[i].err = result.Signature, result.Err
	}
	return signed
}

// follow notes a node's events. Without them the duties are done at their deadlines.
func (c *client) follow(ctx context.Context, n *beaconNode) {
	warned := false
	for {
		err := n.events(ctx, func(e event) {
			warned = false
			c.mu.Lock()
			defer c.mu.Unlock()
			n.seen[e.topic] = max(n.seen[e.topic], e.slot)
			close(c.changed)
			c.changed = make(chan struct{})
		})
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, io.EOF) {
			err = errors.New("the stream ended")
		}
		if !warned {
			logger.Warn(logger.Validator, "events of beacon node %s: %v", n.name, err)
			warned = true
		}
		if !c.sleep(ctx, retry) {
			return
		}
	}
}

// await waits for a node's event of a slot, until due. It returns whether the event came.
func (c *client) await(ctx context.Context, n *beaconNode, topic string, slot types.Slot, due time.Time) bool {
	timer := c.Clock.TimerAt(due)
	defer timer.Stop()
	for {
		c.mu.Lock()
		seen, changed := n.seen[topic], c.changed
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
