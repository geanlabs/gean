package node

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/ethereum/go-ethereum/p2p/enode"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/checkpoint"
	"github.com/geanlabs/gean/internal/core/p2p/discovery"
	"github.com/geanlabs/gean/internal/network"
	"github.com/geanlabs/gean/internal/types"
)

// chainFiles is what the files of a network say.
type chainFiles struct {
	config  *types.Config
	genesis network.Genesis
	// genesisAnchor is nil for a public network.
	genesisAnchor *checkpoint.Anchor
	// peers and nodes are the bootnodes, for libp2p and for discovery.
	peers []peer.AddrInfo
	nodes []*enode.Node
}

// loadNetwork reads the config.yaml of a network, which is the name of a public one or a directory, its genesis.ssz if
// it is a directory, and its bootnodes if there is a bootstrap_nodes.txt or bootstrap_nodes.yaml. The others are added
// to these.
func loadNetwork(name string, bootnodes []string) (*chainFiles, error) {
	config, err := network.Config(name)
	if err != nil {
		return nil, err
	}
	n, files := &chainFiles{config: config}, network.Files(name)
	var public bool
	if n.genesis, public = network.Public(name); !public {
		encoded, err := fs.ReadFile(files, "genesis.ssz")
		if err != nil {
			return nil, fmt.Errorf("network %s: %w", name, err)
		}
		if n.genesisAnchor, err = checkpoint.Genesis(n.config, encoded); err != nil {
			return nil, err
		}
		n.genesis = checkpoint.GenesisOf(n.genesisAnchor.State)
	}
	lists := map[string]string{"--bootnodes": strings.Join(bootnodes, "\n")}
	for _, file := range []string{"bootstrap_nodes.txt", "bootstrap_nodes.yaml"} {
		list, err := fs.ReadFile(files, file)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("network %s: %w", name, err)
		}
		lists[file] = string(list)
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
