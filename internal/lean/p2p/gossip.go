package p2p

import (
	"context"
	"fmt"
	"runtime"
	"slices"

	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/core/p2p/gossip"
	"github.com/geanlabs/gean/internal/core/p2p/host"
	"github.com/geanlabs/gean/internal/lean/chain"
	"github.com/geanlabs/gean/internal/lean/types"
)

// forkDigest is where the beacon chain's topics have a fork digest. All lean networks have this one.
const forkDigest = "12345678"

// Topic returns the full name of a topic.
func Topic(name string) string {
	return fmt.Sprintf("/leanconsensus/%s/%s/ssz_snappy", forkDigest, name)
}

var (
	blockTopic = Topic("block")
	proofTopic = Topic("aggregation")
)

func voteTopic(subnet uint64) string { return Topic(fmt.Sprintf("attestation_%d", subnet)) }

// Subnet returns the subnet that a validator's votes go to, of committees many.
func Subnet(i types.ValidatorIndex, committees uint64) uint64 { return uint64(i) % committees }

// Subnets returns the subnets to be in, in ascending order: those of the node's validators, and if it makes
// proofs, those of extra. A node that makes proofs is in one at least.
func Subnets(validators []types.ValidatorIndex, committees uint64, aggregator bool, extra []uint64) []uint64 {
	var subnets []uint64
	for _, i := range validators {
		subnets = append(subnets, Subnet(i, committees))
	}
	if aggregator {
		subnets = append(subnets, extra...)
		if len(subnets) == 0 {
			subnets = []uint64{0}
		}
	}
	slices.Sort(subnets)
	return slices.Compact(subnets)
}

// Receiver takes what comes in by gossip. It is relayed to other peers if there is no error, so the
// receiver has to check it. Its methods are called from many goroutines.
type Receiver interface {
	Block(from peer.ID, b *types.SignedBlock) error
	Vote(from peer.ID, v *types.SignedAttestation) error
	Proof(from peer.ID, p *types.SignedAggregatedAttestation) error
}

// Gossip sends and receives blocks, votes and proofs of votes.
type Gossip struct {
	host       *host.Host
	receiver   Receiver
	committees uint64
	// checking has a place for each message that is being checked: each takes a thread.
	checking chan struct{}
}

// NewGossip returns gossip that has votes on subnets out of committees many. It can send at once, and
// receives once Join is called.
func NewGossip(h *host.Host, r Receiver, committees uint64) *Gossip {
	return &Gossip{host: h, receiver: r, committees: committees, checking: make(chan struct{}, runtime.GOMAXPROCS(0))}
}

// Join joins the topics, with the votes of the given subnets.
func (g *Gossip) Join(subnets []uint64) error {
	topics := map[string]func(peer.ID, []byte) error{blockTopic: g.block, proofTopic: g.proof}
	for _, subnet := range subnets {
		if subnet >= g.committees {
			return fmt.Errorf("no attestation subnet %d of %d", subnet, g.committees)
		}
		topics[voteTopic(subnet)] = func(from peer.ID, encoded []byte) error { return g.vote(from, subnet, encoded) }
	}
	for name, receive := range topics {
		if err := g.host.JoinTopic(name, g.validator(receive), nil); err != nil {
			return err
		}
	}
	return nil
}

// malformed is an error of a message that no node takes.
type malformed struct{ error }

func (g *Gossip) validator(receive func(peer.ID, []byte) error) pubsub.ValidatorEx {
	return func(ctx context.Context, from peer.ID, raw *pubsub.Message) pubsub.ValidationResult {
		select {
		case g.checking <- struct{}{}:
			defer func() { <-g.checking }()
		case <-ctx.Done():
			return pubsub.ValidationIgnore
		}
		encoded, err := gossip.Decompress(raw.Data)
		if err != nil {
			err = malformed{err}
		} else {
			err = receive(from, encoded)
		}
		if err == nil {
			return pubsub.ValidationAccept
		}
		if _, bad := err.(malformed); !bad && !chain.Invalid(err) {
			return pubsub.ValidationIgnore
		}
		logger.Warn(logger.Gossip, "rejected a message on %s from %s: %v", raw.GetTopic(), from, err)
		return pubsub.ValidationReject
	}
}

func (g *Gossip) block(from peer.ID, encoded []byte) error {
	b := new(types.SignedBlock)
	if err := b.UnmarshalSSZ(encoded); err != nil {
		return malformed{err}
	}
	return g.receiver.Block(from, b)
}

func (g *Gossip) vote(from peer.ID, subnet uint64, encoded []byte) error {
	v := new(types.SignedAttestation)
	if err := v.UnmarshalSSZ(encoded); err != nil {
		return malformed{err}
	}
	if want := Subnet(v.ValidatorIndex, g.committees); want != subnet {
		return malformed{fmt.Errorf("validator %d votes on subnet %d, not %d", v.ValidatorIndex, want, subnet)}
	}
	return g.receiver.Vote(from, v)
}

func (g *Gossip) proof(from peer.ID, encoded []byte) error {
	p := new(types.SignedAggregatedAttestation)
	if err := p.UnmarshalSSZ(encoded); err != nil {
		return malformed{err}
	}
	return g.receiver.Proof(from, p)
}

// PublishBlock gossips a block. The receiver is not given what this node publishes.
func (g *Gossip) PublishBlock(ctx context.Context, b *types.SignedBlock) error {
	return g.publish(ctx, blockTopic, b)
}

// PublishVote gossips a vote, which may be for a subnet that the node is not in.
func (g *Gossip) PublishVote(ctx context.Context, v *types.SignedAttestation) error {
	return g.publish(ctx, voteTopic(Subnet(v.ValidatorIndex, g.committees)), v)
}

// PublishProof gossips a proof of votes.
func (g *Gossip) PublishProof(ctx context.Context, p *types.SignedAggregatedAttestation) error {
	return g.publish(ctx, proofTopic, p)
}

func (g *Gossip) publish(ctx context.Context, topic string, m marshaler) error {
	encoded, err := m.MarshalSSZ()
	if err != nil {
		return err
	}
	return g.host.Publish(ctx, topic, gossip.Compress(encoded))
}
