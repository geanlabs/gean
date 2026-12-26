package chain

import (
	"slices"

	"github.com/geanlabs/gean/internal/lean/types"
	"github.com/geanlabs/gean/internal/lean/xmss"
)

// Subnets is how the aggregators share the work. Validator i sends its votes on subnet i % Count.
type Subnets struct {
	Count uint64 // at least 1
	Own   uint64 // the one that this node aggregates first, below Count
	// Spare leaves work to other aggregators that they would do too, if there are some on all subnets.
	Spare bool
}

// Job is a proof of votes to make.
type Job struct {
	Root       types.Root // of Data
	Data       types.AttestationData
	Voters     types.Bitlist
	Signatures []xmss.Signature
	Proofs     []xmss.Proof
}

// maxMerged is how many proofs a job makes into one. Each takes about as long as the rest of the job.
const maxMerged = 2

// Jobs returns the proofs that are worth making at slot, at most limit, the most urgent first.
func (c *Chain) Jobs(slot types.Slot, limit int, subnets Subnets) ([]*Job, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var jobs []*Job
	add := func(root types.Root, data *types.AttestationData, signatures map[types.ValidatorIndex]types.Signature) error {
		job, err := c.job(slot, vote{root, data}, signatures, subnets)
		if job != nil {
			jobs = append(jobs, job)
		}
		return err
	}
	for _, s := range c.signatures.votes {
		if err := add(s.Root, &s.Data, s.By); err != nil {
			return nil, err
		}
	}
	for i := range c.fresh.votes {
		v := &c.fresh.votes[i]
		if !slices.ContainsFunc(c.signatures.votes, func(s *Signatures) bool { return s.Root == v.Root }) {
			if err := add(v.Root, &v.Data, nil); err != nil {
				return nil, err
			}
		}
	}
	if len(jobs) == 0 {
		return nil, nil
	}

	o, err := c.outlook()
	if err != nil {
		return nil, err
	}
	var picked []*Job
	for len(picked) < limit {
		best, most := -1, value{}
		for i, job := range jobs {
			worth := o.value(vote{job.Root, &job.Data}, job.Voters.Indices())
			if worth.tier == 0 {
				continue
			}
			now, bestNow := job.Data.Slot == slot, best >= 0 && jobs[best].Data.Slot == slot
			if best < 0 || now && !bestNow || now == bestNow && better(job.Root, worth, jobs[best].Root, most) {
				best, most = i, worth
			}
		}
		if best < 0 {
			break
		}
		o.include(vote{jobs[best].Root, &jobs[best].Data}, most)
		picked = append(picked, jobs[best])
		jobs = slices.Delete(jobs, best, best+1)
	}
	return picked, nil
}

// job returns how to make the best proof of v out of signatures and the proofs that there are, or nil if
// there is nothing to gain, or if it is for others to do.
func (c *Chain) job(slot types.Slot, v vote, signatures map[types.ValidatorIndex]types.Signature, subnets Subnets) (*Job, error) {
	fresh, known := c.fresh.proofs(v.root), c.known.proofs(v.root)
	// The proofs double their reach from one to the next, as in a tournament. A window of that many subnets,
	// from the own one on, makes aggregators pick others to merge than their neighbors do.
	width := min(max(1, 2*subnets.reach(slices.Concat(fresh, known))), subnets.Count)
	if subnets.Spare && subnets.Own%width != uint64(slot)%width {
		return nil, nil
	}
	job, err := c.jobWithin(v, signatures, fresh, known, func(i types.ValidatorIndex) bool {
		return (uint64(i)%subnets.Count+subnets.Count-subnets.Own)%subnets.Count < width
	})
	if job == nil && err == nil && !subnets.Spare && width < subnets.Count {
		return c.jobWithin(v, signatures, fresh, known, nil)
	}
	return job, err
}

// reach returns how many subnets the largest proof with voters of the own one has voters of, or 0 if there is
// no such proof.
func (s Subnets) reach(proofs []types.SingleMessageAggregate) uint64 {
	largest, reach := 0, 0
	for _, proof := range proofs {
		voters := proof.Participants.Indices()
		seen := make(map[uint64]bool)
		for _, i := range voters {
			seen[uint64(i)%s.Count] = true
		}
		if seen[s.Own] && (len(voters) > largest || len(voters) == largest && len(seen) > reach) {
			largest, reach = len(voters), len(seen)
		}
	}
	return uint64(reach) //nolint:gosec // a count
}

// jobWithin picks the proofs for a job by how many voters they add whom counts wants.
func (c *Chain) jobWithin(v vote, signatures map[types.ValidatorIndex]types.Signature, fresh, known []types.SingleMessageAggregate,
	counts func(types.ValidatorIndex) bool,
) (*Job, error) {
	job := &Job{Root: v.root, Data: *v.data}
	voters := make([]types.ValidatorIndex, 0, len(signatures))
	for i := range signatures {
		voters = append(voters, i)
	}
	slices.Sort(voters)
	signers := voters
	var proven []types.ValidatorIndex
	for _, proofs := range [][]types.SingleMessageAggregate{fresh, known} {
		for len(job.Proofs) < maxMerged {
			i := mostNew(proofs, types.BitlistOf(voters...), counts)
			if i < 0 {
				break
			}
			indices := proofs[i].Participants.Indices()
			claim, err := c.claim(v.root, v.data.Slot, indices)
			if err != nil {
				return nil, err
			}
			job.Proofs = append(job.Proofs, xmss.Proof{Claims: []xmss.Claim{claim}, Data: proofs[i].Proof})
			proven = append(proven, indices...)
			voters = slices.Concat(voters, indices)
		}
	}
	job.Voters = types.BitlistOf(voters...)
	// Who is in one of the proofs needs no signature.
	inProof := types.BitlistOf(proven...)
	for _, i := range signers {
		if !inProof.Get(int(i)) { //nolint:gosec // the index of a validator
			job.Signatures = append(job.Signatures, xmss.Signature{
				Slot: v.data.Slot, Message: v.root, Signature: signatures[i], Key: c.network.Validators[i].AttestationPubkey,
			})
		}
	}
	if len(job.Proofs)+len(job.Signatures) < 2 {
		return nil, nil
	}
	return job, nil
}

// Run makes the proof. It takes a second or more, for which it needs no lock on the chain.
func (j *Job) Run() (*types.SignedAggregatedAttestation, error) {
	proof, err := xmss.Prove(j.Signatures, j.Proofs, nil)
	if err != nil {
		return nil, err
	}
	return &types.SignedAggregatedAttestation{
		Data: j.Data, Proof: types.SingleMessageAggregate{Participants: j.Voters, Proof: proof},
	}, nil
}

// Signers returns how many validators' signatures of a vote at slot are here, for the vote that has the most.
func (c *Chain) Signers(slot types.Slot) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	most := 0
	for _, s := range c.signatures.votes {
		if s.Data.Slot == slot {
			most = max(most, len(s.By))
		}
	}
	return most
}
