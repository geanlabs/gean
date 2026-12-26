package keygen

import (
	"encoding/hex"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"

	gethcrypto "github.com/ethereum/go-ethereum/crypto"
	"gopkg.in/yaml.v3"

	"github.com/geanlabs/gean/internal/core/p2p/discovery"
	"github.com/geanlabs/gean/internal/lean/genesis"
	"github.com/geanlabs/gean/internal/lean/keys"
	"github.com/geanlabs/gean/internal/lean/types"
)

func TestRun(t *testing.T) {
	o := Options{Dir: filepath.Join(t.TempDir(), "network"), Validators: 3, Nodes: 2, Port: 9100, Slots: 16, GenesisTime: 1700000000}
	if err := Run(o, io.Discard); err != nil {
		t.Fatal(err)
	}
	config, err := genesis.Load(filepath.Join(o.Dir, ConfigFile))
	if err != nil {
		t.Fatal(err)
	}
	if len(config.Validators) != 3 || config.GenesisTime != o.GenesisTime || config.SlotMs != types.DefaultSlotMs {
		t.Errorf("config has %d validators, genesis at %d and slots of %d ms", len(config.Validators), config.GenesisTime, config.SlotMs)
	}
	for node, want := range map[string]int{"node0": 2, "node1": 1} {
		validators, err := keys.Load(filepath.Join(o.Dir, ValidatorsFile), filepath.Join(o.Dir, KeysDir), node, config.Validators)
		if err != nil {
			t.Fatal(err)
		}
		if len(validators) != want {
			t.Errorf("%s has %d validators, want %d", node, len(validators), want)
		}
		if first, last := validators[0].Proposal.Slots(); first != 0 || last != 15 {
			t.Errorf("keys have slots %d to %d", first, last)
		}
	}

	list, err := os.ReadFile(filepath.Join(o.Dir, NodesFile))
	if err != nil {
		t.Fatal(err)
	}
	peers, nodes, err := discovery.ParseBootnodes(string(list))
	if err != nil || len(peers) != 2 {
		t.Fatalf("%d nodes: %v", len(peers), err)
	}
	if got := peers[1].Addrs[0].String(); got != "/ip4/127.0.0.1/udp/9101/quic-v1" {
		t.Errorf("node1 is at %s", got)
	}
	secret, err := gethcrypto.LoadECDSA(filepath.Join(o.Dir, "node1.key"))
	if err != nil || !secret.PublicKey.Equal(nodes[1].Pubkey()) {
		t.Errorf("node1's key is not the one in its record: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(o.Dir, NamesFile))
	if err != nil {
		t.Fatal(err)
	}
	var names struct {
		Validators []struct {
			Name, Privkey string
			Count         int
		}
	}
	if err := yaml.Unmarshal(raw, &names); err != nil {
		t.Fatal(err)
	}
	if n := names.Validators; len(n) != 2 || n[1].Name != "node1" || n[1].Count != 1 || n[1].Privkey != hex.EncodeToString(gethcrypto.FromECDSA(secret)) {
		t.Errorf("names %+v", n)
	}

	if err := Run(o, io.Discard); err == nil {
		t.Error("wrote over a network")
	}
}

func TestOptions(t *testing.T) {
	for name, change := range map[string]func(*Options){
		"no validators":       func(o *Options) { o.Validators = 0 },
		"too many validators": func(o *Options) { o.Validators = 4097 },
		"no nodes":            func(o *Options) { o.Nodes = 0 },
		"idle node":           func(o *Options) { o.Nodes = 5 },
		"ports past the last": func(o *Options) { o.Port = 65533 },
		"huge port":           func(o *Options) { o.Port = math.MaxInt },
		"no slots":            func(o *Options) { o.Slots = 0 },
		"too many slots":      func(o *Options) { o.Slots = 1<<32 + 1 },
	} {
		o := Options{Dir: t.TempDir(), Validators: 4, Nodes: 4, Port: 9000, Slots: 1 << 32}
		if err := o.check(); err != nil {
			t.Fatal(err)
		}
		if change(&o); o.check() == nil {
			t.Errorf("accepted %s", name)
		}
	}
}
