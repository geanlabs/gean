package host

import (
	"context"
	"fmt"

	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/peer"
)

// joinedTopic is a topic the host is in, or, when leave is nil, one it only
// publishes to.
type joinedTopic struct {
	topic *pubsub.Topic
	leave pubsub.RelayCancelFunc
}

// JoinTopic joins topic, with validate judging each message before pubsub
// passes it on. Messages have no other receiver than validate. It runs as one
// of the host's tasks, so Close waits for it. score is how peers are scored by
// what they do on the topic, on a host that scores them.
func (h *Host) JoinTopic(name string, validate pubsub.ValidatorEx, score *pubsub.TopicScoreParams) error {
	h.topicsMu.Lock()
	defer h.topicsMu.Unlock()
	t, err := h.topic(name)
	if err != nil {
		return err
	}
	if t.leave != nil {
		return fmt.Errorf("topic %s is joined already", name)
	}
	// gossipsub only scores a mesh that forms after this.
	if h.scored {
		if err := t.topic.SetScoreParams(score); err != nil {
			return fmt.Errorf("score topic %s: %w", name, err)
		}
	}
	if err := h.pubsub.RegisterTopicValidator(name, h.trackedValidator(validate)); err != nil {
		return fmt.Errorf("register validator for %s: %w", name, err)
	}
	if t.leave, err = t.topic.Relay(); err != nil {
		_ = h.pubsub.UnregisterTopicValidator(name)
		return fmt.Errorf("join topic %s: %w", name, err)
	}
	return nil
}

// LeaveTopic is the inverse of JoinTopic.
func (h *Host) LeaveTopic(name string) error {
	h.topicsMu.Lock()
	defer h.topicsMu.Unlock()
	t := h.topics[name]
	if t == nil || t.leave == nil {
		return fmt.Errorf("topic %s is not joined", name)
	}
	delete(h.topics, name)
	t.leave()
	if err := h.pubsub.UnregisterTopicValidator(name); err != nil {
		return fmt.Errorf("unregister validator of %s: %w", name, err)
	}
	return t.topic.Close()
}

// Publish gossips data on a topic, which the host need not have joined.
func (h *Host) Publish(ctx context.Context, name string, data []byte) error {
	h.topicsMu.Lock()
	t, err := h.topic(name)
	h.topicsMu.Unlock()
	if err != nil {
		return err
	}
	return t.topic.Publish(ctx, data)
}

// topic returns the topic of a name, with topicsMu held.
func (h *Host) topic(name string) (*joinedTopic, error) {
	if t := h.topics[name]; t != nil {
		return t, nil
	}
	topic, err := h.pubsub.Join(name)
	if err != nil {
		return nil, fmt.Errorf("topic %s: %w", name, err)
	}
	t := &joinedTopic{topic: topic}
	h.topics[name] = t
	return t, nil
}

func (h *Host) trackedValidator(validate pubsub.ValidatorEx) pubsub.ValidatorEx {
	return func(ctx context.Context, from peer.ID, msg *pubsub.Message) pubsub.ValidationResult {
		// pubsub validates what the host itself publishes too.
		if from == h.host.ID() {
			return pubsub.ValidationAccept
		}
		if !h.tasks.Enter() {
			return pubsub.ValidationIgnore
		}
		defer h.tasks.Leave()
		return validate(ctx, from, msg)
	}
}
