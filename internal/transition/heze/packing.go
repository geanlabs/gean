package heze

import (
	"cmp"
	"math/bits"
	"slices"

	"github.com/geanlabs/gean/internal/core/crypto/bls"
	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// Operations is what a proposer may choose from. All of it has passed the gossip checks.
type Operations struct {
	ProposerSlashings []*heze.ProposerSlashing
	AttesterSlashings []*heze.AttesterSlashing
	Exits             []*heze.SignedVoluntaryExit
	CredentialChanges []*heze.SignedBLSToExecutionChange
	// Aggregates are of one committee each, and no two of Votes are of one validator and epoch.
	Aggregates []*heze.Attestation
	Votes      []*heze.SingleAttestation
	// PayloadVotes, SyncMessages and Contributions of a slot other than the one before the block's are left out.
	PayloadVotes  []*heze.PayloadAttestationMessage
	SyncMessages  []*heze.SyncCommitteeMessage
	Contributions []*heze.SyncCommitteeContribution
}

// trusting is for signatures that are verified already.
func trusting([]types.BLSPubkey, types.Root, types.BLSSignature) error { return nil }

// Pack puts the operations in the body of a block on a parent. The state is the one the block is on, brought forward to
// its slot, with the parent's payload applied if the block builds on it. Pack changes it, as it tries each operation
// there.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/validator.md#constructing-the-beaconblockbody
func Pack(c *types.Config, cache *CommitteeCache, s *heze.BeaconState, parent types.Root, body *heze.BeaconBlockBody, operations *Operations) error {
	p, err := NewBlockProcessor(c, cache, s, trusting)
	if err != nil {
		return err
	}
	parentSlot := s.LatestBlockHeader.Slot
	// The transition finds the parent in the header of the block itself.
	s.LatestBlockHeader.ParentRoot = parent
	body.ProposerSlashings = pack(operations.ProposerSlashings, c.MaxProposerSlashings, p.ProcessProposerSlashing)
	if getCurrentEpoch(c, s) < c.AttesterSlashingsDisabledEpoch {
		body.AttesterSlashings = pack(operations.AttesterSlashings, c.MaxAttesterSlashingsElectra, p.ProcessAttesterSlashing)
	}
	if body.Attestations, err = p.packAttestations(operations, parentSlot); err != nil {
		return err
	}
	body.VoluntaryExits = pack(operations.Exits, c.MaxVoluntaryExits, p.ProcessVoluntaryExit)
	body.BLSToExecutionChanges = pack(operations.CredentialChanges, c.MaxBLSToExecutionChanges, p.ProcessBLSToExecutionChange)
	if body.PayloadAttestations, err = p.packPayloadVotes(operations.PayloadVotes); err != nil {
		return err
	}
	body.SyncAggregate, err = packSyncAggregate(c, s, parent, operations)
	return err
}

// pack returns the operations that a block can have after those before them.
func pack[T any](operations []*T, limit uint64, process func(*T) error) []T {
	var packed []T
	for _, operation := range operations {
		if uint64(len(packed)) == limit {
			break
		}
		if process(operation) == nil {
			packed = append(packed, *operation)
		}
	}
	return packed
}

// part is the votes of one committee for the same data.
type part struct {
	bits       []byte
	signatures [][96]byte
}

func newPart(size int) *part { return &part{bits: make([]byte, (size+7)/8)} }

// add takes a signature of the voters whose bits are set, unless it has the vote of one of them already.
func (p *part) add(voters []byte, signature types.BLSSignature) {
	for i := range p.bits {
		if p.bits[i]&voters[i] != 0 {
			return
		}
	}
	for i := range p.bits {
		p.bits[i] |= voters[i]
	}
	p.signatures = append(p.signatures, signature)
}

// addVotes adds the votes of single members of a committee.
func (p *part) addVotes(committee []types.ValidatorIndex, votes map[types.ValidatorIndex]*heze.SingleAttestation) {
	for position, member := range committee {
		if vote := votes[member]; vote != nil {
			voter := make([]byte, len(p.bits))
			transition.SetBit(voter, uint64(position), true) //nolint:gosec // It is an index.
			p.add(voter, vote.Signature)
		}
	}
}

func count(b []byte) int {
	total := 0
	for _, x := range b {
		total += bits.OnesCount8(x)
	}
	return total
}

// voters returns the bits of an attestation of one committee without the one that marks their end, or nil if they are
// not as many as the committee has members.
func voters(attestation *heze.Attestation, committee []types.ValidatorIndex) []byte {
	size := uint64(len(committee))
	if transition.BitlistLen(attestation.AggregationBits) != size {
		return nil
	}
	cleared := slices.Clone(attestation.AggregationBits)
	transition.SetBit(cleared, size, false)
	return cleared[:(size+7)/8]
}

// join returns the attestation of the parts of the committees of a slot, without a signature. It is nil if nobody votes.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/electra/validator.md#attestations
func join(c *types.Config, data *izar.AttestationData, committees [][]types.ValidatorIndex, parts map[uint64]*part) (*heze.Attestation, [][96]byte) {
	attestation := &heze.Attestation{Data: *data, CommitteeBits: make([]byte, (c.MaxCommitteesPerSlot+7)/8)}
	var signatures [][96]byte
	var members []bool
	for index, committee := range committees {
		part := parts[uint64(index)] //nolint:gosec // It is an index.
		if part == nil || len(part.signatures) == 0 {
			continue
		}
		transition.SetBit(attestation.CommitteeBits, uint64(index), true) //nolint:gosec // It is an index.
		for position := range committee {
			members = append(members, transition.Bit(part.bits, uint64(position))) //nolint:gosec // It is an index.
		}
		signatures = append(signatures, part.signatures...)
	}
	if len(signatures) == 0 {
		return nil, nil
	}
	members = append(members, true) // This marks the end.
	attestation.AggregationBits = make([]byte, (len(members)+7)/8)
	for i, set := range members {
		transition.SetBit(attestation.AggregationBits, uint64(i), set) //nolint:gosec // It is an index.
	}
	return attestation, signatures
}

// Aggregate returns the aggregate of the votes of a committee for the same data, given all committees of the slot. It is
// nil if there are none.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/electra/validator.md#construct-aggregate
func Aggregate(c *types.Config, data *izar.AttestationData, committees [][]types.ValidatorIndex, index types.CommitteeIndex,
	votes []*heze.SingleAttestation) (*heze.Attestation, error) {
	byVoter := map[types.ValidatorIndex]*heze.SingleAttestation{}
	for _, vote := range votes {
		if vote.Data == *data && vote.CommitteeIndex == index {
			byVoter[vote.AttesterIndex] = vote
		}
	}
	if uint64(index) >= uint64(len(committees)) {
		return nil, nil
	}
	one := newPart(len(committees[index]))
	one.addVotes(committees[index], byVoter)
	attestation, signatures := join(c, data, committees, map[uint64]*part{uint64(index): one})
	if attestation == nil {
		return nil, nil
	}
	var err error
	attestation.Signature, err = bls.AggregateSignatures(signatures)
	return attestation, err
}

type candidate struct {
	attestation *heze.Attestation
	signatures  [][96]byte
	attesters   []types.ValidatorIndex
	flags       types.ParticipationFlags
	pays        types.Gwei
}

// packAttestations takes, one after another, the attestation that pays the most after those before it.
func (p *BlockProcessor) packAttestations(operations *Operations, parentSlot types.Slot) ([]heze.Attestation, error) {
	c, s := p.config, p.state
	type votes struct {
		aggregates map[uint64][]*heze.Attestation
		single     map[uint64]map[types.ValidatorIndex]*heze.SingleAttestation
	}
	byData := map[izar.AttestationData]*votes{}
	of := func(data *izar.AttestationData) *votes {
		if byData[*data] == nil {
			byData[*data] = &votes{map[uint64][]*heze.Attestation{}, map[uint64]map[types.ValidatorIndex]*heze.SingleAttestation{}}
		}
		return byData[*data]
	}
	for _, aggregate := range operations.Aggregates {
		for index := range 8 * uint64(len(aggregate.CommitteeBits)) {
			if transition.Bit(aggregate.CommitteeBits, index) {
				v := of(&aggregate.Data)
				v.aggregates[index] = append(v.aggregates[index], aggregate)
				break
			}
		}
	}
	for _, vote := range operations.Votes {
		v, index := of(&vote.Data), uint64(vote.CommitteeIndex)
		if v.single[index] == nil {
			v.single[index] = map[types.ValidatorIndex]*heze.SingleAttestation{}
		}
		v.single[index][vote.AttesterIndex] = vote
	}

	var candidates []*candidate
	for data, votes := range byData {
		epoch := data.Target.Epoch
		if epoch != getPreviousEpoch(c, s) && epoch != getCurrentEpoch(c, s) || epoch != computeEpochAtSlot(c, data.Slot) ||
			uint64(data.Slot)+c.MinAttestationInclusionDelay > uint64(s.Slot) || data.Index >= 2 {
			continue
		}
		sameSlot, err := isAttestationSameSlot(c, s, &data)
		if err != nil {
			return nil, err
		}
		flags, err := getAttestationParticipationFlags(c, s, &data, sameSlot, parentSlot)
		if err != nil {
			continue // It is of another chain.
		}
		committees, parts := p.getCommittees(epoch).OfSlot(data.Slot), map[uint64]*part{}
		for i, committee := range committees {
			index, one := uint64(i), newPart(len(committee)) //nolint:gosec // It is an index.
			aggregates := votes.aggregates[index]
			slices.SortFunc(aggregates, func(a, b *heze.Attestation) int { return count(b.AggregationBits) - count(a.AggregationBits) })
			for _, aggregate := range aggregates {
				if voters := voters(aggregate, committee); voters != nil {
					one.add(voters, aggregate.Signature)
				}
			}
			one.addVotes(committee, votes.single[index])
			parts[index] = one
		}
		joined := &candidate{flags: flags}
		if joined.attestation, joined.signatures = join(c, &data, committees, parts); joined.attestation == nil {
			continue
		}
		if joined.attesters, err = p.getCommittees(epoch).GetAttestingIndices(joined.attestation); err != nil {
			return nil, err
		}
		joined.pays = p.pays(joined)
		candidates = append(candidates, joined)
	}

	order := func(a, b *candidate) int {
		return cmp.Or(cmp.Compare(b.pays, a.pays), cmp.Compare(b.attestation.Data.Slot, a.attestation.Data.Slot),
			slices.Compare(a.attestation.Data.BeaconBlockRoot[:], b.attestation.Data.BeaconBlockRoot[:]))
	}
	var packed []heze.Attestation
	for uint64(len(packed)) < c.MaxAttestationsElectra && len(candidates) > 0 {
		slices.SortFunc(candidates, order)
		best := candidates[0]
		// What was packed since may have the votes already. An attestation only ever pays less than before.
		if now := p.pays(best); now != best.pays {
			best.pays = now
			continue
		}
		if best.pays == 0 {
			break
		}
		candidates = candidates[1:]
		if err := p.ProcessAttestation(best.attestation, parentSlot); err != nil {
			return nil, err
		}
		signature, err := bls.AggregateSignatures(best.signatures)
		if err != nil {
			return nil, err
		}
		best.attestation.Signature = signature
		packed = append(packed, *best.attestation)
	}
	return packed, nil
}

// pays returns what an attestation is worth to the proposer, relative to others.
func (p *BlockProcessor) pays(a *candidate) types.Gwei {
	participation := p.state.PreviousEpochParticipation
	if a.attestation.Data.Target.Epoch == getCurrentEpoch(p.config, p.state) {
		participation = p.state.CurrentEpochParticipation
	}
	total := types.Gwei(0)
	for _, attester := range a.attesters {
		increments := p.state.Validators[attester].EffectiveBalance / p.config.EffectiveBalanceIncrement
		for flag, weight := range participationFlagWeights {
			if (a.flags&^participation[attester])>>flag&1 == 1 {
				total += increments * weight
			}
		}
	}
	return total
}

// packPayloadVotes prefers what more members of the payload timeliness committee say.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/validator.md#payload-attestations
func (p *BlockProcessor) packPayloadVotes(votes []*heze.PayloadAttestationMessage) ([]heze.PayloadAttestation, error) {
	c, s := p.config, p.state
	if s.Slot == 0 {
		return nil, nil
	}
	committee, _ := PTC(c, s, s.Slot-1)
	byData := map[izar.PayloadAttestationData]*part{}
	for _, vote := range votes {
		for seat, member := range committee {
			if member != vote.ValidatorIndex {
				continue
			}
			if byData[vote.Data] == nil {
				byData[vote.Data] = newPart(len(committee))
			}
			voter := make([]byte, (len(committee)+7)/8)
			transition.SetBit(voter, uint64(seat), true) //nolint:gosec // It is an index.
			byData[vote.Data].add(voter, vote.Signature)
		}
	}
	var attestations []*heze.PayloadAttestation
	for data, part := range byData {
		signature, err := bls.AggregateSignatures(part.signatures)
		if err != nil {
			return nil, err
		}
		attestations = append(attestations, &heze.PayloadAttestation{AggregationBits: part.bits, Data: data, Signature: signature})
	}
	slices.SortFunc(attestations, func(a, b *heze.PayloadAttestation) int {
		return cmp.Or(count(b.AggregationBits)-count(a.AggregationBits), slices.Compare(a.Signature[:], b.Signature[:]))
	})
	return pack(attestations, c.MaxPayloadAttestations, p.ProcessPayloadAttestation), nil
}

// addMessages adds the messages of single validators. One signs once for each of its places among the keys.
func (p *part) addMessages(s *heze.BeaconState, keys []types.BLSPubkey, slot types.Slot, block types.Root, messages []*heze.SyncCommitteeMessage) {
	signatures := map[types.BLSPubkey]types.BLSSignature{}
	for _, message := range messages {
		if message.Slot == slot && message.BeaconBlockRoot == block && uint64(message.ValidatorIndex) < uint64(len(s.Validators)) {
			signatures[s.Validators[message.ValidatorIndex].Pubkey] = message.Signature
		}
	}
	for position, key := range keys {
		if signature, ok := signatures[key]; ok {
			voter := make([]byte, len(p.bits))
			transition.SetBit(voter, uint64(position), true) //nolint:gosec // It is an index.
			p.add(voter, signature)
		}
	}
}

// Contribute returns the contribution of the messages from one part of the sync committee, or nil if there are none.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/altair/validator.md#construct-sync-committee-contribution
func Contribute(c *types.Config, s *heze.BeaconState, slot types.Slot, block types.Root, index uint64,
	messages []*heze.SyncCommitteeMessage) (*heze.SyncCommitteeContribution, error) {
	keys := SyncSubcommittee(c, s, slot, index)
	one := newPart(len(keys))
	one.addMessages(s, keys, slot, block, messages)
	if len(one.signatures) == 0 {
		return nil, nil
	}
	signature, err := bls.AggregateSignatures(one.signatures)
	return &heze.SyncCommitteeContribution{
		Slot: slot, BeaconBlockRoot: block, SubcommitteeIndex: index, AggregationBits: one.bits, Signature: signature,
	}, err
}

// NoSyncAggregate returns the aggregate of a sync committee of which nobody took part.
func NoSyncAggregate(c *types.Config) heze.SyncAggregate {
	return heze.SyncAggregate{SyncCommitteeBits: make([]byte, c.SyncCommitteeSize/8), SyncCommitteeSignature: infinitySignature}
}

// packSyncAggregate takes the best contribution of each part of the committee, and adds the messages that it lacks.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/altair/validator.md#sync-committee
func packSyncAggregate(c *types.Config, s *heze.BeaconState, parent types.Root, operations *Operations) (heze.SyncAggregate, error) {
	aggregate := NoSyncAggregate(c)
	slot, size := max(s.Slot, 1)-1, c.SyncCommitteeSize/SyncCommitteeSubnetCount
	var signatures [][96]byte
	for index := range uint64(SyncCommitteeSubnetCount) {
		var best *heze.SyncCommitteeContribution
		for _, contribution := range operations.Contributions {
			if contribution.Slot == slot && contribution.BeaconBlockRoot == parent && contribution.SubcommitteeIndex == index &&
				(best == nil || count(contribution.AggregationBits) > count(best.AggregationBits)) {
				best = contribution
			}
		}
		one := newPart(int(size)) //nolint:gosec // The committee has few members.
		if best != nil {
			one.add(best.AggregationBits, best.Signature)
		}
		one.addMessages(s, s.CurrentSyncCommittee.Pubkeys[index*size:(index+1)*size], slot, parent, operations.SyncMessages)
		for position := range size {
			if transition.Bit(one.bits, position) {
				transition.SetBit(aggregate.SyncCommitteeBits, index*size+position, true)
			}
		}
		signatures = append(signatures, one.signatures...)
	}
	var err error
	aggregate.SyncCommitteeSignature, err = bls.AggregateSignatures(signatures)
	return aggregate, err
}
