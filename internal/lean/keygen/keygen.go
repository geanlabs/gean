// Package keygen makes the directory that the nodes of a lean network share: its config, the keys of its
// validators, and the nodes that have them.
package keygen

import (
	"crypto/ecdsa"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"time"

	gethcrypto "github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/p2p/enode"
	"github.com/ethereum/go-ethereum/p2p/enr"
	"gopkg.in/yaml.v3"

	"github.com/geanlabs/gean/internal/lean/types"
	"github.com/geanlabs/gean/internal/lean/xmss"
)

// The names of the files, which are those that other lean clients use.
const (
	ConfigFile     = "config.yaml"
	ValidatorsFile = "annotated_validators.yaml"
	NodesFile      = "nodes.yaml"
	KeysDir        = "hash-sig-keys"
)

type Options struct {
	Dir               string // must be new or empty
	Validators, Nodes int
	Port              int    // the first node's; each next one has the next
	Slots             uint64 // how many slots, from genesis, the keys can sign at
	GenesisTime       uint64 // if zero, a minute after the keys are made
}

func (o *Options) check() error {
	switch {
	case o.Validators < 1 || o.Validators > types.ValidatorRegistryLimit:
		return fmt.Errorf("%d validators, not 1 to %d", o.Validators, types.ValidatorRegistryLimit)
	case o.Nodes < 1 || o.Nodes > o.Validators:
		return fmt.Errorf("%d nodes, not 1 to one for each validator", o.Nodes)
	case o.Port < 1 || o.Port+o.Nodes-1 > math.MaxUint16:
		return fmt.Errorf("ports %d to %d are not all ports", o.Port, o.Port+o.Nodes-1)
	case o.Slots < 1 || o.Slots > 1<<32:
		return fmt.Errorf("keys for %d slots, not 1 to 2^32", o.Slots)
	}
	// Keys must not be used again: a new genesis starts at slot 0, where they may have signed.
	switch entries, err := os.ReadDir(o.Dir); {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return err
	case len(entries) > 0:
		return fmt.Errorf("%s is not empty", o.Dir)
	}
	return nil
}

type validator struct {
	Attestation string `yaml:"attestation_pubkey"`
	Proposal    string `yaml:"proposal_pubkey"`
}

// key is an entry of ValidatorsFile. Other clients take no 0x before the public key.
type key struct {
	Index  int    `yaml:"index"`
	Public string `yaml:"pubkey_hex"`
	File   string `yaml:"privkey_file"`
}

// Run writes the directory. It tells progress of each validator, as keys for many slots take a while.
func Run(o Options, progress io.Writer) error {
	if err := o.check(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(o.Dir, KeysDir), 0o755); err != nil {
		return err
	}

	config := struct {
		GenesisTime uint64      `yaml:"GENESIS_TIME"`
		Validators  []validator `yaml:"GENESIS_VALIDATORS"`
	}{GenesisTime: o.GenesisTime}
	nodes := make(map[string][]key)
	for i := range o.Validators {
		attester, err := o.newKey(i, "attester")
		if err != nil {
			return err
		}
		proposer, err := o.newKey(i, "proposer")
		if err != nil {
			return err
		}
		config.Validators = append(config.Validators, validator{attester.Public, proposer.Public})
		node := nodeName(i % o.Nodes)
		nodes[node] = append(nodes[node], attester, proposer)
		fmt.Fprintf(progress, "made the keys of validator %d of %d, for %s\n", i+1, o.Validators, node)
	}

	records := make([]string, o.Nodes)
	for i := range records {
		var err error
		if records[i], err = o.newNode(i); err != nil {
			return err
		}
	}
	if config.GenesisTime == 0 {
		config.GenesisTime = uint64(time.Now().Add(time.Minute).Unix()) //nolint:gosec // after 1970
	}
	return errors.Join(o.write(ConfigFile, config), o.write(ValidatorsFile, nodes), o.write(NodesFile, records))
}

func nodeName(i int) string { return fmt.Sprintf("node%d", i) }

func (o *Options) newKey(index int, duty string) (key, error) {
	var seed [32]byte
	_, _ = rand.Read(seed[:])                              // never fails
	secret, err := xmss.NewKey(seed, 0, uint32(o.Slots-1)) //nolint:gosec // check has bounded it
	if err != nil {
		return key{}, err
	}
	data, err := secret.Encode()
	if err != nil {
		return key{}, err
	}
	public := secret.Public()
	k := key{Index: index, Public: hex.EncodeToString(public[:]), File: fmt.Sprintf("validator_%d_%s_key_sk.ssz", index, duty)}
	return k, os.WriteFile(filepath.Join(o.Dir, KeysDir, k.File), data, 0o600)
}

// newNode writes the key of node i, and returns its record, by which the others dial it.
func (o *Options) newNode(i int) (string, error) {
	secret, err := gethcrypto.GenerateKey()
	if err != nil {
		return "", err
	}
	if err := gethcrypto.SaveECDSA(filepath.Join(o.Dir, nodeName(i)+".key"), secret); err != nil {
		return "", err
	}
	return record(secret, uint16(o.Port+i)) //nolint:gosec // check has bounded it
}

func record(secret *ecdsa.PrivateKey, port uint16) (string, error) {
	var r enr.Record
	r.Set(enr.IPv4(net.IPv4(127, 0, 0, 1)))
	r.Set(enr.QUIC(port))
	if err := enode.SignV4(&r, secret); err != nil {
		return "", err
	}
	node, err := enode.New(enode.ValidSchemes, &r)
	if err != nil {
		return "", err
	}
	return node.String(), nil
}

func (o *Options) write(name string, content any) error {
	data, err := yaml.Marshal(content)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(o.Dir, name), data, 0o644)
}
