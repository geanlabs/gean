package types

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/p2p/enr"

	"github.com/geanlabs/gean/internal/core/p2p/discovery"
)

// testConfig parses a config with every fork unscheduled, every version zero and the given values
// set, BLOB_SCHEDULE among them.
func testConfig(t *testing.T, values map[string]string) *Config {
	t.Helper()
	all := map[string]string{
		"PRESET_BASE": "minimal", "GENESIS_FORK_VERSION": "0x00000000", "MAX_BLOBS_PER_BLOCK_ELECTRA": "9",
		"INACTIVITY_SCORE_BIAS": "4", "INACTIVITY_SCORE_RECOVERY_RATE": "16",
		"EJECTION_BALANCE": "16000000000", "MIN_VALIDATOR_WITHDRAWABILITY_DELAY": "256",
		"MIN_PER_EPOCH_CHURN_LIMIT_ELECTRA": "64000000000", "CHURN_LIMIT_QUOTIENT_GLOAS": "16",
		"X_MAX_COMMITTEE_COUNT_PER_SLOT": "4", "X_COMMITTEE_COUNTS": "[]",
	}
	for fork := Altair; fork < forkCount; fork++ {
		all[fork.configName()+"_VERSION"] = "0x00000000"
		all[fork.configName()+"_EPOCH"] = "18446744073709551615"
	}
	maps.Copy(all, values)
	var b strings.Builder
	for k, v := range all {
		fmt.Fprintf(&b, "%s: %s\n", k, v)
	}
	c, err := ParseConfig([]byte(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// The consensus-specs vectors for compute_fork_digest, with Fulu from genesis.
// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/tests/core/pyspec/eth_consensus_specs/test/fulu/validator/test_compute_fork_digest.py
func TestComputeForkDigest(t *testing.T) {
	const schedule = `[{EPOCH: 9, MAX_BLOBS_PER_BLOCK: 9}, {EPOCH: 100, MAX_BLOBS_PER_BLOCK: 100},
  {EPOCH: 150, MAX_BLOBS_PER_BLOCK: 175}, {EPOCH: 200, MAX_BLOBS_PER_BLOCK: 200},
  {EPOCH: 250, MAX_BLOBS_PER_BLOCK: 275}, {EPOCH: 300, MAX_BLOBS_PER_BLOCK: 300}]`
	for _, tc := range []struct {
		epoch   Epoch
		version string
		root    byte
		want    string
	}{
		{9, "06000000", 0, "ab3ae6c8"}, {10, "06000000", 0, "ab3ae6c8"},
		{11, "06000000", 0, "ab3ae6c8"}, {99, "06000000", 0, "ab3ae6c8"},
		{100, "06000000", 0, "df67557b"}, {101, "06000000", 0, "df67557b"},
		{150, "06000000", 0, "8ab38b59"}, {199, "06000000", 0, "8ab38b59"},
		{200, "06000000", 0, "d9b81438"}, {201, "06000000", 0, "d9b81438"},
		{250, "06000000", 0, "4ef32a62"}, {299, "06000000", 0, "4ef32a62"},
		{300, "06000000", 0, "ca100d64"}, {301, "06000000", 0, "ca100d64"},
		{9, "06000000", 1, "89671111"}, {9, "06000000", 2, "f49b0e24"},
		{9, "06000000", 3, "86544e4f"}, {100, "06000000", 1, "fd3aa2a2"},
		{100, "06000000", 2, "80c6bd97"}, {100, "06000000", 3, "f209fdfc"},
		{9, "06000001", 0, "30f8c25b"}, {9, "07000000", 0, "0432f5a9"},
		{9, "07000001", 0, "6e69a671"}, {100, "06000001", 0, "44a571e8"},
		{100, "07000000", 0, "706f461a"}, {100, "07000001", 0, "1a3415c2"},
	} {
		c := testConfig(t, map[string]string{
			"FULU_FORK_EPOCH": "0", "FULU_FORK_VERSION": "0x" + tc.version, "BLOB_SCHEDULE": schedule,
		})
		root := Root(bytes.Repeat([]byte{tc.root}, 32))
		if got := c.ComputeForkDigest(root, tc.epoch); hex.EncodeToString(got[:]) != tc.want {
			t.Errorf("epoch %d, version %s, root %#x: digest %x, want %s", tc.epoch, tc.version, tc.root, got, tc.want)
		}
	}
}

func TestForkSchedule(t *testing.T) {
	c := testConfig(t, map[string]string{
		"ALTAIR_FORK_EPOCH": "1", "BELLATRIX_FORK_EPOCH": "2", "CAPELLA_FORK_EPOCH": "3",
		"DENEB_FORK_EPOCH": "4", "ELECTRA_FORK_EPOCH": "5", "FULU_FORK_EPOCH": "6",
		"GLOAS_FORK_EPOCH": "7", "PQ_FORK_EPOCH": "10",
		"BLOB_SCHEDULE": "[{EPOCH: 8, MAX_BLOBS_PER_BLOCK: 15}, {EPOCH: 6, MAX_BLOBS_PER_BLOCK: 12}]",
	})
	for _, tc := range []struct {
		epoch Epoch
		fork  Fork
		blobs BlobParameters
		next  Epoch
	}{
		{0, Phase0, BlobParameters{5, 9}, 1},
		{5, Electra, BlobParameters{5, 9}, 6},
		{6, Fulu, BlobParameters{6, 12}, 7},
		// A blob parameter change is a fork for the digest, so it is the next one.
		{7, Gloas, BlobParameters{6, 12}, 8},
		{8, Gloas, BlobParameters{8, 15}, 10},
		// EIP-8483 is not scheduled, so PQ follows Gloas.
		{9, Gloas, BlobParameters{8, 15}, 10},
		{10, PQ, BlobParameters{8, 15}, FarFutureEpoch},
		{FarFutureEpoch - 1, PQ, BlobParameters{8, 15}, FarFutureEpoch},
	} {
		if got := c.ForkAt(tc.epoch); got != tc.fork {
			t.Errorf("ForkAt(%d) = %s, want %s", tc.epoch, got, tc.fork)
		}
		if got := c.GetBlobParameters(tc.epoch); got != tc.blobs {
			t.Errorf("GetBlobParameters(%d) = %+v, want %+v", tc.epoch, got, tc.blobs)
		}
		if got := c.NextForkEpoch(tc.epoch); got != tc.next {
			t.Errorf("NextForkEpoch(%d) = %d, want %d", tc.epoch, got, tc.next)
		}
	}
	// Before Fulu the digest has no blob parameters mixed in: with mainnet's genesis version and
	// genesis_validators_root this is mainnet's phase0 digest.
	mainnet, err := hex.DecodeString("4b363db94e286120d76eb905340fdd4e54bfe9f06bf33ff6cf5ad27f511bfe95")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.ComputeForkDigest(Root(mainnet), 0); hex.EncodeToString(got[:]) != "b5303f2a" {
		t.Errorf("phase0 digest %x, want b5303f2a", got)
	}
}

// The ENRs of pq-devnet-3's bootnodes carry the fork digest every client there computed, and
// their next fork; from ethpandaops/pq-devnets at d7d7e3de, network-configs/devnet-3/metadata.
func TestDevnetENRs(t *testing.T) {
	data, err := os.ReadFile("testdata/pq-devnet-3/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := ParseConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile("testdata/pq-devnet-3/genesis_validators_root.txt")
	if err != nil {
		t.Fatal(err)
	}
	var root Root
	if err := hexutil.UnmarshalFixedText("Root", bytes.TrimSpace(text), root[:]); err != nil {
		t.Fatal(err)
	}
	// The devnet schedules nothing after genesis, so every epoch has these values, and the next
	// fork's version is the current one.
	digest := c.ComputeForkDigest(root, 0)
	version := c.ComputeForkVersion(0)
	var want [16]byte
	copy(want[:4], digest[:])
	copy(want[4:8], version[:])
	binary.LittleEndian.PutUint64(want[8:], uint64(c.NextForkEpoch(0)))

	nodes, err := discovery.LoadENRs("testdata/pq-devnet-3/bootstrap_nodes.txt")
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) == 0 {
		t.Fatal("no ENR checked")
	}
	for _, node := range nodes {
		var eth2 []byte
		if err := node.Load(enr.WithEntry("eth2", &eth2)); err != nil {
			t.Fatalf("%s: %v", node.ID(), err)
		}
		if !bytes.Equal(eth2, want[:]) {
			t.Errorf("%s: eth2 %x, want %x", node.ID(), eth2, want)
		}
		// With no next fork, the next fork digest is zero; not every client sets it.
		var nfd []byte
		if node.Load(enr.WithEntry("nfd", &nfd)) == nil && !bytes.Equal(nfd, make([]byte, 4)) {
			t.Errorf("%s: nfd %x, want zero", node.ID(), nfd)
		}
	}
}

func TestParseConfigRefuses(t *testing.T) {
	data, err := os.ReadFile("testdata/pq-devnet-3/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	const blobs = "  - EPOCH: 0\n    MAX_BLOBS_PER_BLOCK: 21\n"
	for _, tc := range []struct {
		name  string
		edits []string // pairs of text and its replacement
		want  string
	}{
		{"an unknown preset", []string{"PRESET_BASE: 'mainnet'", "PRESET_BASE: 'gnosis'"},
			`PRESET_BASE: no preset "gnosis"`},
		{"a missing fork epoch", []string{"PQ_FORK_EPOCH: 0\n", ""}, "PQ_FORK_EPOCH is not set"},
		{"an empty fork epoch", []string{"PQ_FORK_EPOCH: 0\n", "PQ_FORK_EPOCH:\n"},
			`PQ_FORK_EPOCH: unexpected !!null ""`},
		{"a short fork version", []string{"PQ_FORK_VERSION: 0xe0397780", "PQ_FORK_VERSION: 0xe03977"},
			"PQ_FORK_VERSION: hex string has length 6, want 8"},
		{"a fork before the one it builds on", []string{"GLOAS_FORK_EPOCH: 0", "GLOAS_FORK_EPOCH: 5"},
			"pq starts at epoch 0, before gloas at 5"},
		{"a blob schedule epoch twice", []string{blobs, blobs + blobs}, "epoch 0 twice"},
		{"a blob schedule epoch before Fulu", []string{"FULU_FORK_EPOCH: 0", "FULU_FORK_EPOCH: 1",
			"GLOAS_FORK_EPOCH: 0", "GLOAS_FORK_EPOCH: 1", "PQ_FORK_EPOCH: 0", "PQ_FORK_EPOCH: 1"},
			"epoch 0, before Fulu"},
		{"a committee count cap above the committee bits", []string{"X_MAX_COMMITTEE_COUNT_PER_SLOT: 16",
			"X_MAX_COMMITTEE_COUNT_PER_SLOT: 17"}, "X_MAX_COMMITTEE_COUNT_PER_SLOT is 17, want 1 to 16"},
		{"a committee count cap of zero", []string{"X_MAX_COMMITTEE_COUNT_PER_SLOT: 16",
			"X_MAX_COMMITTEE_COUNT_PER_SLOT: 0"}, "X_MAX_COMMITTEE_COUNT_PER_SLOT is 0, want 1 to 16"},
		{"a committee count not a power of two", []string{"[1, 2, 4, 8, 16]", "[1, 3]"},
			"X_COMMITTEE_COUNTS has 3, want a power of two up to 16"},
		{"a committee count of zero", []string{"[1, 2, 4, 8, 16]", "[0]"},
			"X_COMMITTEE_COUNTS has 0, want a power of two up to 16"},
		{"a committee count above the cap", []string{"[1, 2, 4, 8, 16]", "[32]"},
			"X_COMMITTEE_COUNTS has 32, want a power of two up to 16"},
		{"a committee count twice", []string{"[1, 2, 4, 8, 16]", "[2, 1, 2]"},
			"X_COMMITTEE_COUNTS has 2 twice"},
		{"a fractional committee count", []string{"[1, 2, 4, 8, 16]", "[1, 2.5]"},
			`X_COMMITTEE_COUNTS: unexpected !!float "2.5"`},
		{"null committee counts", []string{"[1, 2, 4, 8, 16]", "null"},
			`X_COMMITTEE_COUNTS: unexpected !!null "null"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := strings.NewReplacer(tc.edits...).Replace(string(data))
			if _, err := ParseConfig([]byte(changed)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want one saying %q", err, tc.want)
			}
		})
	}
}
