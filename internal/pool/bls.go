package pool

import (
	"maps"
	"slices"

	"github.com/geanlabs/gean/internal/transition/heze"
	"github.com/geanlabs/gean/internal/types"
	hezetypes "github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// BLS is the pool for blocks from before Izar. It is for one goroutine, and takes only what passed the gossip checks.
type BLS struct {
	config *types.Config

	votes      map[izar.AttestationData]map[types.ValidatorIndex]*hezetypes.SingleAttestation
	aggregates map[izar.AttestationData][]*hezetypes.Attestation
	proposer   []*hezetypes.ProposerSlashing
	attester   []*hezetypes.AttesterSlashing
	exits      map[types.ValidatorIndex]*hezetypes.SignedVoluntaryExit
	changes    map[types.ValidatorIndex]*hezetypes.SignedBLSToExecutionChange

	// These are of no use after the next slot.
	payloadVotes  map[types.Slot][]*hezetypes.PayloadAttestationMessage
	syncMessages  map[types.Slot][]*hezetypes.SyncCommitteeMessage
	contributions map[types.Slot][]*hezetypes.SyncCommitteeContribution
}

// NewBLS returns an empty pool.
func NewBLS(c *types.Config) *BLS {
	return &BLS{
		config:        c,
		votes:         map[izar.AttestationData]map[types.ValidatorIndex]*hezetypes.SingleAttestation{},
		aggregates:    map[izar.AttestationData][]*hezetypes.Attestation{},
		exits:         map[types.ValidatorIndex]*hezetypes.SignedVoluntaryExit{},
		changes:       map[types.ValidatorIndex]*hezetypes.SignedBLSToExecutionChange{},
		payloadVotes:  map[types.Slot][]*hezetypes.PayloadAttestationMessage{},
		syncMessages:  map[types.Slot][]*hezetypes.SyncCommitteeMessage{},
		contributions: map[types.Slot][]*hezetypes.SyncCommitteeContribution{},
	}
}

// AddVote keeps the vote of one attester.
func (p *BLS) AddVote(vote *hezetypes.SingleAttestation) {
	if p.votes[vote.Data] == nil {
		p.votes[vote.Data] = map[types.ValidatorIndex]*hezetypes.SingleAttestation{}
	}
	p.votes[vote.Data][vote.AttesterIndex] = vote
}

// AddAggregate keeps an aggregate of one committee.
func (p *BLS) AddAggregate(aggregate *hezetypes.Attestation) {
	p.aggregates[aggregate.Data] = append(p.aggregates[aggregate.Data], aggregate)
}

// AddProposerSlashing keeps a slashing.
func (p *BLS) AddProposerSlashing(slashing *hezetypes.ProposerSlashing) {
	p.proposer = append(p.proposer, slashing)
	p.proposer = p.proposer[max(0, len(p.proposer)-maxSlashings):]
}

// AddAttesterSlashing keeps a slashing.
func (p *BLS) AddAttesterSlashing(slashing *hezetypes.AttesterSlashing) {
	p.attester = append(p.attester, slashing)
	p.attester = p.attester[max(0, len(p.attester)-maxSlashings):]
}

// AddExit keeps the exit of a validator.
func (p *BLS) AddExit(exit *hezetypes.SignedVoluntaryExit) {
	p.exits[exit.Message.ValidatorIndex] = exit
}

// AddCredentialChange keeps the change of a validator's withdrawal credentials.
func (p *BLS) AddCredentialChange(change *hezetypes.SignedBLSToExecutionChange) {
	p.changes[change.Message.ValidatorIndex] = change
}

// AddPayloadVote keeps the vote of a member of the payload timeliness committee.
func (p *BLS) AddPayloadVote(vote *hezetypes.PayloadAttestationMessage) {
	add(p.payloadVotes, vote.Data.Slot, vote)
}

// AddSyncMessage keeps the message of a member of the sync committee.
func (p *BLS) AddSyncMessage(message *hezetypes.SyncCommitteeMessage) {
	add(p.syncMessages, message.Slot, message)
}

// AddContribution keeps the aggregate of a part of the sync committee.
func (p *BLS) AddContribution(contribution *hezetypes.SyncCommitteeContribution) {
	add(p.contributions, contribution.Slot, contribution)
}

// add keeps what is of a slot or the two before it, as one may still come late.
func add[T any](bySlot map[types.Slot][]T, slot types.Slot, value T) {
	bySlot[slot] = append(bySlot[slot], value)
	maps.DeleteFunc(bySlot, func(old types.Slot, _ []T) bool { return old+2 < slot })
}

// PayloadVotes returns those of all slots.
func (p *BLS) PayloadVotes() (votes []*hezetypes.PayloadAttestationMessage) {
	for _, slot := range slices.Sorted(maps.Keys(p.payloadVotes)) {
		votes = append(votes, p.payloadVotes[slot]...)
	}
	return votes
}

// Operations returns all there is for a block of a slot, of the votes those whose data fits. The caller may keep it.
func (p *BLS) Operations(slot types.Slot, fits func(*izar.AttestationData) bool) *heze.Operations {
	operations := &heze.Operations{
		ProposerSlashings: slices.Clone(p.proposer), AttesterSlashings: slices.Clone(p.attester),
		Exits: slices.Collect(maps.Values(p.exits)), CredentialChanges: slices.Collect(maps.Values(p.changes)),
	}
	for data, votes := range p.votes {
		if fits(&data) {
			operations.Votes = slices.AppendSeq(operations.Votes, maps.Values(votes))
		}
	}
	for data, aggregates := range p.aggregates {
		if fits(&data) {
			operations.Aggregates = append(operations.Aggregates, aggregates...)
		}
	}
	if slot > 0 {
		operations.PayloadVotes = slices.Clone(p.payloadVotes[slot-1])
		operations.SyncMessages = slices.Clone(p.syncMessages[slot-1])
		operations.Contributions = slices.Clone(p.contributions[slot-1])
	}
	return operations
}

// VotesFor returns the data of a slot with a root, and the votes for it, or nil if there are none.
func (p *BLS) VotesFor(slot types.Slot, root types.Root) (*izar.AttestationData, []*hezetypes.SingleAttestation, error) {
	for data, votes := range p.votes {
		if data.Slot != slot {
			continue
		}
		if got, err := p.config.SSZ().HashTreeRoot(&data); err != nil || got != root {
			if err != nil {
				return nil, nil, err
			}
			continue
		}
		return &data, slices.Collect(maps.Values(votes)), nil
	}
	return nil, nil, nil
}

// SyncMessages returns the messages of the sync committee for a slot.
func (p *BLS) SyncMessages(slot types.Slot) []*hezetypes.SyncCommitteeMessage {
	return slices.Clone(p.syncMessages[slot])
}

// Prune drops what no block from epoch on can have, given the state of the finalized block. That is all if it is of Izar,
// and the state is nil then.
func (p *BLS) Prune(epoch types.Epoch, finalized *hezetypes.BeaconState) {
	if finalized == nil {
		*p = *NewBLS(p.config)
		return
	}
	maps.DeleteFunc(p.votes, func(data izar.AttestationData, _ map[types.ValidatorIndex]*hezetypes.SingleAttestation) bool {
		return data.Target.Epoch+1 < epoch
	})
	maps.DeleteFunc(p.aggregates, func(data izar.AttestationData, _ []*hezetypes.Attestation) bool { return data.Target.Epoch+1 < epoch })
	p.proposer = slices.DeleteFunc(p.proposer, func(slashing *hezetypes.ProposerSlashing) bool {
		return heze.CheckProposerSlashing(p.config, finalized, slashing) != nil
	})
	p.attester = slices.DeleteFunc(p.attester, func(slashing *hezetypes.AttesterSlashing) bool {
		_, err := heze.CheckAttesterSlashing(p.config, finalized, slashing)
		return err != nil
	})
	maps.DeleteFunc(p.exits, func(index types.ValidatorIndex, _ *hezetypes.SignedVoluntaryExit) bool {
		return uint64(index) < uint64(len(finalized.Validators)) && finalized.Validators[index].ExitEpoch != types.FarFutureEpoch
	})
	maps.DeleteFunc(p.changes, func(_ types.ValidatorIndex, change *hezetypes.SignedBLSToExecutionChange) bool {
		return heze.CheckBLSToExecutionChange(finalized, &change.Message) != nil
	})
}
