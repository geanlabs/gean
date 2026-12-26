//go:build spectests

package spectest

import (
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	hezetypes "github.com/geanlabs/gean/internal/types/heze"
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

type (
	// decoder reads the message being checked into the container of its fork.
	decoder func(any)
	// topic decodes a message and checks it.
	topic func(*validate.Checker, decoder, arrival) (*validate.Pending, error)
)

// networking returns the handlers of a fork's networking cases.
func networking(fork types.Fork) handlers {
	h := handlers{
		"networking/get_custody_groups":                custodyGroups,
		"networking/compute_columns_for_custody_group": custodyColumns,
	}
	topics := map[string]topic{
		"beacon_block": func(v *validate.Checker, read decoder, at arrival) (*validate.Pending, error) {
			block, err := versioned.NewBlock(fork)
			if err != nil {
				return nil, err
			}
			read(block.Value())
			return v.BeaconBlock(block, at.timeMs)
		},
		"execution_payload_envelope": func(v *validate.Checker, read decoder, _ arrival) (*validate.Pending, error) {
			envelope, err := versioned.NewEnvelope(fork)
			if err != nil {
				return nil, err
			}
			read(envelope.Value())
			return v.ExecutionPayloadEnvelope(envelope)
		},
		"data_column_sidecar": func(v *validate.Checker, read decoder, at arrival) (*validate.Pending, error) {
			if fork == types.Fulu {
				var m fulu.DataColumnSidecar
				read(&m)
				return v.FuluDataColumnSidecar(&m, at.subnet, at.timeMs)
			}
			var m izar.DataColumnSidecar
			read(&m)
			return v.DataColumnSidecar(&m, at.subnet, at.timeMs)
		},
		"beacon_attestation": func(v *validate.Checker, read decoder, at arrival) (*validate.Pending, error) {
			m := of(fork, func(m *hezetypes.SingleAttestation) *versioned.SingleAttestation {
				return &versioned.SingleAttestation{BLS: m}
			},
				func(m *izar.SingleAttestation) *versioned.SingleAttestation {
					return &versioned.SingleAttestation{Izar: m}
				}, read)
			pending, err := v.Attestation(m, at.subnet, at.timeMs)
			if m.BLS != nil && err == nil {
				err = findsSubnet(v, m.BLS, at)
			}
			return pending, err
		},
		"payload_attestation_message": func(v *validate.Checker, read decoder, at arrival) (*validate.Pending, error) {
			m := of(fork, func(m *hezetypes.PayloadAttestationMessage) *versioned.PayloadAttestationMessage {
				return &versioned.PayloadAttestationMessage{BLS: m}
			}, func(m *izar.PayloadAttestationMessage) *versioned.PayloadAttestationMessage {
				return &versioned.PayloadAttestationMessage{Izar: m}
			}, read)
			return v.PayloadAttestationMessage(m, at.timeMs)
		},
		"execution_payload_bid": func(v *validate.Checker, read decoder, at arrival) (*validate.Pending, error) {
			m := of(fork, func(m *hezetypes.SignedExecutionPayloadBid) *versioned.Bid { return &versioned.Bid{BLS: m} },
				func(m *izar.SignedExecutionPayloadBid) *versioned.Bid { return &versioned.Bid{Izar: m} }, read)
			return v.ExecutionPayloadBid(m, at.timeMs)
		},
		"proposer_preferences": func(v *validate.Checker, read decoder, at arrival) (*validate.Pending, error) {
			m := of(fork, func(m *hezetypes.SignedProposerPreferences) *versioned.Preferences {
				return &versioned.Preferences{BLS: m}
			},
				func(m *izar.SignedProposerPreferences) *versioned.Preferences { return &versioned.Preferences{Izar: m} }, read)
			return v.ProposerPreferences(m, at.timeMs)
		},
		"proposer_slashing": func(v *validate.Checker, read decoder, _ arrival) (*validate.Pending, error) {
			m := of(fork, func(m *hezetypes.ProposerSlashing) *versioned.ProposerSlashing {
				return &versioned.ProposerSlashing{BLS: m}
			},
				func(m *izar.ProposerSlashing) *versioned.ProposerSlashing {
					return &versioned.ProposerSlashing{Izar: m}
				}, read)
			return v.ProposerSlashing(m)
		},
		"attester_slashing": func(v *validate.Checker, read decoder, at arrival) (*validate.Pending, error) {
			if fork == types.Fulu {
				var m fulu.AttesterSlashing
				read(&m)
				return v.AttesterSlashing(&versioned.AttesterSlashing{BLS: m.Heze()}, at.timeMs)
			}
			m := of(fork, func(m *hezetypes.AttesterSlashing) *versioned.AttesterSlashing {
				return &versioned.AttesterSlashing{BLS: m}
			},
				func(m *izar.AttesterSlashing) *versioned.AttesterSlashing {
					return &versioned.AttesterSlashing{Izar: m}
				}, read)
			return v.AttesterSlashing(m, at.timeMs)
		},
	}
	if fork != types.Izar {
		topics["beacon_aggregate_and_proof"] = func(v *validate.Checker, read decoder, at arrival) (*validate.Pending, error) {
			if fork == types.Fulu {
				var m fulu.SignedAggregateAndProof
				read(&m)
				return v.FuluAggregateAndProof(&m, at.timeMs)
			}
			var m hezetypes.SignedAggregateAndProof
			read(&m)
			return v.AggregateAndProof(&m, at.timeMs)
		}
		topics["voluntary_exit"] = func(v *validate.Checker, read decoder, at arrival) (*validate.Pending, error) {
			var m hezetypes.SignedVoluntaryExit
			read(&m)
			return v.VoluntaryExit(&m, at.timeMs)
		}
		topics["bls_to_execution_change"] = func(v *validate.Checker, read decoder, _ arrival) (*validate.Pending, error) {
			var m hezetypes.SignedBLSToExecutionChange
			read(&m)
			return v.BLSToExecutionChange(&m)
		}
		topics["sync_committee_message"] = func(v *validate.Checker, read decoder, at arrival) (*validate.Pending, error) {
			var m hezetypes.SyncCommitteeMessage
			read(&m)
			pending, err := v.SyncCommitteeMessage(&m, at.subnet, at.timeMs)
			if err == nil {
				err = findsSubnet(v, &m, at)
			}
			return pending, err
		}
		topics["sync_committee_contribution_and_proof"] = func(v *validate.Checker, read decoder, at arrival) (*validate.Pending, error) {
			var m hezetypes.SignedContributionAndProof
			read(&m)
			return v.ContributionAndProof(&m, at.timeMs)
		}
	}
	if fork == types.Fulu {
		// The rest came with Gloas.
		maps.DeleteFunc(topics, func(name string, _ topic) bool {
			return name == "execution_payload_envelope" || name == "payload_attestation_message" || name == "execution_payload_bid" ||
				name == "proposer_preferences"
		})
	}
	for name, check := range topics {
		h["networking/gossip_"+name] = gossip(topics, check)
	}
	return h
}

// of reads a message that Izar changed the signatures of.
func of[B, I, V any](fork types.Fork, bls func(*B) *V, izar func(*I) *V, read decoder) *V {
	if fork == types.Izar {
		m := new(I)
		read(m)
		return izar(m)
	}
	m := new(B)
	read(m)
	return bls(m)
}

// gossip runs the cases of a topic. A bid's case also has preferences and envelopes that come first.
func gossip(topics map[string]topic, own topic) func(*testing.T, Case) {
	return func(t *testing.T, c Case) {
		config := caseConfig(t, c)
		data, err := os.ReadFile(filepath.Join(c.Dir, "meta.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		var g gossipCase
		d := yaml.NewDecoder(strings.NewReader(string(data)))
		// A key gean does not know would otherwise pass unchecked.
		d.KnownFields(true)
		if err := d.Decode(&g); err != nil {
			t.Fatalf("meta.yaml: %v", err)
		}
		chain := g.chain(t, config, c)
		checker := validate.New(config, chain, meta{BLSSetting: g.BLSSetting}.verifiers())
		for n, m := range g.Messages {
			check := own
			for _, name := range []string{"proposer_preferences", "execution_payload_envelope"} {
				if strings.HasPrefix(m.Message, name+"_") {
					check = topics[name]
				}
			}
			pending, err := check(checker, func(v any) { readSSZ(t, config, c, m.Message, v) }, arrival{m.TimeMs, m.Subnet})
			if got, reason := outcome(pending, err); got != m.Expected {
				t.Errorf("message %d: %s (%v), want %s (%s)", n, got, reason, m.Expected, m.Reason)
			}
		}
	}
}

// findsSubnet checks that a node whose validator made a valid message would send it to the subnet that it came on.
func findsSubnet(v *validate.Checker, message any, at arrival) error {
	subnets, err := v.Subnets(message, at.timeMs)
	if err == nil && !slices.Contains(subnets, at.subnet) {
		err = fmt.Errorf("sent to subnets %d and not to %d", subnets, at.subnet)
	}
	return err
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
	fork := caseFork(t, c)
	if config.ForkAt(0) != fork {
		// The case of the first epoch of Gloas has blocks of Gloas before it, which only its message is not to know.
		config = forkConfig(t, c, fork, 0)
	}
	anchor, err := versioned.NewState(fork)
	if err != nil {
		t.Fatal(err)
	}
	readSSZ(t, config, c, "state", anchor.Value())
	var i *importer.Importer
	roots := map[string]types.Root{}
	for n, b := range g.Blocks {
		block, err := versioned.NewBlock(fork)
		if err != nil {
			t.Fatal(err)
		}
		readSSZ(t, config, c, b.Block, block.Value())
		root, err := config.SSZ().HashTreeRoot(block.Message())
		if err != nil {
			t.Fatal(err)
		}
		roots[b.Block] = root // the file has the signed block's root for a name
		if n == 0 {
			// The blocks are signed by nobody.
			nobody := meta{BLSSetting: signaturesIgnored}.verifiers()
			if i, err = importer.New(config, store.New(config, storage.NewInMemoryBackend()), block, anchor, nobody.XMSS); err != nil {
				t.Fatal(err)
			}
			i.VerifyBLS = nobody.BLS
		} else if b.Failed {
			// The case says so: the block itself may be a good one.
			i.SetInvalid(root, block.Slot(), b.PayloadStatus == "VALID" || b.PayloadStatus == "INVALIDATED")
		} else if !b.Pending {
			at := i.ForkChoice().SlotStartMs(block.Slot())
			if b.Late {
				at += i.ForkChoice().DueMs(config.AttestationDueBPSGloas)
			}
			if err := i.OnTick(at); err != nil {
				t.Fatal(err)
			}
			if fork == types.Fulu {
				importJudged(t, i, block, b.PayloadStatus)
			} else if err := i.OnBlock(block); err != nil {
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

// importJudged imports a block of Fulu after the execution client judged its payload.
func importJudged(t *testing.T, i *importer.Importer, block *versioned.Block, status string) {
	t.Helper()
	pending, err := i.CheckBlock(block)
	if err != nil {
		t.Fatal(err)
	}
	validity, ok := map[string]execution.Validity{
		"": execution.Valid, "VALID": execution.Valid, "NOT_VALIDATED": execution.Unknown, "INVALIDATED": execution.Invalid,
	}[status]
	if !ok {
		t.Fatalf("payload status %q", status)
	}
	pending.Payload.Validity = validity
	if err := i.AddBlock(pending, pending.Transition()); (err != nil) != (validity == execution.Invalid) {
		t.Fatalf("block with a payload of status %q: %v", status, err)
	}
}

func (g *gossipCase) importPayload(t *testing.T, config *types.Config, c Case, i *importer.Importer, root types.Root, b gossipBlock) {
	t.Helper()
	envelope, err := versioned.NewEnvelope(caseFork(t, c))
	if err != nil {
		t.Fatal(err)
	}
	readSSZ(t, config, c, b.Payload, envelope.Value())
	if _, err := i.CheckExecutionPayloadEnvelope(envelope); err != nil {
		t.Fatalf("envelope: %v", err)
	}
	status := execution.PayloadStatus{Validity: execution.Valid}
	switch b.PayloadStatus {
	case "", "VALID":
	case "NOT_VALIDATED":
		status.Validity = execution.Unknown
	case "INVALIDATED":
		hash := envelope.Message().Payload.ParentHash
		status = execution.PayloadStatus{Validity: execution.Invalid, LatestValidHash: &hash}
	default:
		t.Fatalf("payload status %q", b.PayloadStatus)
	}
	err = i.OnPayloadStatus(envelope, status)
	if status.Validity == execution.Invalid && err != nil {
		err = nil
	} else if status.Validity == execution.Invalid {
		err = errors.New("an invalid payload was imported")
	}
	if err != nil {
		t.Fatal(err)
	}
}
