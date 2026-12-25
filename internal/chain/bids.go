package chain

import (
	"math/big"

	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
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
func (c *Chain) addBid(signed *izar.SignedExecutionPayloadBid) {
	bid := &signed.Message
	c.proposals.mu.Lock()
	defer c.proposals.mu.Unlock()
	for parent := range c.proposals.bids {
		if parent.slot+1 < bid.Slot {
			delete(c.proposals.bids, parent)
		}
	}
	c.proposals.bids[bidParent{bid.Slot, bid.ParentBlockHash, bid.ParentBlockRoot}] = signed
}

// chooseBid returns the bid to make a proposal's block with, or nil if it is to have the node's own payload. That one may be
// nil too.
//
// https://github.com/ethereum/beacon-APIs/blob/master/apis/validator/block.v4.yaml
func (c *Chain) chooseBid(p *proposal, terms BidTerms, own *execution.BuiltPayload) *izar.SignedExecutionPayloadBid {
	c.proposals.mu.Lock()
	signed := c.proposals.bids[bidParent{p.slot, p.forkchoice.Head, p.parentRoot}]
	c.proposals.mu.Unlock()
	switch {
	case signed == nil || signed.Message.Value < terms.Min:
		return nil
	case own == nil:
		return signed
	case own.OverrideBuilder:
		return nil
	}
	weighted := new(big.Int).Mul(inWei(signed.Message.Value), new(big.Int).SetUint64(terms.Boost))
	if weighted.Cmp(new(big.Int).Mul(own.Value, big.NewInt(100))) <= 0 {
		return nil
	}
	return signed
}

func inWei(value types.Gwei) *big.Int {
	return new(big.Int).Mul(new(big.Int).SetUint64(uint64(value)), big.NewInt(1_000_000_000))
}
