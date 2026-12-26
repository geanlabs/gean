package p2p

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/core/p2p/discovery"
	"github.com/geanlabs/gean/internal/core/p2p/gossip"
	"github.com/geanlabs/gean/internal/core/p2p/host"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

var errStopped = errors.New("stopped")

// testChain owns a chain on whatever goroutine calls it.
type testChain struct {
	// asked, when set, gets a value for each call of Do, which then fails.
	asked    chan struct{}
	received []any
	missing  []*validate.Missing
}

func (c *testChain) Do(_ context.Context, f func(*validate.Checker)) error {
	if c.asked != nil {
		c.asked <- struct{}{}
		return errStopped
	}
	f(&validate.Checker{})
	return nil
}

func (c *testChain) Receive(_ peer.ID, message any) { c.received = append(c.received, message) }
func (c *testChain) Missing(_ peer.ID, _ any, missing *validate.Missing, _ func() (*validate.Pending, error)) {
	c.missing = append(c.missing, missing)
}

func TestJudge(t *testing.T) {
	config := testConfig(t)
	encoded, err := config.SSZ().MarshalSSZ(&izar.SingleAttestation{Data: izar.AttestationData{Index: 2}})
	if err != nil {
		t.Fatal(err)
	}
	message := gossip.Compress(encoded)
	fails, passes := func() error { return errStopped }, func() error { return nil }
	answer := func(pending *validate.Pending, err error) check {
		return func(*validate.Checker, any, uint64) (*validate.Pending, error) {
			return pending, err
		}
	}
	missing := &validate.Missing{Block: types.Root{1}}
	tests := []struct {
		name     string
		data     []byte
		check    check
		want     pubsub.ValidationResult
		received int
		missing  int
	}{
		{"not snappy", []byte{0xff}, nil, pubsub.ValidationReject, 0, 0},
		{"not an attestation", gossip.Compress([]byte("junk")), nil, pubsub.ValidationReject, 0, 0},
		{"rejected", message, checkOn(0), pubsub.ValidationReject, 0, 0},
		{"ignored", message, answer(nil, errStopped), pubsub.ValidationIgnore, 0, 0},
		{"block missing", message, answer(nil, missing), pubsub.ValidationIgnore, 0, 1},
		{"bad signature", message, answer(&validate.Pending{Verify: fails, Accept: passes}, nil), pubsub.ValidationReject, 0, 0},
		{"overtaken by another", message, answer(&validate.Pending{Verify: passes, Accept: fails}, nil), pubsub.ValidationIgnore, 0, 0},
		{"accepted", message, answer(&validate.Pending{Verify: passes, Accept: passes}, nil), pubsub.ValidationAccept, 1, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chain := &testChain{}
			g := NewGossip(config, nil, genesisRoot, chain, clock.Real{}, nil)
			got, err := g.judge(t.Context(), "peer", tt.data, new(izar.SingleAttestation), tt.check, nil)
			if got != tt.want || (err == nil) != (tt.want == pubsub.ValidationAccept) {
				t.Errorf("result %d, %v, want %d", got, err, tt.want)
			}
			if len(chain.received) != tt.received || len(chain.missing) != tt.missing {
				t.Errorf("%d received, %d missing, want %d and %d", len(chain.received), len(chain.missing), tt.received, tt.missing)
			}
		})
	}

	g := NewGossip(config, nil, genesisRoot, &testChain{asked: make(chan struct{}, 1)}, clock.Real{}, nil)
	if got, err := g.judge(t.Context(), "peer", message, new(izar.SingleAttestation), nil, nil); got != pubsub.ValidationIgnore || !errors.Is(err, errStopped) {
		t.Errorf("chain stopped: result %d, %v, want it ignored", got, err)
	}
}

// The fork digest changes at epoch 1. Its topics are joined an epoch before, and the old ones left two
// epochs after.
func TestUpdateTopics(t *testing.T) {
	config := testConfig(t)
	_, h := connect(t, newTestNode(t, config))
	g := NewGossip(config, h, genesisRoot, &testChain{}, clock.Real{}, nil)
	names := func(epoch types.Epoch, columns ...uint64) (names []string) {
		topics, err := g.topics(epoch, columns)
		if err != nil {
			t.Fatal(err)
		}
		for name := range topics {
			names = append(names, g.topicName(name, epoch))
		}
		return names
	}
	for _, tt := range []struct {
		epoch   types.Epoch
		columns []uint64
		want    []string
	}{
		{0, []uint64{3, 5}, append(names(0, 3, 5), names(1, 3, 5)...)},
		{2, []uint64{5}, append(names(0, 5), names(1, 5)...)},
		{3, []uint64{5, 7}, names(1, 5, 7)},
		// The old column topic can be joined again.
		{4, []uint64{3}, names(1, 3)},
	} {
		if err := g.Update(tt.epoch, tt.columns); err != nil {
			t.Fatalf("epoch %d: %v", tt.epoch, err)
		}
		if got := slices.Sorted(maps.Keys(g.joined)); !slices.Equal(got, slices.Sorted(slices.Values(tt.want))) {
			t.Errorf("epoch %d: topics\n%s\nwant\n%s", tt.epoch, strings.Join(got, "\n"), strings.Join(tt.want, "\n"))
		}
	}
	if name, want := g.topicName(columnTopic(5), 0), "/data_column_sidecar_5/ssz_snappy"; !strings.HasSuffix(name, want) || !strings.HasPrefix(name, "/eth2/") || len(name) != len("/eth2/01234567")+len(want) {
		t.Errorf("topic %q", name)
	}
}

// Each fork has its own topics, and those of the next are joined an epoch before it starts.
func TestTopicsAcrossForks(t *testing.T) {
	config := configWith(t, map[string]string{"GLOAS": "2", "HEZE": "3", "IZAR": "6"})
	h := newHosts(t, config)[0]
	g := NewGossip(config, h, genesisRoot, &testChain{}, clock.Real{}, nil)
	id, err := discovery.NodeID(h.PeerID())
	if err != nil {
		t.Fatal(err)
	}
	shared := []string{
		"beacon_block", "execution_payload", "payload_attestation_message", "execution_payload_bid", "proposer_preferences",
		"proposer_slashing", "attester_slashing", "data_column_sidecar_5",
	}
	names := func(epoch types.Epoch) (names []string) {
		short := append(slices.Clone(shared), "beacon_attestation_0")
		if epoch < 6 {
			short = append(slices.Clone(shared), "beacon_aggregate_and_proof", "voluntary_exit", "bls_to_execution_change",
				"sync_committee_contribution_and_proof", "sync_committee_0", "sync_committee_1", "sync_committee_2", "sync_committee_3")
			for _, subnet := range AttestationSubnets(config, id, epoch) {
				short = append(short, attestationTopic(subnet))
			}
		}
		if epoch < 2 {
			short = slices.DeleteFunc(short, func(name string) bool {
				return strings.HasPrefix(name, "execution_payload") || strings.HasPrefix(name, "payload_") || name == "proposer_preferences"
			})
		}
		for _, name := range short {
			names = append(names, g.topicName(name, epoch))
		}
		return names
	}
	for _, tt := range []struct {
		epoch types.Epoch
		want  []string
	}{
		{0, slices.Concat(names(0), names(1))},
		{1, slices.Concat(names(0), names(1), names(2))},
		{2, slices.Concat(names(0), names(1), names(2), names(3))},
		{4, slices.Concat(names(2), names(3))},
		{5, slices.Concat(names(3), names(6))},
		{8, slices.Concat(names(6))},
	} {
		if err := g.Update(tt.epoch, []uint64{5}); err != nil {
			t.Fatalf("epoch %d: %v", tt.epoch, err)
		}
		if got, want := slices.Sorted(maps.Keys(g.joined)), slices.Sorted(slices.Values(tt.want)); !slices.Equal(got, want) {
			t.Errorf("epoch %d: topics\n%s\nwant\n%s", tt.epoch, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

// Each topic has the container of its fork, though empty ones may encode to the same bytes.
func TestContainersOfTopics(t *testing.T) {
	config := configWith(t, map[string]string{"GLOAS": "2", "HEZE": "3", "IZAR": "6"})
	g := NewGossip(config, newHosts(t, config)[0], genesisRoot, &testChain{}, clock.Real{}, nil)
	for epoch, want := range map[types.Epoch]map[string]any{
		0: {
			"beacon_block": &fulu.SignedBeaconBlock{}, "data_column_sidecar_5": &fulu.DataColumnSidecar{},
			"attester_slashing": &fulu.AttesterSlashing{}, "beacon_aggregate_and_proof": &fulu.SignedAggregateAndProof{},
		},
		2: {
			"beacon_block": &gloas.SignedBeaconBlock{}, "data_column_sidecar_5": &izar.DataColumnSidecar{},
			"attester_slashing": &heze.AttesterSlashing{}, "beacon_aggregate_and_proof": &heze.SignedAggregateAndProof{},
		},
	} {
		topics, err := g.topics(epoch, []uint64{5})
		if err != nil {
			t.Fatal(err)
		}
		for name, container := range want {
			if got := topics[name].message(); reflect.TypeOf(got) != reflect.TypeOf(container) {
				t.Errorf("epoch %d: %s has %T, want %T", epoch, name, got, container)
			}
		}
	}
}

// The node is in the subnet of a committee whose votes are aggregated here, for the epoch of its slot.
func TestAggregate(t *testing.T) {
	config := configWith(t, map[string]string{"GLOAS": "0", "HEZE": "0", "IZAR": "3"})
	h := newHosts(t, config)[0]
	g := NewGossip(config, h, genesisRoot, &testChain{}, clock.Real{}, nil)
	id, err := discovery.NodeID(h.PeerID())
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Update(1, nil); err != nil {
		t.Fatal(err)
	}
	perEpoch := types.Slot(config.SlotsPerEpoch)
	// The second committee of two in the fourth slot of an epoch is on subnet 7.
	const subnet = 7
	if own := slices.Concat(AttestationSubnets(config, id, 1), AttestationSubnets(config, id, 2)); slices.Contains(own, subnet) {
		t.Fatalf("the node is always on subnets %v", own)
	}
	topic := g.topicName(attestationTopic(subnet), 1)
	for _, tt := range []struct {
		name              string
		slot              types.Slot
		committees, index uint64
		ok, outdated      bool
	}{
		{"past epoch", 3, 2, 1, true, false},
		{"far epoch", 4*perEpoch + 3, 2, 1, false, false},
		{"no such committee", perEpoch + 3, 2, 2, false, false},
		{"too many committees", perEpoch + 3, config.MaxCommitteesPerSlot + 1, 1, false, false},
		{"next epoch", 2*perEpoch + 3, 2, 1, true, true},
	} {
		if err := g.Aggregate(tt.slot, tt.committees, types.CommitteeIndex(tt.index)); (err == nil) != tt.ok || g.Outdated() != tt.outdated {
			t.Errorf("%s: %v, outdated %v", tt.name, err, g.Outdated())
		}
	}
	for _, tt := range []struct {
		epoch types.Epoch
		in    bool
	}{{1, true}, {2, true}, {3, false}} {
		if err := g.Update(tt.epoch, nil); err != nil {
			t.Fatal(err)
		}
		if g.joined[topic] != tt.in || g.Outdated() {
			t.Errorf("epoch %d: on the subnet %v, want %v", tt.epoch, g.joined[topic], tt.in)
		}
	}
	if err := g.Aggregate(3*perEpoch+3, 2, 1); err != nil || g.Outdated() {
		t.Errorf("Izar has one subnet, but: %v, outdated %v", err, g.Outdated())
	}
}

// Validators may know that an epoch started before the gossip does. What they ask for then is not lost.
func TestAggregateBeforeUpdate(t *testing.T) {
	config := configWith(t, map[string]string{"GLOAS": "0", "HEZE": "0", "IZAR": "9"})
	g := NewGossip(config, newHosts(t, config)[0], genesisRoot, &testChain{}, clock.Real{}, nil)
	if err := g.Update(1, nil); err != nil {
		t.Fatal(err)
	}
	if err := g.Aggregate(types.Slot(3*config.SlotsPerEpoch+3), 2, 1); err != nil {
		t.Fatal(err)
	}
	for _, epoch := range []types.Epoch{1, 2} {
		if err := g.Update(epoch, nil); err != nil {
			t.Fatal(err)
		}
	}
	if !g.aggregated[3][7] || !g.joined[g.topicName(attestationTopic(7), 3)] {
		t.Error("the node is not on the subnet")
	}
}

// mesh connects two hosts, and waits for the heartbeat that puts them in each other's meshes. Until then
// what one publishes is lost.
func mesh(t *testing.T, hosts [2]*host.Host) {
	t.Helper()
	if err := hosts[0].ConnectPeer(t.Context(), peer.AddrInfo{ID: hosts[1].PeerID(), Addrs: hosts[1].Addrs()}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * gossip.HeartbeatInterval)
}

// Every message that a node publishes gets to its check on another node, and not to its own.
func TestPublish(t *testing.T) {
	config := testConfig(t)
	hosts := newHosts(t, config)
	ours, theirs := &testChain{asked: make(chan struct{}, 100)}, &testChain{asked: make(chan struct{}, 100)}
	sender := NewGossip(config, hosts[0], genesisRoot, ours, clock.Real{}, nil)
	receiver := NewGossip(config, hosts[1], genesisRoot, theirs, clock.Real{}, nil)
	if err := errors.Join(sender.Update(0, nil), receiver.Update(0, []uint64{9})); err != nil {
		t.Fatal(err)
	}
	mesh(t, hosts)

	envelope, preferences := &izar.SignedExecutionPayloadEnvelope{}, &izar.SignedProposerPreferences{}
	envelope.Message.Payload.SlotNumber = 1
	preferences.Message.ProposalSlot = types.Slot(config.SlotsPerEpoch) // Under the next digest.
	for _, message := range []any{
		&izar.SignedBeaconBlock{}, envelope, preferences, &izar.PayloadAttestationMessage{}, &izar.SignedExecutionPayloadBid{},
		&izar.ProposerSlashing{}, &izar.AttesterSlashing{},
		// The sender is not in this topic.
		&izar.DataColumnSidecar{Index: 9},
	} {
		if err := sender.Publish(t.Context(), message); err != nil {
			t.Fatalf("%T: %v", message, err)
		}
		select {
		case <-theirs.asked:
		case <-time.After(10 * time.Second):
			t.Fatalf("%T did not reach the other node", message)
		}
	}
	if len(ours.asked) != 0 {
		t.Error("the sender checked its own messages")
	}
	if err := sender.Publish(t.Context(), &izar.BeaconState{}); err == nil {
		t.Error("published a state")
	}
}

// Before Izar messages are in the containers of their fork, and some are only of then.
func TestPublishBeforeIzar(t *testing.T) {
	next := &heze.SignedBeaconBlock{}
	nextPayload := &heze.SignedExecutionPayloadEnvelope{}
	config := configWith(t, map[string]string{"HEZE": "1", "IZAR": "3"})
	next.Message.Slot, nextPayload.Message.Payload.SlotNumber = types.Slot(config.SlotsPerEpoch), config.SlotsPerEpoch
	checkPublish(t, config,
		&gloas.SignedBeaconBlock{}, &gloas.SignedExecutionPayloadEnvelope{}, next, nextPayload,
		&heze.SingleAttestation{}, &heze.PayloadAttestationMessage{}, &heze.SignedExecutionPayloadBid{}, &heze.SignedProposerPreferences{},
		&heze.ProposerSlashing{}, &heze.AttesterSlashing{}, &heze.SignedAggregateAndProof{}, &heze.SignedVoluntaryExit{},
		&heze.SignedBLSToExecutionChange{}, &heze.SyncCommitteeMessage{}, &heze.SignedContributionAndProof{})
}

func TestPublishInFulu(t *testing.T) {
	config := configWith(t, map[string]string{"GLOAS": "2", "HEZE": "3", "IZAR": "4"})
	checkPublish(t, config,
		&fulu.SignedBeaconBlock{}, &fulu.DataColumnSidecar{Index: 3}, &heze.SingleAttestation{}, &heze.ProposerSlashing{}, &fulu.AttesterSlashing{},
		&fulu.SignedAggregateAndProof{}, &heze.SignedVoluntaryExit{}, &heze.SignedBLSToExecutionChange{}, &heze.SyncCommitteeMessage{},
		&heze.SignedContributionAndProof{})
}

// checkPublish has one node publish messages that another is to get.
func checkPublish(t *testing.T, config *types.Config, messages ...any) {
	t.Helper()
	hosts := newHosts(t, config)
	theirs := &testChain{asked: make(chan struct{}, 100)}
	sender := NewGossip(config, hosts[0], genesisRoot, &testChain{}, clock.Real{}, nil)
	receiver := NewGossip(config, hosts[1], genesisRoot, theirs, clock.Real{}, nil)
	if err := errors.Join(sender.Update(0, []uint64{3}), receiver.Update(0, []uint64{3})); err != nil {
		t.Fatal(err)
	}
	mesh(t, hosts)
	id, err := discovery.NodeID(hosts[1].PeerID())
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range messages {
		subnet := uint64(3)
		if _, ok := message.(*heze.SyncCommitteeMessage); ok {
			if name, _, err := sender.address(message, subnet); err != nil || name != "sync_committee_3" {
				t.Errorf("sync committee message goes to %s, %v", name, err)
			}
		}
		if _, ok := message.(*heze.SingleAttestation); ok {
			subnet = AttestationSubnets(config, id, 0)[1]
		}
		if err := sender.publish(t.Context(), message, subnet, nil); err != nil {
			t.Fatalf("%T: %v", message, err)
		}
		select {
		case <-theirs.asked:
		case <-time.After(10 * time.Second):
			t.Fatalf("%T did not reach the other node", message)
		}
	}
}
