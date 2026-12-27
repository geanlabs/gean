package discovery

import (
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/p2p/enr"
)

func TestParseBootnodesEmpty(t *testing.T) {
	addrs, _, err := ParseBootnodes("# empty\n")
	if err != nil {
		t.Fatalf("should not error on empty: %v", err)
	}
	if len(addrs) != 0 {
		t.Fatalf("expected 0 addrs, got %d", len(addrs))
	}
}

func TestParseBootnodesWithYAMLList(t *testing.T) {
	content := `- "/ip4/127.0.0.1/udp/9000/quic-v1/p2p/12D3KooWDpJ7As7BWAwRMfu1VU2WCqNjvq387JEYKDBj4kx6nXTN"
- "/ip4/127.0.0.1/udp/9001/quic-v1/p2p/12D3KooWLc4yBi3vYo4udihGu2HFxCWMWCdJoXYMFNp2CX9otY5A" # home
`
	addrs, _, err := ParseBootnodes(content)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(addrs) != 2 {
		t.Fatalf("expected 2 addrs, got %d", len(addrs))
	}
}

// A bootnode that only runs discv5 has nothing to dial, which is no reason to
// refuse the others.
func TestParseBootnodesSkipsDiscoveryOnlyENR(t *testing.T) {
	discoveryOnly, _ := testNode(t, enr.IPv4{10, 0, 0, 7}, enr.UDP(9001))
	full, id := testNode(t, enr.IPv4{10, 0, 0, 8}, enr.UDP(9001), enr.TCP(9000))
	peers, nodes, err := ParseBootnodes(discoveryOnly.String() + "\n" + full.String())
	if err != nil || len(peers) != 1 || peers[0].ID != id || len(nodes) != 2 {
		t.Fatalf("%v, %v, %v, want just %s to dial and both to discover from", peers, nodes, err, id)
	}
}

func TestParseBootnodesRejectsInvalidLine(t *testing.T) {
	addrs, _, err := ParseBootnodes("not-a-bootnode\n")
	if err == nil {
		t.Fatalf("expected invalid line error, got addrs=%v", addrs)
	}
	if !strings.Contains(err.Error(), "bootnode on line 1 ") {
		t.Fatalf("error=%v, want invalid line with number", err)
	}
}
