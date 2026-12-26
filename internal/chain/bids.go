package chain

import (
	"bytes"
	"math/big"

	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// BidTerms is what a proposer asks of the bids of builders.
type BidTerms struct {
	// Min is the least that a bid has to pay.
	Min types.Gwei
	// Boost is what percentage of a bid's value to compare with the value of the node's own payload. With zero, a bid is only
	// for when the node has no payload.
	Boost uint64
}

// bidParent is what a bid is for.
type bidParent struct {
	slot  types.Slot
	hash  types.Hash32
	block types.Root
}

// addBid keeps a bid that came by gossip, which passes only those that beat the last one.
func (c *Chain) addBid(signed *versioned.Bid) {
	bid := signed.Message()
	c.proposals.mu.Lock()
	defer c.proposals.mu.Unlock()
	for parent := range c.proposals.bids {
		if parent.slot+1 < bid.Slot {
			delete(c.proposals.bids, parent)
		}
	}
	c.proposals.bids[bidParent{bid.Slot, bid.ParentBlockHash, bid.ParentBlockRoot}] = signed
}

// HasBid reports whether a bid is the best one for its parent.
func (c *Chain) HasBid(signed *versioned.Bid) (bool, error) {
	bid := signed.Message()
	c.proposals.mu.Lock()
	best := c.proposals.bids[bidParent{bid.Slot, bid.ParentBlockHash, bid.ParentBlockRoot}]
	c.proposals.mu.Unlock()
	if best == nil {
		return false, nil
	}
	known, err := c.Config.SSZ().MarshalSSZ(best.Value())
	if err != nil {
		return false, err
	}
	sent, err := c.Config.SSZ().MarshalSSZ(signed.Value())
	return bytes.Equal(known, sent), err
}

// bidFor returns the best bid for a proposal, or nil if there is none that pays the minimum.
func (c *Chain) bidFor(p *proposal, terms BidTerms) *versioned.Bid {
	c.proposals.mu.Lock()
	defer c.proposals.mu.Unlock()
	signed := c.proposals.bids[bidParent{p.slot, p.forkchoice.Head, p.parentRoot}]
	if signed == nil || signed.Message().Value < terms.Min {
		return nil
	}
	return signed
}

// preferBid reports whether a block is to have the payload of a bid rather than the node's own.
//
// https://github.com/ethereum/beacon-APIs/blob/master/apis/validator/block.v4.yaml
func preferBid(signed *versioned.Bid, terms BidTerms, own *execution.BuiltPayload) bool {
	if own.OverrideBuilder {
		return false
	}
	weighted := new(big.Int).Mul(inWei(signed.Message().Value), new(big.Int).SetUint64(terms.Boost))
	return weighted.Cmp(new(big.Int).Mul(own.Value, big.NewInt(100))) > 0
}

func inWei(value types.Gwei) *big.Int {
	return new(big.Int).Mul(new(big.Int).SetUint64(uint64(value)), big.NewInt(1_000_000_000))
}
