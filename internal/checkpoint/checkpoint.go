// Package checkpoint gets the block that a node with an empty store starts from: the genesis block, or
// the finalized block of a Beacon API server that the operator trusts.
package checkpoint

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/geanlabs/gean/internal/network"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/versioned"
)

const (
	// timeout is for a whole answer. States are large, and servers may have to rebuild them.
	timeout = 10 * time.Minute
	// maxSize is far more than a state of all of mainnet's validators.
	maxSize = 2 << 30
)

// Anchor is a block to start from, and its post state.
type Anchor struct {
	Block *versioned.Block
	State *versioned.State
}

// Genesis returns the genesis block of a network from its genesis state. All that its body has is the state's
// payload bid, by which the next block finds its parent payload. In Fulu it has nothing.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/beacon-chain.md#genesis-block
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/tests/core/pyspec/eth_consensus_specs/test/helpers/genesis.py
func Genesis(c *types.Config, encoded []byte) (*Anchor, error) {
	s, err := versioned.DecodeState(c, 0, encoded)
	if err != nil {
		return nil, fmt.Errorf("genesis state: %w", err)
	}
	if s.Slot() != 0 {
		return nil, fmt.Errorf("genesis state is of slot %d", s.Slot())
	}
	stateRoot, err := c.SSZ().HashTreeRoot(s.Value())
	if err != nil {
		return nil, err
	}
	block, err := versioned.NewBlock(s.Fork())
	if err != nil {
		return nil, err
	}
	var body any
	var want types.Root
	switch {
	case s.Fulu != nil:
		m := &block.Fulu.Message
		m.StateRoot = stateRoot
		m.Body.SyncAggregate.SyncCommitteeBits = make([]byte, c.SyncCommitteeSize/8)
		body, want = &m.Body, s.Fulu.LatestBlockHeader.BodyRoot
	case s.Gloas != nil:
		m := &block.Gloas.Message
		m.StateRoot, m.Body.SignedExecutionPayloadBid.Message = stateRoot, s.Gloas.LatestExecutionPayloadBid
		m.Body.SyncAggregate.SyncCommitteeBits = make([]byte, c.SyncCommitteeSize/8)
		body, want = &m.Body, s.Gloas.LatestBlockHeader.BodyRoot
	case s.Heze != nil:
		m := &block.Heze.Message
		m.StateRoot, m.Body.SignedExecutionPayloadBid.Message = stateRoot, s.Heze.LatestExecutionPayloadBid
		m.Body.SyncAggregate.SyncCommitteeBits = make([]byte, c.SyncCommitteeSize/8)
		body, want = &m.Body, s.Heze.LatestBlockHeader.BodyRoot
	default:
		m := &block.Izar.Message
		m.StateRoot, m.Body.SignedExecutionPayloadBid.Message = stateRoot, s.Izar.LatestExecutionPayloadBid
		body, want = &m.Body, s.Izar.LatestBlockHeader.BodyRoot
	}
	bodyRoot, err := c.SSZ().HashTreeRoot(body)
	if err != nil {
		return nil, err
	}
	if want != bodyRoot {
		return nil, fmt.Errorf("genesis state has block body %x, want %x", want, bodyRoot)
	}
	return &Anchor{block, s}, nil
}

// Fetch returns the finalized block that the server at a URL has, if it is of the network with this genesis.
func Fetch(ctx context.Context, c *types.Config, server string, genesis network.Genesis) (*Anchor, error) {
	base, err := url.Parse(server)
	if err != nil {
		return nil, errors.New("checkpoint URL is malformed")
	}
	client := &http.Client{Timeout: timeout}
	encoded, err := get(ctx, client, base.JoinPath("eth/v2/beacon/blocks/finalized"))
	if err != nil {
		return nil, fmt.Errorf("finalized block: %w", err)
	}
	a := &Anchor{}
	// Public checkpoint servers do not say which fork the block is of.
	if a.Block, err = versioned.DecodeUnknownBlock(c, encoded); err != nil {
		return nil, fmt.Errorf("finalized block: %w", err)
	}
	slot := a.Block.Slot()
	// By slot, as finality may move on between the requests, and as "finalized" would be the state at the
	// start of the epoch, which is not the block's if that slot is empty.
	if encoded, err = get(ctx, client, base.JoinPath("eth/v2/debug/beacon/states", fmt.Sprint(slot))); err != nil {
		return nil, fmt.Errorf("state of slot %d: %w", slot, err)
	}
	if a.State, err = versioned.DecodeState(c, slot, encoded); err != nil {
		return nil, fmt.Errorf("state of slot %d: %w", slot, err)
	}
	return a, a.check(c, genesis)
}

// GenesisOf returns the genesis of the network that a state is of.
func GenesisOf(s *versioned.State) network.Genesis {
	return network.Genesis{Time: s.GenesisTime(), ValidatorsRoot: s.GenesisValidatorsRoot()}
}

// check checks that the state is the block's, and of the network with this genesis.
func (a *Anchor) check(c *types.Config, genesis network.Genesis) error {
	root, err := c.SSZ().HashTreeRoot(a.State.Value())
	if err != nil {
		return err
	}
	block, slot := a.Block.Header(), a.State.Slot()
	version := c.ComputeForkVersion(transition.ComputeEpochAtSlot(c, slot))
	switch {
	case root != block.StateRoot:
		return fmt.Errorf("the state has root %x, but its block says %x", root, block.StateRoot)
	case slot != block.Slot:
		return fmt.Errorf("the state is of slot %d, but its block of %d", slot, block.Slot)
	case GenesisOf(a.State) != genesis:
		return fmt.Errorf("the server is on another network, with genesis time %d and validators root %x",
			a.State.GenesisTime(), a.State.GenesisValidatorsRoot())
	case a.State.ForkVersion() != version:
		return fmt.Errorf("the state has fork version %x, but the config %x", a.State.ForkVersion(), version)
	}
	return nil
}

func get(ctx context.Context, client *http.Client, from *url.URL) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, from.String(), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/octet-stream")
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		message, _ := io.ReadAll(io.LimitReader(response.Body, 200))
		return nil, fmt.Errorf("the server answered %s: %q", response.Status, message)
	}
	return io.ReadAll(io.LimitReader(response.Body, maxSize))
}
