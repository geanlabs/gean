package types

// Deadlines has when in a slot its messages are due, in basis points of the slot.
type Deadlines struct{ Attestation, Aggregate, SyncMessage, Contribution uint64 }

// DeadlinesAt returns the deadlines of the slots of an epoch, which come earlier from Gloas on.
func (c *Config) DeadlinesAt(epoch Epoch) Deadlines {
	if c.ForkAt(epoch) < Gloas {
		return Deadlines{c.AttestationDueBPS, c.AggregateDueBPS, c.SyncMessageDueBPS, c.ContributionDueBPS}
	}
	return Deadlines{c.AttestationDueBPSGloas, c.AggregateDueBPSGloas, c.SyncMessageDueBPSGloas, c.ContributionDueBPSGloas}
}
