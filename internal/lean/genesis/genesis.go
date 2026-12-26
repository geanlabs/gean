// Package genesis reads the config that the nodes of a lean network share, and makes the state it
// starts from.
package genesis

import (
	"errors"
	"fmt"
	"os"
	"slices"

	"gopkg.in/yaml.v3"

	"github.com/geanlabs/gean/internal/lean/types"
)

// Config is a network's config.yaml.
type Config struct {
	GenesisTime uint64
	SlotMs      uint64
	Validators  []types.Validator
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// Parse reads a config.yaml. It ignores the keys that it does not know, as each client has its own.
func Parse(data []byte) (*Config, error) {
	var file struct {
		GenesisTime *uint64 `yaml:"GENESIS_TIME"`
		SlotMs      uint64  `yaml:"MILLISECONDS_PER_SLOT"`
		Validators  []struct {
			Attestation pubkey `yaml:"attestation_pubkey"`
			Proposal    pubkey `yaml:"proposal_pubkey"`
		} `yaml:"GENESIS_VALIDATORS"`
	}
	file.SlotMs = types.DefaultSlotMs
	if err := yaml.Unmarshal(data, &file); err != nil {
		return nil, err
	}
	switch n := len(file.Validators); {
	case file.GenesisTime == nil:
		return nil, errors.New("GENESIS_TIME is missing")
	// Slots may be slower than the default but not faster, as the duties need their time.
	case file.SlotMs < types.DefaultSlotMs || file.SlotMs%types.IntervalsPerSlot != 0:
		return nil, fmt.Errorf("MILLISECONDS_PER_SLOT is %d, not a multiple of %d from %d", file.SlotMs, types.IntervalsPerSlot, types.DefaultSlotMs)
	case n == 0 || n > types.ValidatorRegistryLimit:
		return nil, fmt.Errorf("GENESIS_VALIDATORS has %d validators, not 1 to %d", n, types.ValidatorRegistryLimit)
	}
	c := &Config{GenesisTime: *file.GenesisTime, SlotMs: file.SlotMs}
	seen := make(map[pubkey]bool)
	for i, v := range file.Validators {
		if v.Attestation == (pubkey{}) || v.Proposal == (pubkey{}) {
			return nil, fmt.Errorf("validator %d lacks a key", i)
		}
		// One signature would count for all validators with its key, and a key must not sign twice at a slot.
		if seen[v.Attestation] || seen[v.Proposal] || v.Attestation == v.Proposal {
			return nil, fmt.Errorf("validator %d has a key that is in use already", i)
		}
		seen[v.Attestation], seen[v.Proposal] = true, true
		c.Validators = append(c.Validators, types.Validator{
			AttestationPubkey: types.Pubkey(v.Attestation),
			ProposalPubkey:    types.Pubkey(v.Proposal),
			Index:             types.ValidatorIndex(i),
		})
	}
	return c, nil
}

// pubkey is a key in hex, which may start with 0x.
type pubkey types.Pubkey

func (p *pubkey) UnmarshalYAML(node *yaml.Node) error {
	key, err := types.ParsePubkey(node.Value)
	if err != nil {
		return fmt.Errorf("line %d: %w", node.Line, err)
	}
	*p = pubkey(key)
	return nil
}

func (c *Config) Clock() types.SlotClock {
	return types.SlotClock{GenesisTime: c.GenesisTime, SlotMs: c.SlotMs}
}

// State returns the state at genesis.
func (c *Config) State() (*types.State, error) {
	body, err := new(types.BlockBody).HashTreeRoot()
	if err != nil {
		return nil, err
	}
	return &types.State{
		Config:                   types.Config{GenesisTime: c.GenesisTime},
		LatestBlockHeader:        types.BlockHeader{BodyRoot: body},
		Validators:               slices.Clone(c.Validators),
		JustifiedSlots:           types.NewBitlist(0),
		JustificationsValidators: types.NewBitlist(0),
	}, nil
}

// Check returns an error unless s is a state of this network, whose validators never change.
func (c *Config) Check(s *types.State) error {
	if s.Config.GenesisTime != c.GenesisTime {
		return fmt.Errorf("state is of a network with genesis at %d, not %d", s.Config.GenesisTime, c.GenesisTime)
	}
	if !slices.Equal(s.Validators, c.Validators) {
		return errors.New("state is of a network with other validators")
	}
	return nil
}
