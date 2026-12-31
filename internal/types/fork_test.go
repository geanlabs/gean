package types

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"regexp"
	"strings"
	"testing"
)

// testConfig parses a config with every fork unscheduled, every version zero and the given values
// set, BLOB_SCHEDULE among them.
func testConfig(t *testing.T, values map[string]string) *Config {
	t.Helper()
	all := map[string]string{
		"PRESET_BASE": "minimal", "GENESIS_FORK_VERSION": "0x00000000", "MAX_BLOBS_PER_BLOCK_ELECTRA": "9",
		"INACTIVITY_SCORE_BIAS": "4", "INACTIVITY_SCORE_RECOVERY_RATE": "16",
		"EJECTION_BALANCE": "16000000000", "MIN_VALIDATOR_WITHDRAWABILITY_DELAY": "256", "UNREGISTERED_VALIDATOR_WITHDRAWABILITY_DELAY": "16384",
		"MIN_PER_EPOCH_CHURN_LIMIT_ELECTRA": "64000000000", "CHURN_LIMIT_QUOTIENT_GLOAS": "16",
		"CHURN_LIMIT_QUOTIENT": "32", "ATTESTATION_DUE_BPS": "3333", "AGGREGATE_DUE_BPS": "6667", "SYNC_MESSAGE_DUE_BPS": "3332", "CONTRIBUTION_DUE_BPS": "6666",
		"MAX_PER_EPOCH_ACTIVATION_EXIT_CHURN_LIMIT":  "128000000000",
		"MAX_PER_EPOCH_ACTIVATION_CHURN_LIMIT_GLOAS": "128000000000", "SLOT_DURATION_MS": "6000", "ATTESTATION_DUE_BPS_GLOAS": "2500",
		"PAYLOAD_DUE_BPS": "5000", "PAYLOAD_ATTESTATION_DUE_BPS": "7500", "PROPOSER_REORG_CUTOFF_BPS": "1667", "PROPOSER_SCORE_BOOST": "40",
		"REORG_HEAD_WEIGHT_THRESHOLD": "20", "REORG_PARENT_WEIGHT_THRESHOLD": "160",
		"REORG_MAX_EPOCHS_SINCE_FINALIZATION": "2", "SHARD_COMMITTEE_PERIOD": "64", "MIN_BUILDER_WITHDRAWABILITY_DELAY": "8",
		"CONSOLIDATION_CHURN_LIMIT_QUOTIENT": "32", "CORE_SIZE": "64", "ORBIT_SIZE": "32",
		"NUMBER_OF_CUSTODY_GROUPS": "128", "DATA_COLUMN_SIDECAR_SUBNET_COUNT": "128", "SAMPLES_PER_SLOT": "8",
		"CUSTODY_REQUIREMENT": "4", "VALIDATOR_CUSTODY_REQUIREMENT": "8", "BALANCE_PER_ADDITIONAL_CUSTODY_GROUP": "32000000000",
		"MAXIMUM_GOSSIP_CLOCK_DISPARITY": "500", "ATTESTATION_SUBNET_COUNT_IZAR": "1", "MIN_TRANSACTION_GAS": "4096",
		"MAX_REQUEST_BLOCKS_DENEB": "128", "MAX_REQUEST_PAYLOADS": "128", "MIN_EPOCHS_FOR_DATA_COLUMN_SIDECARS_REQUESTS": "4096",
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
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/tests/core/pyspec/eth_consensus_specs/test/fulu/validator/test_compute_fork_digest.py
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
		"GLOAS_FORK_EPOCH": "7", "IZAR_FORK_EPOCH": "10",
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
		// Heze is not scheduled, so Izar follows Gloas.
		{9, Gloas, BlobParameters{8, 15}, 10},
		{10, Izar, BlobParameters{8, 15}, FarFutureEpoch},
		{FarFutureEpoch - 1, Izar, BlobParameters{8, 15}, FarFutureEpoch},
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

// A network may leave this out, which means never.
func TestAttesterSlashingsDisabledEpoch(t *testing.T) {
	if got := testConfig(t, map[string]string{"BLOB_SCHEDULE": "[]"}).AttesterSlashingsDisabledEpoch; got != FarFutureEpoch {
		t.Errorf("not set: epoch %d, want never", got)
	}
	if got := testConfig(t, map[string]string{"BLOB_SCHEDULE": "[]", "ATTESTER_SLASHINGS_DISABLED_EPOCH": "7"}).AttesterSlashingsDisabledEpoch; got != 7 {
		t.Errorf("epoch %d, want 7", got)
	}
}

func TestParseConfigRefuses(t *testing.T) {
	data, err := os.ReadFile("../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// Every fork from genesis, as a devnet sets them.
	config := strings.ReplaceAll(string(data), "_FORK_EPOCH: 18446744073709551615", "_FORK_EPOCH: 0")
	for _, tc := range []struct {
		name  string
		edits []string // pairs of text and its replacement
		want  string
	}{
		{"an unknown preset", []string{"PRESET_BASE: 'minimal'", "PRESET_BASE: 'gnosis'"},
			`PRESET_BASE: no preset "gnosis"`},
		{"a missing fork epoch", []string{"IZAR_FORK_EPOCH: 0\n", ""}, "IZAR_FORK_EPOCH is not set"},
		{"an empty fork epoch", []string{"IZAR_FORK_EPOCH: 0\n", "IZAR_FORK_EPOCH:\n"},
			`IZAR_FORK_EPOCH: unexpected !!null ""`},
		{"a short fork version", []string{"IZAR_FORK_VERSION: 0x09000001", "IZAR_FORK_VERSION: 0x090000"},
			"IZAR_FORK_VERSION: hex string has length 6, want 8"},
		{"a fork before the one it builds on", []string{"HEZE_FORK_EPOCH: 0", "HEZE_FORK_EPOCH: 5"},
			"izar starts at epoch 0, before heze at 5"},
		{"a blob schedule epoch twice", []string{"BLOB_SCHEDULE: []",
			"BLOB_SCHEDULE: [{EPOCH: 0, MAX_BLOBS_PER_BLOCK: 21}, {EPOCH: 0, MAX_BLOBS_PER_BLOCK: 9}]"}, "epoch 0 twice"},
		{"a blob schedule epoch before Fulu", []string{"BLOB_SCHEDULE: []",
			"BLOB_SCHEDULE: [{EPOCH: 0, MAX_BLOBS_PER_BLOCK: 21}]", "FULU_FORK_EPOCH: 0", "FULU_FORK_EPOCH: 1",
			"GLOAS_FORK_EPOCH: 0", "GLOAS_FORK_EPOCH: 1", "HEZE_FORK_EPOCH: 0", "HEZE_FORK_EPOCH: 1",
			"IZAR_FORK_EPOCH: 0", "IZAR_FORK_EPOCH: 1"}, "epoch 0, before Fulu"},
		{"more blobs than a block can commit to", []string{"BLOB_SCHEDULE: []",
			"BLOB_SCHEDULE: [{EPOCH: 0, MAX_BLOBS_PER_BLOCK: 4097}]"}, "4097 blobs per block, more than 4096"},
		{"a fractional value", []string{"ORBIT_SIZE: 1024", "ORBIT_SIZE: 2.5"}, `ORBIT_SIZE: unexpected !!float "2.5"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := strings.NewReplacer(tc.edits...).Replace(config)
			if _, err := ParseConfig([]byte(changed)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want one saying %q", err, tc.want)
			}
		})
	}
}

// Only a network that has epochs from before Gloas needs the churn limits of then.
func TestChurnLimitsBeforeGloas(t *testing.T) {
	data, err := os.ReadFile("../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	config := strings.NewReplacer("_FORK_EPOCH: 18446744073709551615", "_FORK_EPOCH: 0",
		"\nMAX_PER_EPOCH_ACTIVATION_EXIT_CHURN_LIMIT:", "\nX:").Replace(string(data))
	if _, err := ParseConfig([]byte(config)); err != nil {
		t.Errorf("from Izar on: %v", err)
	}
	config = strings.NewReplacer("GLOAS_FORK_EPOCH: 0", "GLOAS_FORK_EPOCH: 1", "HEZE_FORK_EPOCH: 0", "HEZE_FORK_EPOCH: 1",
		"IZAR_FORK_EPOCH: 0", "IZAR_FORK_EPOCH: 1").Replace(config)
	if _, err := ParseConfig([]byte(config)); err == nil || !strings.Contains(err.Error(), "EXIT_CHURN_LIMIT is not set") {
		t.Errorf("from Fulu on: %v, want an error for the limit", err)
	}
}

// A network may not know of the last forks. One that has a fork needs all of its values.
func TestConfigWithoutLateForks(t *testing.T) {
	data, err := os.ReadFile("../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	parse := func(leaveOut string, scheduled bool) (*Config, error) {
		config := regexp.MustCompile("(?m)^("+leaveOut+"):.*\n").ReplaceAll(data, nil)
		if scheduled {
			config = regexp.MustCompile("(?m)^(FULU|GLOAS|HEZE|IZAR)_FORK_EPOCH: .*$").ReplaceAll(config, []byte("${1}_FORK_EPOCH: 3"))
		}
		return ParseConfig(config)
	}
	const ofIzar = "UNREGISTERED_VALIDATOR_WITHDRAWABILITY_DELAY|CORE_SIZE|ORBIT_SIZE|ATTESTATION_SUBNET_COUNT_IZAR"
	c, err := parse("(HEZE|IZAR)_FORK_(VERSION|EPOCH)|"+ofIzar, false)
	if err != nil {
		t.Fatal(err)
	}
	if c.ForkEpoch(Heze) != FarFutureEpoch || c.ForkEpoch(Izar) != FarFutureEpoch || c.ForkAt(FarFutureEpoch-1) > Gloas {
		t.Errorf("Heze starts at epoch %d and Izar at %d, want neither", c.ForkEpoch(Heze), c.ForkEpoch(Izar))
	}
	if c, err := parse("none", false); err != nil || c.CoreSize == 0 || c.AttestationSubnetCountIzar == 0 {
		t.Errorf("the values of a fork without an epoch are not read: %v", err)
	}
	if _, err := parse("HEZE_FORK_(VERSION|EPOCH)", true); err != nil {
		t.Errorf("Izar after Gloas: %v", err)
	}
	for _, name := range append(strings.Split(ofIzar, "|"), "IZAR_FORK_VERSION", "IZAR_FORK_EPOCH", "GLOAS_FORK_(VERSION|EPOCH)") {
		if _, err := parse(name, true); err == nil || !strings.Contains(err.Error(), "is not set") {
			t.Errorf("without %s: error %v, want one saying that it is not set", name, err)
		}
	}
}

func TestDeadlinesAt(t *testing.T) {
	c := testConfig(t, map[string]string{"BLOB_SCHEDULE": "[]", "FULU_FORK_EPOCH": "0", "GLOAS_FORK_EPOCH": "3", "CONTRIBUTION_DUE_BPS_GLOAS": "5001"})
	for epoch, want := range map[Epoch]Deadlines{2: {3333, 6667, 3332, 6666}, 3: {2500, 5000, 2500, 5001}} {
		if got := c.DeadlinesAt(epoch); got != want {
			t.Errorf("epoch %d: %+v, want %+v", epoch, got, want)
		}
	}
}

func TestDeadlinesBeforeIzar(t *testing.T) {
	for _, tt := range []struct {
		set  map[string]string
		want [3]uint64
	}{
		{map[string]string{"BLOB_SCHEDULE": "[]"}, [3]uint64{5000, 2500, 5000}},
		{map[string]string{
			"BLOB_SCHEDULE": "[]", "AGGREGATE_DUE_BPS_GLOAS": "1", "SYNC_MESSAGE_DUE_BPS_GLOAS": "2", "CONTRIBUTION_DUE_BPS_GLOAS": "3",
		}, [3]uint64{1, 2, 3}},
	} {
		c := testConfig(t, tt.set)
		if got := [3]uint64{c.AggregateDueBPSGloas, c.SyncMessageDueBPSGloas, c.ContributionDueBPSGloas}; got != tt.want {
			t.Errorf("%v: %d, want %d", tt.set, got, tt.want)
		}
	}
}
