//go:build spectests

package spectest

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/ethereum/go-ethereum/common/hexutil"
	dynssz "github.com/pk910/dynamic-ssz"

	"github.com/geanlabs/gean/internal/state"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/pq"
)

// TestDevnetGenesis loads pq-devnet-3's genesis state, which make devnet-pq downloads for the
// commit pins.env pins, and checks it against the devnet's published genesis_validators_root. A
// re-pin that leaves the config and root in internal/types/testdata behind fails here.
func TestDevnetGenesis(t *testing.T) {
	commit, err := pin(filepath.Join("..", "..", "pins.env"), "PQ_DEVNET_COMMIT")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join("..", "..", "devnets", "pq-devnet-3")
	if _, err := os.Stat(filepath.Join(dir, ".commit-"+commit)); err != nil {
		skipOrFail(t, fmt.Sprintf("no pq-devnet-3 genesis state for %s, the commit pins.env pins. "+
			"Run `make devnet-pq` to download it.", commit))
	}
	read := func(path string) []byte {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	testdata := filepath.Join("..", "..", "internal", "types", "testdata", "pq-devnet-3")
	c, err := types.ParseConfig(read(filepath.Join(testdata, "config.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	var published types.Root
	text := bytes.TrimSpace(read(filepath.Join(testdata, "genesis_validators_root.txt")))
	if err := hexutil.UnmarshalFixedText("Root", text, published[:]); err != nil {
		t.Fatal(err)
	}

	s, err := state.Decode(c, read(filepath.Join(dir, "genesis.ssz")))
	if err != nil {
		t.Fatal(err)
	}
	root, err := c.SSZ().HashTreeRoot(&dynssz.TypeWrapper[struct {
		Data []pq.Validator `ssz-type:"progressive-list"`
	}, []pq.Validator]{Data: s.Validators})
	if err != nil {
		t.Fatal(err)
	}
	if root != published {
		t.Errorf("validators root %x, want %x", root, published)
	}
	if s.GenesisValidatorsRoot != published {
		t.Errorf("state's genesis_validators_root %x, want %x", s.GenesisValidatorsRoot, published)
	}
}
