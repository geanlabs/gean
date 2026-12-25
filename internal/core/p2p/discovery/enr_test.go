package discovery

import (
	"bytes"
	"encoding/base64"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"

	gethcrypto "github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/p2p/enode"
	"github.com/ethereum/go-ethereum/p2p/enr"
	"github.com/ethereum/go-ethereum/rlp"
)

func TestAddrInfo(t *testing.T) {
	ip4, ip6 := enr.IPv4{10, 0, 0, 1}, enr.IPv6(net.ParseIP("2001:db8::1"))
	tests := []struct {
		name    string
		entries []enr.Entry
		want    []string
	}{
		{"every address", []enr.Entry{ip4, ip6, enr.UDP(1), enr.UDP6(2), enr.QUIC(3), enr.QUIC6(4), enr.TCP(5), enr.TCP6(6)}, []string{
			"/ip4/10.0.0.1/udp/3/quic-v1", "/ip4/10.0.0.1/tcp/5", "/ip6/2001:db8::1/udp/4/quic-v1", "/ip6/2001:db8::1/tcp/6",
		}},
		{"tcp only", []enr.Entry{ip4, enr.TCP(5)}, []string{"/ip4/10.0.0.1/tcp/5"}},
		{"ports of another ip version", []enr.Entry{ip4, enr.QUIC6(4), enr.TCP6(6)}, nil},
		{"no ip", []enr.Entry{enr.QUIC(3), enr.TCP(5)}, nil},
		// The udp entry is discv5's own port.
		{"discv5 only", []enr.Entry{ip4, enr.UDP(1)}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node, id := testNode(t, tt.entries...)
			info, err := AddrInfo(node)
			if tt.want == nil {
				if !errors.Is(err, errNoAddress) {
					t.Fatalf("%v, %v, want %v", info, err, errNoAddress)
				}
				return
			}
			if err != nil || info.ID != id {
				t.Fatalf("peer %s, %v, want %s", info.ID, err, id)
			}
			var got []string
			for _, addr := range info.Addrs {
				got = append(got, addr.String())
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("addresses %v, want %v", got, tt.want)
			}
		})
	}
}

func TestNodeID(t *testing.T) {
	node, id := testNode(t)
	if got, err := NodeID(id); err != nil || got != node.ID() {
		t.Errorf("node ID %s, %v, want %s", got, err, node.ID())
	}
	if _, err := NodeID("junk"); err == nil {
		t.Error("an ID without a key has a node ID")
	}
}

// testENR is a record with an ip4 address and a quic port.
const testENR = "enr:-IW4QGGifTt9ypyMtChDISUNX3z4z5iPdiEPOmBoILvnDuWIKbWVmKXxZERPnw0piQyaBNCENFEPoIi-vxsnsrBig9MBgmlkgnY0gmlwhH8AAAGEcXVpY4IjKYlzZWNwMjU2azGhAhMMnGF1rmIPQ9tWgqfkNmvsG-aIyc9EJU5JFo3Tegys"

// FuzzAddrInfo feeds arbitrary records to AddrInfo, which must not panic: any
// node on the network can write one. The fuzzer mutates the record's RLP,
// and the body signs what decodes, so mutations reach the entry parsing past
// the signature check.
func FuzzAddrInfo(f *testing.F) {
	record, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(testENR, "enr:"))
	if err != nil {
		f.Fatal(err)
	}
	key, err := gethcrypto.ToECDSA(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		f.Fatal(err)
	}
	f.Add(record)
	f.Fuzz(func(t *testing.T, record []byte) {
		var r enr.Record
		if rlp.DecodeBytes(record, &r) != nil || enode.SignV4(&r, key) != nil {
			return
		}
		if node, err := enode.New(enode.ValidSchemes, &r); err == nil {
			_, _ = AddrInfo(node)
		}
	})
}
