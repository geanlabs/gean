package api

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/ethereum/go-ethereum/common/hexutil"

	"github.com/geanlabs/gean/internal/forkchoice"
	transitionheze "github.com/geanlabs/gean/internal/transition/heze"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// findState returns the state that a request names by a slot, its root, head, finalized, justified or
// genesis, and how settled it is.
func (a *api) findState(r *http.Request) (*versioned.State, map[string]any, error) {
	id, summary := r.PathValue("state_id"), a.Chain.Summary()
	atSlot := func(slot types.Slot) (*versioned.State, map[string]any, error) {
		s, err := a.Chain.StateAt(r.Context(), slot)
		return s, a.meta(slot, true), err
	}
	switch id {
	case "head":
		s, err := a.Chain.StateOf(r.Context(), summary.Head)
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
		s, err := a.Chain.StateOf(r.Context(), block)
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
	return a.container(s.Value(), s.Slot(), meta)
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
	root, err := a.config.SSZ().HashTreeRoot(s.Value())
	return &answer{data: map[string]any{"root": hexString(root[:])}, meta: meta}, err
}

func (a *api) stateFork(r *http.Request) (*answer, error) {
	s, meta, err := a.findState(r)
	if err != nil {
		return nil, err
	}
	fork := part(s, func(s *izar.BeaconState) any { return &s.Fork }, func(s *heze.BeaconState) any { return &s.Fork })
	return &answer{data: lazy{fork}, meta: meta}, nil
}

func (a *api) finalityCheckpoints(r *http.Request) (*answer, error) {
	s, meta, err := a.findState(r)
	if err != nil {
		return nil, err
	}
	previous := part(s, func(s *izar.BeaconState) *izar.Checkpoint { return &s.PreviousJustifiedCheckpoint },
		func(s *heze.BeaconState) *izar.Checkpoint { return &s.PreviousJustifiedCheckpoint })
	justified, finalized := s.Checkpoints()
	return &answer{data: map[string]any{
		"previous_justified": lazy{previous}, "current_justified": lazy{&justified}, "finalized": lazy{&finalized},
	}, meta: meta}, nil
}

// randao returns the RANDAO mix of an epoch, by default the state's own.
func (a *api) randao(r *http.Request) (*answer, error) {
	s, meta, err := a.findState(r)
	if err != nil {
		return nil, err
	}
	epoch := transition.ComputeEpochAtSlot(a.config, s.Slot())
	if text := r.URL.Query().Get("epoch"); text != "" {
		wanted, err := strconv.ParseUint(text, 10, 64)
		// The mixes are a ring that holds the last EPOCHS_PER_HISTORICAL_VECTOR epochs up to the state's.
		if err != nil || wanted > uint64(epoch) || uint64(epoch)-wanted >= a.config.EpochsPerHistoricalVector {
			return nil, badRequest("epoch %q is out of range for the randao mixes of the state", text)
		}
		epoch = types.Epoch(wanted)
	}
	mix := s.RandaoMixes()[uint64(epoch)%a.config.EpochsPerHistoricalVector]
	return &answer{data: map[string]any{"randao": hexString(mix[:])}, meta: meta}, nil
}

// part returns what one of the functions finds in a state, of which the second takes those from before Izar.
func part[T any](s *versioned.State, ofIzar func(*izar.BeaconState) T, before func(*heze.BeaconState) T) T {
	if s.Izar != nil {
		return ofIzar(s.Izar)
	}
	return before(s.AsHeze())
}

// stateList answers with a list of a state, which has the state's version.
func (a *api) stateList(ofIzar func(*izar.BeaconState) any, before func(*heze.BeaconState) any) func(*http.Request) (*answer, error) {
	return func(r *http.Request) (*answer, error) {
		s, meta, err := a.findState(r)
		if err != nil {
			return nil, err
		}
		return a.container(part(s, ofIzar, before), s.Slot(), meta)
	}
}

// These are the payload timeliness committee of a slot.
type (
	ptcCommittee struct {
		Slot       types.Slot
		Validators []types.ValidatorIndex `ssz-size:"32" dynssz-size:"PTC_SIZE_IZAR"`
	}
	ptcCommitteeBeforeIzar struct {
		Slot       types.Slot
		Validators []types.ValidatorIndex `ssz-size:"512" dynssz-size:"PTC_SIZE"`
	}
)

func (a *api) ptc(r *http.Request) (*answer, error) {
	s, meta, err := a.findState(r)
	if err != nil {
		return nil, err
	}
	slot := s.Slot()
	if text := r.URL.Query().Get("slot"); text != "" {
		if slot, err = number[types.Slot]("slot", text); err != nil {
			return nil, err
		}
	}
	committee, ok := a.Chain.Importer.Rules().PTC(s, slot)
	if !ok {
		return nil, badRequest("slot %d is outside the payload timeliness committee window of the state", slot)
	}
	if s.Izar == nil {
		return a.container(&ptcCommitteeBeforeIzar{slot, committee}, s.Slot(), meta)
	}
	return a.container(&ptcCommittee{slot, committee}, s.Slot(), meta)
}

// registry is the validators of a state of any fork.
type registry struct {
	count    int
	balances []types.Gwei
	epoch    types.Epoch
	key      func(types.ValidatorIndex) []byte
	keySize  int
	life     func(types.ValidatorIndex) life
	// container returns a pointer to a validator.
	container func(types.ValidatorIndex) any
}

// life is what says where a validator is in its life.
type life struct {
	eligible, active, exit, withdrawable types.Epoch
	slashed                              bool
}

func (a *api) registryOf(s *versioned.State) *registry {
	epoch := transition.ComputeEpochAtSlot(a.config, s.Slot())
	return part(s, func(s *izar.BeaconState) *registry {
		return &registry{
			len(s.Validators), s.Balances, epoch,
			func(i types.ValidatorIndex) []byte { return s.Validators[i].Pubkey[:] }, len(izar.XMSSPubkey{}),
			func(i types.ValidatorIndex) life {
				v := &s.Validators[i]
				return life{v.ActivationEligibilityEpoch, v.ActivationEpoch, v.ExitEpoch, v.WithdrawableEpoch, v.Slashed}
			},
			func(i types.ValidatorIndex) any { return &s.Validators[i] },
		}
	}, func(s *heze.BeaconState) *registry {
		return &registry{
			len(s.Validators), s.Balances, epoch,
			func(i types.ValidatorIndex) []byte { return s.Validators[i].Pubkey[:] }, len(types.BLSPubkey{}),
			func(i types.ValidatorIndex) life {
				v := &s.Validators[i]
				return life{v.ActivationEligibilityEpoch, v.ActivationEpoch, v.ExitEpoch, v.WithdrawableEpoch, v.Slashed}
			},
			func(i types.ValidatorIndex) any { return &s.Validators[i] },
		}
	})
}

// validatorStatus returns where a validator is in its life.
//
// https://hackmd.io/ofFJ5gOmQpu1jjHilHbdQQ
func validatorStatus(v life, balance types.Gwei, epoch types.Epoch) string {
	switch {
	case epoch < v.active && v.eligible == types.FarFutureEpoch:
		return "pending_initialized"
	case epoch < v.active:
		return "pending_queued"
	case epoch < v.exit && v.exit == types.FarFutureEpoch:
		return "active_ongoing"
	case epoch < v.exit && v.slashed:
		return "active_slashed"
	case epoch < v.exit:
		return "active_exiting"
	case epoch < v.withdrawable && v.slashed:
		return "exited_slashed"
	case epoch < v.withdrawable:
		return "exited_unslashed"
	case balance != 0:
		return "withdrawal_possible"
	}
	return "withdrawal_done"
}

func (r *registry) json(index types.ValidatorIndex) map[string]any {
	return map[string]any{
		"index": decimal(index), "balance": decimal(r.balances[index]),
		"status": validatorStatus(r.life(index), r.balances[index], r.epoch), "validator": lazy{r.container(index)},
	}
}

// find returns the validators that IDs name by index or public key, or all without any.
// Unknown ones are left out, as the API asks.
func (r *registry) find(ids []string) ([]types.ValidatorIndex, error) {
	var indices []types.ValidatorIndex
	if len(ids) == 0 {
		for i := range r.count {
			indices = append(indices, types.ValidatorIndex(i)) //nolint:gosec // It is an index.
		}
		return indices, nil
	}
	keys := map[string]types.ValidatorIndex{}
	for _, id := range ids {
		if index, err := strconv.ParseUint(id, 10, 64); err == nil {
			if index < uint64(r.count) { //nolint:gosec // It is a length.
				indices = append(indices, types.ValidatorIndex(index))
			}
			continue
		}
		if key, err := hexutil.Decode(id); err != nil || len(key) != r.keySize {
			return nil, badRequest("invalid validator ID %q", id)
		}
		if len(keys) == 0 {
			for i := range r.count {
				index := types.ValidatorIndex(i) //nolint:gosec // It is an index.
				keys[hexString(r.key(index))] = index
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
	registry := a.registryOf(s)
	indices, err := registry.find(filter.IDs)
	if err != nil {
		return nil, err
	}
	list := []any{}
	for _, index := range indices {
		v := registry.json(index)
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
	registry := a.registryOf(s)
	indices, err := registry.find([]string{r.PathValue("validator")})
	if err != nil {
		return nil, err
	}
	if len(indices) == 0 {
		return nil, notFound("no such validator")
	}
	return &answer{data: registry.json(indices[0]), meta: meta}, nil
}

// listed returns the validators that a request names in its query or body, or all.
func (a *api) listed(r *http.Request) (*registry, []types.ValidatorIndex, map[string]any, error) {
	ids := queryList(r, "id")
	if r.Method == http.MethodPost {
		if err := body(r, &ids); err != nil {
			return nil, nil, nil, err
		}
	}
	s, meta, err := a.findState(r)
	if err != nil {
		return nil, nil, nil, err
	}
	registry := a.registryOf(s)
	indices, err := registry.find(ids)
	return registry, indices, meta, err
}

func (a *api) validatorBalances(r *http.Request) (*answer, error) {
	registry, indices, meta, err := a.listed(r)
	if err != nil {
		return nil, err
	}
	list := []any{}
	for _, index := range indices {
		list = append(list, map[string]any{"index": decimal(index), "balance": decimal(registry.balances[index])})
	}
	return &answer{data: list, meta: meta}, nil
}

func (a *api) validatorIdentities(r *http.Request) (*answer, error) {
	registry, indices, meta, err := a.listed(r)
	if err != nil {
		return nil, err
	}
	list := []any{}
	for _, index := range indices {
		list = append(list, map[string]any{
			"index": decimal(index), "pubkey": hexString(registry.key(index)), "activation_epoch": decimal(registry.life(index).active),
		})
	}
	return &answer{data: list, meta: meta, ssz: func() ([]byte, error) {
		var encoded []byte
		for _, index := range indices {
			encoded = binary.LittleEndian.AppendUint64(encoded, uint64(index))
			encoded = append(encoded, registry.key(index)...)
			encoded = binary.LittleEndian.AppendUint64(encoded, uint64(registry.life(index).active))
		}
		return encoded, nil
	}}, nil
}

// builders returns the builders of a state, or those with one of some IDs and statuses.
func (a *api) builders(r *http.Request) (*answer, error) {
	var filter struct{ IDs, Statuses []string }
	if err := body(r, &filter); err != nil {
		return nil, err
	}
	for _, status := range filter.Statuses {
		if !slices.Contains([]string{"pending", "active", "exited"}, status) {
			return nil, badRequest("invalid status %q", status)
		}
	}
	s, meta, err := a.findState(r)
	if err != nil {
		return nil, err
	}
	// Those of Izar differ in their keys only.
	type builder struct {
		container               any
		deposited, withdrawable types.Epoch
	}
	var list []builder
	known := part(s, func(s *izar.BeaconState) *registry {
		for i := range s.Builders {
			b := &s.Builders[i]
			list = append(list, builder{b, b.DepositEpoch, b.WithdrawableEpoch})
		}
		return &registry{count: len(list), keySize: len(izar.XMSSPubkey{}), key: func(i types.ValidatorIndex) []byte { return s.Builders[i].Pubkey[:] }}
	}, func(s *heze.BeaconState) *registry {
		for i := range s.Builders {
			b := &s.Builders[i]
			list = append(list, builder{b, b.DepositEpoch, b.WithdrawableEpoch})
		}
		return &registry{count: len(list), keySize: len(types.BLSPubkey{}), key: func(i types.ValidatorIndex) []byte { return s.Builders[i].Pubkey[:] }}
	})
	indices, err := known.find(filter.IDs)
	if err != nil {
		return nil, err
	}
	_, finalized := s.Checkpoints()
	found := []any{}
	for _, index := range indices {
		b, status := list[index], "pending"
		switch {
		case b.withdrawable != types.FarFutureEpoch:
			status = "exited"
		case b.deposited < finalized.Epoch:
			status = "active"
		}
		if len(filter.Statuses) == 0 || slices.Contains(filter.Statuses, status) {
			found = append(found, map[string]any{"index": decimal(index), "status": status, "builder": lazy{b.container}})
		}
	}
	return &answer{data: found, meta: meta}, nil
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
	epoch := transition.ComputeEpochAtSlot(a.config, s.Slot())
	if wanted, ok := filter["epoch"]; ok {
		epoch = types.Epoch(wanted)
	}
	// The committees before Izar and from it on are of different validators.
	own := transition.ComputeEpochAtSlot(a.config, s.Slot())
	if izar := a.config.ForkAt(epoch) == types.Izar; izar != (s.Izar != nil) || !izar && (epoch+1 < own || epoch > own+1) {
		return nil, badRequest("the committees of epoch %d are not known in epoch %d", epoch, own)
	}
	start := transition.ComputeStartSlotAtEpoch(a.config, epoch)
	list := []any{}
	for slot := start; slot < start+types.Slot(a.config.SlotsPerEpoch); slot++ {
		if wanted, ok := filter["slot"]; ok && slot != types.Slot(wanted) {
			continue
		}
		committees, err := a.Chain.Importer.Rules().Committees(s, slot)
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

// syncCommittees returns the validators of a sync committee of a state, by default the one of its own epoch.
func (a *api) syncCommittees(r *http.Request) (*answer, error) {
	s, meta, err := a.findState(r)
	if err != nil {
		return nil, err
	}
	old := s.AsHeze()
	if old == nil {
		return nil, badRequest("Izar has no sync committees")
	}
	own := transition.ComputeEpochAtSlot(a.config, old.Slot)
	epoch := own
	if text := r.URL.Query().Get("epoch"); text != "" {
		if epoch, err = number[types.Epoch]("epoch", text); err != nil {
			return nil, err
		}
	}
	period := types.Epoch(a.config.EpochsPerSyncCommitteePeriod)
	committee := &old.CurrentSyncCommittee
	switch {
	case epoch/period == own/period+1:
		committee = &old.NextSyncCommittee
	case epoch/period != own/period:
		return nil, badRequest("epoch %d is outside the sync committee periods of the state", epoch)
	}
	indices := map[types.BLSPubkey]string{}
	for i := range old.Validators {
		indices[old.Validators[i].Pubkey] = strconv.Itoa(i)
	}
	members := make([]string, len(committee.Pubkeys))
	for i, key := range committee.Pubkeys {
		members[i] = indices[key]
	}
	parts := slices.Collect(slices.Chunk(members, len(members)/transitionheze.SyncCommitteeSubnetCount))
	return &answer{data: map[string]any{"validators": members, "validator_aggregates": parts}, meta: meta}, nil
}
