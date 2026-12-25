package p2p

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"sync/atomic"

	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/core/p2p/gossip"
	"github.com/geanlabs/gean/internal/core/p2p/host"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/telemetry"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// Chain is what gossip needs of the chain it is for.
type Chain interface {
	// Do has the goroutine that owns the chain call f, and returns when it has. An error means that f was
	// not called and will not be.
	Do(ctx context.Context, f func(*validate.Checker)) error

	// Receive takes a message that passed every check, as a pointer to its container. The goroutine that
	// owns the chain calls it, as it does Missing.
	Receive(from peer.ID, message any)
	// Missing takes a message that was ignored for lack of a block or payload, with the check to make
	// again once that is there.
	Missing(from peer.ID, message any, missing *validate.Missing, check func() (*validate.Pending, error))
}

// Gossip joins the topics of a chain and checks what comes in on them. One goroutine at a time may call
// Update.
type Gossip struct {
	config      *types.Config
	host        *host.Host
	genesisRoot types.Root
	chain       Chain
	clock       clock.Clock
	telemetry   *telemetry.Recorder
	// joined has the names of the topics it is in.
	joined map[string]bool
	epoch  atomic.Uint64
	// verifying has a place for each message whose signatures are being verified: each takes a thread.
	verifying chan struct{}
}

// NewGossip returns the gossip of the chain whose genesis validators root is genesisRoot. It joins no
// topic before Update. The recorder may be nil.
func NewGossip(c *types.Config, h *host.Host, genesisRoot types.Root, chain Chain, clk clock.Clock, recorder *telemetry.Recorder) *Gossip {
	return &Gossip{
		config: c, host: h, genesisRoot: genesisRoot, chain: chain, clock: clk, telemetry: recorder,
		joined: map[string]bool{}, verifying: make(chan struct{}, runtime.GOMAXPROCS(0)),
	}
}

// Update joins and leaves topics so that the node is in those of epoch, with the columns of
// columnSubnets. It joins the topics of another fork digest an epoch before that starts, and leaves
// those of the last one two epochs after it ended.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/altair/p2p-interface.md#transitioning-the-gossip
func (g *Gossip) Update(epoch types.Epoch, columnSubnets []uint64) error {
	g.epoch.Store(uint64(epoch))
	g.telemetry.EpochStarted()
	topics := g.topics(columnSubnets)
	type topic struct {
		validator pubsub.ValidatorEx
		score     *pubsub.TopicScoreParams
	}
	wanted := map[string]*topic{}
	for e := epoch - min(epoch, 2); e <= epoch+1; e++ {
		if g.config.ForkAt(e) != types.Izar {
			continue
		}
		for name, validator := range topics {
			wanted[g.topicName(name, e)] = &topic{validator, topicScore(g.config, name)}
		}
	}
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(wanted)) {
		if g.joined[name] {
			continue
		}
		if err := g.host.JoinTopic(name, wanted[name].validator, wanted[name].score); err != nil {
			errs = append(errs, err)
			continue
		}
		g.joined[name] = true
		g.telemetry.Joined(name)
	}
	for name := range g.joined {
		if wanted[name] != nil {
			continue
		}
		if err := g.host.LeaveTopic(name); err != nil {
			errs = append(errs, err)
			continue
		}
		delete(g.joined, name)
		g.telemetry.Left(name)
	}
	return errors.Join(errs...)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/p2p-interface.md#topics-and-messages
func (g *Gossip) topicName(name string, epoch types.Epoch) string {
	return fmt.Sprintf("/eth2/%x/%s/ssz_snappy", g.config.ComputeForkDigest(g.genesisRoot, epoch), name)
}

const (
	blockTopic              = "beacon_block"
	envelopeTopic           = "execution_payload"
	payloadAttestationTopic = "payload_attestation_message"
	bidTopic                = "execution_payload_bid"
	preferencesTopic        = "proposer_preferences"
	proposerSlashingTopic   = "proposer_slashing"
	attesterSlashingTopic   = "attester_slashing"
)

func attestationTopic(subnet uint64) string { return fmt.Sprintf("beacon_attestation_%d", subnet) }
func columnTopic(subnet uint64) string      { return fmt.Sprintf("data_column_sidecar_%d", subnet) }

// topics returns the validator of each topic to be in, by the topic's short name.
func (g *Gossip) topics(columnSubnets []uint64) map[string]pubsub.ValidatorEx {
	topics := map[string]pubsub.ValidatorEx{
		blockTopic:              validator(g, checkBlock),
		envelopeTopic:           validator(g, checkEnvelope),
		payloadAttestationTopic: validator(g, checkPayloadAttestation),
		bidTopic:                validator(g, checkBid),
		preferencesTopic:        validator(g, checkPreferences),
		proposerSlashingTopic:   validator(g, checkProposerSlashing),
		attesterSlashingTopic:   validator(g, checkAttesterSlashing),
	}
	for subnet := range g.config.AttestationSubnetCountIzar {
		topics[attestationTopic(subnet)] = validator(g, checkAttestation(subnet))
	}
	for _, subnet := range columnSubnets {
		topics[columnTopic(subnet)] = validator(g, onSubnet((*validate.Checker).DataColumnSidecar, subnet))
	}
	return topics
}

// check makes the cheap checks of a message at a Unix time in milliseconds.
type check[T any] = func(c *validate.Checker, message *T, nowMs uint64) (*validate.Pending, error)

// ofIzar returns the check of a container of Izar, given one of the message in any fork.
func ofIzar[T, V any](wrap func(*T) *V, of check[V]) check[T] {
	return func(c *validate.Checker, message *T, nowMs uint64) (*validate.Pending, error) {
		return of(c, wrap(message), nowMs)
	}
}

var (
	checkBlock = ofIzar(func(m *izar.SignedBeaconBlock) *versioned.Block { return &versioned.Block{Izar: m} },
		(*validate.Checker).BeaconBlock)
	checkEnvelope = ofIzar(func(m *izar.SignedExecutionPayloadEnvelope) *versioned.Envelope { return &versioned.Envelope{Izar: m} },
		untimed((*validate.Checker).ExecutionPayloadEnvelope))
	checkPayloadAttestation = ofIzar(func(m *izar.PayloadAttestationMessage) *versioned.PayloadAttestationMessage {
		return &versioned.PayloadAttestationMessage{Izar: m}
	}, (*validate.Checker).PayloadAttestationMessage)
	checkBid = ofIzar(func(m *izar.SignedExecutionPayloadBid) *versioned.Bid { return &versioned.Bid{Izar: m} },
		(*validate.Checker).ExecutionPayloadBid)
	checkPreferences = ofIzar(func(m *izar.SignedProposerPreferences) *versioned.Preferences { return &versioned.Preferences{Izar: m} },
		(*validate.Checker).ProposerPreferences)
	checkProposerSlashing = ofIzar(func(m *izar.ProposerSlashing) *versioned.ProposerSlashing {
		return &versioned.ProposerSlashing{Izar: m}
	},
		untimed((*validate.Checker).ProposerSlashing))
	checkAttesterSlashing = ofIzar(func(m *izar.AttesterSlashing) *versioned.AttesterSlashing {
		return &versioned.AttesterSlashing{Izar: m}
	},
		(*validate.Checker).AttesterSlashing)
)

func checkAttestation(subnet uint64) check[izar.SingleAttestation] {
	return ofIzar(func(m *izar.SingleAttestation) *versioned.SingleAttestation {
		return &versioned.SingleAttestation{Izar: m}
	},
		onSubnet((*validate.Checker).Attestation, subnet))
}

func untimed[T any](check func(*validate.Checker, *T) (*validate.Pending, error)) check[T] {
	return func(c *validate.Checker, message *T, _ uint64) (*validate.Pending, error) { return check(c, message) }
}

func onSubnet[T any](check func(c *validate.Checker, message *T, subnet, nowMs uint64) (*validate.Pending, error), subnet uint64) check[T] {
	return func(c *validate.Checker, message *T, nowMs uint64) (*validate.Pending, error) {
		return check(c, message, subnet, nowMs)
	}
}

// validator returns the validator of a topic whose messages are of T.
func validator[T any](g *Gossip, check check[T]) pubsub.ValidatorEx {
	return func(ctx context.Context, from peer.ID, raw *pubsub.Message) pubsub.ValidationResult {
		message := new(T)
		result, err := judge(ctx, g, from, raw.Data, message, check, g.telemetry.Received(message, raw.GetTopic(), raw.ID))
		if result == pubsub.ValidationReject {
			logger.Warn(logger.Gossip, "rejected a message on %s from %s: %v", raw.GetTopic(), from, err)
		}
		return result
	}
}

// judge decodes a message and checks it.
func judge[T any](ctx context.Context, g *Gossip, from peer.ID, data []byte, message *T, check check[T], attempt *telemetry.Attempt) (
	pubsub.ValidationResult, error,
) {
	nowMs := clock.UnixMilli(g.clock)
	encoded, err := gossip.Decompress(data)
	if err == nil {
		err = g.config.SSZ().UnmarshalSSZ(message, encoded)
	}
	attempt.Decoded(message, err)
	if err != nil {
		return pubsub.ValidationReject, err
	}
	result, err := receive(ctx, g, from, message, nowMs, check)
	attempt.Judged(result == pubsub.ValidationReject, err)
	return result, err
}

// receive checks a message, and has the chain take it if it is good. The message is from no peer if this
// node's validators made it.
func receive[T any](ctx context.Context, g *Gossip, from peer.ID, message *T, nowMs uint64, check check[T]) (pubsub.ValidationResult, error) {
	var pending *validate.Pending
	var refusal error
	if err := g.chain.Do(ctx, func(c *validate.Checker) {
		again := func() (*validate.Pending, error) { return check(c, message, nowMs) }
		pending, refusal = again()
		var missing *validate.Missing
		if errors.As(refusal, &missing) && from != "" {
			g.chain.Missing(from, message, missing, again)
		}
	}); err != nil {
		return pubsub.ValidationIgnore, err
	}
	if validate.Rejected(refusal) {
		return pubsub.ValidationReject, refusal
	}
	if refusal != nil {
		return pubsub.ValidationIgnore, refusal
	}

	select {
	case g.verifying <- struct{}{}:
	case <-ctx.Done():
		return pubsub.ValidationIgnore, ctx.Err()
	}
	err := pending.Verify()
	<-g.verifying
	if err != nil {
		return pubsub.ValidationReject, err
	}

	if err := g.chain.Do(ctx, func(*validate.Checker) {
		if refusal = pending.Accept(); refusal == nil {
			g.chain.Receive(from, message)
		}
	}); err != nil {
		return pubsub.ValidationIgnore, err
	}
	if refusal != nil {
		return pubsub.ValidationIgnore, refusal
	}
	return pubsub.ValidationAccept, nil
}

// Submit takes a message of this node's validators, given as a pointer to its container. It is checked
// like one from a peer, taken by the chain, and gossiped.
func (g *Gossip) Submit(ctx context.Context, message any) error {
	publication := g.telemetry.Publishing(message)
	nowMs := clock.UnixMilli(g.clock)
	var result pubsub.ValidationResult
	var err error
	switch m := message.(type) {
	case *izar.SignedBeaconBlock:
		result, err = receive(ctx, g, "", m, nowMs, checkBlock)
	case *izar.SignedExecutionPayloadEnvelope:
		result, err = receive(ctx, g, "", m, nowMs, checkEnvelope)
	case *izar.DataColumnSidecar:
		subnet := uint64(m.Index) % g.config.DataColumnSidecarSubnetCount
		result, err = receive(ctx, g, "", m, nowMs, onSubnet((*validate.Checker).DataColumnSidecar, subnet))
	case *izar.SingleAttestation:
		result, err = receive(ctx, g, "", m, nowMs, checkAttestation(0))
	case *izar.PayloadAttestationMessage:
		result, err = receive(ctx, g, "", m, nowMs, checkPayloadAttestation)
	case *izar.SignedProposerPreferences:
		result, err = receive(ctx, g, "", m, nowMs, checkPreferences)
	case *izar.ProposerSlashing:
		result, err = receive(ctx, g, "", m, nowMs, checkProposerSlashing)
	case *izar.AttesterSlashing:
		result, err = receive(ctx, g, "", m, nowMs, checkAttesterSlashing)
	default:
		return fmt.Errorf("%T is not for validators to send", message)
	}
	if result != pubsub.ValidationAccept {
		publication.Refused(result == pubsub.ValidationReject, err)
		return err
	}
	return g.publish(ctx, message, publication)
}

// Publish gossips a message that this node made, given as a pointer to its container. It is not checked
// or received here. It goes out under the fork digest of its slot, which for the preferences of a later
// epoch may not be today's, and a slashing under that of the epoch last given to Update.
func (g *Gossip) Publish(ctx context.Context, message any) error {
	return g.publish(ctx, message, nil)
}

func (g *Gossip) publish(ctx context.Context, message any, publication *telemetry.Publication) error {
	epoch := types.Epoch(g.epoch.Load())
	var name string
	var slot types.Slot
	switch m := message.(type) {
	case *izar.SignedBeaconBlock:
		name, slot = blockTopic, m.Message.Slot
	case *izar.SignedExecutionPayloadEnvelope:
		name, slot = envelopeTopic, types.Slot(m.Message.Payload.SlotNumber)
	case *izar.DataColumnSidecar:
		name, slot = columnTopic(uint64(m.Index)%g.config.DataColumnSidecarSubnetCount), m.Slot
	case *izar.SingleAttestation:
		name, slot = attestationTopic(0), m.Data.Slot
	case *izar.PayloadAttestationMessage:
		name, slot = payloadAttestationTopic, m.Data.Slot
	case *izar.SignedExecutionPayloadBid:
		name, slot = bidTopic, m.Message.Slot
	case *izar.SignedProposerPreferences:
		name, slot = preferencesTopic, m.Message.ProposalSlot
	case *izar.ProposerSlashing:
		name, slot = proposerSlashingTopic, types.Slot(uint64(epoch)*g.config.SlotsPerEpoch)
	case *izar.AttesterSlashing:
		name, slot = attesterSlashingTopic, types.Slot(uint64(epoch)*g.config.SlotsPerEpoch)
	default:
		return fmt.Errorf("no topic for %T", message)
	}
	encoded, err := g.config.SSZ().MarshalSSZ(message)
	if err != nil {
		return err
	}
	epoch = types.Epoch(uint64(slot) / g.config.SlotsPerEpoch)
	topic, data := g.topicName(name, epoch), gossip.Compress(encoded)
	publication.Sending(topic, data)
	err = g.host.Publish(ctx, topic, data)
	publication.Sent(err)
	return err
}
