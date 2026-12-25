package forkchoice

import (
	"iter"
	"slices"

	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// SlotStartMs returns the Unix time in milliseconds at which a slot starts.
func (s *Store) SlotStartMs(slot types.Slot) uint64 { return s.slotStartMs(slot) }

// DueMs returns how far into a slot a deadline given in basis points of it is, in milliseconds.
func (s *Store) DueMs(basisPoints uint64) uint64 { return s.dueMs(basisPoints) }

// PayloadInvalid reports whether the execution client judged the block's payload, or one that it
// builds on, invalid.
func (s *Store) PayloadInvalid(root types.Root) bool {
	i, ok := s.indices[root]
	return ok && (s.payloads[s.blocks[i].blockHash] == invalid || s.restsOnInvalid(i))
}

// PayloadParent returns the last block before this one whose payload its chain has, or false if that
// is older than fork choice goes back.
func (s *Store) PayloadParent(root types.Root) (types.Root, bool) {
	i, ok := s.indices[root]
	if !ok {
		return types.Root{}, false
	}
	for ; s.blocks[i].parent >= 0; i = s.blocks[i].parent {
		if s.blocks[i].parentStatus == Full {
			return s.blocks[s.blocks[i].parent].root, true
		}
	}
	return types.Root{}, false
}

// Ancestors yields a block and those before it, back to the first that fork choice holds.
func (s *Store) Ancestors(root types.Root) iter.Seq[types.Root] {
	return func(yield func(types.Root) bool) {
		i, ok := s.indices[root]
		for ok && yield(s.blocks[i].root) && s.blocks[i].parent >= 0 {
			i = s.blocks[i].parent
		}
	}
}

// DependentRoot returns the block that settles the shuffling of epoch on the chain of a block that
// fork choice holds.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/fork-choice.md#modified-get_shuffling_dependent_root
func (s *Store) DependentRoot(root types.Root, epoch types.Epoch) (types.Root, bool) {
	i, ok := s.indices[root]
	if !ok {
		return types.Root{}, false
	}
	at, _ := s.ancestor(i, Pending, transition.ComputeShufflingDependentSlot(s.config, epoch))
	return s.blocks[at].root, true
}

// CouldBeDependentRoot reports whether some chain has the block as its latest at the dependent slot,
// or may yet have.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/fork-choice.md#new-is_valid_dependent_root
func (s *Store) CouldBeDependentRoot(root types.Root, dependentSlot types.Slot) bool {
	at, ok := s.indices[root]
	if !ok {
		return false
	}
	return slices.ContainsFunc(s.blocks[at+1:], func(b block) bool {
		return b.parent == at && b.slot > dependentSlot
	}) || root == s.Head().Root
}

// BidFitsHead reports whether a proposer that follows this fork choice could take the bid.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/p2p-interface.md#new-is_bid_compatible_with_head
func (s *Store) BidFitsHead(bid *izar.ExecutionPayloadBid) bool {
	node := s.Head()
	i := s.indices[node.Root]
	head := &s.blocks[i]
	onParentPayload := bid.ParentBlockHash == head.parentHash
	if head.parent >= 0 && bid.ParentBlockRoot == s.blocks[head.parent].root && onParentPayload {
		// A proposer builds on the head's parent only to reorg the head.
		return head.slot+1 == bid.Slot && (!head.attestTimely || s.isProposerEquivocation(i))
	}
	if bid.ParentBlockRoot != node.Root {
		return false
	}
	if s.ShouldBuildOnFull(node, bid.Slot) {
		return bid.ParentBlockHash == head.blockHash
	}
	return onParentPayload
}
