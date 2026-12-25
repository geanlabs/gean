//go:build spectests

package spectest

import (
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// gossipCase is a gossip case's meta.yaml.
type gossipCase struct {
	Topic      string          `yaml:"topic"`
	BLSSetting int             `yaml:"bls_setting"`
	Blocks     []gossipBlock   `yaml:"blocks"`
	Finalized  *gossipFinal    `yaml:"finalized_checkpoint"`
	Messages   []gossipMessage `yaml:"messages"`
}

type gossipBlock struct {
	Block         string `yaml:"block"`
	Failed        bool   `yaml:"failed"`
	Pending       bool   `yaml:"pending"`
	PayloadStatus string `yaml:"payload_status"`
	Payload       string `yaml:"payload"`
	Late          bool   `yaml:"late"`
}

type gossipFinal struct {
	Epoch types.Epoch `yaml:"epoch"`
	Root  string      `yaml:"root"`
	Block string      `yaml:"block"`
}

type gossipMessage struct {
	TimeMs   uint64 `yaml:"current_time_ms"`
	Subnet   uint64 `yaml:"subnet_id"`
	Message  string `yaml:"message"`
	Expected string `yaml:"expected"`
	Reason   string `yaml:"reason"`
}

// arrival is when, and on which subnet, a message arrives.
type arrival struct{ timeMs, subnet uint64 }

// gossip runs the cases of a topic. A bid's case also has preferences and envelopes that come first.
func gossip[T any](check func(*validate.Checker, *T, arrival) (*validate.Pending, error)) func(*testing.T, Case) {
	return func(t *testing.T, c Case) {
		config := caseConfig(t, c)
		data, err := os.ReadFile(filepath.Join(c.Dir, "meta.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		var g gossipCase
		decoder := yaml.NewDecoder(strings.NewReader(string(data)))
		// A key gean does not know would otherwise pass unchecked.
		decoder.KnownFields(true)
		if err := decoder.Decode(&g); err != nil {
			t.Fatalf("meta.yaml: %v", err)
		}
		verify := meta{BLSSetting: g.BLSSetting}.verifier()
		chain := g.chain(t, config, c)
		checker := validate.New(config, chain, verify)
		for n, m := range g.Messages {
			at := arrival{m.TimeMs, m.Subnet}
			var pending *validate.Pending
			var err error
			switch {
			case strings.HasPrefix(m.Message, "proposer_preferences_"):
				var preferences izar.SignedProposerPreferences
				readSSZ(t, config, c, m.Message, &preferences)
				pending, err = checker.ProposerPreferences(&preferences, m.TimeMs)
			case strings.HasPrefix(m.Message, "execution_payload_envelope_"):
				var envelope izar.SignedExecutionPayloadEnvelope
				readSSZ(t, config, c, m.Message, &envelope)
				pending, err = checker.ExecutionPayloadEnvelope(&envelope)
			default:
				message := new(T)
				readSSZ(t, config, c, m.Message, message)
				pending, err = check(checker, message, at)
			}
			if got, reason := outcome(pending, err); got != m.Expected {
				t.Errorf("message %d: %s (%v), want %s (%s)", n, got, reason, m.Expected, m.Reason)
			}
		}
	}
}

// outcome finishes a check as the node would, and names its result as the cases do.
func outcome(pending *validate.Pending, err error) (string, error) {
	if err == nil {
		if err := pending.Verify(); err != nil {
			return "reject", err
		}
		err = pending.Accept()
	}
	switch {
	case err == nil:
		return "valid", nil
	case validate.Rejected(err):
		return "reject", err
	default:
		return "ignore", err
	}
}

// chain imports the case's blocks, the first of which is the anchor.
func (g *gossipCase) chain(t *testing.T, config *types.Config, c Case) *importer.Importer {
	t.Helper()
	anchor := readState[izar.BeaconState](t, config, filepath.Join(c.Dir, "state.ssz_snappy"))
	var i *importer.Importer
	roots := map[string]types.Root{}
	for n, b := range g.Blocks {
		var block izar.SignedBeaconBlock
		readSSZ(t, config, c, b.Block, &block)
		root, err := config.SSZ().HashTreeRoot(&block.Message)
		if err != nil {
			t.Fatal(err)
		}
		roots[b.Block] = root // the file has the signed block's root for a name
		if n == 0 {
			// The blocks are signed by nobody.
			if i, err = importer.New(config, store.New(config, storage.NewInMemoryBackend()), &versioned.Block{Izar: &block}, &versioned.State{Izar: anchor}, meta{BLSSetting: 2}.verifier()); err != nil {
				t.Fatal(err)
			}
		} else if b.Failed {
			// The case says so: the block itself may be a good one.
			i.SetInvalid(root, block.Message.Slot)
		} else if !b.Pending {
			at := i.ForkChoice().SlotStartMs(block.Message.Slot)
			if b.Late {
				at += i.ForkChoice().DueMs(config.AttestationDueBPSGloas)
			}
			if err := i.OnTick(at); err != nil {
				t.Fatal(err)
			}
			if err := i.OnBlock(&versioned.Block{Izar: &block}); err != nil {
				t.Fatalf("block %d: %v", n, err)
			}
		}
		if b.Payload != "" {
			g.importPayload(t, config, c, i, root, b)
		}
	}
	if f := g.Finalized; f != nil {
		checkpoint := izar.Checkpoint{Epoch: f.Epoch, Root: roots[f.Block]}
		if f.Root != "" {
			if _, err := hex.Decode(checkpoint.Root[:], []byte(strings.TrimPrefix(f.Root, "0x"))); err != nil {
				t.Fatal(err)
			}
		}
		if err := i.SetFinalized(checkpoint); err != nil {
			t.Fatal(err)
		}
	}
	return i
}

func (g *gossipCase) importPayload(t *testing.T, config *types.Config, c Case, i *importer.Importer, root types.Root, b gossipBlock) {
	t.Helper()
	var envelope izar.SignedExecutionPayloadEnvelope
	readSSZ(t, config, c, b.Payload, &envelope)
	if _, err := i.CheckExecutionPayloadEnvelope(&versioned.Envelope{Izar: &envelope}); err != nil {
		t.Fatalf("envelope: %v", err)
	}
	status := execution.PayloadStatus{Validity: execution.Valid}
	switch b.PayloadStatus {
	case "", "VALID":
	case "NOT_VALIDATED":
		status.Validity = execution.Unknown
	case "INVALIDATED":
		hash := envelope.Message.Payload.ParentHash
		status = execution.PayloadStatus{Validity: execution.Invalid, LatestValidHash: &hash}
	default:
		t.Fatalf("payload status %q", b.PayloadStatus)
	}
	err := i.OnPayloadStatus(&versioned.Envelope{Izar: &envelope}, status)
	if status.Validity == execution.Invalid && err != nil {
		err = nil
	} else if status.Validity == execution.Invalid {
		err = errors.New("an invalid payload was imported")
	}
	if err != nil {
		t.Fatal(err)
	}
}
