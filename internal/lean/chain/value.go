package chain

import (
	"bytes"
	"slices"

	"github.com/geanlabs/gean/internal/lean/transition"
	"github.com/geanlabs/gean/internal/lean/types"
)

// tier is the most that votes do for a chain. More is better.
type tier int

const (
	adds      tier = iota + 1 // brings votes for a target or a head
	settles                   // gives a head two thirds of the latest votes
	justifies                 // gives a target two thirds of the votes
	finalizes                 // also finalizes the source
)

// value says how much votes are worth to a chain. Its zero value is worth nothing.
type value struct {
	tier  tier
	order [4]uint64     // decides within a tier, first number first
	votes types.Bitlist // who has not voted for the target yet
	heads types.Bitlist // whose latest vote is for another head
}

func (v value) compare(other value) int {
	if v.tier != other.tier {
		return int(v.tier - other.tier)
	}
	return slices.Compare(v.order[:], other.order[:])
}

// recentBlocks is how many blocks from the head back votes for a head still matter. Votes for one before
// those are settled by the votes for the blocks after it.
const recentBlocks = 3

// outlook is what a chain comes to with votes that are to be in its next blocks.
type outlook struct {
	state     *types.State // after the head
	head      types.Checkpoint
	finalized types.Slot
	justified map[types.Slot]bool          // since the state
	votes     map[types.Root]types.Bitlist // for each target that is not justified
	recent    []types.Root                 // the last blocks
	latest    votePool                     // the votes that the last blocks have
}

func (c *Chain) outlook() (*outlook, error) {
	state, err := c.state(c.head)
	if err != nil {
		return nil, err
	}
	o := &outlook{
		state:     state,
		head:      types.Checkpoint{Root: c.head, Slot: c.blocks[c.head].Slot},
		finalized: state.LatestFinalized.Slot,
		justified: make(map[types.Slot]bool),
	}
	if o.votes, err = transition.UnpackVotes(state); err != nil {
		return nil, err
	}
	for b := c.blocks[c.head]; b != nil && len(o.recent) < recentBlocks; b = c.blocks[b.Parent] {
		o.recent = append(o.recent, b.Root)
		content, err := c.store.Block(b.Root)
		if err != nil {
			return nil, err
		}
		if content == nil {
			break // the chain starts here
		}
		if err := countVotes(&o.latest, content); err != nil {
			return nil, err
		}
	}
	return o, nil
}

func (o *outlook) isJustified(slot types.Slot) bool {
	if slot <= o.finalized || o.justified[slot] {
		return true
	}
	// The state does not track the slots from its block on, which no votes have justified yet.
	justified, err := transition.IsJustified(o.state, slot)
	return err == nil && justified
}

func (o *outlook) onChain(c types.Checkpoint) bool {
	if c.Slot == o.head.Slot {
		return c.Root == o.head.Root
	}
	return c.Root != (types.Root{}) && c.Slot < o.head.Slot && o.state.HistoricalBlockHashes[c.Slot] == c.Root
}

// value returns what the votes of voters for v are worth. Votes for a target that is justified already are
// worth something still: they count for the head.
func (o *outlook) value(v vote, voters []types.ValidatorIndex) value {
	data := v.data
	// Validators vote for genesis until there is something else, which justifies nothing.
	genesis := data.Source.Slot == 0 && data.Target.Slot == 0
	if !o.isJustified(data.Source.Slot) || !o.onChain(data.Source) || !o.onChain(data.Target) || !o.onChain(data.Head) ||
		!genesis && !transition.IsJustifiable(data.Target.Slot, o.finalized) {
		return value{}
	}
	validators := len(o.state.Validators)
	worth := value{votes: types.NewBitlist(validators), heads: types.NewBitlist(validators)}
	settled := !genesis && o.isJustified(data.Target.Slot)
	recent := slices.Contains(o.recent, data.Head.Root)
	for _, i := range voters {
		if !settled && !o.votes[data.Target.Root].Get(int(i)) { //nolint:gosec // the pools have only votes of validators
			worth.votes.Set(int(i)) //nolint:gosec // as above
		}
		if last := o.latest.of(i); recent && v.replaces(last) && (last.data == nil || last.data.Head.Root != data.Head.Root) {
			worth.heads.Set(int(i)) //nolint:gosec // as above
		}
	}
	votes, heads := worth.votes.Count(), worth.heads.Count()
	if votes == 0 && heads == 0 {
		return value{}
	}

	before := 0
	for _, head := range o.latest.heads() {
		if head == data.Head.Root {
			before++
		}
	}
	target, slot := uint64(data.Target.Slot), uint64(data.Slot)
	switch {
	case !genesis && votes > 0 && transition.IsSupermajority(o.votes[data.Target.Root].Count()+votes, validators):
		worth.tier = justifies
		if transition.CanFinalize(data, o.finalized) {
			worth.tier = finalizes
		}
		worth.order = [4]uint64{target, slot, uint64(heads), uint64(votes)} //nolint:gosec // counts
	case !transition.IsSupermajority(before, validators) && transition.IsSupermajority(before+heads, validators):
		worth.tier = settles
		worth.order = [4]uint64{slot, uint64(heads)} //nolint:gosec // a count
	default:
		worth.tier = adds
		worth.order = [4]uint64{uint64(votes), uint64(heads), target, slot} //nolint:gosec // counts
	}
	return worth
}

// include takes votes for v, of which value has returned worth, into the outlook.
func (o *outlook) include(v vote, worth value) {
	o.latest.count(v, worth.heads.Indices())
	target := v.data.Target
	if worth.tier >= justifies {
		o.justified[target.Slot] = true
		delete(o.votes, target.Root)
		if worth.tier == finalizes {
			o.finalized = v.data.Source.Slot
		}
		return
	}
	if o.votes[target.Root] == nil {
		o.votes[target.Root] = types.NewBitlist(len(o.state.Validators))
	}
	for _, i := range worth.votes.Indices() {
		o.votes[target.Root].Set(int(i)) //nolint:gosec // an index of a bitlist
	}
}

// better reports whether votes for a, worth more, go before those for b. Without a difference the root
// decides, so that the same votes always make the same block.
func better(a types.Root, worth value, b types.Root, other value) bool {
	if order := worth.compare(other); order != 0 {
		return order > 0
	}
	return worth.tier > 0 && bytes.Compare(a[:], b[:]) < 0
}
