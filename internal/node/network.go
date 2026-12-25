package node

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/ethereum/go-ethereum/p2p/enode"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/checkpoint"
	"github.com/geanlabs/gean/internal/core/p2p/discovery"
	"github.com/geanlabs/gean/internal/types"
)

// network is what the files of a network say.
type network struct {
	config  *types.Config
	genesis *checkpoint.Anchor
	// peers and nodes are the bootnodes, for libp2p and for discovery.
	peers []peer.AddrInfo
	nodes []*enode.Node
}

// loadNetwork reads a directory with the config.yaml and genesis.ssz of a network, and its bootnodes if
// there is a bootstrap_nodes.txt or bootstrap_nodes.yaml. The others are added to these.
func loadNetwork(dir string, bootnodes []string) (*network, error) {
	text, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		return nil, err
	}
	n := &network{}
	if n.config, err = types.ParseConfig(text); err != nil {
		return nil, err
	}
	encoded, err := os.ReadFile(filepath.Join(dir, "genesis.ssz"))
	if err != nil {
		return nil, err
	}
	if n.genesis, err = checkpoint.Genesis(n.config, encoded); err != nil {
		return nil, err
	}
	lists := map[string]string{"--bootnodes": strings.Join(bootnodes, "\n")}
	for _, name := range []string{"bootstrap_nodes.txt", "bootstrap_nodes.yaml"} {
		list, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		lists[name] = string(list)
	}
	for name, list := range lists {
		peers, nodes, err := discovery.ParseBootnodes(list)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		n.peers, n.nodes = append(n.peers, peers...), append(n.nodes, nodes...)
	}
	return n, nil
}
