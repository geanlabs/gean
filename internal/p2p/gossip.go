package p2p

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"

	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/core/p2p/discovery"
	"github.com/geanlabs/gean/internal/core/p2p/gossip"
	"github.com/geanlabs/gean/internal/core/p2p/host"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/telemetry"
	transition "github.com/geanlabs/gean/internal/transition/heze"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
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
	// aggregated has the attestation subnets whose votes validators of this node aggregate, by epoch. The node is in those
	// for the whole epoch.
	aggregatedMu sync.Mutex
	aggregated   map[types.Epoch]map[uint64]bool
	// outdated is set if aggregated changed since the last Update.
	outdated atomic.Bool
	// verifying has a place for each message whose signatures are being verified: each takes a thread.
	verifying chan struct{}
}

// NewGossip returns the gossip of the chain whose genesis validators root is genesisRoot. It joins no
// topic before Update. The recorder may be nil.
func NewGossip(c *types.Config, h *host.Host, genesisRoot types.Root, chain Chain, clk clock.Clock, recorder *telemetry.Recorder) *Gossip {
	return &Gossip{
		config: c, host: h, genesisRoot: genesisRoot, chain: chain, clock: clk, telemetry: recorder,
		joined: map[string]bool{}, aggregated: map[types.Epoch]map[uint64]bool{}, verifying: make(chan struct{}, runtime.GOMAXPROCS(0)),
	}
}

// Update joins and leaves topics so that the node is in those of epoch, with the columns of
// columnSubnets. It joins the topics of another fork digest, or another attestation subnet, an epoch before that starts,
// and leaves those of the last one two epochs after it ended.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/altair/p2p-interface.md#transitioning-the-gossip
func (g *Gossip) Update(epoch types.Epoch, columnSubnets []uint64) error {
	g.epoch.Store(uint64(epoch))
	g.outdated.Store(false)
	g.aggregatedMu.Lock()
	maps.DeleteFunc(g.aggregated, func(old types.Epoch, _ map[uint64]bool) bool { return old < epoch })
	g.aggregatedMu.Unlock()
	g.telemetry.EpochStarted()
	type joining struct {
		topic
		score *pubsub.TopicScoreParams
	}
	wanted := map[string]*joining{}
	for e := epoch - min(epoch, 2); e <= epoch+1; e++ {
		topics, err := g.topics(e, columnSubnets)
		if err != nil {
			return err
		}
		for name, topic := range topics {
			wanted[g.topicName(name, e)] = &joining{topic, topicScore(g.config, g.config.ForkAt(e), name)}
		}
	}
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(wanted)) {
		if g.joined[name] {
			continue
		}
		if err := g.host.JoinTopic(name, g.validator(wanted[name].topic), wanted[name].score); err != nil {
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

// Aggregate has the node join the subnet of a committee at the next Update, as a validator aggregates its votes. It takes
// how many committees the slot has. A slot of an epoch long after the next is refused.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/validator.md#lookahead
func (g *Gossip) Aggregate(slot types.Slot, committees uint64, index types.CommitteeIndex) error {
	epoch, current := types.Epoch(uint64(slot)/g.config.SlotsPerEpoch), types.Epoch(g.epoch.Load())
	if committees > g.config.MaxCommitteesPerSlot || uint64(index) >= committees {
		return fmt.Errorf("no committee %d of %d", index, committees)
	}
	// The last Update may be of the epoch before, as validators ask for theirs right when one starts.
	if epoch > current+2 {
		return fmt.Errorf("slot %d is of epoch %d, but it is epoch %d", slot, epoch, current)
	}
	// Nobody aggregates in Izar.
	if epoch < current || g.config.ForkAt(epoch) == types.Izar {
		return nil
	}
	subnet := validate.SubnetOf(g.config, committees, slot, index, validate.AttestationSubnetCount)
	g.aggregatedMu.Lock()
	defer g.aggregatedMu.Unlock()
	if g.aggregated[epoch] == nil {
		g.aggregated[epoch] = map[uint64]bool{}
	}
	if !g.aggregated[epoch][subnet] {
		g.aggregated[epoch][subnet] = true
		g.outdated.Store(true)
	}
	return nil
}

// Outdated reports whether an Update would join more topics, as Aggregate was called since the last one.
func (g *Gossip) Outdated() bool { return g.outdated.Load() }

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/p2p-interface.md#topics-and-messages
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

	// These end with Izar.
	aggregateTopic        = "beacon_aggregate_and_proof"
	exitTopic             = "voluntary_exit"
	credentialChangeTopic = "bls_to_execution_change"
	contributionTopic     = "sync_committee_contribution_and_proof"
)

func attestationTopic(subnet uint64) string { return fmt.Sprintf("beacon_attestation_%d", subnet) }
func columnTopic(subnet uint64) string      { return fmt.Sprintf("data_column_sidecar_%d", subnet) }
func syncCommitteeTopic(part uint64) string { return fmt.Sprintf("sync_committee_%d", part) }

// topic is what a node expects on a topic: messages in the container that message makes, for a subnet if the topic has
// those.
type topic struct {
	message func() any
	subnet  uint64
}

func of[T any]() func() any { return func() any { return new(T) } }

// topics returns the topics to be in at an epoch, by short name. There are none in a fork that gean does not know.
func (g *Gossip) topics(epoch types.Epoch, columnSubnets []uint64) (map[string]topic, error) {
	fork := g.config.ForkAt(epoch)
	if fork < types.Fulu {
		return nil, nil
	}
	topics := map[string]topic{
		blockTopic: {message: func() any {
			block, _ := versioned.NewBlock(fork)
			return block.Value()
		}},
	}
	attestation, column := of[izar.SingleAttestation](), of[izar.DataColumnSidecar]()
	if fork == types.Fulu {
		column = of[fulu.DataColumnSidecar]()
	} else {
		topics[envelopeTopic] = topic{message: func() any {
			envelope, _ := versioned.NewEnvelope(fork)
			return envelope.Value()
		}}
	}
	if fork == types.Izar {
		topics[payloadAttestationTopic] = topic{message: of[izar.PayloadAttestationMessage]()}
		topics[bidTopic] = topic{message: of[izar.SignedExecutionPayloadBid]()}
		topics[preferencesTopic] = topic{message: of[izar.SignedProposerPreferences]()}
		topics[proposerSlashingTopic] = topic{message: of[izar.ProposerSlashing]()}
		topics[attesterSlashingTopic] = topic{message: of[izar.AttesterSlashing]()}
	} else {
		attestation = of[heze.SingleAttestation]()
		if fork == types.Fulu {
			topics[attesterSlashingTopic] = topic{message: of[fulu.AttesterSlashing]()}
			topics[aggregateTopic] = topic{message: of[fulu.SignedAggregateAndProof]()}
		} else {
			topics[payloadAttestationTopic] = topic{message: of[heze.PayloadAttestationMessage]()}
			topics[bidTopic] = topic{message: of[heze.SignedExecutionPayloadBid]()}
			topics[preferencesTopic] = topic{message: of[heze.SignedProposerPreferences]()}
			topics[attesterSlashingTopic] = topic{message: of[heze.AttesterSlashing]()}
			topics[aggregateTopic] = topic{message: of[heze.SignedAggregateAndProof]()}
		}
		topics[proposerSlashingTopic] = topic{message: of[heze.ProposerSlashing]()}
		topics[exitTopic] = topic{message: of[heze.SignedVoluntaryExit]()}
		topics[credentialChangeTopic] = topic{message: of[heze.SignedBLSToExecutionChange]()}
		topics[contributionTopic] = topic{message: of[heze.SignedContributionAndProof]()}
		for subnet := range uint64(transition.SyncCommitteeSubnetCount) {
			topics[syncCommitteeTopic(subnet)] = topic{of[heze.SyncCommitteeMessage](), subnet}
		}
	}
	nodeID, err := discovery.NodeID(g.host.PeerID())
	if err != nil {
		return nil, err
	}
	g.aggregatedMu.Lock()
	subnets := slices.Collect(maps.Keys(g.aggregated[epoch]))
	g.aggregatedMu.Unlock()
	for _, subnet := range append(subnets, AttestationSubnets(g.config, nodeID, epoch)...) {
		topics[attestationTopic(subnet)] = topic{attestation, subnet}
	}
	for _, subnet := range columnSubnets {
		topics[columnTopic(subnet)] = topic{column, subnet}
	}
	return topics, nil
}

// check makes the cheap checks of a message at a Unix time in milliseconds.
type check = func(c *validate.Checker, message any, nowMs uint64) (*validate.Pending, error)

// checkOn returns the check of messages that come on a subnet, which only matters to those that have subnets.
func checkOn(subnet uint64) check {
	return func(c *validate.Checker, message any, nowMs uint64) (*validate.Pending, error) {
		switch m := message.(type) {
		case *fulu.SignedBeaconBlock, *gloas.SignedBeaconBlock, *heze.SignedBeaconBlock, *izar.SignedBeaconBlock:
			return c.BeaconBlock(versioned.BlockOf(m), nowMs)
		case *gloas.SignedExecutionPayloadEnvelope, *heze.SignedExecutionPayloadEnvelope, *izar.SignedExecutionPayloadEnvelope:
			return c.ExecutionPayloadEnvelope(versioned.EnvelopeOf(m))
		case *fulu.DataColumnSidecar:
			return c.FuluDataColumnSidecar(m, subnet, nowMs)
		case *izar.DataColumnSidecar:
			return c.DataColumnSidecar(m, subnet, nowMs)
		case *heze.SingleAttestation:
			return c.Attestation(&versioned.SingleAttestation{BLS: m}, subnet, nowMs)
		case *izar.SingleAttestation:
			return c.Attestation(&versioned.SingleAttestation{Izar: m}, subnet, nowMs)
		case *heze.PayloadAttestationMessage:
			return c.PayloadAttestationMessage(&versioned.PayloadAttestationMessage{BLS: m}, nowMs)
		case *izar.PayloadAttestationMessage:
			return c.PayloadAttestationMessage(&versioned.PayloadAttestationMessage{Izar: m}, nowMs)
		case *heze.SignedExecutionPayloadBid:
			return c.ExecutionPayloadBid(&versioned.Bid{BLS: m}, nowMs)
		case *izar.SignedExecutionPayloadBid:
			return c.ExecutionPayloadBid(&versioned.Bid{Izar: m}, nowMs)
		case *heze.SignedProposerPreferences:
			return c.ProposerPreferences(&versioned.Preferences{BLS: m}, nowMs)
		case *izar.SignedProposerPreferences:
			return c.ProposerPreferences(&versioned.Preferences{Izar: m}, nowMs)
		case *heze.ProposerSlashing:
			return c.ProposerSlashing(&versioned.ProposerSlashing{BLS: m})
		case *izar.ProposerSlashing:
			return c.ProposerSlashing(&versioned.ProposerSlashing{Izar: m})
		case *fulu.AttesterSlashing:
			return c.AttesterSlashing(&versioned.AttesterSlashing{BLS: m.Heze()}, nowMs)
		case *heze.AttesterSlashing:
			return c.AttesterSlashing(&versioned.AttesterSlashing{BLS: m}, nowMs)
		case *izar.AttesterSlashing:
			return c.AttesterSlashing(&versioned.AttesterSlashing{Izar: m}, nowMs)
		case *fulu.SignedAggregateAndProof:
			return c.FuluAggregateAndProof(m, nowMs)
		case *heze.SignedAggregateAndProof:
			return c.AggregateAndProof(m, nowMs)
		case *heze.SignedVoluntaryExit:
			return c.VoluntaryExit(m, nowMs)
		case *heze.SignedBLSToExecutionChange:
			return c.BLSToExecutionChange(m)
		case *heze.SyncCommitteeMessage:
			return c.SyncCommitteeMessage(m, subnet, nowMs)
		case *heze.SignedContributionAndProof:
			return c.ContributionAndProof(m, nowMs)
		}
		return nil, fmt.Errorf("no check for %T", message)
	}
}

func (g *Gossip) validator(t topic) pubsub.ValidatorEx {
	check := checkOn(t.subnet)
	return func(ctx context.Context, from peer.ID, raw *pubsub.Message) pubsub.ValidationResult {
		message := t.message()
		result, err := g.judge(ctx, from, raw.Data, message, check, g.telemetry.Received(message, raw.GetTopic(), raw.ID))
		if result == pubsub.ValidationReject {
			logger.Warn(logger.Gossip, "rejected a message on %s from %s: %v", raw.GetTopic(), from, err)
		}
		return result
	}
}

// judge decodes a message and checks it.
func (g *Gossip) judge(ctx context.Context, from peer.ID, data []byte, message any, check check, attempt *telemetry.Attempt) (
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
	result, err := g.receive(ctx, from, message, nowMs, check)
	attempt.Judged(result == pubsub.ValidationReject, err)
	return result, err
}

// receive checks a message, and has the chain take it if it is good. The message is from no peer if this
// node's validators made it.
func (g *Gossip) receive(ctx context.Context, from peer.ID, message any, nowMs uint64, check check) (pubsub.ValidationResult, error) {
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
	subnets, err := g.subnetsOf(ctx, message, nowMs)
	if err != nil {
		publication.Refused(validate.Rejected(err), err)
		return err
	}
	for _, subnet := range subnets {
		result, err := g.receive(ctx, "", message, nowMs, checkOn(subnet))
		if result != pubsub.ValidationAccept {
			publication.Refused(result == pubsub.ValidationReject, err)
			return err
		}
		if err := g.publish(ctx, message, subnet, publication); err != nil {
			return err
		}
	}
	return nil
}

// subnetsOf returns the subnets that a message is for. A message without subnets has one, whose number means nothing.
func (g *Gossip) subnetsOf(ctx context.Context, message any, nowMs uint64) (subnets []uint64, err error) {
	switch m := message.(type) {
	case *fulu.DataColumnSidecar:
		return []uint64{uint64(m.Index) % g.config.DataColumnSidecarSubnetCount}, nil
	case *izar.DataColumnSidecar:
		return []uint64{uint64(m.Index) % g.config.DataColumnSidecarSubnetCount}, nil
	case *heze.SingleAttestation, *heze.SyncCommitteeMessage:
		if doErr := g.chain.Do(ctx, func(c *validate.Checker) { subnets, err = c.Subnets(message, nowMs) }); doErr != nil {
			return nil, doErr
		}
		return subnets, err
	}
	return []uint64{0}, nil
}

// Publish gossips a message that this node made, given as a pointer to its container. It is not checked
// or received here. It goes out under the fork digest of its slot, which for the preferences of a later
// epoch may not be today's, and one without a slot under that of the epoch last given to Update.
func (g *Gossip) Publish(ctx context.Context, message any) error {
	subnets, err := g.subnetsOf(ctx, message, clock.UnixMilli(g.clock))
	if err != nil {
		return err
	}
	for _, subnet := range subnets {
		if err := g.publish(ctx, message, subnet, nil); err != nil {
			return err
		}
	}
	return nil
}

// address returns the short name of a message's topic and the slot that it is of.
func (g *Gossip) address(message any, subnet uint64) (name string, slot types.Slot, err error) {
	today := types.Slot(g.epoch.Load() * g.config.SlotsPerEpoch)
	switch m := message.(type) {
	case *fulu.SignedBeaconBlock, *gloas.SignedBeaconBlock, *heze.SignedBeaconBlock, *izar.SignedBeaconBlock:
		return blockTopic, versioned.BlockOf(m).Slot(), nil
	case *gloas.SignedExecutionPayloadEnvelope, *heze.SignedExecutionPayloadEnvelope, *izar.SignedExecutionPayloadEnvelope:
		return envelopeTopic, versioned.EnvelopeOf(m).Slot(), nil
	case *fulu.DataColumnSidecar:
		return columnTopic(subnet), m.SignedBlockHeader.Message.Slot, nil
	case *izar.DataColumnSidecar:
		return columnTopic(subnet), m.Slot, nil
	case *heze.SingleAttestation:
		return attestationTopic(subnet), m.Data.Slot, nil
	case *izar.SingleAttestation:
		return attestationTopic(subnet), m.Data.Slot, nil
	case *heze.PayloadAttestationMessage:
		return payloadAttestationTopic, m.Data.Slot, nil
	case *izar.PayloadAttestationMessage:
		return payloadAttestationTopic, m.Data.Slot, nil
	case *heze.SignedExecutionPayloadBid:
		return bidTopic, m.Message.Slot, nil
	case *izar.SignedExecutionPayloadBid:
		return bidTopic, m.Message.Slot, nil
	case *heze.SignedProposerPreferences:
		return preferencesTopic, m.Message.ProposalSlot, nil
	case *izar.SignedProposerPreferences:
		return preferencesTopic, m.Message.ProposalSlot, nil
	case *heze.ProposerSlashing, *izar.ProposerSlashing:
		return proposerSlashingTopic, today, nil
	case *fulu.AttesterSlashing, *heze.AttesterSlashing, *izar.AttesterSlashing:
		return attesterSlashingTopic, today, nil
	case *fulu.SignedAggregateAndProof:
		return aggregateTopic, m.Message.Aggregate.Data.Slot, nil
	case *heze.SignedAggregateAndProof:
		return aggregateTopic, m.Message.Aggregate.Data.Slot, nil
	case *heze.SignedVoluntaryExit:
		return exitTopic, today, nil
	case *heze.SignedBLSToExecutionChange:
		return credentialChangeTopic, today, nil
	case *heze.SyncCommitteeMessage:
		return syncCommitteeTopic(subnet), m.Slot, nil
	case *heze.SignedContributionAndProof:
		return contributionTopic, m.Message.Contribution.Slot, nil
	}
	return "", 0, fmt.Errorf("no topic for %T", message)
}

func (g *Gossip) publish(ctx context.Context, message any, subnet uint64, publication *telemetry.Publication) error {
	name, slot, err := g.address(message, subnet)
	if err != nil {
		return err
	}
	encoded, err := g.config.SSZ().MarshalSSZ(message)
	if err != nil {
		return err
	}
	topic, data := g.topicName(name, types.Epoch(uint64(slot)/g.config.SlotsPerEpoch)), gossip.Compress(encoded)
	publication.Sending(topic, data)
	err = g.host.Publish(ctx, topic, data)
	publication.Sent(err)
	return err
}
