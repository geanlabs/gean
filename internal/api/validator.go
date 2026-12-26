package api

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/geanlabs/gean/internal/chain"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// synced refuses duties while the node catches up: it does not know the head.
func (a *api) synced(handle func(*http.Request) (*answer, error)) func(*http.Request) (*answer, error) {
	return func(r *http.Request) (*answer, error) {
		if a.Behind() {
			return nil, httpError{http.StatusServiceUnavailable, "the node is syncing"}
		}
		return handle(r)
	}
}

// number reads an unsigned number that a request names.
func number[T ~uint64](name, text string) (T, error) {
	n, err := strconv.ParseUint(text, 10, 64)
	if err != nil {
		return 0, badRequest("invalid %s %q", name, text)
	}
	return T(n), nil
}

// hexBytes reads 0x and the digits of as many bytes as into has.
func hexBytes(name, text string, into []byte) error {
	digits, ok := strings.CutPrefix(text, "0x")
	if ok && len(digits) == hex.EncodedLen(len(into)) {
		if _, err := hex.Decode(into, []byte(digits)); err == nil {
			return nil
		}
	}
	return badRequest("%s is not 0x and %d bytes in hex", name, len(into))
}

// dutyEpoch returns the epoch of a duties request, a state that has them, and the answer without data.
// The duties change if the block of the slot that dependent returns does.
func (a *api) dutyEpoch(r *http.Request, dependent func(types.Epoch) types.Slot) (types.Epoch, *versioned.State, *answer, error) {
	epoch, err := number[types.Epoch]("epoch", r.PathValue("epoch"))
	if err != nil {
		return 0, nil, nil, err
	}
	root, s, err := a.Chain.DutyState(r.Context(), epoch)
	if err != nil {
		return 0, nil, nil, err
	}
	if slot := dependent(epoch); slot < s.Slot() {
		roots := part(s, func(s *izar.BeaconState) []types.Root { return s.BlockRoots }, func(s *heze.BeaconState) []types.Root { return s.BlockRoots })
		root = roots[uint64(slot)%a.config.SlotsPerHistoricalRoot]
	}
	return epoch, s, &answer{meta: map[string]any{
		"dependent_root": hexString(root[:]), "execution_optimistic": a.Chain.Summary().Optimistic,
	}}, nil
}

func (a *api) shufflingSlot(epoch types.Epoch) types.Slot {
	return transition.ComputeShufflingDependentSlot(a.config, epoch)
}

func duty(r *registry, validator types.ValidatorIndex, slot types.Slot) map[string]any {
	return map[string]any{
		"pubkey": hexString(r.key(validator)), "validator_index": decimal(validator), "slot": decimal(slot),
	}
}

func (a *api) epochSlots(epoch types.Epoch) func(func(types.Slot) bool) {
	return func(yield func(types.Slot) bool) {
		start := transition.ComputeStartSlotAtEpoch(a.config, epoch)
		for slot := start; slot < start+types.Slot(a.config.SlotsPerEpoch); slot++ {
			if !yield(slot) {
				return
			}
		}
	}
}

func (a *api) proposerDuties(r *http.Request) (*answer, error) {
	dependent := a.shufflingSlot
	if strings.HasPrefix(r.URL.Path, "/eth/v1/") {
		// The first version is from when an epoch's proposers were settled at its start.
		dependent = func(epoch types.Epoch) types.Slot {
			start := transition.ComputeStartSlotAtEpoch(a.config, epoch)
			return start - min(start, 1)
		}
	}
	epoch, s, out, err := a.dutyEpoch(r, dependent)
	if err != nil {
		return nil, err
	}
	list, registry := []any{}, a.registryOf(s)
	for slot := range a.epochSlots(epoch) {
		proposer, ok := a.Chain.Importer.Rules().ProposerAt(s, slot)
		if !ok {
			return nil, badRequest("the proposers of epoch %d are not known", epoch)
		}
		list = append(list, duty(registry, proposer, slot))
	}
	out.data = list
	return out, nil
}

// wantedValidators reads a body with a list of validator indices.
func wantedValidators(r *http.Request) (map[types.ValidatorIndex]bool, error) {
	var list []string
	if err := body(r, &list); err != nil {
		return nil, err
	}
	wanted := map[types.ValidatorIndex]bool{}
	for _, text := range list {
		index, err := number[types.ValidatorIndex]("validator index", text)
		if err != nil {
			return nil, err
		}
		wanted[index] = true
	}
	return wanted, nil
}

func (a *api) liveness(r *http.Request) (*answer, error) {
	epoch, err := number[types.Epoch]("epoch", r.PathValue("epoch"))
	if err != nil {
		return nil, err
	}
	wanted, err := wantedValidators(r)
	if err != nil {
		return nil, err
	}
	validators := slices.Sorted(maps.Keys(wanted))
	live, err := a.Chain.Live(r.Context(), epoch, validators)
	if err != nil {
		return nil, err
	}
	list := []any{}
	for i, validator := range validators {
		list = append(list, map[string]any{"index": decimal(validator), "is_live": live[i]})
	}
	return &answer{data: list}, nil
}

func (a *api) attesterDuties(r *http.Request) (*answer, error) {
	wanted, err := wantedValidators(r)
	if err != nil {
		return nil, err
	}
	epoch, s, out, err := a.dutyEpoch(r, a.shufflingSlot)
	if err != nil {
		return nil, err
	}
	list, registry := []any{}, a.registryOf(s)
	for slot := range a.epochSlots(epoch) {
		committees, err := a.Chain.Importer.Rules().Committees(s, slot)
		if err != nil {
			return nil, err
		}
		for index, committee := range committees {
			for position, member := range committee {
				if !wanted[member] {
					continue
				}
				d := duty(registry, member, slot)
				d["committee_index"], d["committee_length"] = strconv.Itoa(index), strconv.Itoa(len(committee))
				d["committees_at_slot"], d["validator_committee_index"] = strconv.Itoa(len(committees)), strconv.Itoa(position)
				list = append(list, d)
			}
		}
	}
	out.data = list
	return out, nil
}

func (a *api) ptcDuties(r *http.Request) (*answer, error) {
	wanted, err := wantedValidators(r)
	if err != nil {
		return nil, err
	}
	epoch, s, out, err := a.dutyEpoch(r, a.shufflingSlot)
	if err != nil {
		return nil, err
	}
	list, registry := []any{}, a.registryOf(s)
	for slot := range a.epochSlots(epoch) {
		committee, ok := a.Chain.Importer.Rules().PTC(s, slot)
		if !ok {
			return nil, badRequest("the payload timeliness committees of epoch %d are not known", epoch)
		}
		members := slices.Clone(committee)
		slices.Sort(members)
		for _, member := range slices.Compact(members) {
			if wanted[member] {
				list = append(list, duty(registry, member, slot))
			}
		}
	}
	out.data = list
	return out, nil
}

func (a *api) attestationData(r *http.Request) (*answer, error) {
	slot, err := number[types.Slot]("slot", r.URL.Query().Get("slot"))
	if err != nil {
		return nil, err
	}
	data, err := a.Chain.AttestationData(r.Context(), slot)
	if err != nil {
		return nil, err
	}
	return a.container(data, slot, nil)
}

func (a *api) payloadAttestationData(r *http.Request) (*answer, error) {
	slot, err := number[types.Slot]("slot", r.URL.Query().Get("slot"))
	if err != nil {
		return nil, err
	}
	data, err := a.Chain.PayloadAttestationData(r.Context(), slot)
	if err != nil {
		return nil, err
	}
	if data == nil {
		return &answer{status: http.StatusNoContent}, nil
	}
	return a.container(data, slot, nil)
}

// prepareProposers takes the fee recipients of the validators of a validator client.
func (a *api) prepareProposers(r *http.Request) (*answer, error) {
	var list []struct {
		ValidatorIndex string `json:"validator_index"`
		FeeRecipient   string `json:"fee_recipient"`
	}
	if err := body(r, &list); err != nil {
		return nil, err
	}
	preferences := map[types.ValidatorIndex]chain.PayloadPreference{}
	for _, entry := range list {
		index, err := number[types.ValidatorIndex]("validator index", entry.ValidatorIndex)
		if err != nil {
			return nil, err
		}
		var preference chain.PayloadPreference
		if err := hexBytes("fee_recipient", entry.FeeRecipient, preference.FeeRecipient[:]); err != nil {
			return nil, err
		}
		preferences[index] = preference
	}
	a.Chain.Prefer(preferences)
	return &answer{}, nil
}

// made has the node make the block that a request asks for.
func (a *api) made(r *http.Request, slot types.Slot, terms chain.BidTerms) (*chain.Produced, error) {
	query := r.URL.Query()
	reveal, err := a.reveal(slot, query.Get("randao_reveal"))
	if err != nil {
		return nil, err
	}
	var graffiti [32]byte
	if text := query.Get("graffiti"); text != "" {
		if err := hexBytes("graffiti", text, graffiti[:]); err != nil {
			return nil, err
		}
	}
	return a.Chain.Produce(r.Context(), slot, reveal, graffiti, terms)
}

// produceFulu returns a block with the payload in it, and the blobs of that. The node asks no builder for one.
//
// https://github.com/ethereum/beacon-APIs/blob/master/apis/validator/block.v3.yaml
func (a *api) produceFulu(r *http.Request) (*answer, error) {
	slot, err := a.slotToPropose(r, true)
	if err != nil {
		return nil, err
	}
	made, err := a.made(r, slot, chain.BidTerms{})
	if err != nil {
		return nil, err
	}
	out, err := a.container(&fulu.BlockContents{Block: &made.Block.Fulu.Message, KZGProofs: made.Blobs.Proofs, Blobs: made.Blobs.Blobs}, slot, nil)
	if err != nil {
		return nil, err
	}
	out.headers = map[string]string{
		"Eth-Execution-Payload-Blinded": "false", "Eth-Execution-Payload-Value": made.Value.String(), "Eth-Consensus-Block-Value": "0",
	}
	out.meta = map[string]any{"execution_payload_blinded": false, "execution_payload_value": made.Value.String(), "consensus_block_value": "0"}
	return out, nil
}

// slotToPropose returns the slot that a request wants a block of. It has to be of Fulu, or of a later fork.
func (a *api) slotToPropose(r *http.Request, inFulu bool) (types.Slot, error) {
	slot, err := number[types.Slot]("slot", r.PathValue("slot"))
	if err != nil {
		return 0, err
	}
	if fork := a.config.ForkAt(transition.ComputeEpochAtSlot(a.config, slot)); (fork == types.Fulu) != inFulu {
		return 0, badRequest("slot %d is of %s, whose blocks another version of this endpoint makes", slot, fork)
	}
	return slot, nil
}

func (a *api) produceBlock(r *http.Request) (*answer, error) {
	slot, err := a.slotToPropose(r, false)
	if err != nil {
		return nil, err
	}
	query := r.URL.Query()
	withPayload, err := strconv.ParseBool(query.Get("include_payload"))
	if err != nil {
		return nil, badRequest("include_payload is not true or false")
	}
	terms, err := bidTerms(r)
	if err != nil {
		return nil, err
	}
	made, err := a.made(r, slot, terms)
	if err != nil {
		return nil, err
	}
	// The payload of a builder is not here.
	withPayload = withPayload && made.Envelope != nil
	var out *answer
	if withPayload {
		out, err = a.container(contentsOf(made), slot, nil)
	} else {
		out, err = a.container(made.Block.Message(), slot, nil)
	}
	if err != nil {
		return nil, err
	}
	out.headers = map[string]string{
		"Eth-Execution-Payload-Included": strconv.FormatBool(withPayload),
		"Eth-Execution-Payload-Value":    made.Value.String(), "Eth-Consensus-Block-Value": "0",
	}
	out.meta = map[string]any{
		"execution_payload_included": withPayload, "execution_payload_value": made.Value.String(), "consensus_block_value": "0",
	}
	return out, nil
}

// reveal reads a randao reveal in the form of the fork of a slot.
func (a *api) reveal(slot types.Slot, text string) (reveal chain.Reveal, err error) {
	if a.config.ForkAt(transition.ComputeEpochAtSlot(a.config, slot)) != types.Izar {
		return reveal, hexBytes("randao_reveal", text, reveal.BLS[:])
	}
	var encoded [len(izar.VRFProof{}) * len(izar.VRFProof{}[0])]byte
	if err := hexBytes("randao_reveal", text, encoded[:]); err != nil {
		return reveal, err
	}
	for i := range reveal.Izar {
		copy(reveal.Izar[i][:], encoded[i*len(reveal.Izar[i]):])
	}
	return reveal, nil
}

// contentsOf returns a pointer to the fork's container of a block with its payload.
func contentsOf(made *chain.Produced) any {
	switch block, envelope, blobs := made.Block, made.Envelope, &made.Blobs; {
	case block.Gloas != nil:
		return &gloas.BlockContents{
			Block: &block.Gloas.Message, ExecutionPayloadEnvelope: &envelope.Gloas.Message, KZGProofs: blobs.Proofs, Blobs: blobs.Blobs,
		}
	case block.Heze != nil:
		return &heze.BlockContents{
			Block: &block.Heze.Message, ExecutionPayloadEnvelope: &envelope.Heze.Message, KZGProofs: blobs.Proofs, Blobs: blobs.Blobs,
		}
	default:
		return &izar.BlockContents{
			Block: &block.Izar.Message, ExecutionPayloadEnvelope: &envelope.Izar.Message, KZGProofs: blobs.Proofs, Blobs: blobs.Blobs,
		}
	}
}

// bidTerms reads the BuilderConfig of a request for a block. The node asks no builder for a bid, so it takes only what
// applies to those that come by gossip.
//
// https://github.com/ethereum/beacon-APIs/blob/master/types/gloas/builder_entry.yaml
func bidTerms(r *http.Request) (chain.BidTerms, error) {
	var none chain.BidTerms
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return none, badRequest("body: %v", err)
	}
	if media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); media == "application/octet-stream" {
		// The minimum, the factor and the offset of the builders.
		if len(data) < 20 || binary.LittleEndian.Uint32(data[16:]) != 20 || !isBuilderList(data[20:]) {
			return none, badRequest("body: not a BuilderConfig")
		}
		return chain.BidTerms{Min: types.Gwei(binary.LittleEndian.Uint64(data)), Boost: binary.LittleEndian.Uint64(data[8:])}, nil
	}
	var config struct {
		Min      *types.Gwei        `json:"min_bid,string"`
		Boost    *uint64            `json:"builder_boost_factor,string"`
		Builders *[]json.RawMessage `json:"builders"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return none, badRequest("body: %v", err)
	}
	if config.Min == nil || config.Boost == nil || config.Builders == nil {
		return none, badRequest("body: not a BuilderConfig")
	}
	return chain.BidTerms{Min: *config.Min, Boost: *config.Boost}, nil
}

// isBuilderList reports whether data is the SSZ of a list of BuilderEntry, as far as their parts go. What is in these does
// not matter, as the node asks no builder.
func isBuilderList(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	if len(data) < 4 {
		return false
	}
	const maxBuilders, maxURL = 64, 2048
	count := int(binary.LittleEndian.Uint32(data)) / 4
	if count == 0 || count > maxBuilders {
		return false
	}
	entries, ok := variableParts(data, 4*count, count)
	return ok && !slices.ContainsFunc(entries, func(entry []byte) bool {
		// The URL, the authentication and the keys, and then three numbers.
		parts, ok := variableParts(entry, 36, 3)
		return !ok || len(parts[0]) == 0 || len(parts[0]) > maxURL
	})
}

// variableParts splits the SSZ of something that begins with the offsets of its parts. The first one is at the end of what
// has a fixed size.
func variableParts(data []byte, fixed, count int) ([][]byte, bool) {
	if len(data) < fixed || int(binary.LittleEndian.Uint32(data)) != fixed {
		return nil, false
	}
	parts := make([][]byte, count)
	end := len(data)
	for i := count - 1; i >= 0; i-- {
		start := int(binary.LittleEndian.Uint32(data[4*i:]))
		if start < fixed || start > end {
			return nil, false
		}
		parts[i], end = data[start:end], start
	}
	return parts, true
}

// madeEnvelope returns the envelope of a block that produceBlock returned without it.
func (a *api) madeEnvelope(r *http.Request) (*answer, error) {
	slot, err := number[types.Slot]("slot", r.PathValue("slot"))
	if err != nil {
		return nil, err
	}
	root, ok := parseRoot(r.PathValue("block_root"))
	if !ok {
		return nil, badRequest("invalid block root")
	}
	made := a.Chain.Made(root)
	if made == nil || made.Block.Slot() != slot {
		return nil, notFound("this node did not make block %x of slot %d", root, slot)
	}
	return a.container(made.Envelope.Unsigned(), slot, nil)
}
