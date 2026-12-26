package lightclient

import (
	"crypto/sha256"
	"os"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// The header of a block of Fulu proves its own payload's hash against the block's body, with zeros up to the length that
// Gloas has.
func TestHeaderOfFulu(t *testing.T) {
	data, err := os.ReadFile("../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := types.ParseConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	block := new(fulu.SignedBeaconBlock)
	block.Message.Slot = 7
	body := &block.Message.Body
	body.SyncAggregate.SyncCommitteeBits = make([]byte, c.SyncCommitteeSize/8)
	body.ExecutionPayload.BlockHash, body.ExecutionPayload.ParentHash = types.Hash32{1}, types.Hash32{2}
	h, err := Header(c, &versioned.Block{Fulu: block})
	if err != nil {
		t.Fatal(err)
	}
	root, err := c.SSZ().HashTreeRoot(body)
	if err != nil {
		t.Fatal(err)
	}
	if h.Beacon.Slot != 7 || h.Beacon.BodyRoot != root || h.ExecutionBlockHash != (types.Hash32{1}) {
		t.Errorf("header %+v", h)
	}
	const zeros = 2
	if h.ExecutionBranch[0] != (types.Root{}) || h.ExecutionBranch[1] != (types.Root{}) {
		t.Errorf("the branch starts with %x", h.ExecutionBranch[:zeros])
	}
	node := [32]byte(h.ExecutionBlockHash)
	for i, at := zeros, fulu.ExecutionBlockHashGindex; at > 1; i, at = i+1, at/2 {
		if sibling := h.ExecutionBranch[i]; at%2 == 0 {
			node = sha256.Sum256(append(node[:], sibling[:]...))
		} else {
			node = sha256.Sum256(append(sibling[:], node[:]...))
		}
	}
	if types.Root(node) != root {
		t.Errorf("the branch leads to %x, not to %x", node, root)
	}
}
