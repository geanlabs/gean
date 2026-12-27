// Package network finds the files of a network: those of the public ones are built in.
package network

import (
	"embed"
	"fmt"
	"io/fs"
	"os"

	"github.com/ethereum/go-ethereum/common"

	"github.com/geanlabs/gean/internal/types"
)

// Genesis is what tells the chain of a network from others.
type Genesis struct {
	Time           uint64
	ValidatorsRoot types.Root
}

// public has the config.yaml and bootstrap_nodes.yaml of each network in geneses, copied from metadata in
// https://github.com/eth-clients/<name>.
//
//go:embed hoodi mainnet
var public embed.FS

// geneses has the public networks. They started with forks that gean does not run, so it cannot read their genesis
// states.
var geneses = map[string]Genesis{
	"hoodi":   {1742213400, types.Root(common.FromHex("212f13fc4df078b6cb7db228f1c8307566dcecf900867401a92023d7ba99cb5f"))},
	"mainnet": {1606824023, types.Root(common.FromHex("4b363db94e286120d76eb905340fdd4e54bfe9f06bf33ff6cf5ad27f511bfe95"))},
}

// Public returns the genesis of the public network of a name, or false if there is none.
func Public(name string) (Genesis, bool) {
	genesis, ok := geneses[name]
	return genesis, ok
}

// Files returns the files of a network, which is the name of a public one or a directory.
func Files(network string) fs.FS {
	if _, ok := geneses[network]; ok {
		files, _ := fs.Sub(public, network) // It fails only for a malformed path.
		return files
	}
	return os.DirFS(network)
}

// Config reads the config.yaml of a network, which is the name of a public one or a directory.
func Config(network string) (*types.Config, error) {
	text, err := fs.ReadFile(Files(network), "config.yaml")
	if err != nil {
		return nil, fmt.Errorf("network %s: %w", network, err)
	}
	return types.ParseConfig(text)
}
