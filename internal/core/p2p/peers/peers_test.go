package peers

import (
	"maps"
	"testing"

	"github.com/libp2p/go-libp2p/core/peer"
)

func TestPeerStoreAddRemove(t *testing.T) {
	ps := NewStore()
	if ps.Count() != 0 {
		t.Fatal("should start empty")
	}

	ps.AddNew("peer1")
	ps.AddNew("peer2")
	if ps.Count() != 2 {
		t.Fatalf("expected 2, got %d", ps.Count())
	}

	ps.Remove("peer1")
	if ps.Count() != 1 {
		t.Fatalf("expected 1, got %d", ps.Count())
	}
}

func peerScore(ps *Store, id peer.ID) int {
	ps.mu.RLock()
	defer ps.mu.RUnlock()
	return ps.peers[id].score
}

// Request reputation: +10 per completed request, -20 per failure,
// clamped to [0, 200] from a start of 100.
func TestPeerStoreRecordRequestScores(t *testing.T) {
	tests := []struct {
		name      string
		successes int
		failures  int
		want      int
	}{
		{"new peer", 0, 0, 100},
		{"one success", 1, 0, 110},
		{"one failure", 0, 1, 80},
		{"capped at 200", 20, 0, 200},
		{"floored at 0", 0, 10, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ps := NewStore()
			ps.AddNew("p")
			for range tt.successes {
				ps.RecordRequest("p", true)
			}
			for range tt.failures {
				ps.RecordRequest("p", false)
			}
			if got := peerScore(ps, "p"); got != tt.want {
				t.Fatalf("score = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestPickWeightedFollowsCumulativeWeights(t *testing.T) {
	ids := []peer.ID{"good", "floor"}
	weights := []int{200, 1}
	for _, tt := range []struct {
		r    int
		want peer.ID
	}{{0, "good"}, {199, "good"}, {200, "floor"}} {
		if got := pickWeighted(ids, weights, tt.r); got != tt.want {
			t.Fatalf("pickWeighted(r=%d) = %s, want %s", tt.r, got, tt.want)
		}
	}
}

func TestPeerStoreSelectPeer(t *testing.T) {
	ps := NewStore()
	for _, id := range []peer.ID{"a", "b", "c"} {
		ps.AddNew(id)
	}
	for _, tt := range []struct {
		name       string
		candidates []peer.ID
		want       map[peer.ID]bool
	}{
		{"only a candidate", []peer.ID{"a"}, map[peer.ID]bool{"a": true}},
		{"only a tracked peer", []peer.ID{"gone", "b"}, map[peer.ID]bool{"b": true}},
		{"any candidate", []peer.ID{"a", "b"}, map[peer.ID]bool{"a": true, "b": true}},
		{"none left", []peer.ID{"gone"}, map[peer.ID]bool{"": true}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := map[peer.ID]bool{}
			for range 200 {
				got[ps.SelectPeer(tt.candidates)] = true
			}
			if !maps.Equal(got, tt.want) {
				t.Fatalf("SelectPeer gave %v, want %v", got, tt.want)
			}
		})
	}
}
