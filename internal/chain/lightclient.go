package chain

import (
	"context"

	"github.com/geanlabs/gean/internal/lightclient"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// unfinalized returns the blocks of the head's chain after the finalized one, oldest first.
func (c *Chain) unfinalized() (blocks []lightclient.Place, err error) {
	for block, err := range c.canonical(c.view.Load().finalizedSlot+1, ^uint64(0)) {
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, lightclient.Place{Slot: block.Slot, Root: block.Root})
	}
	return blocks, nil
}

func (c *Chain) stateFunc(ctx context.Context) lightclient.StateFunc {
	return func(block types.Root) (*versioned.State, error) { return c.StateOf(ctx, block) }
}

// LightClientBootstrap returns what a light client starts with at a block, or nil if that is unknown or of Izar.
func (c *Chain) LightClientBootstrap(ctx context.Context, block types.Root) (*gloas.LightClientBootstrap, error) {
	return c.Importer.LightClients().Bootstrap(c.states.rules, block, c.stateFunc(ctx))
}

// LightClientUpdate returns the best update of a sync committee period, or nil if there is none.
func (c *Chain) LightClientUpdate(ctx context.Context, period uint64) (*gloas.LightClientUpdate, error) {
	blocks, err := c.unfinalized()
	if err != nil {
		return nil, err
	}
	return c.Importer.LightClients().Best(c.states.rules, period, blocks, c.stateFunc(ctx))
}

// LightClientFinalityUpdate returns the last one of the head's chain, or nil if there is none.
func (c *Chain) LightClientFinalityUpdate(ctx context.Context) (*gloas.LightClientFinalityUpdate, error) {
	blocks, err := c.unfinalized()
	if err != nil {
		return nil, err
	}
	return c.Importer.LightClients().Finality(c.states.rules, blocks, c.stateFunc(ctx))
}

// LightClientOptimisticUpdate returns the last one of the head's chain, or nil if there is none.
func (c *Chain) LightClientOptimisticUpdate() (*gloas.LightClientOptimisticUpdate, error) {
	blocks, err := c.unfinalized()
	if err != nil {
		return nil, err
	}
	return c.Importer.LightClients().Optimistic(blocks)
}
