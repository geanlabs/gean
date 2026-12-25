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
	"strings"
	"time"

	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

const (
	// timeout is for a whole answer. States are large, and servers may have to rebuild them.
	timeout = 10 * time.Minute
	// maxSize is far more than a state of all of mainnet's validators.
	maxSize = 2 << 30
)

// Anchor is a block to start from, and its post state.
type Anchor struct {
	Block *izar.SignedBeaconBlock
	State *izar.BeaconState
}

// Genesis returns the genesis block of a network from its genesis state. All that its body has is the state's
// payload bid, by which the next block finds its parent payload.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#genesis-block
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/tests/core/pyspec/eth_consensus_specs/test/helpers/genesis.py
func Genesis(c *types.Config, encoded []byte) (*Anchor, error) {
	s := new(izar.BeaconState)
	if err := c.SSZ().UnmarshalSSZ(s, encoded); err != nil {
		return nil, fmt.Errorf("genesis state: %w", err)
	}
	if s.Slot != 0 {
		return nil, fmt.Errorf("genesis state is of slot %d", s.Slot)
	}
	stateRoot, err := c.SSZ().HashTreeRoot(s)
	if err != nil {
		return nil, err
	}
	block := &izar.SignedBeaconBlock{Message: izar.BeaconBlock{StateRoot: stateRoot}}
	block.Message.Body.SignedExecutionPayloadBid.Message = s.LatestExecutionPayloadBid
	bodyRoot, err := c.SSZ().HashTreeRoot(&block.Message.Body)
	if err != nil {
		return nil, err
	}
	if s.LatestBlockHeader.BodyRoot != bodyRoot {
		return nil, fmt.Errorf("genesis state has block body %x, want %x", s.LatestBlockHeader.BodyRoot, bodyRoot)
	}
	return &Anchor{block, s}, nil
}

// Fetch returns the finalized block that the server at a URL has, if it is of the network with this
// genesis state.
func Fetch(ctx context.Context, c *types.Config, server string, genesis *izar.BeaconState) (*Anchor, error) {
	base, err := url.Parse(server)
	if err != nil {
		return nil, errors.New("checkpoint URL is malformed")
	}
	client := &http.Client{Timeout: timeout}
	a := &Anchor{new(izar.SignedBeaconBlock), new(izar.BeaconState)}
	if err := get(ctx, client, c, base.JoinPath("eth/v2/beacon/blocks/finalized"), a.Block); err != nil {
		return nil, fmt.Errorf("finalized block: %w", err)
	}
	// By slot, as finality may move on between the requests, and as "finalized" would be the state at the
	// start of the epoch, which is not the block's if that slot is empty.
	slot := a.Block.Message.Slot
	if err := get(ctx, client, c, base.JoinPath("eth/v2/debug/beacon/states", fmt.Sprint(slot)), a.State); err != nil {
		return nil, fmt.Errorf("state of slot %d: %w", slot, err)
	}
	return a, a.check(c, genesis)
}

// check checks that the state is the block's, and of the network with this genesis state.
func (a *Anchor) check(c *types.Config, genesis *izar.BeaconState) error {
	root, err := c.SSZ().HashTreeRoot(a.State)
	if err != nil {
		return err
	}
	version := c.ComputeForkVersion(transition.ComputeEpochAtSlot(c, a.State.Slot))
	switch {
	case root != a.Block.Message.StateRoot:
		return fmt.Errorf("the state has root %x, but its block says %x", root, a.Block.Message.StateRoot)
	case a.State.Slot != a.Block.Message.Slot:
		return fmt.Errorf("the state is of slot %d, but its block of %d", a.State.Slot, a.Block.Message.Slot)
	case a.State.GenesisTime != genesis.GenesisTime || a.State.GenesisValidatorsRoot != genesis.GenesisValidatorsRoot:
		return fmt.Errorf("the server is on another network, with genesis time %d and validators root %x",
			a.State.GenesisTime, a.State.GenesisValidatorsRoot)
	case a.State.Fork.CurrentVersion != version:
		return fmt.Errorf("the state has fork version %x, but the config %x", a.State.Fork.CurrentVersion, version)
	}
	return nil
}

func get(ctx context.Context, client *http.Client, c *types.Config, from *url.URL, into any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, from.String(), nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/octet-stream")
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		message, _ := io.ReadAll(io.LimitReader(response.Body, 200))
		return fmt.Errorf("the server answered %s: %q", response.Status, message)
	}
	if fork := response.Header.Get("Eth-Consensus-Version"); fork != "" && !strings.EqualFold(fork, types.Izar.String()) {
		return fmt.Errorf("it is of fork %q, and only %s is supported", fork, types.Izar)
	}
	encoded, err := io.ReadAll(io.LimitReader(response.Body, maxSize))
	if err != nil {
		return err
	}
	return c.SSZ().UnmarshalSSZ(into, encoded)
}
