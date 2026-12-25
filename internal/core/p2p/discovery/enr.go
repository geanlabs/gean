// Package discovery finds peers to dial: it runs discv5 and reads node records
// and bootnode lists.
package discovery

import (
	"crypto/ecdsa"
	"errors"
	"fmt"
	"net"

	gethcrypto "github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/p2p/enode"
	"github.com/ethereum/go-ethereum/p2p/enr"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/multiformats/go-multiaddr"
)

var errNoAddress = errors.New("no ip with a quic or tcp entry")

// AddrInfo returns the libp2p peer of a node's record, with every QUIC and TCP
// address it advertises. The udp entry is not one: that is discv5's port.
func AddrInfo(node *enode.Node) (peer.AddrInfo, error) {
	pub := node.Pubkey()
	if pub == nil {
		return peer.AddrInfo{}, fmt.Errorf("record of %s has no secp256k1 key", node.ID())
	}
	id, err := peerIDFromPubkey(pub)
	if err != nil {
		return peer.AddrInfo{}, fmt.Errorf("peer id of %s: %w", node.ID(), err)
	}

	has := func(e enr.Entry) bool { return node.Load(e) == nil }
	var addrs []string
	var ip4 enr.IPv4
	if has(&ip4) {
		var quic enr.QUIC
		if has(&quic) {
			addrs = append(addrs, fmt.Sprintf("/ip4/%s/udp/%d/quic-v1", net.IP(ip4), quic))
		}
		var tcp enr.TCP
		if has(&tcp) {
			addrs = append(addrs, fmt.Sprintf("/ip4/%s/tcp/%d", net.IP(ip4), tcp))
		}
	}
	var ip6 enr.IPv6
	if has(&ip6) {
		var quic enr.QUIC6
		if has(&quic) {
			addrs = append(addrs, fmt.Sprintf("/ip6/%s/udp/%d/quic-v1", net.IP(ip6), quic))
		}
		var tcp enr.TCP6
		if has(&tcp) {
			addrs = append(addrs, fmt.Sprintf("/ip6/%s/tcp/%d", net.IP(ip6), tcp))
		}
	}
	if len(addrs) == 0 {
		return peer.AddrInfo{}, fmt.Errorf("record of %s: %w", node.ID(), errNoAddress)
	}
	info := peer.AddrInfo{ID: id}
	for _, addr := range addrs {
		m, err := multiaddr.NewMultiaddr(addr)
		if err != nil {
			return peer.AddrInfo{}, fmt.Errorf("address of %s: %w", node.ID(), err)
		}
		info.Addrs = append(info.Addrs, m)
	}
	return info, nil
}

func peerIDFromPubkey(pub *ecdsa.PublicKey) (peer.ID, error) {
	key, err := crypto.UnmarshalSecp256k1PublicKey(gethcrypto.CompressPubkey(pub))
	if err != nil {
		return "", fmt.Errorf("convert to libp2p key: %w", err)
	}
	return peer.IDFromPublicKey(key)
}

// NodeID returns the discv5 ID of the node with a libp2p identity.
func NodeID(id peer.ID) (enode.ID, error) {
	key, err := id.ExtractPublicKey()
	if err != nil {
		return enode.ID{}, fmt.Errorf("key of %s: %w", id, err)
	}
	raw, err := key.Raw()
	if err != nil {
		return enode.ID{}, fmt.Errorf("key of %s: %w", id, err)
	}
	pub, err := gethcrypto.DecompressPubkey(raw)
	if err != nil {
		return enode.ID{}, fmt.Errorf("key of %s: %w", id, err)
	}
	return enode.PubkeyToIDV4(pub), nil
}
