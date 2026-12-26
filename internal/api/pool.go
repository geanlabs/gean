package api

import (
	"cmp"
	"net/http"
	"net/url"
	"slices"

	"github.com/geanlabs/gean/internal/transition/heze"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	hezetypes "github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// optional returns a number of a query, or nil if it has none.
func optional[T ~uint64](query url.Values, name string) (*T, error) {
	if !query.Has(name) {
		return nil, nil
	}
	n, err := number[T](name, query.Get(name))
	return &n, err
}

// is reports whether a value is the wanted one, or any will do.
func is[T comparable](value T, wanted *T) bool { return wanted == nil || value == *wanted }

// lazies are the containers of a list.
func lazies[T any](containers []*T) []any {
	list := []any{}
	for _, container := range containers {
		list = append(list, lazy{container})
	}
	return list
}

// slotOf returns the slot that a query asks for, if any, and the one whose fork the answer is of.
func (a *api) slotOf(r *http.Request) (wanted *types.Slot, slot types.Slot, err error) {
	if wanted, err = optional[types.Slot](r.URL.Query(), "slot"); err != nil || wanted == nil {
		return nil, a.Chain.CurrentSlot(), err
	}
	return wanted, *wanted, nil
}

func (a *api) inIzar(slot types.Slot) bool {
	return a.config.ForkAt(transition.ComputeEpochAtSlot(a.config, slot)) == types.Izar
}

// poolAttestations returns aggregates, or in Izar the single votes, as only a block aggregates those.
func (a *api) poolAttestations(r *http.Request) (*answer, error) {
	wanted, slot, err := a.slotOf(r)
	if err != nil {
		return nil, err
	}
	index, err := optional[types.CommitteeIndex](r.URL.Query(), "committee_index")
	if err != nil {
		return nil, err
	}
	if !a.inIzar(slot) {
		aggregates, err := alone(r.Context(), a, func() ([]*hezetypes.Attestation, error) {
			return a.Chain.Aggregates(r.Context(), func(slot types.Slot, committee types.CommitteeIndex) bool {
				return is(slot, wanted) && is(committee, index)
			})
		})
		return &answer{data: lazies(aggregates), fork: a.forkAt(slot)}, err
	}
	_, operations, err := a.Chain.Pool(r.Context())
	if err != nil {
		return nil, err
	}
	votes := []*izar.SingleAttestation{}
	for _, of := range operations.Attestations {
		for _, vote := range of {
			if is(vote.Data.Slot, wanted) && is(vote.CommitteeIndex, index) {
				votes = append(votes, vote)
			}
		}
	}
	slices.SortFunc(votes, func(a, b *izar.SingleAttestation) int {
		return cmp.Or(cmp.Compare(a.Data.Slot, b.Data.Slot), cmp.Compare(a.AttesterIndex, b.AttesterIndex))
	})
	return &answer{data: lazies(votes), fork: a.forkAt(slot)}, nil
}

// poolPayloadVotes returns none in Izar, whose blocks do not have them.
func (a *api) poolPayloadVotes(r *http.Request) (*answer, error) {
	wanted, slot, err := a.slotOf(r)
	if err != nil {
		return nil, err
	}
	operations, _, err := a.Chain.Pool(r.Context())
	if err != nil {
		return nil, err
	}
	votes := slices.DeleteFunc(operations.PayloadVotes, func(vote *hezetypes.PayloadAttestationMessage) bool {
		return a.inIzar(slot) || !is(vote.Data.Slot, wanted)
	})
	return &answer{data: lazies(votes), fork: a.forkAt(slot)}, nil
}

// poolOperations returns a list of what a block of today's fork can have.
func (a *api) poolOperations(r *http.Request, bls func(*heze.Operations) []any, pq func(*transition.Operations) []any) (*answer, error) {
	before, after, err := a.Chain.Pool(r.Context())
	if err != nil {
		return nil, err
	}
	if a.inIzar(a.Chain.CurrentSlot()) {
		return &answer{data: pq(after)}, nil
	}
	return &answer{data: bls(before)}, nil
}

func (a *api) poolProposerSlashings(r *http.Request) (*answer, error) {
	return a.poolOperations(r, func(o *heze.Operations) []any { return lazies(o.ProposerSlashings) },
		func(o *transition.Operations) []any { return lazies(o.ProposerSlashings) })
}

func (a *api) poolAttesterSlashings(r *http.Request) (*answer, error) {
	list, err := a.poolOperations(r, func(o *heze.Operations) []any { return lazies(o.AttesterSlashings) },
		func(o *transition.Operations) []any { return lazies(o.AttesterSlashings) })
	if err != nil {
		return nil, err
	}
	list.fork = a.forkAt(a.Chain.CurrentSlot())
	return list, nil
}

// none is of operations that Izar does not have.
func none(*transition.Operations) []any { return []any{} }

func (a *api) poolExits(r *http.Request) (*answer, error) {
	return a.poolOperations(r, func(o *heze.Operations) []any { return lazies(o.Exits) }, none)
}

func (a *api) poolCredentialChanges(r *http.Request) (*answer, error) {
	return a.poolOperations(r, func(o *heze.Operations) []any { return lazies(o.CredentialChanges) }, none)
}

// proposerPreferences returns those of the coming proposers, for builders. Izar has another form, so the answer is only
// of slots with the same form as the one that is asked for, or else as today.
func (a *api) proposerPreferences(r *http.Request) (*answer, error) {
	wanted, slot, err := a.slotOf(r)
	if err != nil {
		return nil, err
	}
	var dependent *types.Root
	if text := r.URL.Query().Get("dependent_root"); text != "" {
		root, ok := parseRoot(text)
		if !ok {
			return nil, badRequest("invalid dependent_root %q", text)
		}
		dependent = &root
	}
	known, err := a.Chain.Preferences(r.Context())
	if err != nil {
		return nil, err
	}
	list, containers := []any{}, []any{}
	for _, signed := range known {
		message := signed.Message()
		if (signed.Izar != nil) != a.inIzar(slot) || !is(message.ProposalSlot, wanted) || !is(message.DependentRoot, dependent) {
			continue
		}
		list, containers = append(list, lazy{signed.Value()}), append(containers, signed.Value())
	}
	return &answer{data: list, fork: a.forkAt(slot), ssz: func() ([]byte, error) {
		// They all have the same size.
		encoded := []byte{}
		for _, container := range containers {
			one, err := a.config.SSZ().MarshalSSZ(container)
			if err != nil {
				return nil, err
			}
			encoded = append(encoded, one...)
		}
		return encoded, nil
	}}, nil
}

// publishBid passes on the bid of a builder. One that is the best already may come again.
func (a *api) publishBid(r *http.Request) (*answer, error) {
	fork, err := a.forkOf(r)
	if err != nil {
		return nil, err
	}
	data, isSSZ, err := readBody(r)
	if err != nil {
		return nil, err
	}
	message, err := a.decodeKind(data, isSSZ, fork, kind{of[hezetypes.SignedExecutionPayloadBid](), of[izar.SignedExecutionPayloadBid]()})
	if err != nil {
		return nil, badRequest("body: %v", err)
	}
	bid := new(versioned.Bid)
	bid.BLS, _ = message.(*hezetypes.SignedExecutionPayloadBid)
	bid.Izar, _ = message.(*izar.SignedExecutionPayloadBid)
	if known, err := a.Chain.HasBid(bid); err != nil || known {
		return &answer{}, err
	}
	if err := a.submit(r.Context(), message); err != nil {
		return nil, badRequest("%v", err)
	}
	return &answer{}, nil
}
