package syncer

import (
	"errors"
	"sync"
	"testing"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/testing/testchain"
)

// mortal is a disk that takes no more writes once it has taken some, as when the node crashes.
type mortal struct {
	storage.Backend
	mu   sync.Mutex
	left int
	dead chan struct{}
}

type mortalBatch struct {
	storage.WriteBatch
	disk *mortal
}

func (m *mortal) BeginWrite() (storage.WriteBatch, error) {
	b, err := m.Backend.BeginWrite()
	return &mortalBatch{b, m}, err
}

func (b *mortalBatch) Commit() error {
	b.disk.mu.Lock()
	defer b.disk.mu.Unlock()
	if b.disk.left == 0 {
		select {
		case <-b.disk.dead:
		default:
			close(b.disk.dead)
		}
		return errors.New("the node has crashed")
	}
	b.disk.left--
	return b.WriteBatch.Commit()
}

// A node that crashes at any write while it fetches old blocks has no gap in its chain, and gets the rest after.
func TestCrashInBackfill(t *testing.T) {
	blocks := testchain.New(t)
	good := longChain(blocks)
	s := newSimulation(t, blocks, 91)
	server := s.newNode(options{})
	server.importAll(good...)

	// The node starts at the last block, so all that it fetches is old.
	backend, anchor := storage.NewInMemoryBackend(), good[len(good)-1]
	s.newNode(options{backend: backend, anchor: anchor}).stop()
	crashes, last := 0, anchor.Signed.Message.Slot
	for ; last > 0; crashes++ {
		if crashes > 20 {
			t.Fatalf("at slot %d after %d crashes", last, crashes)
		}
		disk := &mortal{Backend: backend, left: 1, dead: make(chan struct{})}
		client := s.newNode(options{backend: disk})
		client.connect(server)
		client.sync()
		client.eventually("the crash or the first block", func() bool {
			select {
			case <-disk.dead:
				return true
			default:
				return client.chain.Status().EarliestAvailableSlot == 0
			}
		})
		client.stop()

		after := s.newNode(options{backend: backend})
		first := after.chain.Status().EarliestAvailableSlot
		if first >= last {
			t.Fatalf("crash %d: the chain is from slot %d on, and was from %d on", crashes, first, last)
		}
		// The last payload is of a block that nothing builds on yet.
		after.sameIn(server, first, uint64(anchor.Signed.Message.Slot-first))
		after.stop()
		last = first
	}
	if crashes < 4 {
		t.Errorf("only %d crashes", crashes)
	}
}
