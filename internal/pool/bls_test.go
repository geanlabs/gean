package pool

import (
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/testing/testchain"
)

func voteAt(slot types.Slot, epoch types.Epoch) izar.AttestationData {
	return izar.AttestationData{Slot: slot, Target: izar.Checkpoint{Epoch: epoch}}
}

func TestBLSOperations(t *testing.T) {
	p := NewBLS(testchain.NewBLS(t, 1, 2).Config)
	for range 2 {
		p.AddVote(&heze.SingleAttestation{AttesterIndex: 1, Data: voteAt(8, 1)})
		p.AddExit(&heze.SignedVoluntaryExit{Message: heze.VoluntaryExit{ValidatorIndex: 3}})
		p.AddCredentialChange(&heze.SignedBLSToExecutionChange{Message: heze.BLSToExecutionChange{ValidatorIndex: 3}})
	}
	p.AddVote(&heze.SingleAttestation{AttesterIndex: 2, Data: voteAt(8, 1)})
	p.AddAggregate(&heze.Attestation{Data: voteAt(8, 1)})
	p.AddAggregate(&heze.Attestation{Data: voteAt(9, 1)})
	for range maxSlashings + 1 {
		p.AddProposerSlashing(&heze.ProposerSlashing{})
		p.AddAttesterSlashing(&heze.AttesterSlashing{})
	}
	for slot := types.Slot(6); slot < 10; slot++ {
		p.AddPayloadVote(&heze.PayloadAttestationMessage{Data: izar.PayloadAttestationData{Slot: slot}})
		p.AddSyncMessage(&heze.SyncCommitteeMessage{Slot: slot})
		p.AddContribution(&heze.SyncCommitteeContribution{Slot: slot})
	}

	o := p.Operations(10, anyData)
	if len(o.Votes) != 2 || len(o.Aggregates) != 2 || len(o.Exits) != 1 || len(o.CredentialChanges) != 1 {
		t.Errorf("%d votes, %d aggregates, %d exits, %d changes", len(o.Votes), len(o.Aggregates), len(o.Exits), len(o.CredentialChanges))
	}
	if len(o.ProposerSlashings) != maxSlashings || len(o.AttesterSlashings) != maxSlashings {
		t.Errorf("%d and %d slashings", len(o.ProposerSlashings), len(o.AttesterSlashings))
	}
	if len(o.PayloadVotes) != 1 || o.PayloadVotes[0].Data.Slot != 9 || len(o.SyncMessages) != 1 || o.SyncMessages[0].Slot != 9 ||
		len(o.Contributions) != 1 || o.Contributions[0].Slot != 9 {
		t.Errorf("of the slot before: %v, %v, %v", o.PayloadVotes, o.SyncMessages, o.Contributions)
	}
	if o := p.Operations(7, anyData); len(o.PayloadVotes)+len(o.SyncMessages)+len(o.Contributions) != 0 {
		t.Error("kept what no block can have any more")
	}
}

func TestPruneBLS(t *testing.T) {
	chain := testchain.NewBLS(t, 1, 2)
	finalized := chain.State.AsHeze()
	p := NewBLS(chain.Config)
	for epoch := types.Epoch(1); epoch < 4; epoch++ {
		p.AddVote(&heze.SingleAttestation{Data: voteAt(0, epoch)})
		p.AddAggregate(&heze.Attestation{Data: voteAt(0, epoch)})
	}
	finalized.Validators[3].ExitEpoch, finalized.Validators[3].Slashed = 9, true
	for index := types.ValidatorIndex(3); index < 5; index++ {
		p.AddExit(&heze.SignedVoluntaryExit{Message: heze.VoluntaryExit{ValidatorIndex: index}})
		slashing := &heze.ProposerSlashing{}
		slashing.SignedHeader1.Message.ProposerIndex, slashing.SignedHeader2.Message.ProposerIndex = index, index
		slashing.SignedHeader2.Message.BodyRoot[0] = 1
		p.AddProposerSlashing(slashing)
		first := heze.IndexedAttestation{AttestingIndices: []types.ValidatorIndex{index}, Data: voteAt(0, 1)}
		second := first
		second.Data.BeaconBlockRoot[0] = 1
		p.AddAttesterSlashing(&heze.AttesterSlashing{Attestation1: first, Attestation2: second})
	}
	// Its credentials are of an execution address already.
	p.AddCredentialChange(&heze.SignedBLSToExecutionChange{})

	p.Prune(3, finalized)
	o := p.Operations(24, anyData)
	if len(o.Votes) != 2 || len(o.Aggregates) != 2 {
		t.Errorf("%d votes and %d aggregates, want those of the last two epochs", len(o.Votes), len(o.Aggregates))
	}
	if len(o.Exits) != 1 || o.Exits[0].Message.ValidatorIndex != 4 {
		t.Errorf("exits %v", o.Exits)
	}
	if len(o.ProposerSlashings) != 1 || len(o.AttesterSlashings) != 1 || len(o.CredentialChanges) != 0 {
		t.Errorf("%d and %d slashings, %d changes", len(o.ProposerSlashings), len(o.AttesterSlashings), len(o.CredentialChanges))
	}

	p.Prune(3, nil)
	if o := p.Operations(24, anyData); len(o.Votes)+len(o.Aggregates)+len(o.Exits)+len(o.ProposerSlashings)+len(o.AttesterSlashings) != 0 {
		t.Error("kept what no block of Izar can have")
	}
}
