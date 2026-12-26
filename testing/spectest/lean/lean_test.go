//go:build spectests

// Package lean runs leanSpec's reference tests against gean's lean code.
package lean

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common/hexutil"
	dynssz "github.com/pk910/dynamic-ssz"

	"github.com/geanlabs/gean/internal/lean/transition"
	"github.com/geanlabs/gean/internal/lean/types"
)

// runners has the code for each kind of test, by the name of its directory.
var runners = map[string]func(t *testing.T, raw json.RawMessage){
	"api_endpoint":     runAPI,
	"fork_choice":      runForkChoice,
	"justifiability":   runJustifiability,
	"networking_codec": runCodec,
	"slot_clock":       runSlotClock,
	"ssz":              runSSZ,
	"state_transition": runStateTransition,
	"sync":             runCheckpoint,
}

// testsDir is where the tests are.
func testsDir() string {
	if root := os.Getenv("GEAN_LEAN_SPEC_TESTS"); root != "" {
		return root
	}
	return "../../../spectests/lean"
}

const keysOfBefore = "these are of the scheme before leanVM's"

// skipped are the kinds of tests that gean cannot run, and why.
var skipped = map[string]string{
	"gossipsub_handler":            "the rules of gossip are libp2p's, which tests them itself",
	"poseidon_permutation":         keysOfBefore,
	"verify_signatures":            keysOfBefore,
	"verify_single_message_proofs": keysOfBefore,
}

func TestSpec(t *testing.T) {
	root := testsDir()
	if _, err := os.Stat(root); err != nil {
		if os.Getenv("GEAN_REQUIRE_SPEC_TESTS") != "" {
			t.Fatal(err)
		}
		t.Skip("no reference tests for lean")
	}
	kinds, err := os.ReadDir(filepath.Join(root, "consensus"))
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range kinds {
		t.Run(kind.Name(), func(t *testing.T) {
			run := runners[kind.Name()]
			if why := skipped[kind.Name()]; why != "" {
				t.Skip(why)
			}
			if run == nil {
				t.Fatal("no code for these tests")
			}
			dir := filepath.Join(root, "consensus", kind.Name())
			err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				raw, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				var cases map[string]json.RawMessage
				if err := json.Unmarshal(raw, &cases); err != nil {
					return err
				}
				for _, raw := range cases {
					t.Run(strings.TrimSuffix(d.Name(), ".json"), func(t *testing.T) { run(t, raw) })
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func runJustifiability(t *testing.T, raw json.RawMessage) {
	var test struct {
		Slot, FinalizedSlot types.Slot
		Output              struct{ IsJustifiable bool }
	}
	decode(t, raw, &test)
	if got := transition.IsJustifiable(test.Slot, test.FinalizedSlot); got != test.Output.IsJustifiable {
		t.Errorf("slot %d after %d: got %t", test.Slot, test.FinalizedSlot, got)
	}
}

func runSlotClock(t *testing.T, raw json.RawMessage) {
	var test struct {
		// Some of these are written as floats, all of them whole.
		Operation struct {
			Kind                                                    string
			GenesisTime, CurrentTimeMilliseconds, UnixSeconds, Slot float64
		}
		Config struct{ SecondsPerSlot, IntervalsPerSlot uint64 }
		Output struct {
			Slot                     types.Slot
			Interval, TotalIntervals uint64
		}
	}
	decode(t, raw, &test)
	if test.Config.SecondsPerSlot*1000 != types.DefaultSlotMs || test.Config.IntervalsPerSlot != types.IntervalsPerSlot {
		t.Fatalf("the test's slots differ from gean's: %+v", test.Config)
	}
	op, want := test.Operation, test.Output
	clock := types.SlotClock{GenesisTime: uint64(op.GenesisTime), SlotMs: types.DefaultSlotMs}
	now := uint64(op.CurrentTimeMilliseconds)
	ok := false
	switch op.Kind {
	case "current_slot":
		ok = clock.Slot(now) == want.Slot
	case "current_interval":
		ok = clock.Interval(now) == want.Interval
	case "total_intervals":
		ok = clock.Intervals(now) == want.TotalIntervals
	case "from_unix_time":
		ok = clock.Intervals(uint64(op.UnixSeconds)*1000) == want.Interval
	case "from_slot":
		ok = clock.Intervals((uint64(op.GenesisTime)*1000)+uint64(op.Slot)*types.DefaultSlotMs) == want.Interval
	}
	if !ok {
		t.Errorf("%+v: want %+v", op, want)
	}
}

type container interface {
	MarshalSSZ() ([]byte, error)
	UnmarshalSSZ([]byte) error
	HashTreeRoot() ([32]byte, error)
}

func runSSZ(t *testing.T, raw json.RawMessage) {
	var test struct {
		TypeName             string
		Value                json.RawMessage
		Serialized, RawBytes hexutil.Bytes
		Root                 string
		RejectionReason      string
	}
	decode(t, raw, &test)
	if test.RejectionReason != "" {
		if refuse := decoders[test.TypeName]; refuse == nil {
			t.Skipf("gean has no %s", test.TypeName)
		} else if refuse(test.RawBytes) == nil {
			t.Error("decoded what the spec refuses")
		}
		return
	}
	value := map[string]container{
		"AggregatedAttestation":       new(types.AggregatedAttestation),
		"Attestation":                 new(types.Attestation),
		"AttestationData":             new(types.AttestationData),
		"Block":                       new(types.Block),
		"BlockBody":                   new(types.BlockBody),
		"BlockHeader":                 new(types.BlockHeader),
		"BlocksByRootRequest":         new(types.BlocksByRootRequest),
		"Checkpoint":                  new(types.Checkpoint),
		"Config":                      new(types.Config),
		"MultiMessageAggregate":       new(types.MultiMessageAggregate),
		"SignedAggregatedAttestation": new(types.SignedAggregatedAttestation),
		"SignedBlock":                 new(types.SignedBlock),
		"SingleMessageAggregate":      new(types.SingleMessageAggregate),
		"State":                       new(types.State),
		"Status":                      new(types.Status),
		"Validator":                   new(types.Validator),
	}[test.TypeName]
	if value == nil {
		t.Skipf("gean has no %s", test.TypeName)
	}
	if hasPoseidonKeys(raw) {
		// gean cannot decode these keys, but the value has the same root with what stands in for them.
		if err := json.Unmarshal(test.Value, value); err != nil {
			t.Fatal(err)
		}
	} else if err := value.UnmarshalSSZ(test.Serialized); err != nil {
		t.Fatal(err)
	} else if got, err := value.MarshalSSZ(); err != nil || !bytes.Equal(got, test.Serialized) {
		t.Errorf("encoded as %x, %v; want %x", got, err, test.Serialized)
	}
	if got, err := value.HashTreeRoot(); err != nil || hexutil.Encode(got[:]) != test.Root {
		t.Errorf("root %x, %v; want %s", got, err, test.Root)
	}
}

// decoders decode what the spec tests only with input that it refuses.
var decoders = map[string]func([]byte) error{
	"DecodeBitlist8": func(raw []byte) error {
		var list struct {
			Bits types.Bitlist `ssz-type:"bitlist" ssz-max:"8"`
		}
		offset := []byte{4, 0, 0, 0}
		return dynssz.NewDynSsz(nil).UnmarshalSSZ(&list, append(offset, raw...))
	},
	"Validators": func(raw []byte) error {
		const size = 2*poseidonKeySize + 8
		if len(raw)%size != 0 {
			panic("not a list of validators")
		}
		var state types.State
		for ; len(raw) > 0; raw = raw[size:] {
			index := binary.LittleEndian.Uint64(raw[size-8:])
			state.Validators = append(state.Validators, types.Validator{Index: types.ValidatorIndex(index)})
		}
		return state.CheckValidators()
	},
}

// refusals maps the spec's reasons to refuse a block to gean's.
var refusals = map[string]error{
	"BLOCK_SLOT_NOT_IN_FUTURE":            transition.ErrSlotNotInFuture,
	"BLOCK_SLOT_MISMATCH":                 transition.ErrSlotMismatch,
	"BLOCK_OLDER_THAN_LATEST_HEADER":      transition.ErrOlderThanParent,
	"WRONG_PROPOSER":                      transition.ErrWrongProposer,
	"PARENT_ROOT_MISMATCH":                transition.ErrWrongParent,
	"STATE_ROOT_MISMATCH":                 transition.ErrWrongStateRoot,
	"TOO_MANY_ATTESTATION_DATA":           transition.ErrTooManyVotes,
	"EMPTY_VALIDATOR_REGISTRY":            transition.ErrNoValidators,
	"JUSTIFICATION_VOTES_LENGTH_MISMATCH": transition.ErrVotesMisaligned,
	"ZERO_HASH_JUSTIFICATION_ROOT":        transition.ErrZeroTarget,
	"JUSTIFIED_SLOT_OUT_OF_RANGE":         transition.ErrSlotNotTracked,
	"EMPTY_AGGREGATION_BITS":              transition.ErrNoVoters,
	"VALIDATOR_INDEX_OUT_OF_RANGE":        transition.ErrUnknownVoter,
}

func runStateTransition(t *testing.T, raw json.RawMessage) {
	var test struct {
		Pre             types.State
		Blocks          []types.Block
		Post            json.RawMessage
		PostStateRoot   *types.Root
		RejectionReason json.RawMessage
	}
	decode(t, raw, &test)
	var reason string
	if len(test.RejectionReason) > 0 && json.Unmarshal(test.RejectionReason, &reason) != nil {
		t.Fatalf("rejection reason %s", test.RejectionReason)
	}
	if reason != "" && len(test.Blocks) == 0 {
		t.Skip("the spec refused this while it made the test: it has no block")
	}
	apply := transition.StateTransition
	if reason == "BLOCK_SLOT_MISMATCH" || reason == "BLOCK_OLDER_THAN_LATEST_HEADER" {
		// Moving the state to the block's slot rules these out, so these tests leave that out.
		apply = transition.ProcessBlock
	}
	var err error
	for i := range test.Blocks {
		if err = apply(&test.Pre, &test.Blocks[i]); err != nil {
			break
		}
	}
	if reason != "" {
		if want := refusals[reason]; want == nil || !errors.Is(err, want) {
			t.Fatalf("got %v, want %s", err, reason)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if test.PostStateRoot == nil {
		t.Fatal("the test has no state root to compare with")
	}
	if root, err := test.Pre.HashTreeRoot(); err != nil || root != *test.PostStateRoot {
		t.Fatalf("state root %x, %v; want %x", root, err, *test.PostStateRoot)
	}
}

// decode decodes a test into v.
func decode(t *testing.T, raw json.RawMessage, v any) {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var tree any
	if err := d.Decode(&tree); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(toGean(tree))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatal(err)
	}
}

// toGean turns the spec's JSON into gean's. The spec writes a list as {"data": [...]}, and a list
// of bits as one of booleans. gean's containers have names in snake case; what else a test holds
// keeps its own.
func toGean(v any) any {
	switch v := v.(type) {
	case []any:
		for i := range v {
			v[i] = toGean(v[i])
		}
	case string:
		if key, err := hex.DecodeString(strings.TrimPrefix(v, "0x")); err == nil && len(key) == poseidonKeySize {
			// A state holds a key only by its root, so that stands in for a key gean cannot hold.
			root := sha256.Sum256(append(key, make([]byte, 64-poseidonKeySize)...))
			return hexutil.Encode(root[:])
		}
	case map[string]any:
		if data, ok := v["data"]; ok && len(v) == 1 {
			if list, ok := data.([]any); ok && isBits(list) {
				return bitlist(list)
			}
			return toGean(data)
		}
		out := make(map[string]any, len(v))
		for name, x := range v {
			x = toGean(x)
			out[name] = x
			out[snake(name)] = x
		}
		for _, name := range []string{"aggregation_bits", "justified_slots", "justifications_validators", "participants"} {
			if list, ok := out[name].([]any); ok && len(list) == 0 {
				out[name] = "0x01"
			}
		}
		return out
	}
	return v
}

func isBits(list []any) bool {
	if len(list) == 0 {
		return false
	}
	_, ok := list[0].(bool)
	return ok
}

func bitlist(list []any) types.Bitlist {
	b := types.NewBitlist(len(list))
	for i, set := range list {
		if set.(bool) {
			b.Set(i)
		}
	}
	return b
}

// snake turns proposerIndex into proposer_index, and attestationPublicKey into attestation_pubkey.
func snake(name string) string {
	name = strings.ReplaceAll(name, "PublicKey", "Pubkey")
	var b strings.Builder
	for _, r := range name {
		if 'A' <= r && r <= 'Z' {
			b.WriteByte('_')
			r += 'a' - 'A'
		}
		b.WriteRune(r)
	}
	return b.String()
}

// The spec's tests have keys of the scheme it used before leanVM's, which are longer.
const poseidonKeySize = 52

func hasPoseidonKeys(raw json.RawMessage) bool {
	_, rest, ok := bytes.Cut(raw, []byte(`PublicKey": "0x`))
	return ok && bytes.IndexByte(rest, '"') == 2*poseidonKeySize
}
