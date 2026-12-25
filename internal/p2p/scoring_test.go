package p2p

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/core/p2p/gossip"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// Whatever a peer earned and whatever the topic, one invalid message makes its score negative, five leave
// it in gossip and twelve have it ignored.
func TestInvalidMessagesOutweighAnything(t *testing.T) {
	data, err := os.ReadFile("../../testing/spectest/configs/mainnet.yaml")
	if err != nil {
		t.Fatal(err)
	}
	mainnet, err := types.ParseConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]*types.Config{"mainnet": mainnet, "minimal": testConfig(t)} {
		earned := Scoring(c).Params.TopicScoreCap
		for _, topic := range []string{
			blockTopic, envelopeTopic, attestationTopic(0), payloadAttestationTopic, bidTopic, preferencesTopic,
			proposerSlashingTopic, attesterSlashingTopic, columnTopic(3),
		} {
			score := topicScore(c, topic)
			after := func(invalid float64) float64 {
				return earned + invalid*invalid*score.InvalidMessageDeliveriesWeight*score.TopicWeight
			}
			if after(1) >= 0 {
				t.Errorf("%s: %s: an invalid message leaves a good peer at %f", name, topic, after(1))
			}
			if after(5) < gossipThreshold || after(12) > graylistThreshold {
				t.Errorf("%s: %s: score %f after 5 invalid messages and %f after 12", name, topic, after(5), after(12))
			}
			if score.TimeInMeshQuantum <= 0 {
				t.Errorf("%s: %s: no time quantum, by which gossipsub divides", name, topic)
			}
			if topicTraffics(c)[topic].weight == 0 {
				continue
			}
			got := score.TimeInMeshCap*score.TimeInMeshWeight + score.FirstMessageDeliveriesCap*score.FirstMessageDeliveriesWeight
			if want := float64(maxTimeInMeshScore + maxFirstDeliveryScore); got < want-1e-6 || got > want+1e-6 {
				t.Errorf("%s: %s: a peer can earn %f, want %f", name, topic, got, want)
			}
		}
	}
}

// A peer that keeps sending invalid messages is not listened to any more.
func TestInvalidMessagesSilencePeer(t *testing.T) {
	config := testConfig(t)
	hosts := newHosts(t, config)
	chain := &testChain{asked: make(chan struct{}, 1000)}
	sender := NewGossip(config, hosts[0], genesisRoot, &testChain{}, clock.Real{})
	receiver := NewGossip(config, hosts[1], genesisRoot, chain, clock.Real{})
	if err := errors.Join(sender.Update(0, nil), receiver.Update(0, nil)); err != nil {
		t.Fatal(err)
	}
	if err := hosts[0].ConnectPeer(t.Context(), peer.AddrInfo{ID: hosts[1].PeerID(), Addrs: hosts[1].Addrs()}); err != nil {
		t.Fatal(err)
	}
	next := types.ValidatorIndex(0)
	// heard reports whether one of some valid messages gets to the receiver.
	heard := func(tries int) bool {
		for range tries {
			next++
			if err := sender.Publish(t.Context(), &izar.SingleAttestation{AttesterIndex: next}); err != nil {
				t.Fatal(err)
			}
			select {
			case <-chain.asked:
				return true
			case <-time.After(20 * time.Millisecond):
			}
		}
		return false
	}
	if !heard(500) {
		t.Fatal("no message arrived")
	}
	topic := sender.topicName(attestationTopic(0), 0)
	for i := range 40 {
		if err := hosts[0].Publish(t.Context(), topic, gossip.Compress([]byte{byte(i)})); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(200 * time.Millisecond)
	for len(chain.asked) > 0 {
		<-chain.asked
	}
	if heard(10) {
		t.Error("the receiver still listens")
	}
}
