//go:build spectests

package spectest

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/da"

	"gopkg.in/yaml.v3"

	"github.com/geanlabs/gean/internal/checkpoint"
	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/forkchoice"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/store"
	hezerules "github.com/geanlabs/gean/internal/transition/heze"
	"github.com/geanlabs/gean/internal/transition/rules"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// step is one entry of a case's steps.yaml: one event, or the checks that follow it.
type step struct {
	Tick                      *uint64 `yaml:"tick"`
	Block                     string  `yaml:"block"`
	Attestation               string  `yaml:"attestation"`
	AttesterSlashing          string  `yaml:"attester_slashing"`
	ExecutionPayload          string  `yaml:"execution_payload"`
	PayloadAttestationMessage string  `yaml:"payload_attestation_message"`
	Valid                     *bool   `yaml:"valid"`
	// Columns are the blob data of a block of Fulu.
	Columns *[]string `yaml:"columns"`
	// BlockHash and PayloadStatus are what the execution client says of the payload in a later block.
	BlockHash     *string        `yaml:"block_hash"`
	PayloadStatus *payloadStatus `yaml:"payload_status"`
	Checks        *checks        `yaml:"checks"`
}

type checks struct {
	Time       *uint64 `yaml:"time"`
	Genesis    *uint64 `yaml:"genesis_time"`
	Head       *leaf   `yaml:"head"`
	Justified  *check  `yaml:"justified_checkpoint"`
	Finalized  *check  `yaml:"finalized_checkpoint"`
	Boost      *string `yaml:"proposer_boost_root"`
	Leaves     []leaf  `yaml:"viable_for_head_roots_and_weights"`
	Timeliness *votes  `yaml:"payload_timeliness_vote"`
	Available  *votes  `yaml:"payload_data_availability_vote"`
	Proposer   *string `yaml:"get_proposer_head"`

	PreviousObserved   *check  `yaml:"previous_epoch_observed_justified_checkpoint"`
	CurrentObserved    *check  `yaml:"current_epoch_observed_justified_checkpoint"`
	GreatestUnrealized *check  `yaml:"previous_epoch_greatest_unrealized_checkpoint"`
	PreviousHead       *string `yaml:"previous_slot_head"`
	CurrentHead        *string `yaml:"current_slot_head"`
	Confirmed          *string `yaml:"confirmed_root"`
	SafeHash           *string `yaml:"safe_execution_block_hash"`
}

type payloadStatus struct {
	Status          string  `yaml:"status"`
	LatestValidHash *string `yaml:"latest_valid_hash"`
	ValidationError *string `yaml:"validation_error"`
}

func (s *payloadStatus) status(t *testing.T) execution.PayloadStatus {
	t.Helper()
	validity, ok := map[string]execution.Validity{
		"VALID": execution.Valid, "INVALID": execution.Invalid, "SYNCING": execution.Unknown, "ACCEPTED": execution.Unknown,
	}[s.Status]
	if !ok {
		t.Fatalf("payload status %q", s.Status)
	}
	status := execution.PayloadStatus{Validity: validity}
	if s.LatestValidHash != nil {
		hash := types.Hash32(parseRoot(t, *s.LatestValidHash))
		status.LatestValidHash = &hash
	}
	return status
}

func parseRoot(t *testing.T, s string) (root types.Root) {
	t.Helper()
	if n, err := hex.Decode(root[:], []byte(strings.TrimPrefix(s, "0x"))); err != nil || n != len(root) {
		t.Fatalf("root %q: %v", s, err)
	}
	return root
}

type leaf struct {
	Slot   types.Slot               `yaml:"slot"`
	Root   string                   `yaml:"root"`
	Status forkchoice.PayloadStatus `yaml:"payload_status"`
	Weight types.Gwei               `yaml:"weight"`
}

type check struct {
	Epoch types.Epoch `yaml:"epoch"`
	Root  string      `yaml:"root"`
}

type votes struct {
	BlockRoot string  `yaml:"block_root"`
	Votes     []*bool `yaml:"votes"`
}

// forkChoice feeds the case's events to an importer and compares its fork choice at each check.
func forkChoice(t *testing.T, c Case) {
	config := caseConfig(t, c)
	fork := config.ForkAt(0)
	if fork.String() != c.Fork {
		t.Fatalf("the config is of %s", fork)
	}
	anchor, err1 := versioned.NewState(fork)
	block, err2 := versioned.NewBlock(fork)
	if err := errors.Join(err1, err2); err != nil {
		t.Fatal(err)
	}
	readSSZ(t, config, c, "anchor_state", anchor.Value())
	readSSZ(t, config, c, "anchor_block", block.Message())
	st, m := store.New(config, storage.NewInMemoryBackend()), readMeta(t, c)
	i, err := importer.New(config, st, block, anchor, m.verifier())
	if err != nil {
		t.Fatal(err)
	}
	i.VerifyBLS = m.hezeVerifier()
	if m.BLSSetting == signaturesIgnored {
		hezerules.IgnoreDepositSignatures(config)
		t.Cleanup(func() { hezerules.CheckDepositSignatures(config) })
	}
	data, err := os.ReadFile(filepath.Join(c.Dir, "steps.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var steps []step
	decoder := yaml.NewDecoder(strings.NewReader(string(data)))
	// A key gean does not know would otherwise pass unchecked.
	decoder.KnownFields(true)
	if err := decoder.Decode(&steps); err != nil {
		t.Fatalf("steps.yaml: %v", err)
	}
	judged := map[types.Hash32]execution.PayloadStatus{}
	for n, s := range steps {
		if s.PayloadStatus != nil {
			judged[types.Hash32(parseRoot(t, *s.BlockHash))] = s.PayloadStatus.status(t)
			continue
		}
		if s.Checks != nil {
			// These checks follow each run of the rule, which has no step of its own.
			if s.Checks.Confirmed != nil {
				if err := i.FastConfirmation().Run(); err != nil {
					t.Fatalf("step %d: %v", n, err)
				}
				s.Checks.compareConfirmation(t, n, i)
			}
			s.Checks.compare(t, n, anchor.GenesisTime(), fork, i.ForkChoice())
			continue
		}
		err := s.run(t, config, c, fork, i, anchor.GenesisTime(), judged)
		if want := s.Valid == nil || *s.Valid; (err == nil) != want {
			t.Fatalf("step %d: err = %v, want valid %t", n, err, want)
		}
	}
	checkBackfill(t, config, st, i, m)
	// The states of the mainnet preset take long to store and compare, and show nothing more.
	if c.Preset == "minimal" {
		restart(t, config, st, i)
		if fork != types.Fulu {
			checkAnchor(t, config, block, anchor)
		}
	}
}

// checkAnchor checks that a node could start from the first block of a case, from a server or as the genesis.
func checkAnchor(t *testing.T, config *types.Config, block *versioned.Block, state *versioned.State) {
	t.Helper()
	encodedState, err1 := config.SSZ().MarshalSSZ(state.Value())
	encodedBlock, err2 := config.SSZ().MarshalSSZ(block.Value())
	want, err3 := config.SSZ().HashTreeRoot(block.Message())
	if err := errors.Join(err1, err2, err3); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/blocks/") {
			_, _ = w.Write(encodedBlock)
		} else {
			_, _ = w.Write(encodedState)
		}
	}))
	defer server.Close()
	fetched, err := checkpoint.Fetch(t.Context(), config, server.URL, checkpoint.GenesisOf(state))
	anchors := []*checkpoint.Anchor{fetched}
	if state.Slot() == 0 && err == nil {
		var genesis *checkpoint.Anchor
		genesis, err = checkpoint.Genesis(config, encodedState)
		anchors = append(anchors, genesis)
	}
	if err != nil {
		t.Errorf("anchor: %v", err)
		return
	}
	for _, anchor := range anchors {
		if got, err := config.SSZ().HashTreeRoot(anchor.Block.Message()); err != nil || got != want {
			t.Errorf("anchor block %x, %v, want %x", got, err, want)
		}
	}
}

// checkBackfill checks the stored payloads as if the node had started at the head.
func checkBackfill(t *testing.T, config *types.Config, st *store.Store, i *importer.Importer, m meta) {
	t.Helper()
	head, err := i.State(i.ForkChoice().Head().Root)
	if err != nil {
		t.Fatal(err)
	}
	for root := range i.ForkChoice().Ancestors(i.ForkChoice().Head().Root) {
		if !i.ForkChoice().PayloadVerified(root) {
			continue
		}
		block, err1 := st.Block(root)
		envelope, err2 := st.Envelope(root)
		if err := errors.Join(err1, err2); err != nil {
			t.Fatal(err)
		}
		if envelope == nil {
			continue
		}
		if err := i.Rules().CheckBackfilledEnvelope(head, block, envelope, m.verifiers()); err != nil {
			t.Errorf("backfilled payload of slot %d: %v", block.Slot(), err)
		}
		bad := errors.New("bad signature")
		if err := i.Rules().CheckBackfilledEnvelope(head, block, envelope, rules.Verifiers{
			BLS:  func([]types.BLSPubkey, types.Root, types.BLSSignature) error { return bad },
			XMSS: func(xmss.PublicKey, xmss.Message, xmss.Signature) error { return bad },
		}); !errors.Is(err, bad) {
			t.Errorf("backfilled payload of slot %d with a bad signature: %v", block.Slot(), err)
		}
		block.Bid().ExecutionRequestsRoot[0] ^= 1
		if err := i.Rules().CheckBackfilledEnvelope(head, block, envelope, m.verifiers()); err == nil {
			t.Errorf("took the backfilled payload of slot %d with other requests", block.Slot())
		}
	}
}

// restart opens the store again, and checks that the blocks, payloads and states are all there.
func restart(t *testing.T, config *types.Config, st *store.Store, before *importer.Importer) {
	t.Helper()
	// The store starts from the finalized block once its state is saved.
	st.Wait()
	if err := before.OnTick(before.ForkChoice().TimeMs()); err != nil {
		t.Fatal(err)
	}
	after, err := importer.Open(config, st, func(xmss.PublicKey, xmss.Message, xmss.Signature) error {
		return errors.New("a stored signature was verified again")
	})
	if err != nil {
		t.Fatal(err)
	}
	after.VerifyBLS = func([]types.BLSPubkey, types.Root, types.BLSSignature) error {
		return errors.New("a stored signature was verified again")
	}
	if err := after.OnTick(before.ForkChoice().TimeMs()); err != nil {
		t.Fatal(err)
	}
	if err := after.Replay(); err != nil {
		t.Fatal(err)
	}
	slot, _, err := st.Finalized()
	if err != nil {
		t.Fatal(err)
	}
	for entry, err := range st.Chain(slot) {
		if err != nil {
			t.Fatal(err)
		}
		if !before.ForkChoice().Contains(entry.Root) || !after.ForkChoice().Contains(entry.Root) {
			t.Errorf("block %x of slot %d is stored: %t before, %t after the restart", entry.Root, entry.Slot,
				before.ForkChoice().Contains(entry.Root), after.ForkChoice().Contains(entry.Root))
			continue
		}
		// The execution client is asked again about one that it judged invalid.
		if before.ForkChoice().PayloadInvalid(entry.Root) {
			continue
		}
		if a, b := before.ForkChoice().PayloadVerified(entry.Root), after.ForkChoice().PayloadVerified(entry.Root); a != b {
			t.Errorf("payload of block %x is imported: %t before, %t after the restart", entry.Root, a, b)
		}
		want, err := before.State(entry.Root)
		if err != nil {
			t.Fatal(err)
		}
		got, err := after.State(entry.Root)
		if err != nil {
			t.Fatal(err)
		}
		// The encodings are compared, as a list with nothing in it may be nil in one state only.
		encoded, err1 := config.SSZ().MarshalSSZ(got.Value())
		wantEncoded, err2 := config.SSZ().MarshalSSZ(want.Value())
		if err := errors.Join(err1, err2); err != nil || got.Fork() != want.Fork() || !bytes.Equal(encoded, wantEncoded) {
			t.Errorf("state of block %x after the restart: %v, or another", entry.Root, err)
		}
	}
}

func (s *step) run(t *testing.T, config *types.Config, c Case, fork types.Fork, i *importer.Importer, genesis uint64,
	judged map[types.Hash32]execution.PayloadStatus) error {
	switch {
	case s.Tick != nil:
		return i.OnTick((genesis + *s.Tick) * 1000)
	case s.Block != "":
		block, err := versioned.NewBlock(fork)
		if err != nil {
			t.Fatal(err)
		}
		if err := config.SSZ().UnmarshalSSZ(block.Value(), readSnappy(t, filepath.Join(c.Dir, s.Block+".ssz_snappy"))); err != nil {
			return err
		}
		pending, err := i.CheckBlock(block)
		if err != nil || pending == nil {
			return err
		}
		if fork == types.Fulu {
			if s.Columns != nil {
				if len(*s.Columns) == 0 && len(block.Fulu.Message.Body.BlobKZGCommitments) > 0 {
					return errors.New("the blob data is not here")
				}
				for _, name := range *s.Columns {
					sidecar := new(fulu.DataColumnSidecar)
					readSSZ(t, config, c, name, sidecar)
					column, err := da.FromFulu(config, sidecar)
					if err == nil && column.BeaconBlockRoot != pending.Root {
						err = errors.New("column of another block")
					}
					if err = errors.Join(err, da.VerifyFulu(config, sidecar)); err != nil {
						return err
					}
				}
			}
			own, _ := block.ExecutionHashes()
			var ok bool
			if pending.Payload, ok = judged[own]; !ok {
				pending.Payload.Validity = execution.Valid
			}
		}
		err = i.AddBlock(pending, pending.Transition())
		if pending.Payload.Validity == execution.Invalid && !i.Invalid(pending.Root) {
			t.Errorf("block %x is not kept as invalid", pending.Root)
		}
		return err
	case s.Attestation != "":
		if fork < types.Izar {
			var attestation heze.Attestation
			if fork == types.Fulu {
				readSSZ(t, config, c, s.Attestation, (*fulu.Attestation)(&attestation))
			} else {
				readSSZ(t, config, c, s.Attestation, &attestation)
			}
			forged := attestation
			forged.Signature[5] ^= 1
			if err := i.OnAttestation(&versioned.Attestation{BLS: &forged}); err == nil && readMeta(t, c).BLSSetting != signaturesIgnored {
				t.Error("took an attestation with another signature")
			}
			return i.OnAttestation(&versioned.Attestation{BLS: &attestation})
		}
		var attestation izar.Attestation
		readSSZ(t, config, c, s.Attestation, &attestation)
		return i.OnAttestation(&versioned.Attestation{Izar: &attestation})
	case s.AttesterSlashing != "":
		if fork < types.Izar {
			var slashing heze.AttesterSlashing
			if fork == types.Fulu {
				var older fulu.AttesterSlashing
				readSSZ(t, config, c, s.AttesterSlashing, &older)
				slashing = *older.Heze()
			} else {
				readSSZ(t, config, c, s.AttesterSlashing, &slashing)
			}
			return i.OnAttesterSlashing(&versioned.AttesterSlashing{BLS: &slashing})
		}
		var slashing izar.AttesterSlashing
		readSSZ(t, config, c, s.AttesterSlashing, &slashing)
		return i.OnAttesterSlashing(&versioned.AttesterSlashing{Izar: &slashing})
	case s.ExecutionPayload != "":
		envelope, err := versioned.NewEnvelope(fork)
		if err != nil {
			t.Fatal(err)
		}
		readSSZ(t, config, c, s.ExecutionPayload, envelope.Value())
		if _, err := i.CheckExecutionPayloadEnvelope(envelope); err != nil {
			return err
		}
		// No case has a payload that only an execution client could refuse.
		return i.OnPayloadStatus(envelope, execution.PayloadStatus{Validity: execution.Valid})
	case s.PayloadAttestationMessage != "":
		if fork < types.Izar {
			var message heze.PayloadAttestationMessage
			readSSZ(t, config, c, s.PayloadAttestationMessage, &message)
			return i.OnPayloadAttestationMessage(&versioned.PayloadAttestationMessage{BLS: &message})
		}
		var message izar.PayloadAttestationMessage
		readSSZ(t, config, c, s.PayloadAttestationMessage, &message)
		return i.OnPayloadAttestationMessage(&versioned.PayloadAttestationMessage{Izar: &message})
	}
	t.Fatal("a step with no event gean knows")
	return nil
}

func (want *checks) compare(t *testing.T, n int, genesis uint64, fork types.Fork, store *forkchoice.Store) {
	t.Helper()
	// A case of Fulu has no payload status, as each block has its payload.
	status := func(node forkchoice.Node) forkchoice.PayloadStatus {
		if fork != types.Fulu {
			return node.Status
		}
		if node.Status != forkchoice.Full {
			t.Errorf("step %d: block %x has status %d", n, node.Root, node.Status)
		}
		return 0
	}
	if want.Proposer != nil {
		if got := store.ProposerHead(store.Head(), store.CurrentSlot()); hexRoot(got.Root) != *want.Proposer {
			t.Errorf("step %d: proposer head %x, want %s", n, got.Root, *want.Proposer)
		}
	}
	if want.Time != nil && store.TimeMs()/1000 != *want.Time {
		t.Errorf("step %d: time %d, want %d", n, store.TimeMs()/1000, *want.Time)
	}
	if want.Genesis != nil && genesis != *want.Genesis {
		t.Errorf("step %d: genesis time %d, want %d", n, genesis, *want.Genesis)
	}
	if want.Head != nil {
		head := store.Head()
		slot, _ := store.Slot(head.Root)
		if got := (leaf{Slot: slot, Root: hexRoot(head.Root), Status: status(head)}); got != *want.Head {
			t.Errorf("step %d: head %+v, want %+v", n, got, *want.Head)
		}
	}
	want.Justified.compare(t, n, "justified", store.Justified())
	want.Finalized.compare(t, n, "finalized", store.Finalized())
	if want.Boost != nil && hexRoot(store.ProposerBoostRoot()) != *want.Boost {
		t.Errorf("step %d: proposer boost root %x, want %s", n, store.ProposerBoostRoot(), *want.Boost)
	}
	if want.Leaves != nil {
		var got []leaf
		for _, l := range store.ViableLeaves() {
			got = append(got, leaf{Root: hexRoot(l.Root), Status: status(l.Node), Weight: l.Weight})
		}
		byNode := func(a, b leaf) int {
			return strings.Compare(fmt.Sprint(a.Root, a.Status), fmt.Sprint(b.Root, b.Status))
		}
		slices.SortFunc(got, byNode)
		slices.SortFunc(want.Leaves, byNode)
		if !slices.Equal(got, want.Leaves) {
			t.Errorf("step %d: viable leaves %+v, want %+v", n, got, want.Leaves)
		}
	}
	want.Timeliness.compare(t, n, "timeliness", store, func(timeliness, _ []forkchoice.PayloadVote) []forkchoice.PayloadVote {
		return timeliness
	})
	want.Available.compare(t, n, "data availability", store, func(_, available []forkchoice.PayloadVote) []forkchoice.PayloadVote {
		return available
	})
}

func (want *checks) compareConfirmation(t *testing.T, n int, i *importer.Importer) {
	t.Helper()
	got := i.FastConfirmation()
	want.PreviousObserved.compare(t, n, "previous observed", got.PreviousObserved)
	want.CurrentObserved.compare(t, n, "current observed", got.CurrentObserved)
	want.GreatestUnrealized.compare(t, n, "greatest unrealized", got.GreatestUnrealized)
	safe, _ := i.ForkChoice().ExecutionHash(forkchoice.Node{Root: got.Safe(), Status: forkchoice.Empty})
	for _, root := range []struct {
		name string
		got  types.Root
		want *string
	}{
		{"previous head", got.PreviousHead, want.PreviousHead}, {"current head", got.CurrentHead, want.CurrentHead},
		{"confirmed block", got.Confirmed, want.Confirmed}, {"safe payload", types.Root(safe), want.SafeHash},
	} {
		if root.want == nil || hexRoot(root.got) != *root.want {
			t.Errorf("step %d: %s %x, want %v", n, root.name, root.got, root.want)
		}
	}
}

func (want *check) compare(t *testing.T, n int, name string, got izar.Checkpoint) {
	t.Helper()
	if want != nil && (got.Epoch != want.Epoch || hexRoot(got.Root) != want.Root) {
		t.Errorf("step %d: %s checkpoint %d %x, want %d %s", n, name, got.Epoch, got.Root, want.Epoch, want.Root)
	}
}

func (want *votes) compare(t *testing.T, n int, name string, store *forkchoice.Store,
	pick func(timeliness, available []forkchoice.PayloadVote) []forkchoice.PayloadVote) {
	t.Helper()
	if want == nil {
		return
	}
	root := parseRoot(t, want.BlockRoot)
	var wantVotes []forkchoice.PayloadVote
	for _, vote := range want.Votes {
		switch {
		case vote == nil:
			wantVotes = append(wantVotes, forkchoice.NotVoted)
		case *vote:
			wantVotes = append(wantVotes, forkchoice.VotedYes)
		default:
			wantVotes = append(wantVotes, forkchoice.VotedNo)
		}
	}
	if got := pick(store.PayloadVotes(root)); !slices.Equal(got, wantVotes) {
		t.Errorf("step %d: %s votes %v, want %v", n, name, got, wantVotes)
	}
}

func hexRoot(root types.Root) string { return "0x" + hex.EncodeToString(root[:]) }

// readSSZ decodes the case's file of that name into v.
func readSSZ(t *testing.T, config *types.Config, c Case, name string, v any) {
	t.Helper()
	if err := config.SSZ().UnmarshalSSZ(v, readSnappy(t, filepath.Join(c.Dir, name+".ssz_snappy"))); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}
