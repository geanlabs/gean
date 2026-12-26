package transition

import (
	"bytes"
	"fmt"
	"maps"
	"math"
	"slices"

	"github.com/geanlabs/gean/internal/lean/types"
)

// processAttestations counts a block's votes. A target that two thirds of the validators vote for
// is justified, and its source is finalized if no slot between them could have been justified.
func processAttestations(state *types.State, attestations []types.AggregatedAttestation) error {
	distinct := make(map[types.AttestationData]struct{})
	for i := range attestations {
		distinct[attestations[i].Data] = struct{}{}
	}
	if len(distinct) > types.MaxAttestationsData {
		return fmt.Errorf("%w: %d, at most %d", ErrTooManyVotes, len(distinct), types.MaxAttestationsData)
	}
	votes, err := UnpackVotes(state)
	if err != nil {
		return err
	}

	validators := len(state.Validators)
	for i := range attestations {
		data := &attestations[i].Data
		if fault, err := CheckVote(state, data); err != nil {
			return err
		} else if fault != "" {
			continue
		}
		voters := attestations[i].AggregationBits.Indices()
		if len(voters) == 0 {
			return ErrNoVoters
		}
		if last := voters[len(voters)-1]; uint64(last) >= uint64(validators) {
			return fmt.Errorf("%w: %d of %d", ErrUnknownVoter, last, validators)
		}

		target := votes[data.Target.Root]
		if target == nil {
			target = types.NewBitlist(validators)
			votes[data.Target.Root] = target
		}
		for _, v := range voters {
			target.Set(int(v)) //nolint:gosec // below the number of validators
		}
		if !IsSupermajority(target.Count(), validators) {
			continue
		}

		// Targets may come in any order, so an earlier one does not take the checkpoint back.
		if data.Target.Slot > state.LatestJustified.Slot {
			state.LatestJustified = data.Target
		}
		state.JustifiedSlots.Set(int(data.Target.Slot - state.LatestFinalized.Slot - 1)) //nolint:gosec // CheckVote found it in the list
		delete(votes, data.Target.Root)
		if CanFinalize(data, state.LatestFinalized.Slot) {
			finalize(state, data.Source, votes)
		}
	}
	packVotes(state, votes)
	return nil
}

// IsSupermajority reports whether votes are at least two thirds of validators.
func IsSupermajority(votes, validators int) bool { return 3*votes >= 2*validators }

// Fault is why a vote does not count towards justification. A block may still carry the vote.
type Fault string

const (
	SourceNotJustified     Fault = "source_not_justified"
	TargetAlreadyJustified Fault = "target_already_justified"
	NotOnChain             Fault = "not_on_chain"
	TargetNotAfterSource   Fault = "target_not_after_source"
	TargetNotJustifiable   Fault = "target_not_justifiable"
)

// CheckVote returns why data does not count in state, or "" if it does. An error means that no
// block may carry it.
func CheckVote(state *types.State, data *types.AttestationData) (Fault, error) {
	if justified, err := IsJustified(state, data.Source.Slot); err != nil {
		return "", err
	} else if !justified {
		return SourceNotJustified, nil
	}
	if justified, err := IsJustified(state, data.Target.Slot); err != nil {
		return "", err
	} else if justified {
		return TargetAlreadyJustified, nil
	}
	switch {
	case !onChain(state, data.Source), !onChain(state, data.Target), !onChain(state, data.Head):
		return NotOnChain, nil
	case data.Target.Slot <= data.Source.Slot:
		return TargetNotAfterSource, nil
	case !IsJustifiable(data.Target.Slot, state.LatestFinalized.Slot):
		return TargetNotJustifiable, nil
	}
	return "", nil
}

// IsJustified reports whether slot is justified in state: all are up to the finalized one. A slot
// that state does not track yet, as it is not in the past of its latest block, is an error.
func IsJustified(state *types.State, slot types.Slot) (bool, error) {
	finalized := state.LatestFinalized.Slot
	if slot <= finalized {
		return true, nil
	}
	i, tracked := uint64(slot-finalized-1), state.JustifiedSlots.Len()
	if i >= uint64(tracked) { //nolint:gosec // a length is not negative
		return false, fmt.Errorf("%w: %d, finalized %d and %d after it", ErrSlotNotTracked, slot, finalized, tracked)
	}
	return state.JustifiedSlots.Get(int(i)), nil //nolint:gosec // below the length
}

// onChain reports whether state's chain has the block of c at its slot.
func onChain(state *types.State, c types.Checkpoint) bool {
	return c.Root != (types.Root{}) && uint64(c.Slot) < uint64(len(state.HistoricalBlockHashes)) &&
		state.HistoricalBlockHashes[c.Slot] == c.Root
}

// IsJustifiable reports whether votes may justify slot while finalized is the latest finalized
// slot. Only some may, further apart the longer finality takes, so that votes meet on the same one:
// those at most 5 after it, or n*n or n*(n+1) after it.
func IsJustifiable(slot, finalized types.Slot) bool {
	if slot < finalized {
		return false
	}
	delta := uint64(slot - finalized)
	// n*n <= n*(n+1) < (n+1)*(n+1), so the root of either, rounded down, is n. A float can round the
	// root of another large number up, but only to a number whose square is not delta either.
	n := uint64(math.Sqrt(float64(delta)))
	return delta <= 5 || delta == n*n || delta == n*(n+1)
}

// CanFinalize reports whether justifying the target of data finalizes its source, while finalized is the
// latest finalized slot.
func CanFinalize(data *types.AttestationData, finalized types.Slot) bool {
	if data.Source.Slot <= finalized {
		return false
	}
	for slot := data.Source.Slot + 1; slot < data.Target.Slot; slot++ {
		if IsJustifiable(slot, finalized) {
			return false
		}
	}
	return true
}

// finalize makes c the finalized checkpoint, and drops the votes for targets that are not after it.
func finalize(state *types.State, c types.Checkpoint, votes map[types.Root]types.Bitlist) {
	passed := int(c.Slot - state.LatestFinalized.Slot) //nolint:gosec // both are in the state's history
	state.JustifiedSlots = state.JustifiedSlots.Resize(passed, state.JustifiedSlots.Len()-passed)
	state.LatestFinalized = c

	after := make(map[types.Root]struct{})
	for _, root := range state.HistoricalBlockHashes[c.Slot+1:] {
		after[root] = struct{}{}
	}
	maps.DeleteFunc(votes, func(root types.Root, _ types.Bitlist) bool {
		_, ok := after[root]
		return !ok
	})
}

// UnpackVotes returns which validators voted for each of state's targets.
func UnpackVotes(state *types.State) (map[types.Root]types.Bitlist, error) {
	validators := len(state.Validators)
	if validators == 0 {
		return nil, ErrNoValidators
	}
	if got, want := state.JustificationsValidators.Len(), len(state.JustificationsRoots)*validators; got != want {
		return nil, fmt.Errorf("%w: %d votes, not %d", ErrVotesMisaligned, got, want)
	}
	votes := make(map[types.Root]types.Bitlist, len(state.JustificationsRoots))
	for i, root := range state.JustificationsRoots {
		if root == (types.Root{}) {
			return nil, ErrZeroTarget
		}
		votes[root] = state.JustificationsValidators.Resize(i*validators, validators)
	}
	return votes, nil
}

// packVotes is the inverse of UnpackVotes.
func packVotes(state *types.State, votes map[types.Root]types.Bitlist) {
	validators := len(state.Validators)
	state.JustificationsRoots = slices.SortedFunc(maps.Keys(votes), func(a, b types.Root) int {
		return bytes.Compare(a[:], b[:])
	})
	state.JustificationsValidators = types.NewBitlist(len(votes) * validators)
	for i, root := range state.JustificationsRoots {
		for _, v := range votes[root].Indices() {
			state.JustificationsValidators.Set(i*validators + int(v)) //nolint:gosec // below the number of validators
		}
	}
}
