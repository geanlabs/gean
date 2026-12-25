package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/ethereum/go-ethereum/common/hexutil"

	"github.com/geanlabs/gean/internal/forkchoice"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// findState returns the state that a request names by a slot, its root, head, finalized, justified or
// genesis, and how settled it is.
func (a *api) findState(r *http.Request) (*izar.BeaconState, map[string]any, error) {
	id, summary := r.PathValue("state_id"), a.Chain.Summary()
	atSlot := func(slot types.Slot) (*izar.BeaconState, map[string]any, error) {
		s, err := versioned.IzarState(a.Chain.StateAt(r.Context(), slot))
		return s, a.meta(slot, true), err
	}
	switch id {
	case "head":
		s, err := versioned.IzarState(a.Chain.StateOf(r.Context(), summary.Head))
		return s, a.meta(summary.HeadSlot, true), err
	case "finalized":
		return atSlot(transition.ComputeStartSlotAtEpoch(a.config, summary.Finalized.Epoch))
	case "justified":
		return atSlot(transition.ComputeStartSlotAtEpoch(a.config, summary.Justified.Epoch))
	case "genesis":
		return atSlot(0)
	}
	if root, ok := parseRoot(id); ok {
		block, slot, err := a.Chain.BlockOfState(root)
		if err != nil {
			return nil, nil, err
		}
		s, err := versioned.IzarState(a.Chain.StateOf(r.Context(), block))
		return s, a.meta(slot, true), err
	}
	slot, err := strconv.ParseUint(id, 10, 64)
	if err != nil {
		return nil, nil, badRequest("invalid state ID %q", id)
	}
	return atSlot(types.Slot(slot))
}

func (a *api) state(r *http.Request) (*answer, error) {
	s, meta, err := a.findState(r)
	if err != nil {
		return nil, err
	}
	return a.container(s, s.Slot, meta)
}

// heads returns the head alone, though the endpoint is for all of them.
func (a *api) heads(*http.Request) (*answer, error) {
	chain := a.Chain.Summary()
	return &answer{data: []any{map[string]any{
		"root": hexString(chain.Head[:]), "slot": decimal(chain.HeadSlot), "execution_optimistic": chain.Optimistic,
	}}}, nil
}

var payloadStatuses = [...]string{forkchoice.Empty: "empty", forkchoice.Full: "full", forkchoice.Pending: "pending"}

// forkChoice returns the nodes that fork choice keeps.
func (a *api) forkChoice(r *http.Request) (*answer, error) {
	tree, justified, finalized, err := a.Chain.ForkChoice(r.Context())
	if err != nil {
		return nil, err
	}
	nodes := []any{}
	for _, n := range tree {
		var parentRoot types.Root
		var parentStatus any
		if n.Parent != nil {
			parentRoot, parentStatus = n.Parent.Root, payloadStatuses[n.Parent.Status]
		} else {
			// The oldest block's parent is not in fork choice, but its root is in the block.
			signed, err := a.Chain.Store.Block(n.Root)
			if err != nil {
				return nil, err
			}
			if signed != nil {
				parentRoot = signed.Header().ParentRoot
			}
		}
		validity := "valid"
		switch {
		case n.Invalid:
			validity = "invalid"
		case n.Optimistic:
			validity = "optimistic"
		}
		nodes = append(nodes, map[string]any{
			"slot": decimal(n.Slot), "block_root": hexString(n.Root[:]), "payload_status": payloadStatuses[n.Status],
			"parent_root": hexString(parentRoot[:]), "parent_payload_status": parentStatus,
			"justified_checkpoint": lazy{&n.Justified}, "finalized_checkpoint": lazy{&n.Finalized},
			"weight": decimal(n.Weight), "validity": validity, "execution_block_hash": hexString(n.ExecutionHash[:]),
			"payload_attester_count": strconv.Itoa(n.Voted), "payload_availability_yes_count": strconv.Itoa(n.Present),
			"payload_data_availability_yes_count": strconv.Itoa(n.DataAvailable), "extra_data": map[string]any{},
		})
	}
	return &answer{data: map[string]any{
		"justified_checkpoint": lazy{&justified}, "finalized_checkpoint": lazy{&finalized}, "fork_choice_nodes": nodes,
		"extra_data": map[string]any{},
	}}, nil
}

func (a *api) stateRoot(r *http.Request) (*answer, error) {
	s, meta, err := a.findState(r)
	if err != nil {
		return nil, err
	}
	root, err := a.config.SSZ().HashTreeRoot(s)
	return &answer{data: map[string]any{"root": hexString(root[:])}, meta: meta}, err
}

func (a *api) stateFork(r *http.Request) (*answer, error) {
	s, meta, err := a.findState(r)
	if err != nil {
		return nil, err
	}
	return &answer{data: lazy{&s.Fork}, meta: meta}, nil
}

func (a *api) finalityCheckpoints(r *http.Request) (*answer, error) {
	s, meta, err := a.findState(r)
	if err != nil {
		return nil, err
	}
	return &answer{data: map[string]any{
		"previous_justified": lazy{&s.PreviousJustifiedCheckpoint}, "current_justified": lazy{&s.CurrentJustifiedCheckpoint},
		"finalized": lazy{&s.FinalizedCheckpoint},
	}, meta: meta}, nil
}

// randao returns the RANDAO mix of an epoch, by default the state's own.
func (a *api) randao(r *http.Request) (*answer, error) {
	s, meta, err := a.findState(r)
	if err != nil {
		return nil, err
	}
	epoch := transition.ComputeEpochAtSlot(a.config, s.Slot)
	if text := r.URL.Query().Get("epoch"); text != "" {
		wanted, err := strconv.ParseUint(text, 10, 64)
		// The mixes are a ring that holds the last EPOCHS_PER_HISTORICAL_VECTOR epochs up to the state's.
		if err != nil || wanted > uint64(epoch) || uint64(epoch)-wanted >= a.config.EpochsPerHistoricalVector {
			return nil, badRequest("epoch %q is out of range for the randao mixes of the state", text)
		}
		epoch = types.Epoch(wanted)
	}
	mix := transition.GetRandaoMix(a.config, s, epoch)
	return &answer{data: map[string]any{"randao": hexString(mix[:])}, meta: meta}, nil
}

// stateList answers with a list of a state, which has the state's version.
func (a *api) stateList(list func(*izar.BeaconState) any) func(*http.Request) (*answer, error) {
	return func(r *http.Request) (*answer, error) {
		s, meta, err := a.findState(r)
		if err != nil {
			return nil, err
		}
		return a.container(list(s), s.Slot, meta)
	}
}

// ptcCommittee is the payload timeliness committee of a slot.
type ptcCommittee struct {
	Slot       types.Slot
	Validators []types.ValidatorIndex `ssz-size:"32" dynssz-size:"PTC_SIZE_IZAR"`
}

func (a *api) ptc(r *http.Request) (*answer, error) {
	s, meta, err := a.findState(r)
	if err != nil {
		return nil, err
	}
	slot := s.Slot
	if text := r.URL.Query().Get("slot"); text != "" {
		if slot, err = number[types.Slot]("slot", text); err != nil {
			return nil, err
		}
	}
	committee, ok := transition.PTC(a.config, s, slot)
	if !ok {
		return nil, badRequest("slot %d is outside the payload timeliness committee window of the state", slot)
	}
	return a.container(&ptcCommittee{slot, committee}, s.Slot, meta)
}

// validatorStatus returns where a validator is in its life.
//
// https://hackmd.io/ofFJ5gOmQpu1jjHilHbdQQ
func validatorStatus(v *izar.Validator, balance types.Gwei, epoch types.Epoch) string {
	switch {
	case epoch < v.ActivationEpoch && v.ActivationEligibilityEpoch == types.FarFutureEpoch:
		return "pending_initialized"
	case epoch < v.ActivationEpoch:
		return "pending_queued"
	case epoch < v.ExitEpoch && v.ExitEpoch == types.FarFutureEpoch:
		return "active_ongoing"
	case epoch < v.ExitEpoch && v.Slashed:
		return "active_slashed"
	case epoch < v.ExitEpoch:
		return "active_exiting"
	case epoch < v.WithdrawableEpoch && v.Slashed:
		return "exited_slashed"
	case epoch < v.WithdrawableEpoch:
		return "exited_unslashed"
	case balance != 0:
		return "withdrawal_possible"
	}
	return "withdrawal_done"
}

func (a *api) validatorJSON(s *izar.BeaconState, index types.ValidatorIndex) map[string]any {
	epoch := transition.ComputeEpochAtSlot(a.config, s.Slot)
	return map[string]any{
		"index": decimal(index), "balance": decimal(s.Balances[index]),
		"status":    validatorStatus(&s.Validators[index], s.Balances[index], epoch),
		"validator": lazy{&s.Validators[index]},
	}
}

// findValidators returns the validators that IDs name by index or public key, or all without any.
// Unknown ones are left out, as the API asks.
func findValidators(s *izar.BeaconState, ids []string) ([]types.ValidatorIndex, error) {
	var indices []types.ValidatorIndex
	if len(ids) == 0 {
		for i := range s.Validators {
			indices = append(indices, types.ValidatorIndex(i)) //nolint:gosec // It is an index.
		}
		return indices, nil
	}
	keys := map[string]types.ValidatorIndex{}
	for _, id := range ids {
		if index, err := strconv.ParseUint(id, 10, 64); err == nil {
			if index < uint64(len(s.Validators)) {
				indices = append(indices, types.ValidatorIndex(index))
			}
			continue
		}
		if key, err := hexutil.Decode(id); err != nil || len(key) != len(izar.XMSSPubkey{}) {
			return nil, badRequest("invalid validator ID %q", id)
		}
		if len(keys) == 0 {
			for i := range s.Validators {
				keys[hexString(s.Validators[i].Pubkey[:])] = types.ValidatorIndex(i) //nolint:gosec // It is an index.
			}
		}
		if index, ok := keys[strings.ToLower(id)]; ok {
			indices = append(indices, index)
		}
	}
	slices.Sort(indices)
	return slices.Compact(indices), nil
}

// body reads the JSON body of a POST, which may be empty.
func body(r *http.Request, into any) error {
	if err := json.NewDecoder(r.Body).Decode(into); err != nil && !errors.Is(err, io.EOF) {
		return badRequest("body: %v", err)
	}
	return nil
}

func (a *api) validators(r *http.Request) (*answer, error) {
	filter := struct{ IDs, Statuses []string }{queryList(r, "id"), queryList(r, "status")}
	if r.Method == http.MethodPost {
		if err := body(r, &filter); err != nil {
			return nil, err
		}
	}
	s, meta, err := a.findState(r)
	if err != nil {
		return nil, err
	}
	indices, err := findValidators(s, filter.IDs)
	if err != nil {
		return nil, err
	}
	list := []any{}
	for _, index := range indices {
		v := a.validatorJSON(s, index)
		status := v["status"].(string)
		// A filter may name a group, such as active.
		if len(filter.Statuses) == 0 || slices.ContainsFunc(filter.Statuses, func(want string) bool {
			return status == want || len(status) > len(want) && status[:len(want)+1] == want+"_"
		}) {
			list = append(list, v)
		}
	}
	return &answer{data: list, meta: meta}, nil
}

func (a *api) validator(r *http.Request) (*answer, error) {
	s, meta, err := a.findState(r)
	if err != nil {
		return nil, err
	}
	indices, err := findValidators(s, []string{r.PathValue("validator")})
	if err != nil {
		return nil, err
	}
	if len(indices) == 0 {
		return nil, notFound("no such validator")
	}
	return &answer{data: a.validatorJSON(s, indices[0]), meta: meta}, nil
}

func (a *api) validatorBalances(r *http.Request) (*answer, error) {
	ids := queryList(r, "id")
	if r.Method == http.MethodPost {
		if err := body(r, &ids); err != nil {
			return nil, err
		}
	}
	s, meta, err := a.findState(r)
	if err != nil {
		return nil, err
	}
	indices, err := findValidators(s, ids)
	if err != nil {
		return nil, err
	}
	list := []any{}
	for _, index := range indices {
		list = append(list, map[string]any{"index": decimal(index), "balance": decimal(s.Balances[index])})
	}
	return &answer{data: list, meta: meta}, nil
}

func (a *api) committees(r *http.Request) (*answer, error) {
	s, meta, err := a.findState(r)
	if err != nil {
		return nil, err
	}
	filter := map[string]uint64{}
	for _, name := range []string{"epoch", "slot", "index"} {
		if text := r.URL.Query().Get(name); text != "" {
			if filter[name], err = strconv.ParseUint(text, 10, 64); err != nil {
				return nil, badRequest("invalid %s %q", name, text)
			}
		}
	}
	epoch := transition.ComputeEpochAtSlot(a.config, s.Slot)
	if wanted, ok := filter["epoch"]; ok {
		epoch = types.Epoch(wanted)
	}
	start := transition.ComputeStartSlotAtEpoch(a.config, epoch)
	list := []any{}
	for slot := start; slot < start+types.Slot(a.config.SlotsPerEpoch); slot++ {
		if wanted, ok := filter["slot"]; ok && slot != types.Slot(wanted) {
			continue
		}
		committees, err := transition.GetBeaconCommittees(a.config, s, slot)
		if err != nil {
			return nil, badRequest("committees of epoch %d: %v", epoch, err)
		}
		for index, committee := range committees {
			if wanted, ok := filter["index"]; ok && uint64(index) != wanted { //nolint:gosec // It is an index.
				continue
			}
			members := []string{}
			for _, member := range committee {
				members = append(members, decimal(member))
			}
			list = append(list, map[string]any{"index": strconv.Itoa(index), "slot": decimal(slot), "validators": members})
		}
	}
	if wanted, ok := filter["slot"]; ok && len(list) == 0 && filter["index"] == 0 {
		return nil, badRequest("slot %d is not in epoch %d", wanted, epoch)
	}
	return &answer{data: list, meta: meta}, nil
}
