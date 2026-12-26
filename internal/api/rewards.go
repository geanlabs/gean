package api

import (
	"maps"
	"net/http"
	"slices"
	"strconv"

	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// blockRewards returns what a block paid its proposer.
func (a *api) blockRewards(r *http.Request) (*answer, error) {
	b, parent, err := a.withParentState(r)
	if err != nil {
		return nil, err
	}
	rewards, err := alone(r.Context(), a, func() (transition.BlockRewards, error) {
		return a.Chain.Importer.Rules().BlockRewards(parent, b.signed)
	})
	if err != nil {
		return nil, err
	}
	return &answer{data: map[string]any{
		"proposer_index": decimal(b.signed.Header().ProposerIndex), "total": decimal(rewards.Total()),
		"attestations": decimal(rewards.Attestations), "sync_aggregate": decimal(rewards.SyncAggregate),
		"proposer_slashings": decimal(rewards.ProposerSlashings), "attester_slashings": decimal(rewards.AttesterSlashings),
	}, meta: b.meta}, nil
}

// withParentState returns the block that a request names, and the post state of its parent.
func (a *api) withParentState(r *http.Request) (*foundBlock, *versioned.State, error) {
	b, err := a.findBlock(r.PathValue("block_id"))
	if err != nil {
		return nil, nil, err
	}
	if b.slot == 0 {
		return nil, nil, notFound("genesis paid nothing")
	}
	parent, err := a.Chain.StateOf(r.Context(), b.parent)
	return b, parent, err
}

// syncCommitteeRewards returns what a block paid the members of the sync committee, or those of them that the body names.
func (a *api) syncCommitteeRewards(r *http.Request) (*answer, error) {
	var ids []string
	if err := body(r, &ids); err != nil {
		return nil, err
	}
	b, parent, err := a.withParentState(r)
	if err != nil {
		return nil, err
	}
	if b.signed.Izar != nil {
		return nil, badRequest("Izar has no sync committees")
	}
	rewards, err := alone(r.Context(), a, func() (map[types.ValidatorIndex]int64, error) {
		return a.Chain.Importer.Rules().SyncCommitteeRewards(parent, b.signed)
	})
	if err != nil {
		return nil, err
	}
	members := slices.Sorted(maps.Keys(rewards))
	if len(ids) > 0 {
		if members, err = a.registryOf(parent).find(ids); err != nil {
			return nil, err
		}
	}
	type reward struct {
		Validator string `json:"validator_index"`
		Reward    string `json:"reward"`
	}
	list := []reward{}
	for _, index := range members {
		if amount, ok := rewards[index]; ok {
			list = append(list, reward{decimal(index), signed(amount)})
		}
	}
	return &answer{data: list, meta: b.meta}, nil
}

func signed(amount int64) string { return strconv.FormatInt(amount, 10) }

// votes has the rewards for each part of a vote.
type votes struct {
	Head       string `json:"head"`
	Target     string `json:"target"`
	Source     string `json:"source"`
	Inactivity string `json:"inactivity"`
}

// attestationRewards returns what the validators got or lost for their votes of an epoch, and what a vote on all that is
// right would have got them.
func (a *api) attestationRewards(r *http.Request) (*answer, error) {
	epoch, err := number[types.Epoch]("epoch", r.PathValue("epoch"))
	if err != nil {
		return nil, err
	}
	var ids []string
	if err := body(r, &ids); err != nil {
		return nil, err
	}
	// Blocks may have the votes until the end of the next epoch.
	now := a.Chain.CurrentSlot()
	if epoch >= izar.ComputeEpochAtSlot(a.config, now) || izar.ComputeStartSlotAtEpoch(a.config, epoch+2) > now {
		return nil, notFound("votes of epoch %d still count", epoch)
	}
	slot := izar.ComputeStartSlotAtEpoch(a.config, epoch+2) - 1
	// Without the blocks up to there, it would look as if nobody had voted.
	if a.Behind() && a.Chain.Status().HeadSlot < slot {
		return nil, httpError{http.StatusServiceUnavailable, "the node is syncing"}
	}
	s, err := a.Chain.StateAt(r.Context(), slot)
	if err != nil {
		return nil, err
	}
	registry := a.registryOf(s)
	indices, err := registry.find(ids)
	if err != nil {
		return nil, err
	}
	rewards, err := alone(r.Context(), a, func() (*transition.AttestationRewards, error) {
		return a.Chain.Importer.Rules().AttestationRewards(s)
	})
	if err != nil {
		return nil, err
	}
	type ideal struct {
		Balance string `json:"effective_balance"`
		votes
	}
	ideals := []ideal{}
	increment, most := a.config.EffectiveBalanceIncrement, a.config.MaxEffectiveBalanceElectra
	if s.Izar != nil {
		most = a.config.MaxEffectiveBalanceIzar
	}
	for balance := increment; balance <= most; balance += increment {
		of := func(flag int) string { return decimal(rewards.Ideal[flag].Of(balance)) }
		ideals = append(ideals, ideal{decimal(balance), votes{
			of(izar.TimelyHeadFlagIndex), of(izar.TimelyTargetFlagIndex), of(izar.TimelySourceFlagIndex), "0",
		}})
	}
	type total struct {
		Validator string `json:"validator_index"`
		votes
	}
	totals := []total{}
	for _, index := range indices {
		if len(ids) == 0 && !rewards.Eligible[index] {
			continue
		}
		of := func(flag int) string { return signed(rewards.Flags[flag][index]) }
		totals = append(totals, total{decimal(index), votes{
			of(izar.TimelyHeadFlagIndex), of(izar.TimelyTargetFlagIndex), of(izar.TimelySourceFlagIndex), signed(rewards.Inactivity[index]),
		}})
	}
	return &answer{data: map[string]any{"ideal_rewards": ideals, "total_rewards": totals}, meta: a.meta(slot, true)}, nil
}
