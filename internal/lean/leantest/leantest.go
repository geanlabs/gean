// Package leantest makes lean networks for tests, whose blocks and votes have real signatures.
package leantest

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/p2p/host"
	"github.com/geanlabs/gean/internal/core/p2p/memnet"
	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/lean/chain"
	"github.com/geanlabs/gean/internal/lean/genesis"
	"github.com/geanlabs/gean/internal/lean/store"
	"github.com/geanlabs/gean/internal/lean/types"
	"github.com/geanlabs/gean/internal/lean/xmss"
)

// Network has the keys of all its validators.
type Network struct {
	Config               *genesis.Config
	Attesters, Proposers []*xmss.Key
}

// New returns a network of some validators, whose keys can sign up to slot last.
func New(t testing.TB, validators int, last uint32) *Network {
	t.Helper()
	n := &Network{Config: &genesis.Config{GenesisTime: 1000, SlotMs: types.DefaultSlotMs}}
	for i := range validators {
		a, err := xmss.NewKey([32]byte{byte(i), 1}, 0, last)
		must(t, err)
		p, err := xmss.NewKey([32]byte{byte(i), 2}, 0, last)
		must(t, err)
		n.Attesters, n.Proposers = append(n.Attesters, a), append(n.Proposers, p)
		n.Config.Validators = append(n.Config.Validators, types.Validator{
			AttestationPubkey: a.Public(), ProposalPubkey: p.Public(), Index: types.ValidatorIndex(i),
		})
	}
	return n
}

// Open returns the chain of a new node.
func (n *Network) Open(t testing.TB) *chain.Chain {
	t.Helper()
	c, err := chain.Open(n.Config, store.New(storage.NewInMemoryBackend()), nil)
	must(t, err)
	return c
}

// Tick has it be the start of a slot at each node.
func Tick(t testing.TB, slot types.Slot, chains ...*chain.Chain) {
	t.Helper()
	for _, c := range chains {
		must(t, c.Tick(uint64(slot)*types.IntervalsPerSlot))
	}
}

// Propose has the proposer of slot, which has to have begun, add a block to c's head.
func (n *Network) Propose(t testing.TB, c *chain.Chain, slot types.Slot) *types.SignedBlock {
	t.Helper()
	p, err := c.Propose(slot, 3)
	must(t, err)
	signature, err := n.Proposers[p.Block.ProposerIndex].Sign(slot, p.Root)
	must(t, err)
	b, err := p.Finish(signature)
	must(t, err)
	must(t, c.AddOwnBlock(b))
	return b
}

// Extend has the chain go on for count slots, with a block at each.
func (n *Network) Extend(t testing.TB, c *chain.Chain, count int) (blocks []*types.SignedBlock) {
	t.Helper()
	for range count {
		slot := c.Status().Head.Slot + 1
		Tick(t, slot, c)
		blocks = append(blocks, n.Propose(t, c, slot))
	}
	return blocks
}

// Vote returns what a validator votes for at slot by c.
func (n *Network) Vote(t testing.TB, c *chain.Chain, slot types.Slot, i types.ValidatorIndex) *types.SignedAttestation {
	t.Helper()
	data, err := c.Vote(slot)
	must(t, err)
	root, err := data.HashTreeRoot()
	must(t, err)
	signature, err := n.Attesters[i].Sign(slot, root)
	must(t, err)
	return &types.SignedAttestation{ValidatorIndex: i, Data: *data, Signature: signature}
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Hosts returns some libp2p nodes on a network in memory. They are not connected.
func Hosts(t testing.TB, count int) (hosts []*host.Host) {
	t.Helper()
	net := memnet.New()
	t.Cleanup(func() { _ = net.Close() })
	for i := range count {
		path := filepath.Join(t.TempDir(), "node.key")
		must(t, os.WriteFile(path, fmt.Appendf(nil, "%064x", i+1), 0o600))
		h, err := host.New(t.Context(), host.Config{NodeKeyPath: path, Network: net, SeenTTL: time.Minute})
		must(t, err)
		t.Cleanup(h.Close)
		hosts = append(hosts, h)
	}
	return hosts
}

// Connect has one node dial another.
func Connect(t testing.TB, from, to *host.Host) {
	t.Helper()
	must(t, from.ConnectPeer(t.Context(), peer.AddrInfo{ID: to.PeerID(), Addrs: to.Addrs()}))
}

// Finalize has the chain go on, with the votes of all validators in each block, until a block is finalized.
func (n *Network) Finalize(t testing.TB, c *chain.Chain) (blocks []*types.SignedBlock) {
	t.Helper()
	for c.Status().Finalized.Slot == 0 {
		slot := c.Status().Head.Slot
		for i := range n.Attesters {
			must(t, c.AddVote(n.Vote(t, c, slot, types.ValidatorIndex(i)), true))
		}
		jobs, err := c.Jobs(slot, 1, chain.Subnets{Count: 1})
		must(t, err)
		for _, job := range jobs {
			proof, err := job.Run()
			must(t, err)
			must(t, c.AddOwnProof(proof))
		}
		must(t, c.Tick(uint64(slot)*types.IntervalsPerSlot+3))
		Tick(t, slot+1, c)
		blocks = append(blocks, n.Propose(t, c, slot+1))
	}
	return blocks
}
