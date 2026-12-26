package genesis

import (
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/lean/types"
)

var (
	a = strings.Repeat("a1", 32)
	b = strings.Repeat("b2", 32)
)

func TestParse(t *testing.T) {
	c, err := Parse([]byte(`
# Written by another client's tool.
GENESIS_TIME: 1700000000
ACTIVE_EPOCH: 18
VALIDATOR_COUNT: 2
MILLISECONDS_PER_SLOT: 6000
GENESIS_VALIDATORS:
  - attestation_pubkey: "` + a + `"
    proposal_pubkey: "0x` + b + `"
  - {attestation_pubkey: ` + strings.Repeat("c3", 32) + `, proposal_pubkey: ` + strings.Repeat("d4", 32) + `}
`))
	if err != nil {
		t.Fatal(err)
	}
	if want := (types.SlotClock{GenesisTime: 1700000000, SlotMs: 6000}); c.Clock() != want {
		t.Errorf("clock %v", c.Clock())
	}
	state, err := c.State()
	if err != nil {
		t.Fatal(err)
	}
	if err := state.CheckValidators(); err != nil || len(state.Validators) != 2 || state.Validators[1].AttestationPubkey[0] != 0xc3 {
		t.Errorf("validators %v: %v", state.Validators, err)
	}
	if err := c.Check(state); err != nil {
		t.Error(err)
	}
	other := state.Copy()
	other.Config.GenesisTime++
	if c.Check(other) == nil {
		t.Error("took the state of a network with another genesis")
	}
	other = state.Copy()
	other.Validators[1].ProposalPubkey[0]++
	if c.Check(other) == nil {
		t.Error("took the state of a network with other validators")
	}
}

func TestParseRefuses(t *testing.T) {
	validator := "\n  - {attestation_pubkey: " + a + ", proposal_pubkey: " + b + "}"
	good := "GENESIS_TIME: 5\nGENESIS_VALIDATORS:" + validator
	if c, err := Parse([]byte(good)); err != nil || c.SlotMs != types.DefaultSlotMs {
		t.Fatal(c, err)
	}
	for name, config := range map[string]string{
		"no time":           strings.Replace(good, "GENESIS_TIME", "TIME", 1),
		"no validators":     "GENESIS_TIME: 5",
		"many validators":   good + strings.Repeat(validator, types.ValidatorRegistryLimit),
		"short key":         strings.Replace(good, "a1a1", "a1", 1),
		"no hex":            strings.Replace(good, "a1a1", "xyxy", 1),
		"one key":           strings.Replace(good, ", proposal_pubkey: "+b, "", 1),
		"a validator twice": good + validator,
		"one key for both":  strings.Replace(good, b, a, 1),
		"fast slots":        good + "\nMILLISECONDS_PER_SLOT: 3995",
		"uneven slots":      good + "\nMILLISECONDS_PER_SLOT: 4001",
		"slots of zero":     good + "\nMILLISECONDS_PER_SLOT: 0",
	} {
		if _, err := Parse([]byte(config)); err == nil {
			t.Errorf("accepted a config with %s", name)
		}
	}
}
