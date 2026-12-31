package api

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common/hexutil"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/specjson"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
)

// blsFixture is a node from Gloas on, whose validators do all of their duties over the API.
type blsFixture struct {
	*fixture
	keys *testchain.BLS
	// fulu is nil for a chain that starts with Gloas.
	fulu *testchain.Fulu
	// unsigned are the slots in which the sync committee does nothing.
	unsigned map[types.Slot]bool
}

func newBLSFixture(t *testing.T, izarEpoch types.Epoch) *blsFixture {
	keys := testchain.NewBLS(t, 1, izarEpoch)
	return &blsFixture{fixture: newFixtureOn(t, keys.Config, keys.Genesis, keys.State, 1), keys: keys}
}

func newFuluFixture(t *testing.T, gloasEpoch types.Epoch) *blsFixture {
	f := testchain.NewFulu(t, gloasEpoch)
	return &blsFixture{fixture: newFixtureOn(t, f.Config, f.Genesis, f.State, 1), keys: f.BLS, fulu: f}
}

// ask returns the answer of a request that has to go well.
func (f *blsFixture) ask(method, path, body string) any {
	f.t.Helper()
	code, got := f.get(method, path, body)
	if code != 200 {
		f.t.Fatalf("%s %s: status %d, %.500v", method, path, code, got)
	}
	return got
}

// read puts the data of an answer in a container.
func (f *blsFixture) read(answer any, path string, into any) {
	f.t.Helper()
	text, err := json.Marshal(at(f.t, answer, path))
	if err == nil {
		err = specjson.Unmarshal(text, into)
	}
	if err != nil {
		f.t.Fatalf("%s: %v", path, err)
	}
}

func (f *blsFixture) hash(object any) types.Root {
	f.t.Helper()
	root, err := f.config.SSZ().HashTreeRoot(object)
	if err != nil {
		f.t.Fatal(err)
	}
	return root
}

func (f *blsFixture) epoch(slot types.Slot) types.Epoch {
	return types.Epoch(uint64(slot) / f.config.SlotsPerEpoch)
}

// numberRoot is the root of a number.
func numberRoot(n uint64) (root types.Root) {
	binary.LittleEndian.PutUint64(root[:], n)
	return root
}

// place is a duty.
type place struct {
	validator types.ValidatorIndex
	// committee and seat are of attesters.
	committee, seat uint64
	pubkey          string
}

// duties returns the duties of a slot in the answer for its epoch.
func (f *blsFixture) duties(method, name string, slot types.Slot) (all []place) {
	f.t.Helper()
	var everyone []string
	for i := range testchain.Validators {
		everyone = append(everyone, strconv.Quote(strconv.Itoa(i)))
	}
	got := f.ask(method, fmt.Sprintf("%s/%d", name, f.epoch(slot)), "["+strings.Join(everyone, ",")+"]")
	number := func(d map[string]any, field string) uint64 {
		text, _ := d[field].(string)
		n, _ := strconv.ParseUint(text, 10, 64)
		return n
	}
	for _, entry := range at(f.t, got, "data").([]any) {
		d := entry.(map[string]any)
		if d["slot"] == decimal(slot) {
			all = append(all, place{
				types.ValidatorIndex(number(d, "validator_index")), number(d, "committee_index"),
				number(d, "validator_committee_index"), d["pubkey"].(string),
			})
		}
	}
	return all
}

// propose makes, signs and publishes the block of a slot, and returns it.
func (f *blsFixture) propose(slot types.Slot) *versioned.Block {
	f.t.Helper()
	epoch := f.epoch(slot)
	fork := f.config.ForkAt(epoch)
	proposers := f.duties("GET", "/eth/v2/validator/duties/proposer", slot)
	keySize := 48
	if fork == types.Izar {
		keySize = 40
	}
	if len(proposers) != 1 || len(proposers[0].pubkey) != 2+2*keySize {
		f.t.Fatalf("slot %d: proposers %v", slot, proposers)
	}
	proposer := proposers[0].validator
	sign := func(object any, domain byte) types.BLSSignature {
		return f.keys.Sign(proposer, object, [4]byte{domain}, epoch)
	}

	reveal := fmt.Sprintf("0x%x", sign(numberRoot(uint64(epoch)), 2))
	if fork == types.Izar {
		reveal = "0x"
		for _, part := range f.keys.Reveal(slot) {
			reveal += fmt.Sprintf("%x", part)
		}
	}
	if fork == types.Fulu {
		return f.proposeFulu(slot, reveal)
	}
	response := f.post(fmt.Sprintf("/eth/v4/validator/blocks/%d?include_payload=true&randao_reveal=%s", slot, reveal))
	var got any
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || response.Code != 200 || at(f.t, got, "version") != fork.String() {
		f.t.Fatalf("slot %d: status %d, %.300s", slot, response.Code, response.Body)
	}
	block, err := versioned.NewBlock(fork)
	if err != nil {
		f.t.Fatal(err)
	}
	envelope, err := versioned.NewEnvelope(fork)
	if err != nil {
		f.t.Fatal(err)
	}
	f.read(got, "data.block", block.Message())
	f.read(got, "data.execution_payload_envelope", envelope.Unsigned())
	switch fork {
	case types.Gloas:
		block.Gloas.Signature, envelope.Gloas.Signature = sign(block.Message(), 0), sign(envelope.Unsigned(), 0x0b)
	case types.Heze:
		block.Heze.Signature, envelope.Heze.Signature = sign(block.Message(), 0), sign(envelope.Unsigned(), 0x0b)
	}
	f.ask("POST", "/eth/v2/beacon/blocks", toJSON(f.t, block.Value()))
	f.ask("POST", "/eth/v1/beacon/execution_payload_envelopes", toJSON(f.t, envelope.Value()))
	if head := f.node.Summary().Head; head != f.hash(block.Message()) {
		f.t.Fatalf("slot %d: head %x is not the new block", slot, head)
	}
	return block
}

// proposeFulu is propose for a block that has its payload in it, and that is published with the blobs of that.
func (f *blsFixture) proposeFulu(slot types.Slot, reveal string) *versioned.Block {
	f.t.Helper()
	response := f.serve(httptest.NewRequest("GET", fmt.Sprintf("/eth/v3/validator/blocks/%d?randao_reveal=%s", slot, reveal), nil))
	var got any
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || response.Code != 200 {
		f.t.Fatalf("slot %d: status %d, %.300s", slot, response.Code, response.Body)
	}
	if at(f.t, got, "version") != "fulu" || at(f.t, got, "execution_payload_blinded") != false {
		f.t.Fatalf("slot %d: a block of %v, blinded %v", slot, at(f.t, got, "version"), at(f.t, got, "execution_payload_blinded"))
	}
	made := new(fulu.BlockContents)
	f.read(got, "data", made)
	block := &versioned.Block{Fulu: &fulu.SignedBeaconBlock{Message: *made.Block}}
	f.keys.SignBlock(block, nil)
	contents := &fulu.SignedBlockContents{SignedBlock: block.Fulu, KZGProofs: made.KZGProofs, Blobs: made.Blobs}
	if len(made.Blobs) > 0 {
		wrong := *contents
		wrong.KZGProofs = slices.Clone(made.KZGProofs)
		wrong.KZGProofs[1] = types.KZGProof(hexutil.MustDecode("0x97f1d3a73197d7942695638c4fa9ac0fc3688c4f9774b905a14e3a3f171bac586c55e83ff97a1aeffb3af00adb22c6bb"))
		if code, _ := f.get("POST", "/eth/v2/beacon/blocks", toJSON(f.t, &wrong)); code != 400 {
			f.t.Errorf("slot %d: status %d of a block with a wrong proof, want 400", slot, code)
		}
		wrong.KZGProofs, wrong.Blobs = made.KZGProofs, [][]byte{slices.Clone(made.Blobs[0])}
		wrong.Blobs[0][31] ^= 1
		if code, _ := f.get("POST", "/eth/v2/beacon/blocks", toJSON(f.t, &wrong)); code != 400 {
			f.t.Errorf("slot %d: status %d of a block with another blob, want 400", slot, code)
		}
		wrong.KZGProofs, wrong.Blobs = nil, nil
		if code, _ := f.get("POST", "/eth/v2/beacon/blocks", toJSON(f.t, &wrong)); code != 400 {
			f.t.Errorf("slot %d: status %d of a block without its blobs, want 400", slot, code)
		}
	}
	f.ask("POST", "/eth/v2/beacon/blocks", toJSON(f.t, contents))
	if head := f.node.Summary().Head; head != f.hash(block.Message()) {
		f.t.Fatalf("slot %d: head %x is not the new block", slot, head)
	}
	return block
}

func (f *blsFixture) submit(path string, messages []any) {
	f.t.Helper()
	var texts []string
	for _, message := range messages {
		texts = append(texts, toJSON(f.t, message))
	}
	f.ask("POST", path, "["+strings.Join(texts, ",")+"]")
}

// attest has the validators send their votes of a slot before Izar, and one of each committee the aggregate.
func (f *blsFixture) attest(slot types.Slot) {
	f.t.Helper()
	epoch := f.epoch(slot)
	data := new(izar.AttestationData)
	f.read(f.ask("GET", fmt.Sprintf("/eth/v1/validator/attestation_data?slot=%d&committee_index=0", slot), ""), "data", data)
	attesters := f.duties("POST", "/eth/v1/validator/duties/attester", slot)
	var votes []any
	voters := map[uint64][]place{}
	for _, d := range attesters {
		votes = append(votes, &heze.SingleAttestation{
			CommitteeIndex: types.CommitteeIndex(d.committee), AttesterIndex: d.validator, Data: *data,
			Signature: f.keys.Sign(d.validator, data, [4]byte{1}, epoch),
		})
		voters[d.committee] = append(voters[d.committee], d)
	}
	if len(votes) != testchain.Validators/int(f.config.SlotsPerEpoch) { //nolint:gosec // It is small.
		f.t.Fatalf("slot %d: %d attesters", slot, len(votes))
	}
	aggregatePath := func(committee uint64, root types.Root) string {
		return fmt.Sprintf("/eth/v2/validator/aggregate_attestation?slot=%d&committee_index=%d&attestation_data_root=0x%x", slot, committee, root)
	}
	root := f.hash(data)
	if code, _ := f.get("GET", aggregatePath(0, root), ""); code != 404 {
		f.t.Errorf("slot %d: an aggregate without votes: status %d, want 404", slot, code)
	}
	f.submit("/eth/v2/beacon/pool/attestations", votes)
	var aggregates []any
	for committee, members := range voters {
		aggregate := &heze.SignedAggregateAndProof{Message: heze.AggregateAndProof{AggregatorIndex: members[0].validator}}
		message := &aggregate.Message
		f.read(f.ask("GET", aggregatePath(committee, root), ""), "data", &message.Aggregate)
		if got := transition.BitlistCount(message.Aggregate.AggregationBits); got != len(members) {
			f.t.Errorf("slot %d: an aggregate of %d votes, want %d", slot, got, len(members))
		}
		message.SelectionProof = f.keys.Sign(members[0].validator, numberRoot(uint64(slot)), [4]byte{5}, epoch)
		var toSign any = message
		if f.config.ForkAt(epoch) == types.Fulu {
			toSign = &fulu.NewSignedAggregateAndProof(aggregate).Message
		}
		aggregate.Signature = f.keys.Sign(members[0].validator, toSign, [4]byte{6}, epoch)
		aggregates = append(aggregates, aggregate)
	}
	if code, _ := f.get("GET", aggregatePath(0, types.Root{1}), ""); code != 404 {
		f.t.Errorf("slot %d: an aggregate for other data: status %d, want 404", slot, code)
	}
	f.submit("/eth/v2/validator/aggregate_and_proofs", aggregates)

	if !f.unsigned[slot] {
		f.syncCommittee(slot, data.BeaconBlockRoot)
	}
	if f.config.ForkAt(epoch) == types.Fulu {
		if code, _ := f.get("GET", fmt.Sprintf("/eth/v1/validator/payload_attestation_data?slot=%d", slot), ""); code == 200 {
			f.t.Errorf("slot %d: there is a payload to vote on", slot)
		}
		return
	}
	payload := new(izar.PayloadAttestationData)
	f.read(f.ask("GET", fmt.Sprintf("/eth/v1/validator/payload_attestation_data?slot=%d", slot), ""), "data", payload)
	var payloadVotes []any
	for _, d := range f.duties("POST", "/eth/v1/validator/duties/ptc", slot) {
		payloadVotes = append(payloadVotes, &heze.PayloadAttestationMessage{
			ValidatorIndex: d.validator, Data: *payload, Signature: f.keys.Sign(d.validator, payload, [4]byte{0x0c}, epoch),
		})
	}
	f.submit("/eth/v1/beacon/pool/payload_attestations", payloadVotes)
}

// syncCommittee has the sync committee sign a block, and one member of each part send the contribution.
func (f *blsFixture) syncCommittee(slot types.Slot, block types.Root) {
	f.t.Helper()
	epoch, size := f.epoch(slot), f.config.SyncCommitteeSize/4
	var everyone []string
	for i := range testchain.Validators {
		everyone = append(everyone, strconv.Quote(strconv.Itoa(i)))
	}
	got := f.ask("POST", fmt.Sprintf("/eth/v1/validator/duties/sync/%d", f.epoch(slot+1)), "["+strings.Join(everyone, ",")+"]")
	var messages []any
	aggregators := map[uint64]types.ValidatorIndex{}
	seats := 0
	for _, entry := range at(f.t, got, "data").([]any) {
		d := entry.(map[string]any)
		index, err := strconv.ParseUint(d["validator_index"].(string), 10, 64)
		if err != nil {
			f.t.Fatal(err)
		}
		validator := types.ValidatorIndex(index)
		for _, seat := range d["validator_sync_committee_indices"].([]any) {
			position, err := strconv.ParseUint(seat.(string), 10, 64)
			if err != nil {
				f.t.Fatal(err)
			}
			aggregators[position/size] = validator
			seats++
		}
		messages = append(messages, &heze.SyncCommitteeMessage{
			Slot: slot, BeaconBlockRoot: block, ValidatorIndex: validator, Signature: f.keys.Sign(validator, block, [4]byte{7}, epoch),
		})
	}
	if f.config.ForkAt(f.epoch(slot+1)) == types.Izar {
		if seats != 0 {
			f.t.Errorf("slot %d: %d members of a sync committee in Izar", slot, seats)
		}
		return
	}
	if seats != int(f.config.SyncCommitteeSize) { //nolint:gosec // It is small.
		f.t.Fatalf("slot %d: %d members of the sync committee", slot, seats)
	}
	f.submit("/eth/v1/beacon/pool/sync_committees", messages)
	var contributions []any
	for part, aggregator := range aggregators {
		signed := &heze.SignedContributionAndProof{Message: heze.ContributionAndProof{AggregatorIndex: aggregator}}
		message := &signed.Message
		path := fmt.Sprintf("/eth/v1/validator/sync_committee_contribution?slot=%d&subcommittee_index=%d&beacon_block_root=0x%x", slot, part, block)
		f.read(f.ask("GET", path, ""), "data", &message.Contribution)
		selection := &struct {
			Slot              types.Slot
			SubcommitteeIndex uint64
		}{slot, part}
		message.SelectionProof = f.keys.Sign(aggregator, selection, [4]byte{8}, epoch)
		signed.Signature = f.keys.Sign(aggregator, message, [4]byte{9}, epoch)
		contributions = append(contributions, signed)
	}
	f.submit("/eth/v1/validator/contribution_and_proofs", contributions)
}

// views reads what the API says of the head in a fork.
func (f *blsFixture) views(block *versioned.Block) {
	f.t.Helper()
	fork, root, header := block.Fork(), f.hash(block.Message()), block.Header()
	name := "head of " + fork.String()
	if got := f.ask("GET", "/eth/v2/beacon/blocks/head", ""); at(f.t, got, "version") != fork.String() || at(f.t, got, "data.message.state_root") != hexRoot(header.StateRoot) {
		f.t.Errorf("%s: block of %v", name, at(f.t, got, "version"))
	}
	got := f.ask("GET", "/eth/v1/beacon/headers/head", "")
	signed := new(izar.BeaconBlockHeader)
	f.read(got, "data.header.message", signed)
	if at(f.t, got, "data.root") != hexRoot(root) || f.hash(signed) != root {
		f.t.Errorf("%s: header %v, want one of %x", name, got, root)
	}
	// The first block of Izar cannot have the votes from before it.
	if got := f.ask("GET", "/eth/v2/beacon/blocks/head/attestations", ""); at(f.t, got, "version") != fork.String() || (len(at(f.t, got, "data").([]any)) == 0) != (fork == types.Izar) {
		f.t.Errorf("%s: attestations %.300v", name, got)
	}
	if fork == types.Fulu {
		// The payload is in the block.
		if code, _ := f.get("GET", "/eth/v1/beacon/execution_payload_envelopes/head", ""); code != 404 {
			f.t.Errorf("%s: envelope: status %d, want 404", name, code)
		}
	} else if got := f.ask("GET", "/eth/v1/beacon/execution_payload_envelopes/head", ""); at(f.t, got, "version") != fork.String() || at(f.t, got, "data.message.beacon_block_root") != hexRoot(root) {
		f.t.Errorf("%s: envelope %.300v", name, got)
	}
	if got := f.ask("GET", "/eth/v1/beacon/states/head/root", ""); at(f.t, got, "data.root") != hexRoot(header.StateRoot) {
		f.t.Errorf("%s: state root %v", name, got)
	}
	s, err := versioned.NewState(fork)
	if err != nil {
		f.t.Fatal(err)
	}
	response := f.do("GET", "/eth/v2/debug/beacon/states/head", "application/octet-stream", "")
	if err := f.config.SSZ().UnmarshalSSZ(s.Value(), response.Body.Bytes()); err != nil || f.hash(s.Value()) != header.StateRoot {
		f.t.Errorf("%s: state in SSZ: status %d, %v", name, response.Code, err)
	}
	if got := f.ask("GET", "/eth/v1/beacon/states/head/fork", ""); at(f.t, got, "data.epoch") != decimal(f.config.ForkEpoch(fork)) {
		f.t.Errorf("%s: fork %v", name, got)
	}
	for _, path := range []string{"finality_checkpoints", "randao", "pending_deposits", "proposer_lookahead", "validator_balances?id=5"} {
		f.ask("GET", "/eth/v1/beacon/states/head/"+path, "")
	}
	// Fulu has no votes on payloads.
	if code, _ := f.get("GET", "/eth/v1/beacon/states/head/ptc", ""); (code == 400) != (fork == types.Fulu) || (code != 200 && code != 400) {
		f.t.Errorf("%s: payload committee: status %d", name, code)
	}
	epoch := f.epoch(header.Slot)
	if got := f.ask("GET", "/eth/v1/beacon/states/head/committees", ""); at(f.t, got, "data.0.slot") != decimal(uint64(epoch)*f.config.SlotsPerEpoch) {
		f.t.Errorf("%s: committees %.300v", name, got)
	}
	validator := f.ask("GET", "/eth/v1/beacon/states/head/validators/7", "")
	key := at(f.t, validator, "data.validator.pubkey").(string)
	if at(f.t, validator, "data.status") != "active_ongoing" || at(f.t, f.ask("GET", "/eth/v1/beacon/states/head/validators/"+key, ""), "data.index") != "7" {
		f.t.Errorf("%s: validator %v", name, validator)
	}

	const syncCommittees = "/eth/v1/beacon/states/head/sync_committees"
	const other = "/eth/v1/beacon/states/head/committees?epoch="
	if fork == types.Izar {
		if code, _ := f.get("GET", syncCommittees, ""); code != 400 {
			f.t.Errorf("sync committees in Izar: status %d, want 400", code)
		}
		if code, _ := f.get("GET", other+"4", ""); code != 400 {
			f.t.Errorf("committees from before Izar of a state of Izar: status %d, want 400", code)
		}
		if code, _ := f.get("POST", "/eth/v1/validator/duties/attester/4", "[]"); code != 400 {
			f.t.Errorf("attesters from before Izar: status %d, want 400", code)
		}
		return
	}
	got = f.ask("GET", syncCommittees, "")
	members := at(f.t, got, "data.validators").([]any)
	parts := at(f.t, got, "data.validator_aggregates").([]any)
	if len(members) != int(f.config.SyncCommitteeSize) || len(parts) != 4 || !slices.Equal(parts[1].([]any), members[len(members)/4:len(members)/2]) { //nolint:gosec // It is small.
		f.t.Errorf("%s: sync committees %v", name, got)
	}
	if code, _ := f.get("GET", fmt.Sprintf("%s?epoch=%d", syncCommittees, 2*f.config.EpochsPerSyncCommitteePeriod), ""); code != 400 {
		f.t.Errorf("%s: a far sync committee: status %d, want 400", name, code)
	}
	if code, _ := f.get("GET", other+"5", ""); code != 400 {
		f.t.Errorf("%s: committees of Izar of an older state: status %d, want 400", name, code)
	}
}

// Validators take a chain from Gloas to Izar, over nothing but the API.
func TestDutiesAcrossForks(t *testing.T) {
	t.Parallel()
	f := newBLSFixture(t, 5)
	perEpoch := types.Slot(f.config.SlotsPerEpoch)
	voters := testchain.Validators / int(perEpoch)
	for slot := types.Slot(1); slot <= 5*perEpoch+2; slot++ {
		if slot == perEpoch {
			f.engine.SetRequests(izar.ExecutionRequests{ValidatorPQRegistrations: f.keys.Registrations()})
		}
		block := f.propose(slot)
		if slot > 1 && block.Izar == nil {
			body := f.body(block)
			if a := body.Attestations; len(a) != 1 || transition.BitlistCount(a[0].AggregationBits) != voters {
				t.Errorf("slot %d: %d attestations, want one of %d voters", slot, len(a), voters)
			}
			if bits := body.SyncAggregate.SyncCommitteeBits; slices.ContainsFunc(bits, func(b byte) bool { return b != 0xff }) {
				t.Errorf("slot %d: sync committee bits %x", slot, bits)
			}
			if len(body.PayloadAttestations) != 1 {
				t.Errorf("slot %d: %d payload attestations", slot, len(body.PayloadAttestations))
			}
		}
		// The first block has no votes to include, and those from before Izar are not taken in it.
		if total, _ := f.checkBlockRewards(slot, block); (total > 0) != (slot > 1 && block.Izar == nil) {
			t.Errorf("slot %d: %d for the proposer", slot, total)
		}
		if block.Izar == nil {
			f.attest(slot)
		}
		switch slot {
		case 2, perEpoch + 1:
			f.views(block)
			f.refusals(slot)
		case 5*perEpoch - 1:
			// The duties of the first epoch of Izar are of its own validators.
			if got := f.ask("GET", "/eth/v2/validator/duties/proposer/5", ""); len(at(t, got, "data.0.pubkey").(string)) != 82 {
				t.Errorf("proposers of the first epoch of Izar: %v", at(t, got, "data.0"))
			}
		case 5 * perEpoch:
			f.views(block)
		}
		f.clock.Advance(f.untilSlot(slot + 1))
		// The change to Izar is no reward, but moves balances too.
		if epoch := types.Epoch(slot / perEpoch); slot%perEpoch == perEpoch-1 && epoch > 0 && epoch < 4 {
			lost := 0
			if epoch == 1 {
				lost = voters // Nobody votes in the slot of the genesis block.
			}
			if up, down := f.checkAttestationRewards(epoch - 1); up != testchain.Validators-lost || down != lost {
				t.Errorf("epoch %d: %d validators got something, and %d lost", epoch-1, up, down)
			}
		}
		// The last sync committee signs the blocks up to the one before the last of Heze.
		if slot < 5*perEpoch-1 {
			continue
		}
		if got := f.ask("GET", "/eth/v1/beacon/light_client/optimistic_update", ""); at(t, got, "version") != "heze" || at(t, got, "data.signature_slot") != decimal(5*perEpoch-1) {
			t.Errorf("slot %d: an optimistic update of %v, signed in slot %v", slot, at(t, got, "version"), at(t, got, "data.signature_slot"))
		}
		root := hexRoot(f.hash(block.Message()))
		if code, _ := f.get("GET", "/eth/v1/beacon/light_client/bootstrap/"+root, ""); code != map[bool]int{true: 200, false: 404}[block.Izar == nil] {
			t.Errorf("slot %d: status %d of a bootstrap", slot, code)
		}
	}
}

// Validators take a chain from Fulu to Gloas, over nothing but the API.
func TestDutiesFromFulu(t *testing.T) {
	t.Parallel()
	const gloasEpoch = 2
	f := newFuluFixture(t, gloasEpoch)
	perEpoch := types.Slot(f.config.SlotsPerEpoch)
	voters := testchain.Validators / int(perEpoch)
	for slot := types.Slot(1); slot <= (gloasEpoch+1)*perEpoch; slot++ {
		f.engine.SetBlobs(int((slot + 1) % 2))
		block := f.propose(slot)
		if slot > 1 {
			body := f.body(block)
			if a := body.Attestations; len(a) != 1 || transition.BitlistCount(a[0].AggregationBits) != voters {
				t.Errorf("slot %d: %d attestations, want one of %d voters", slot, len(a), voters)
			}
			if bits := body.SyncAggregate.SyncCommitteeBits; slices.ContainsFunc(bits, func(b byte) bool { return b != 0xff }) {
				t.Errorf("slot %d: sync committee bits %x", slot, bits)
			}
		}
		if total, _ := f.checkBlockRewards(slot, block); (total > 0) != (slot > 1) {
			t.Errorf("slot %d: %d for the proposer", slot, total)
		}
		f.attest(slot)
		if slot == perEpoch || slot == gloasEpoch*perEpoch {
			f.views(block)
		}
		switch slot {
		case 1:
			f.secondBlock(block)
		case 2:
			f.refusals(slot)
			if code, _ := f.get("GET", "/eth/v1/beacon/blob_sidecars/head", ""); code == 500 {
				t.Error("the blobs of the head cannot be read")
			}
			for path, method := range map[string]string{"/eth/v4/validator/blocks/3": "POST", "/eth/v3/validator/blocks/16": "GET"} {
				code, got := f.get(method, path, "")
				if text, _ := at(t, got, "message").(string); code != 400 || !strings.Contains(text, "another version") {
					t.Errorf("%s: status %d, %v", path, code, got)
				}
			}
		case gloasEpoch*perEpoch - 1:
			// The payload votes of the next epoch have no voters yet.
			if code, _ := f.get("POST", fmt.Sprintf("/eth/v1/validator/duties/ptc/%d", gloasEpoch), "[\"1\"]"); code != 400 {
				t.Errorf("payload duties of the first epoch of Gloas: status %d, want 400", code)
			}
		}
		f.clock.Advance(f.untilSlot(slot + 1))
	}
}

// secondBlock sends the first block of the chain again, and then other blocks of its proposer.
func (f *blsFixture) secondBlock(head *versioned.Block) {
	f.t.Helper()
	const path = "/eth/v2/beacon/blocks?broadcast_validation=consensus_and_equivocation"
	send := func(block *fulu.SignedBeaconBlock) (int, any) {
		return f.get("POST", path, toJSON(f.t, &fulu.SignedBlockContents{SignedBlock: block}))
	}
	if code, got := send(head.Fulu); code != 200 {
		f.t.Errorf("the same block: status %d, %v", code, got)
	}
	if code, got := send(f.fulu.Build(f.fulu.First(), head.Slot(), 0, 2).Signed); code != 400 || !strings.Contains(fmt.Sprint(got), validate.ErrSeen.Error()) {
		f.t.Errorf("another valid block of the slot: status %d, %v", code, got)
	}
	future := *head.Fulu
	future.Message.Slot += 10
	if code, got := send(&future); code != 400 || !strings.Contains(fmt.Sprint(got), "future") {
		f.t.Errorf("a block of a future slot: status %d, %v", code, got)
	}
	large := *head.Fulu
	large.Message.Body.BlobKZGCommitments = make([]types.KZGCommitment, 50)
	if code, got := send(&large); code != 400 || !strings.Contains(fmt.Sprint(got), "over the limit") {
		f.t.Errorf("a block with 50 blobs: status %d, %v", code, got)
	}
}

// refusals sends messages that are not valid, but that can be read.
func (f *blsFixture) refusals(slot types.Slot) {
	f.t.Helper()
	exit := &heze.SignedVoluntaryExit{Message: heze.VoluntaryExit{ValidatorIndex: 3}}
	change := &heze.SignedBLSToExecutionChange{Message: heze.BLSToExecutionChange{ValidatorIndex: 3}}
	for _, tt := range []struct{ path, body, message string }{
		{"/eth/v1/beacon/pool/voluntary_exits", toJSON(f.t, exit), "message"},
		{"/eth/v1/beacon/pool/bls_to_execution_changes", "[" + toJSON(f.t, change) + "]", "failures.0.message"},
	} {
		code, got := f.get("POST", tt.path, tt.body)
		if text, _ := at(f.t, got, tt.message).(string); code != 400 || text == "" || strings.HasPrefix(text, "body") {
			f.t.Errorf("%s: status %d, %v", tt.path, code, got)
		}
	}
	for _, path := range []string{
		"/eth/v2/validator/aggregate_attestation?slot=1&committee_index=0", "/eth/v2/validator/aggregate_attestation?slot=x&committee_index=0",
		fmt.Sprintf("/eth/v1/validator/sync_committee_contribution?slot=%d&subcommittee_index=4&beacon_block_root=%s", slot, hexRoot(types.Root{})),
		fmt.Sprintf("/eth/v1/validator/sync_committee_contribution?slot=%d&subcommittee_index=0", slot),
	} {
		if code, _ := f.get("GET", path, ""); code != 400 {
			f.t.Errorf("%s: status %d, want 400", path, code)
		}
	}
}

// The state has the sync committees of two periods.
func TestSyncDutiesAhead(t *testing.T) {
	t.Parallel()
	f := newBLSFixture(t, 1000)
	period := f.config.EpochsPerSyncCommitteePeriod
	for _, tt := range []struct {
		epoch  uint64
		status int
		seat   string
	}{{0, 200, "7"}, {period - 1, 200, "7"}, {period, 200, "6"}, {2*period - 1, 200, "6"}, {2 * period, 400, ""}} {
		code, got := f.get("POST", fmt.Sprintf("/eth/v1/validator/duties/sync/%d", tt.epoch), `["7"]`)
		if code != tt.status || code == 200 && at(t, got, "data.0.validator_sync_committee_indices.0") != tt.seat {
			t.Errorf("epoch %d: status %d, want %d with seat %s: %.200v", tt.epoch, code, tt.status, tt.seat, got)
		}
		code, got = f.get("GET", fmt.Sprintf("/eth/v1/beacon/states/head/sync_committees?epoch=%d", tt.epoch), "")
		if code != tt.status || code == 200 && at(t, got, "data.validators."+tt.seat) != "7" {
			t.Errorf("committee of epoch %d: status %d, want %d: %.200v", tt.epoch, code, tt.status, got)
		}
	}
}

func TestSubscribe(t *testing.T) {
	t.Parallel()
	f := newBLSFixture(t, 5)
	if err := f.gossip.Update(0, nil); err != nil {
		t.Fatal(err)
	}
	const path = "/eth/v1/validator/beacon_committee_subscriptions"
	entry := func(slot, committees, index int, aggregates bool) string {
		return fmt.Sprintf(`[{"validator_index":"1","committee_index":"%d","committees_at_slot":"%d","slot":"%d","is_aggregator":%v}]`, index, committees, slot, aggregates)
	}
	for _, tt := range []struct {
		name, body string
		status     int
		outdated   bool
	}{
		{"no aggregator", entry(3, 1, 0, false), 200, false},
		{"no such committee", entry(3, 1, 1, true), 400, false},
		{"a late epoch", entry(24, 1, 0, true), 400, false},
		{"a bad slot", `[{"slot":"x","committee_index":"0","committees_at_slot":"1"}]`, 400, false},
		{"an aggregator", entry(9, 1, 0, true), 200, true},
	} {
		if code, got := f.get("POST", path, tt.body); code != tt.status || f.gossip.Outdated() != tt.outdated {
			t.Errorf("%s: status %d, outdated %v: %v", tt.name, code, f.gossip.Outdated(), got)
		}
	}
}

// A body may be of the fork that its header names, and not of today's.
func TestVersionHeader(t *testing.T) {
	t.Parallel()
	f := newBLSFixture(t, 5)
	for version, want := range map[string]string{"electra": "is not a fork", "fulu": "body: ", "x": "is not a fork", "HEZE": "body: "} {
		response := f.doAs(version, "/eth/v2/beacon/blocks", `{"message":{}}`)
		if response.Code != 400 || !strings.Contains(response.Body.String(), want) {
			t.Errorf("%s: status %d, %s", version, response.Code, response.Body)
		}
	}
}

// body returns the body of a block from before Izar.
func (f *blsFixture) body(block *versioned.Block) *heze.BeaconBlockBody {
	if block.Fulu != nil {
		return &block.Fulu.Message.Heze().Body
	}
	if block.Gloas != nil {
		return &block.Gloas.Message.Heze().Body
	}
	return &block.Heze.Message.Body
}

func (f *blsFixture) untilSlot(slot types.Slot) time.Duration {
	start := clock.FromUnixMilli(f.keys.State.GenesisTime()*1000 + uint64(slot)*f.config.SlotDurationMs)
	return start.Sub(f.clock.Now())
}

// doAs posts a body that is said to be of a version.
func (f *blsFixture) doAs(version, path, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest("POST", path, strings.NewReader(body))
	request.Header.Set("Eth-Consensus-Version", version)
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	return response
}
