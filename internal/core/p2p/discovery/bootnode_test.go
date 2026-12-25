package discovery

import (
	"os"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/p2p/enr"
)

func TestLoadBootnodesEmpty(t *testing.T) {
	tmpFile := t.TempDir() + "/nodes.yaml"
	if err := os.WriteFile(tmpFile, []byte("# empty\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	addrs, err := LoadBootnodes(tmpFile)
	if err != nil {
		t.Fatalf("should not error on empty: %v", err)
	}
	if len(addrs) != 0 {
		t.Fatalf("expected 0 addrs, got %d", len(addrs))
	}
}

func TestLoadBootnodesWithYAMLList(t *testing.T) {
	content := `- "/ip4/127.0.0.1/udp/9000/quic-v1/p2p/12D3KooWDpJ7As7BWAwRMfu1VU2WCqNjvq387JEYKDBj4kx6nXTN"
- "/ip4/127.0.0.1/udp/9001/quic-v1/p2p/12D3KooWLc4yBi3vYo4udihGu2HFxCWMWCdJoXYMFNp2CX9otY5A"
`
	tmpFile := t.TempDir() + "/nodes.yaml"
	if err := os.WriteFile(tmpFile, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	addrs, err := LoadBootnodes(tmpFile)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(addrs) != 2 {
		t.Fatalf("expected 2 addrs, got %d", len(addrs))
	}
}

// A bootnode that only runs discv5 has nothing to dial, which is no reason to
// refuse the others.
func TestLoadBootnodesSkipsDiscoveryOnlyENR(t *testing.T) {
	discoveryOnly, _ := testNode(t, enr.IPv4{10, 0, 0, 7}, enr.UDP(9001))
	full, id := testNode(t, enr.IPv4{10, 0, 0, 8}, enr.UDP(9001), enr.TCP(9000))
	path := t.TempDir() + "/nodes.yaml"
	if err := os.WriteFile(path, []byte(discoveryOnly.String()+"\n"+full.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	peers, err := LoadBootnodes(path)
	if err != nil || len(peers) != 1 || peers[0].ID != id {
		t.Fatalf("%v, %v, want just %s", peers, err, id)
	}
}

func TestLoadBootnodesRejectsInvalidLine(t *testing.T) {
	tmpFile := t.TempDir() + "/nodes.yaml"
	if err := os.WriteFile(tmpFile, []byte("not-a-bootnode\n"), 0644); err != nil {
		t.Fatalf("write bootnodes: %v", err)
	}

	addrs, err := LoadBootnodes(tmpFile)
	if err == nil {
		t.Fatalf("expected invalid line error, got addrs=%v", addrs)
	}
	if !strings.Contains(err.Error(), "invalid bootnode line 1") {
		t.Fatalf("error=%v, want invalid line with number", err)
	}
}
