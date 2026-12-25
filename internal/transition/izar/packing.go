package izar

import (
	"cmp"
	"slices"

	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// Operations is what a proposer may choose from. All of it has passed the gossip checks.
type Operations struct {
	ProposerSlashings []*izar.ProposerSlashing
	AttesterSlashings []*izar.AttesterSlashing
	// Attestations has the votes by what they are for, and no attester twice for the same.
	Attestations map[izar.AttestationData][]*izar.SingleAttestation
}

// Packed counts the attesters' signatures that Pack dealt with.
type Packed struct {
	// Eligible are of the votes that the block could have and that pay, and Selected of those in it.
	Eligible, Selected SignatureCounts
	// Cut is whether the block was full before all votes were looked at, so that there may be more eligible ones.
	Cut bool
	// Slashings are of the attester slashings in it, which leave room for Limit votes.
	Slashings, Limit uint64
}

// SignatureCounts are of votes by the part of the attesting set that their attester is in.
type SignatureCounts struct{ Core, Orbit uint64 }

func (s *SignatureCounts) add(inOrbit bool) {
	if inOrbit {
		s.Orbit++
	} else {
		s.Core++
	}
}

// Pack puts the operations in a block body that pay best within the block's limits. The state is the
// one the block is on, brought forward to its slot, with the parent's payload applied if the block
// builds on it. The caller verifies the signatures: a key may be another in this state than in the one
// that a vote was checked with.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/validator.md#constructing-the-beaconblockbody
func Pack(c *types.Config, s *izar.BeaconState, body *izar.BeaconBlockBody, operations *Operations) (Packed, error) {
	slashed := map[types.ValidatorIndex]bool{}
	body.ProposerSlashings = packProposerSlashings(c, s, operations.ProposerSlashings, slashed)
	body.AttesterSlashings = packAttesterSlashings(c, s, operations.AttesterSlashings, slashed)
	var packed Packed
	for i := range body.AttesterSlashings {
		packed.Slashings += 2 * uint64(len(body.AttesterSlashings[i].Attestation1.AttestingIndices))
	}
	packed.Limit = c.MaxAttestationSignaturesPerBlock - packed.Slashings
	var err error
	body.Attestations, err = packAttestations(c, s, operations.Attestations, &packed)
	return packed, err
}

func packProposerSlashings(c *types.Config, s *izar.BeaconState, all []*izar.ProposerSlashing,
	slashed map[types.ValidatorIndex]bool) []izar.ProposerSlashing {
	var packed []izar.ProposerSlashing
	for _, slashing := range all {
		proposer := slashing.SignedHeader1.Message.ProposerIndex
		if uint64(len(packed)) == c.MaxProposerSlashings {
			break
		}
		if !slashed[proposer] && CheckProposerSlashing(c, s, slashing) == nil {
			slashed[proposer] = true
			packed = append(packed, *slashing)
		}
	}
	return packed
}

// packAttesterSlashings keeps only the attesters that each slashing can still slash, in slashings of at
// most half of the signatures that a block may spend on them.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/validator.md#attester-slashings
func packAttesterSlashings(c *types.Config, s *izar.BeaconState, all []*izar.AttesterSlashing,
	slashed map[types.ValidatorIndex]bool) []izar.AttesterSlashing {
	var packed []izar.AttesterSlashing
	left := c.MaxAttesterSlashingSignaturesPerBlock / 2
	for _, slashing := range all {
		slashable, err := CheckAttesterSlashing(c, s, slashing)
		if err != nil {
			continue
		}
		slashable = slices.DeleteFunc(slashable, func(index types.ValidatorIndex) bool { return slashed[index] })
		slashable = slashable[:min(uint64(len(slashable)), left)]
		if len(slashable) == 0 {
			continue
		}
		if uint64(len(packed)) == c.MaxAttesterSlashingsIzar {
			break
		}
		left -= uint64(len(slashable))
		for _, index := range slashable {
			slashed[index] = true
		}
		packed = append(packed, izar.AttesterSlashing{
			Attestation1: only(&slashing.Attestation1, slashable), Attestation2: only(&slashing.Attestation2, slashable),
		})
	}
	return packed
}

// only returns an attestation with some of its attesters.
func only(attestation *izar.IndexedAttestation, indices []types.ValidatorIndex) izar.IndexedAttestation {
	kept := izar.IndexedAttestation{AttestingIndices: indices, Data: attestation.Data}
	for i, index := range attestation.AttestingIndices {
		if _, ok := slices.BinarySearch(indices, index); ok {
			kept.Signature = append(kept.Signature, attestation.Signature[i])
		}
	}
	return kept
}

// voteGroup is the votes for the same data that a block can have.
type voteGroup struct {
	data  izar.AttestationData
	flags types.ParticipationFlags
	// tier is lower for votes that pay more.
	tier  int
	votes []*izar.SingleAttestation
	// committees are of the data's slot, and orbit of its epoch.
	committees [][]types.ValidatorIndex
	orbit      []types.ValidatorIndex
}

// packAttestations differs from the spec's compute_block_attestations in that it orders the votes
// itself, by the priorities that the spec gives below it.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/validator.md#attestations
func packAttestations(c *types.Config, s *izar.BeaconState, all map[izar.AttestationData][]*izar.SingleAttestation,
	counts *Packed) ([]izar.Attestation, error) {
	previous, current := getPreviousEpoch(c, s), getCurrentEpoch(c, s)
	participation := map[types.Epoch][]types.ParticipationFlags{
		previous: slices.Clone(s.PreviousEpochParticipation), current: slices.Clone(s.CurrentEpochParticipation),
	}
	// earns reports whether a vote brings its attester a flag.
	earns := func(g *voteGroup, vote *izar.SingleAttestation) bool {
		return g.flags&^participation[g.data.Target.Epoch][vote.AttesterIndex] != 0
	}
	committees := map[types.Slot][][]types.ValidatorIndex{}
	var groups []*voteGroup
	for data, votes := range all {
		epoch := data.Target.Epoch
		if epoch != previous && epoch != current || epoch != ComputeEpochAtSlot(c, data.Slot) ||
			uint64(data.Slot)+c.MinAttestationInclusionDelay > uint64(s.Slot) || data.Index >= 2 {
			continue
		}
		delay := uint64(s.Slot - data.Slot)
		flags, err := getAttestationParticipationFlagIndices(c, s, &data, delay, s.LatestBlockHeader.Slot)
		if err != nil {
			continue // It is of another chain.
		}
		set, err := GetAttestingSet(s, epoch)
		if err != nil {
			return nil, err
		}
		if committees[data.Slot] == nil {
			if committees[data.Slot], err = GetBeaconCommittees(c, s, data.Slot); err != nil {
				return nil, err
			}
		}
		g := &voteGroup{data: data, flags: flags, committees: committees[data.Slot], orbit: set.Orbit}
		for _, vote := range votes {
			if uint64(vote.CommitteeIndex) < uint64(len(g.committees)) &&
				slices.Contains(g.committees[vote.CommitteeIndex], vote.AttesterIndex) && earns(g, vote) {
				g.votes = append(g.votes, vote)
			}
		}
		switch {
		case delay == 1:
		case delay <= transition.IntegerSquareroot(c.SlotsPerEpoch):
			g.tier = 1
		case epoch == previous:
			g.tier = 2
		default:
			g.tier = 3
		}
		if len(g.votes) > 0 {
			groups = append(groups, g)
		}
	}
	slices.SortFunc(groups, func(a, b *voteGroup) int {
		return cmp.Or(cmp.Compare(a.tier, b.tier), cmp.Compare(b.data.Slot, a.data.Slot), cmp.Compare(len(b.votes), len(a.votes)),
			slices.Compare(a.data.BeaconBlockRoot[:], b.data.BeaconBlockRoot[:]))
	})

	var packed []izar.Attestation
	budget, orbitBudget := counts.Limit, c.MaxOrbitAttestationSignaturesPerBlock
	for _, g := range groups {
		if uint64(len(packed)) == c.MaxAttestationsIzar || budget == 0 {
			counts.Cut = true
			break
		}
		var chosen []*izar.SingleAttestation
		for _, vote := range g.votes {
			if budget == 0 {
				counts.Cut = true
				break
			}
			// An earlier group may have a vote of the same attester.
			if !earns(g, vote) {
				continue
			}
			_, inOrbit := slices.BinarySearch(g.orbit, vote.AttesterIndex)
			counts.Eligible.add(inOrbit)
			if inOrbit && orbitBudget == 0 {
				continue
			}
			counts.Selected.add(inOrbit)
			budget--
			if inOrbit {
				orbitBudget--
			}
			participation[g.data.Target.Epoch][vote.AttesterIndex] |= g.flags
			chosen = append(chosen, vote)
		}
		if len(chosen) > 0 {
			packed = append(packed, computeAttestationFromGroup(c, g, chosen))
		}
	}
	return packed, nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/validator.md#attestations
func computeAttestationFromGroup(c *types.Config, g *voteGroup, votes []*izar.SingleAttestation) izar.Attestation {
	slices.SortFunc(votes, func(a, b *izar.SingleAttestation) int { return cmp.Compare(a.AttesterIndex, b.AttesterIndex) })
	attestation := izar.Attestation{Data: g.data, CommitteeBits: make([]byte, (c.MaxCommitteesPerSlot+7)/8)}
	attests := map[types.ValidatorIndex]bool{}
	for _, vote := range votes {
		attests[vote.AttesterIndex] = true
		transition.SetBit(attestation.CommitteeBits, uint64(vote.CommitteeIndex), true)
		attestation.Signature = append(attestation.Signature, vote.Signature)
	}
	var bits []bool
	for _, index := range getCommitteeIndices(attestation.CommitteeBits) {
		for _, member := range g.committees[index] {
			bits = append(bits, attests[member])
		}
	}
	bits = append(bits, true) // This marks the end.
	attestation.AggregationBits = make([]byte, (len(bits)+7)/8)
	for i, set := range bits {
		transition.SetBit(attestation.AggregationBits, uint64(i), set) //nolint:gosec // It is an index.
	}
	return attestation
}
