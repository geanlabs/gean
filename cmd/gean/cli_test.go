package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/crypto/keys"
	leannode "github.com/geanlabs/gean/internal/lean/node"
	"github.com/geanlabs/gean/internal/node"
	"github.com/geanlabs/gean/internal/validator"
	"github.com/geanlabs/gean/testing/testchain"
)

var required = []string{"beacon", "--network", "net", "--data-dir", "data", "--execution-endpoint", "http://el:8551", "--execution-jwt-secret", "jwt"}

var requiredValidator = []string{
	"validator", "--network", "net", "--data-dir", "data", "--keys-dir", "keys", "--secrets-dir", "secrets", "--fee-recipient", "0x0505050505050505050505050505050505050505",
}

func TestRunCommand(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{"help", []string{"--help"}, 0, "Commands:", ""},
		{"help word", []string{"help"}, 0, "Commands:", ""},
		{"unknown command", []string{"node"}, 2, "", `unknown command "node"`},
		{"no command", nil, 2, "", "Commands:"},
		{"beacon help", []string{"beacon", "--help"}, 0, "", "-checkpoint-sync-url"},
		{"missing flag", required[:7], 2, "", "--execution-jwt-secret is required"},
		{"unknown flag", []string{"beacon", "--nope"}, 2, "", "not defined: -nope"},
		{"stray argument", append(required[:len(required):len(required)], "stray"), 2, "", `unexpected argument "stray"`},
		{"one port for two", append(required[:len(required):len(required)], "--port", "9001"), 2, "", "are both 9001"},
		{"bad IP", append(required[:len(required):len(required)], "--advertise-ip", "here"), 2, "", "not an IP"},
		{"unknown telemetry", append(required[:len(required):len(required)], "--telemetry-events", "cl,all"), 2, "", `"all" is not a kind of event`},
		{"telemetry twice", append(required[:len(required):len(required)], "--telemetry-events", "cl", "--telemetry-events", "cl-ptc"), 2, "", "given twice"},
		{"bad telemetry slots", append(required[:len(required):len(required)], "--telemetry-ptc-slots", "1,"), 2, "", `"" is not a slot`},
		{"telemetry without metrics", append(required[:len(required):len(required)], "--telemetry-events", "cl", "--metrics-port", "0"), 2, "", "needs a --metrics-port"},
		{"validator telemetry without metrics", append(requiredValidator[:len(requiredValidator):len(requiredValidator)], "--telemetry-events", "orbit", "--metrics-port", "0"), 2, "", "needs a --metrics-port"},
		{"lean help", []string{"lean", "--help"}, 0, "", "-aggregate-subnets"},
		{"lean without a network", []string{"lean", "--data-dir", "data"}, 2, "", "--network is required"},
		{"lean with a wrong command", []string{"lean", "--network", "net", "--data-dir", "data", "keys"}, 2, "", `unexpected argument "keys"`},
		{"lean with one port for two", []string{"lean", "--network", "net", "--data-dir", "data", "--discovery-port", "9000"}, 2, "", "are both 9000"},
		{"lean subnets for nothing", []string{"lean", "--network", "net", "--data-dir", "data", "--aggregate-subnets", "1"}, 2, "", "are for an --aggregator"},
		{"lean subnets that are none", []string{"lean", "--network", "net", "--data-dir", "data", "--aggregator", "--aggregate-subnets", "1,x"}, 2, "", "not a list of numbers"},
		{"lean without votes in blocks", []string{"lean", "--network", "net", "--data-dir", "data", "--max-proofs-per-block", "0"}, 2, "", "1 or more"},
		{"lean without its files", []string{"lean", "--network", "net", "--data-dir", "data"}, 1, "", "gean lean: network files: "},
		{"keygen help", []string{"lean", "keygen", "--help"}, 0, "", "-validators"},
		{"keygen without a directory", []string{"lean", "keygen"}, 2, "", "--output is required"},
		{"keygen that fails", []string{"lean", "keygen", "--output", ".", "--slots", "1"}, 1, "", ". is not empty"},
		{"validator help", []string{"validator", "--help"}, 0, "", "-new-keys"},
		{"validator without an address", requiredValidator[:9], 2, "", "--fee-recipient is required"},
		{"bad address", append(requiredValidator[:10:10], "0x05"), 2, "", "is not an address"},
		{"bad leaves", append(requiredValidator[:len(requiredValidator):len(requiredValidator)], "--xmss-leaves", "5"), 2, "", "-xmss-leaves"},
		{"used leaf", append(requiredValidator[:len(requiredValidator):len(requiredValidator)], "--first-unused-leaf", "0"), 2, "", "registration"},
		{"long graffiti", append(requiredValidator[:len(requiredValidator):len(requiredValidator)], "--graffiti", strings.Repeat("g", 33)), 2, "", "33 bytes"},
		{"no keys", []string{"validator", "--network", "net", "--data-dir", "data", "--fee-recipient", "0x0505050505050505050505050505050505050505"}, 2, "", "nothing to sign with"},
		{"keys without passwords", []string{"validator", "--network", "net", "--data-dir", "data", "--fee-recipient", "0x0505050505050505050505050505050505050505", "--keys-dir", "keys"}, 2, "", "--secrets-dir need each other"},
		{"BLS keys without passwords", append(requiredValidator[:len(requiredValidator):len(requiredValidator)], "--bls-keys-dir", "bls"), 2, "", "--bls-secrets-dir need each other"},
		{"history help", []string{"validator", "export-history", "--help"}, 0, "", "-file"},
		{"no history file", []string{"validator", "import-history", "--data-dir", "data"}, 2, "", "--file is required"},
		{"no history", []string{"validator", "export-history", "--data-dir", t.TempDir(), "--file", filepath.Join(t.TempDir(), "out")}, 1, "", "gean validator export-history: "},
		{"accept without an epoch", []string{"validator", "accept-copy", "--network", "net", "--data-dir", "data", "--first-unused-leaf", "7"}, 2, "", "--last-epoch is required"},
		{"accept with a negative leaf", []string{"validator", "accept-copy", "--network", "net", "--data-dir", "data", "--first-unused-leaf", "-7", "--last-epoch", "5"}, 2, "", "--first-unused-leaf"},
		{"no network", required, 1, "", "gean beacon: network files: network net: "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := runCommand(t.Context(), tt.args, &stdout, &stderr); code != tt.wantCode {
				t.Fatalf("exit code = %d, want %d (stderr: %s)", code, tt.wantCode, stderr.String())
			}
			if !strings.Contains(stdout.String(), tt.wantStdout) {
				t.Fatalf("stdout = %q, want it to contain %q", stdout.String(), tt.wantStdout)
			}
			if !strings.Contains(stderr.String(), tt.wantStderr) {
				t.Fatalf("stderr = %q, want it to contain %q", stderr.String(), tt.wantStderr)
			}
		})
	}
}

func TestParseBeacon(t *testing.T) {
	args := append(required[1:len(required):len(required)], "--bootnodes", "a,b", "--bootnodes", "c", "--metrics-port", "0")
	got, err := parseBeacon(args, t.Output())
	want := &node.Config{
		Network: "net", DataDir: "data", ExecutionURL: "http://el:8551", JWTSecretFile: "jwt",
		Port: 9000, DiscoveryPort: 9001, Bootnodes: []string{"a", "b", "c"}, APIAddress: "127.0.0.1:5052",
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, %v, want %+v", got, err, want)
	}
}

func TestParseLean(t *testing.T) {
	got, err := parseLean([]string{
		"--network", "net", "--data-dir", "data", "--node", "gean_0", "--checkpoint-sync-url", "http://a,http://b", "--aggregator",
		"--aggregate-subnets", "2,0", "--http-port", "0", "--metrics-address", "0.0.0.0",
	}, t.Output())
	want := &leannode.Config{
		NetworkDir: "net", DataDir: "data", Name: "gean_0", CheckpointURLs: []string{"http://a", "http://b"}, Port: 9000,
		MetricsAddress: "0.0.0.0:5054", Aggregator: true, AggregateSubnets: []uint64{2, 0}, MaxProofs: 3,
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, %v, want %+v", got, err, want)
	}
}

func TestParseValidator(t *testing.T) {
	args := append(requiredValidator[1:len(requiredValidator):len(requiredValidator)], "--graffiti", "gean", "--vrf-slots", "8:15", "--builder-min-bid", "9",
		"--xmss-cache-url", "set.xmss", "--vrf-state-url", "http://keys/set.vrf", "--new-keys", "--first-unused-leaf", "9", "--bls-keys-dir", "bls-keys", "--bls-secrets-dir", "bls-secrets", "--enable-doppelganger-protection")
	got, err := parseValidator("gean validator", args, t.Output())
	want := &validator.Config{
		Network: "net", DataDir: "data", KeysDir: "keys", SecretsDir: "secrets", BLSKeysDir: "bls-keys", BLSSecretsDir: "bls-secrets", BeaconNodes: []string{"http://127.0.0.1:5052"}, MetricsAddress: "127.0.0.1:5064",
		XMSSCache: "set.xmss", VRFCache: "http://keys/set.vrf", NewKeys: true, FirstUnusedLeaf: 9, Doppelganger: true,
		Leaves: keys.Range{Last: 1048575}, Slots: keys.Range{First: 8, Last: 15}, GasLimit: 60_000_000, Graffiti: [32]byte{'g', 'e', 'a', 'n'},
		Bids: validator.BidTerms{Min: 9, Boost: 100},
	}
	copy(want.FeeRecipient[:], bytes.Repeat([]byte{5}, 20))
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, %v, want %+v", got, err, want)
	}
}

func TestAcceptCopy(t *testing.T) {
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in"), filepath.Join(dir, "out")
	history := fmt.Sprintf(`{"metadata":{"interchange_format_version":"5","genesis_validators_root":"0x%064x"},`+
		`"data":[{"pubkey":"0x%096x","signed_blocks":[],"signed_attestations":[]}]}`, 1, 2)
	for name, content := range map[string][]byte{in: []byte(history), filepath.Join(dir, "config.yaml"): testchain.ConfigYAML(t)} {
		if err := os.WriteFile(name, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(want string, args ...string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := runCommand(t.Context(), append([]string{"validator"}, args...), &stdout, &stderr); code != 0 {
			t.Fatalf("%v: exit code %d (%s)", args, code, stderr.String())
		}
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("%v: %q, want it to contain %q", args, stdout.String(), want)
		}
	}
	run("of 1 keys", "import-history", "--data-dir", dir, "--file", in)
	run("of 1 keys", "accept-copy", "--data-dir", dir, "--network", dir, "--first-unused-leaf", "7", "--last-epoch", "5")
	run("NOT exported: the leaf and epoch", "export-history", "--bls", "--data-dir", dir, "--file", out)
	moved, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(moved), `"target_epoch":"5"`) {
		t.Errorf("the key was not held to epoch 5: %s", moved)
	}
}
