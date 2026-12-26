// Package rulesfuzz feeds odd blocks to the chain rules.
package rulesfuzz

import (
	"bytes"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/transition/rules"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
)

// blocksPerRun is the most blocks that a run of the fuzzer makes. Each is up to 31 slots after the last.
const blocksPerRun = 4

// fuzzChain is what a chain of the fuzzer starts with.
type fuzzChain struct {
	config *types.Config
	state  *versioned.State
	// reveals are of the proposers of Izar, by slot. A run does not get further.
	reveals []izar.VRFProof
}

// fuzzChains returns a chain from Fulu to Gloas, one from Gloas to Heze, and one of Izar.
func fuzzChains(f *testing.F) []fuzzChain {
	const never = types.FarFutureEpoch
	fromFulu, fromGloas, ofIzar := testchain.NewFulu(f, 2), testchain.NewBLS(f, 2, never), testchain.New(f)
	chains := []fuzzChain{
		{fromFulu.Config, fromFulu.State, nil}, {fromGloas.Config, fromGloas.State, nil},
		{ofIzar.Config, &versioned.State{Izar: ofIzar.Genesis.State}, nil},
	}
	for slot := range types.Slot(blocksPerRun*31 + 1) {
		chains[2].reveals = append(chains[2].reveals, ofIzar.Reveal(slot))
	}
	for i := range chains {
		// Validators may leave soon.
		config := *chains[i].config
		config.ShardCommitteePeriod = 1
		chains[i].config = &config
	}
	return chains
}

// FuzzRules makes chains of odd blocks, on odd states. The rules may refuse one, but not panic. Whoever makes a block and
// whoever checks it have to agree on its post state, whose root has to be that of all its content, and the parent's state
// has to stay as it is.
func FuzzRules(f *testing.F) {
	chains := fuzzChains(f)
	for i := range chains {
		f.Add(bytes.Repeat([]byte{byte(i)}, 8))
		for seed := range 12 {
			data := []byte{byte(i)}
			for n := range 400 {
				data = append(data, byte(n*n*(2*seed+1)+seed*37)>>1)
			}
			f.Add(data)
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		d := &draw{data: data}
		chain := chains[d.n(len(chains))]
		run := &fuzzRun{t: t, draw: d, fuzzChain: chain, rules: rules.New(chain.config)}
		run.state = run.oddState(chain.state)
		for range blocksPerRun {
			if len(d.data) == 0 || !run.block() {
				return
			}
		}
	})
}

// draw makes choices from the input, and the first of each once that has ended.
type draw struct {
	data []byte
	// These are what values are taken from.
	slot       types.Slot
	epoch      types.Epoch
	validators int
	builders   int
	// beyond is set if an index may be too high. None in a state is.
	beyond  bool
	roots   []types.Root
	pubkeys [][]byte
}

func (d *draw) n(choices int) int {
	if len(d.data) == 0 {
		return 0
	}
	b := d.data[0]
	d.data = d.data[1:]
	return int(b) % choices
}

// index returns that of one of so many. If it may be too high, the first one that is comes often.
func (d *draw) index(of int) uint64 {
	if d.beyond && d.n(6) == 0 {
		return uint64(of + d.n(2))
	}
	return uint64(d.n(max(of, 1)))
}

// fill gives a value odd content, but of the kind that its type and name ask for.
func (d *draw) fill(v reflect.Value, name string) {
	const eth = 1_000_000_000
	switch v.Interface().(type) {
	case types.ValidatorIndex:
		v.SetUint(d.index(d.validators))
		return
	case types.BuilderIndex:
		v.SetUint(d.index(d.builders))
		return
	case types.CommitteeIndex:
		v.SetUint(uint64(d.n(3)))
		return
	case types.Slot:
		v.SetUint(uint64(d.slot - min(d.slot, types.Slot(d.n(10)))))
		return
	case types.Epoch:
		v.SetUint([]uint64{uint64(d.epoch), uint64(d.epoch) + 1, 0, uint64(d.epoch) + 300, math.MaxUint64}[d.n(5)])
		return
	case types.Gwei:
		v.SetUint([]uint64{32 * eth, 0, 1, eth, 33 * eth, 2048 * eth, 5000 * eth}[d.n(7)])
		return
	}
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			d.fill(v.Field(i), v.Type().Field(i).Name)
		}
		// The two halves of a slashing are of one offender, and differ in little.
		if v.NumField() == 2 && v.Type().Field(0).Type == v.Type().Field(1).Type && d.n(4) > 0 {
			v.Field(1).Set(v.Field(0))
			for half := v.Field(1); half.Kind() == reflect.Struct; {
				i := d.n(half.NumField())
				if half = half.Field(i); half.Kind() != reflect.Struct {
					d.fill(half, "")
				}
			}
		}
	case reflect.Slice:
		list := reflect.MakeSlice(v.Type(), d.n(3), 3)
		for i := range list.Len() {
			d.fill(list.Index(i), name)
		}
		v.Set(list)
	case reflect.Array:
		if v.Type().Elem().Kind() != reflect.Uint8 {
			return
		}
		from := []byte{byte(d.n(256))}
		switch {
		case strings.Contains(strings.ToLower(name), "pubkey") && len(d.pubkeys) > 0:
			from = d.pubkeys[d.n(len(d.pubkeys))]
		case v.Len() == 32 && len(d.roots) > 0 && d.n(4) > 0:
			from = d.roots[d.n(len(d.roots))][:]
		case strings.Contains(name, "Address") && d.n(4) > 0:
			// The validators' credentials end with their numbers.
			from = append(make([]byte, 19), byte(d.n(64)))
		}
		reflect.Copy(v, reflect.ValueOf(from))
	case reflect.Uint8:
		v.SetUint(uint64(d.n(4)))
	case reflect.Uint64:
		v.SetUint(uint64(d.n(8)))
	case reflect.Bool:
		v.SetBool(d.n(2) == 1)
	}
}

type fuzzRun struct {
	*draw
	fuzzChain
	t     *testing.T
	rules *rules.Rules
	// requests are those of the last block's payload.
	requests izar.ExecutionRequests
}

func (r *fuzzRun) root(value any) types.Root {
	r.t.Helper()
	root, err := r.config.SSZ().HashTreeRoot(value)
	if err != nil {
		r.t.Fatal(err)
	}
	return root
}

func (r *fuzzRun) copyOf(b *versioned.Block) (*versioned.Block, error) {
	encoded, err := r.config.SSZ().MarshalSSZ(b.Value())
	if err != nil {
		return nil, err
	}
	other, err := versioned.NewBlock(b.Fork())
	if err != nil {
		return nil, err
	}
	return other, r.config.SSZ().UnmarshalSSZ(other.Value(), encoded)
}

// look learns what values to draw for a state.
func (r *fuzzRun) look(s *versioned.State) {
	r.slot, r.epoch = s.Slot(), types.Epoch(uint64(s.Slot())/r.config.SlotsPerEpoch)
	v := reflect.ValueOf(s.Value()).Elem()
	validators := v.FieldByName("Validators")
	r.validators, r.pubkeys = validators.Len(), nil
	for i := range min(r.validators, 8) {
		key := validators.Index(i).FieldByName("Pubkey")
		of := make([]byte, key.Len())
		reflect.Copy(reflect.ValueOf(of), key)
		r.pubkeys = append(r.pubkeys, of)
	}
	if builders := v.FieldByName("Builders"); builders.IsValid() {
		r.builders = builders.Len()
	}
	r.roots = slices.Clone(blockRoots(s))
}

// oddState returns a state with a few odd fields of validators, balances, and operations that wait.
func (r *fuzzRun) oddState(from *versioned.State) *versioned.State {
	s, err := versioned.NewState(from.Fork())
	if err != nil {
		r.t.Fatal(err)
	}
	encoded, err := r.config.SSZ().MarshalSSZ(from.Value())
	if err == nil {
		err = r.config.SSZ().UnmarshalSSZ(s.Value(), encoded)
	}
	if err != nil {
		r.t.Fatal(err)
	}
	r.look(s)
	v := reflect.ValueOf(s.Value()).Elem()
	for range r.n(8) {
		index := r.n(r.validators)
		validator := v.FieldByName("Validators").Index(index)
		if i := r.n(validator.NumField()); validator.Type().Field(i).Name != "Pubkey" {
			r.fill(validator.Field(i), validator.Type().Field(i).Name)
		}
		r.fill(v.FieldByName("Balances").Index(index), "")
	}
	for _, name := range []string{"PendingDeposits", "PendingPartialWithdrawals", "PendingConsolidations", "Builders", "BuilderPendingWithdrawals"} {
		if list := v.FieldByName(name); list.IsValid() && r.n(3) == 1 {
			r.fill(list, name)
			r.builders = max(r.builders, 0)
		}
	}
	r.look(s)
	// Those of builders that are gone cannot be there.
	if list := v.FieldByName("BuilderPendingWithdrawals"); list.IsValid() && r.builders == 0 {
		list.SetZero()
	}
	return s
}

// block adds a block to the chain, and reports whether there may be another.
func (r *fuzzRun) block() bool {
	slot := r.state.Slot() + 1 + []types.Slot{0, 0, 0, 1, 3, 7, 8, 30}[r.n(8)]
	before, err := r.rules.Advance(r.state, slot)
	if err != nil {
		return false
	}
	r.same("the advanced state", before)
	r.look(before)
	proposer, ok := r.rules.ProposerAt(before, slot)
	if !ok {
		return false
	}
	parent := reflect.ValueOf(before.Value()).Elem().FieldByName("LatestBlockHeader").Addr().Interface()
	r.beyond = true
	base, err := r.base(before, slot, proposer, r.root(parent))
	if err != nil {
		return false
	}
	// Each operation stays in the block if the rules take it.
	best, bestPost := base, (*versioned.State)(nil)
	if post, err := r.rules.Seal(before, best, rules.Trusting); err == nil {
		bestPost = post
	}
	for range r.n(8) {
		block, err := r.copyOf(best)
		if err != nil {
			r.t.Fatal(err)
		}
		r.operation(before, block)
		// No block comes to the rules but from its encoding.
		if block, err = r.copyOf(block); err != nil {
			continue
		}
		if post, err := r.rules.Seal(before, block, rules.Trusting); err == nil {
			best, bestPost = block, post
		}
	}
	r.broken(best)
	if bestPost == nil {
		return false
	}
	stateRoot := r.root(r.state.Value())
	post, err := r.rules.Apply(r.state, best, rules.Trusting)
	if err != nil {
		r.t.Fatalf("slot %d: a block made here is refused: %v", slot, err)
	}
	r.same("the post state", post)
	if got := best.Header().StateRoot; got != r.root(post.Value()) || got != r.root(bestPost.Value()) {
		r.t.Fatalf("slot %d: the block has another state root", slot)
	}
	if r.root(r.state.Value()) != stateRoot {
		r.t.Fatalf("slot %d: the parent's state changed", slot)
	}
	r.state = post
	return true
}

// same checks the root that comes from what did not change against that of everything.
func (r *fuzzRun) same(what string, s *versioned.State) {
	r.t.Helper()
	if got, err := r.rules.Root(s); err != nil || got != r.root(s.Value()) {
		r.t.Fatalf("slot %d: the root of %s is not that of its content: %v", s.Slot(), what, err)
	}
}

// base returns a block that has only what it needs.
func (r *fuzzRun) base(before *versioned.State, slot types.Slot, proposer types.ValidatorIndex, parent types.Root) (*versioned.Block, error) {
	fork, epoch := before.Fork(), uint64(slot)/r.config.SlotsPerEpoch
	mix := before.RandaoMixes()[epoch%r.config.EpochsPerHistoricalVector]
	if fork == types.Fulu {
		_, withdrawals, err := r.rules.ForProposal(before, nil, rules.Trusting)
		if err != nil {
			return nil, err
		}
		body := &heze.BeaconBlock{Slot: slot, ProposerIndex: proposer, ParentRoot: parent, Body: heze.BeaconBlockBody{SyncAggregate: r.sync()}}
		payload := &izar.ExecutionPayload{
			ParentHash: before.LatestBlockHash(), PrevRandao: mix, GasLimit: 60_000_000, Withdrawals: withdrawals, BlockHash: types.Hash32{byte(slot)},
			BlockNumber: uint64(slot), Timestamp: before.GenesisTime() + uint64(slot)*r.config.SlotDurationMs/1000,
		}
		block := fulu.NewBeaconBlock(body, before.Fulu.Eth1Data, payload, new(izar.ExecutionRequests), r.commitments())
		return &versioned.Block{Fulu: &fulu.SignedBeaconBlock{Message: *block}}, nil
	}
	message := izar.ExecutionPayloadBid{
		ParentBlockHash: before.LatestBlockHash(), ParentBlockRoot: parent, BlockHash: types.Hash32{byte(slot)}, PrevRandao: mix,
		GasLimit: 60_000_000, Slot: slot, BlobKZGCommitments: r.commitments(),
	}
	// The last block's payload is in the chain or not.
	var requests izar.ExecutionRequests
	if last := before.LatestBid(); last.Slot > 0 && r.n(3) > 0 {
		message.ParentBlockHash, requests = last.BlockHash, r.requests
	}
	r.requests = izar.ExecutionRequests{}
	if r.n(3) > 0 {
		r.fill(reflect.ValueOf(&r.requests).Elem(), "")
	}
	if fork != types.Izar {
		// Heze and Gloas have the first five kinds and all but the last of these.
		r.requests.BuilderPQRegistrations = nil
		if fork == types.Gloas {
			r.requests.ValidatorPQRegistrations = nil
		}
	}
	// What the payload of the last slot of a fork asks for is for the next fork to take.
	bid, err := r.rules.SelfBuiltBid(fork, message, &r.requests)
	if err != nil {
		return nil, err
	}
	if fork == types.Izar {
		return &versioned.Block{Izar: &izar.SignedBeaconBlock{Message: izar.BeaconBlock{
			Slot: slot, ProposerIndex: proposer, ParentRoot: parent,
			Body: izar.BeaconBlockBody{RandaoReveal: r.reveals[slot], SignedExecutionPayloadBid: *bid.Izar, ParentExecutionRequests: requests},
		}}}, nil
	}
	block := &heze.BeaconBlock{Slot: slot, ProposerIndex: proposer, ParentRoot: parent, Body: heze.BeaconBlockBody{
		SyncAggregate: r.sync(), SignedExecutionPayloadBid: *bid.BLS, ParentExecutionRequests: requests,
	}}
	if fork == types.Heze {
		return &versioned.Block{Heze: &heze.SignedBeaconBlock{Message: *block}}, nil
	}
	return &versioned.Block{Gloas: &gloas.SignedBeaconBlock{Message: *gloas.NewBeaconBlock(block, before.Gloas.Eth1Data)}}, nil
}

func (r *fuzzRun) commitments() []types.KZGCommitment {
	return slices.Repeat([]types.KZGCommitment{{0xc0}}, r.n(3))
}

func (r *fuzzRun) sync() heze.SyncAggregate {
	bits := make([]byte, r.config.SyncCommitteeSize/8)
	for i := range bits {
		bits[i] = byte(r.n(256))
	}
	return heze.SyncAggregate{SyncCommitteeBits: bits, SyncCommitteeSignature: types.BLSSignature{0xc0}}
}

// operation adds an operation to one of the lists of a block, or changes a field of one that is there.
func (r *fuzzRun) operation(before *versioned.State, block *versioned.Block) {
	body := reflect.ValueOf(block.Message()).Elem().FieldByName("Body")
	var lists []reflect.StructField
	for _, field := range reflect.VisibleFields(body.Type()) {
		// There are none left to make.
		if field.Name != "Deposits" && field.Type.Kind() == reflect.Slice && field.Type.Elem().Kind() == reflect.Struct {
			lists = append(lists, field)
		}
	}
	if block.Fulu != nil && r.n(5) == 0 {
		r.fill(body.FieldByName("ExecutionRequests"), "")
		return
	}
	of := lists[r.n(len(lists))]
	list := body.FieldByIndex(of.Index)
	if list.Len() > 0 && r.n(3) == 0 {
		one := list.Index(r.n(list.Len()))
		i := r.n(one.NumField())
		r.fill(one.Field(i), one.Type().Field(i).Name)
		return
	}
	one := reflect.New(list.Type().Elem()).Elem()
	r.fill(one, "")
	if of.Name == "Attestations" {
		r.attestation(before, one)
	}
	if of.Name == "PayloadAttestations" {
		bits := make([]byte, r.config.PTCSize/8)
		for i := range bits {
			bits[i] = byte(r.n(256))
		}
		one.FieldByName("AggregationBits").SetBytes(bits)
	}
	list.Set(reflect.Append(list, one))
}

// attestation makes one that is right for the chain, but for a field at times.
func (r *fuzzRun) attestation(before *versioned.State, one reflect.Value) {
	if r.slot == 0 {
		return
	}
	slot := r.slot - min(r.slot, types.Slot(1+r.n(9)))
	epoch := types.Epoch(uint64(slot) / r.config.SlotsPerEpoch)
	at := func(slot types.Slot) types.Root {
		return blockRoots(before)[uint64(slot)%r.config.SlotsPerHistoricalRoot]
	}
	v := reflect.ValueOf(before.Value()).Elem()
	source, _ := v.FieldByName("CurrentJustifiedCheckpoint").Interface().(izar.Checkpoint)
	if epoch < r.epoch {
		source, _ = v.FieldByName("PreviousJustifiedCheckpoint").Interface().(izar.Checkpoint)
	}
	committees, err := r.rules.Committees(before, slot)
	if err != nil {
		return
	}
	data := izar.AttestationData{
		Slot: slot, Index: types.CommitteeIndex(r.n(2)), BeaconBlockRoot: at(slot), Source: source,
		Target: izar.Checkpoint{Epoch: epoch, Root: at(types.Slot(uint64(epoch) * r.config.SlotsPerEpoch))},
	}
	one.FieldByName("Data").Set(reflect.ValueOf(data))
	members, committeeBits := 0, make([]byte, (r.config.MaxCommitteesPerSlot+7)/8)
	for i, committee := range committees {
		if i == 0 || r.n(2) == 0 {
			committeeBits[i/8] |= 1 << (i % 8)
			members += len(committee)
		}
	}
	bits, voters := make([]byte, members/8+1), 0
	for i := range members {
		if r.n(4) > 0 || i == 0 {
			bits[i/8] |= 1 << (i % 8)
			voters++
		}
	}
	bits[members/8] |= 1 << (members % 8)
	// At times there is one committee more than the slot has, or fewer bits than members.
	switch r.n(8) {
	case 0:
		committeeBits[len(committees)/8] |= 1 << (len(committees) % 8)
	case 1:
		bits = []byte{1 << r.n(8)}
	}
	one.FieldByName("AggregationBits").SetBytes(bits)
	one.FieldByName("CommitteeBits").SetBytes(committeeBits)
	if signatures := one.FieldByName("Signature"); signatures.Kind() == reflect.Slice {
		signatures.Set(reflect.MakeSlice(signatures.Type(), voters, voters))
	}
}

// broken changes bytes of an encoded block. What still decodes may be refused, but not panic.
func (r *fuzzRun) broken(block *versioned.Block) {
	encoded, err := r.config.SSZ().MarshalSSZ(block.Value())
	if err != nil {
		r.t.Fatal(err)
	}
	for range 1 + r.n(3) {
		encoded[(r.n(256)<<8|r.n(256))%len(encoded)] ^= byte(1 + r.n(255))
	}
	changed, err := versioned.NewBlock(block.Fork())
	if err != nil {
		r.t.Fatal(err)
	}
	// Blocks of a far slot are refused before the rules see them.
	if err := r.config.SSZ().UnmarshalSSZ(changed.Value(), encoded); err != nil || changed.Slot() > block.Slot()+64 {
		return
	}
	if _, err := r.rules.Apply(r.state, changed, rules.Trusting); err != nil {
		return
	}
}

func blockRoots(s *versioned.State) []types.Root {
	roots, _ := reflect.ValueOf(s.Value()).Elem().FieldByName("BlockRoots").Interface().([]types.Root)
	return roots
}
