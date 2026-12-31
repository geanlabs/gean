package discovery

import (
	"errors"
	"fmt"
	"strings"

	"github.com/ethereum/go-ethereum/p2p/enode"
	"github.com/libp2p/go-libp2p/core/peer"
)

// ParseBootnodes reads a list of bootnodes: one ENR or multiaddr per line or
// YAML list entry, with # comments. It returns those that libp2p can dial, and
// those that discv5 can start from: an ENR may lack a libp2p address, if its
// node only runs discv5, and discv5 cannot use a multiaddr.
func ParseBootnodes(list string) (peers []peer.AddrInfo, nodes []*enode.Node, err error) {
	number := 0
	for line := range strings.Lines(list) {
		number++
		line, _, _ = strings.Cut(line, "#")
		line = strings.TrimSpace(line)
		if entry, ok := strings.CutPrefix(line, "- "); ok {
			line = strings.Trim(entry, "\"' ")
		}
		switch {
		case line == "":
		case strings.HasPrefix(line, "enr:"):
			node, err := enode.Parse(enode.ValidSchemes, line)
			if err != nil {
				return nil, nil, fmt.Errorf("ENR of bootnode on line %d: %w", number, err)
			}
			nodes = append(nodes, node)
			info, err := AddrInfo(node)
			if errors.Is(err, errNoAddress) {
				continue
			}
			if err != nil {
				return nil, nil, err
			}
			peers = append(peers, info)
		case strings.HasPrefix(line, "/"):
			info, err := peer.AddrInfoFromString(line)
			if err != nil {
				return nil, nil, fmt.Errorf("multiaddr of bootnode on line %d: %w", number, err)
			}
			peers = append(peers, *info)
		default:
			return nil, nil, fmt.Errorf("bootnode on line %d is no ENR or multiaddr: %q", number, line)
		}
	}
	return peers, nodes, nil
}
