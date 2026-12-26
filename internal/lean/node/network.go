package node

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ethereum/go-ethereum/p2p/enode"
	"github.com/libp2p/go-libp2p/core/peer"
	"gopkg.in/yaml.v3"

	"github.com/geanlabs/gean/internal/core/p2p/discovery"
	"github.com/geanlabs/gean/internal/lean/genesis"
	"github.com/geanlabs/gean/internal/lean/keygen"
	"github.com/geanlabs/gean/internal/lean/keys"
)

// network is what the files of a network say.
type network struct {
	config *genesis.Config
	// validators are those of this node.
	validators []keys.Validator
	committees uint64
	// peers and nodes are the bootnodes, for libp2p and for discovery.
	peers []peer.AddrInfo
	nodes []*enode.Node
}

// loadNetwork reads the network's directory, and has cfg name the node's key file if it is there.
func loadNetwork(cfg *Config) (*network, error) {
	n := &network{committees: cfg.Committees}
	var err error
	if n.config, err = genesis.Load(filepath.Join(cfg.NetworkDir, keygen.ConfigFile)); err != nil {
		return nil, err
	}
	if cfg.Name != "" {
		path, dir := filepath.Join(cfg.NetworkDir, keygen.ValidatorsFile), filepath.Join(cfg.NetworkDir, keygen.KeysDir)
		if n.validators, err = keys.Load(path, dir, cfg.Name, n.config.Validators); err != nil {
			return nil, err
		}
		if cfg.NodeKeyFile == "" {
			cfg.NodeKeyFile = filepath.Join(cfg.NetworkDir, cfg.Name+".key")
		}
	}
	if n.committees == 0 {
		if n.committees, err = committees(filepath.Join(cfg.NetworkDir, "validator-config.yaml")); err != nil {
			return nil, err
		}
	}
	for _, subnet := range cfg.AggregateSubnets {
		if subnet >= n.committees {
			return nil, fmt.Errorf("there is no vote subnet %d of %d to aggregate", subnet, n.committees)
		}
	}
	list, err := os.ReadFile(filepath.Join(cfg.NetworkDir, keygen.NodesFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for name, list := range map[string]string{keygen.NodesFile: string(list), "--bootnodes": strings.Join(cfg.Bootnodes, "\n")} {
		peers, nodes, err := discovery.ParseBootnodes(list)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		n.peers, n.nodes = append(n.peers, peers...), append(n.nodes, nodes...)
	}
	return n, nil
}

// committees reads how many subnets there are for votes from the file with which lean networks are set up.
// If that is not there, or does not say, there is one.
func committees(path string) (uint64, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 1, nil
	}
	if err != nil {
		return 0, err
	}
	var file struct {
		Config struct {
			Committees *uint64 `yaml:"attestation_committee_count"`
		} `yaml:"config"`
	}
	if err := yaml.Unmarshal(data, &file); err != nil {
		return 0, fmt.Errorf("%s: %w", path, err)
	}
	switch count := file.Config.Committees; {
	case count == nil:
		return 1, nil
	case *count == 0:
		return 0, fmt.Errorf("%s: attestation_committee_count is 0", path)
	default:
		return *count, nil
	}
}

// othersThan returns the bootnodes but for one, as the network's files name all nodes.
func (n *network) othersThan(id peer.ID) []peer.AddrInfo {
	return slices.DeleteFunc(slices.Clone(n.peers), func(p peer.AddrInfo) bool { return p.ID == id })
}
