package p2p

import (
	"net"
	"time"

	pubsub "github.com/libp2p/go-libp2p-pubsub"

	"github.com/geanlabs/gean/internal/core/p2p/gossip"
	"github.com/geanlabs/gean/internal/types"
)

// How peers are scored by their gossip. The spec leaves this open, so these are the values that most
// mainnet clients share, with weights for Izar's topics.
//
// One of gossipsub's terms is off: the penalty for a peer of the mesh that delivers less than its
// share. Only messages that this node accepts count as delivered, and a node that is behind the chain
// accepts almost none, so it would drop its honest peers just when it needs them.
const (
	gossipThreshold   = -4000
	publishThreshold  = -8000
	graylistThreshold = -16000

	// The most that a topic adds to a score, before its weight, for time in its mesh and for being the
	// first to deliver.
	maxTimeInMeshScore    = 10
	maxFirstDeliveryScore = 40

	decayToZero = 0.01
)

// topicTraffic is what is normal on a topic. One without a weight adds nothing to a score, and only
// takes from it for invalid messages.
type topicTraffic struct {
	weight float64
	// perSlot is how many messages a slot has.
	perSlot float64
	// memory is how many epochs a first delivery counts for.
	memory int
}

// topicTraffics returns the traffic of the topics that have a weight. The others are left out because
// how much they carry is up to builders, proposers and the number of blobs, and before Izar to the number of validators.
func topicTraffics(c *types.Config, fork types.Fork) map[string]topicTraffic {
	traffics := map[string]topicTraffic{
		blockTopic:              {0.5, 1, 20},
		envelopeTopic:           {0.5, 1, 20},
		attestationTopic(0):     {1, float64(c.CoreSize+c.OrbitSize) / float64(c.SlotsPerEpoch*c.AttestationSubnetCountIzar), 4},
		payloadAttestationTopic: {0.5, float64(c.PTCSizeIzar), 4},
		proposerSlashingTopic:   {0.05, 1 / float64(5*c.SlotsPerEpoch), 100},
		attesterSlashingTopic:   {0.05, 1 / float64(5*c.SlotsPerEpoch), 100},
	}
	if fork != types.Izar {
		delete(traffics, attestationTopic(0))
		traffics[payloadAttestationTopic] = topicTraffic{0.5, float64(c.PTCSize), 4}
	}
	return traffics
}

func slotDuration(c *types.Config) time.Duration {
	return time.Duration(c.SlotDurationMs) * time.Millisecond //nolint:gosec // A slot is seconds long.
}

// decayInterval is how often counters decay: once a slot, but gossipsub allows no less than a second.
func decayInterval(c *types.Config) time.Duration { return max(slotDuration(c), time.Second) }

// decay returns the factor by which a counter shrinks in a decay interval to be gone after epochs.
func decay(c *types.Config, epochs int) float64 {
	window := time.Duration(epochs) * time.Duration(c.SlotsPerEpoch) * slotDuration(c) //nolint:gosec // An epoch has few slots.
	return pubsub.ScoreParameterDecayWithBase(window, decayInterval(c), decayToZero)
}

// settled returns where a counter settles that gains rate and then decays in every interval.
func settled(decay, rate float64) float64 { return rate / (1 - decay) }

// maxScore is the most that all topics together add to a score.
func maxScore(c *types.Config) float64 {
	weights := 0.0
	for _, traffic := range topicTraffics(c, types.Izar) {
		weights += traffic.weight
	}
	return weights * (maxTimeInMeshScore + maxFirstDeliveryScore)
}

// topicScore returns how peers are scored on the topic of a short name in a fork. One invalid message costs as much
// as a peer can gain on all topics, and the cost grows with the square of their number.
func topicScore(c *types.Config, fork types.Fork, name string) *pubsub.TopicScoreParams {
	traffic := topicTraffics(c, fork)[name]
	params := &pubsub.TopicScoreParams{
		SkipAtomicValidation:           true,
		TopicWeight:                    1,
		TimeInMeshQuantum:              slotDuration(c),
		InvalidMessageDeliveriesWeight: -maxScore(c),
		InvalidMessageDeliveriesDecay:  decay(c, 50),
	}
	if traffic.weight == 0 {
		return params
	}
	params.TopicWeight = traffic.weight
	params.InvalidMessageDeliveriesWeight /= traffic.weight
	params.TimeInMeshCap = float64(time.Hour / slotDuration(c))
	params.TimeInMeshWeight = maxTimeInMeshScore / params.TimeInMeshCap
	params.FirstMessageDeliveriesDecay = decay(c, traffic.memory)
	// Twice a mesh peer's share of the messages.
	params.FirstMessageDeliveriesCap = settled(params.FirstMessageDeliveriesDecay, 2*traffic.perSlot/gossip.MeshN)
	params.FirstMessageDeliveriesWeight = maxFirstDeliveryScore / params.FirstMessageDeliveriesCap
	return params
}

// Scoring returns how a host of the chain scores its peers.
func Scoring(c *types.Config) *gossip.Scoring {
	const (
		// Broken gossip promises and early regrafts. Ten an epoch take a peer to the gossip threshold.
		behaviourThreshold = 6
		peersPerIP         = 8
	)
	behaviourDecay := decay(c, 10)
	excess := settled(behaviourDecay, 10/float64(c.SlotsPerEpoch)) - behaviourThreshold
	topicCap := maxScore(c) / 2
	loopback := []*net.IPNet{
		{IP: net.IPv4(127, 0, 0, 0).To4(), Mask: net.CIDRMask(8, 32)},
		{IP: net.IPv6loopback, Mask: net.CIDRMask(128, 128)},
	}
	return &gossip.Scoring{
		Params: &pubsub.PeerScoreParams{
			SkipAtomicValidation:        true,
			Topics:                      map[string]*pubsub.TopicScoreParams{}, // Set as each is joined.
			TopicScoreCap:               topicCap,
			IPColocationFactorWeight:    -topicCap,
			IPColocationFactorThreshold: peersPerIP,
			// A devnet on one machine is not one party with many peers.
			IPColocationFactorWhitelist: loopback,
			BehaviourPenaltyWeight:      gossipThreshold / (excess * excess),
			BehaviourPenaltyThreshold:   behaviourThreshold,
			BehaviourPenaltyDecay:       behaviourDecay,
			DecayInterval:               decayInterval(c),
			DecayToZero:                 decayToZero,
			RetainScore:                 time.Duration(100*c.SlotsPerEpoch) * slotDuration(c), //nolint:gosec // An epoch has few slots.
		},
		Thresholds: &pubsub.PeerScoreThresholds{
			GossipThreshold:   gossipThreshold,
			PublishThreshold:  publishThreshold,
			GraylistThreshold: graylistThreshold,
			// Above any score, as gean finds its peers with discv5 and not through other peers.
			AcceptPXThreshold:           maxScore(c),
			OpportunisticGraftThreshold: 5,
		},
	}
}
