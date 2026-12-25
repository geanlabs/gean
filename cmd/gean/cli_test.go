package main

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/node"
)

var required = []string{"beacon", "--network", "net", "--data-dir", "data", "--execution-endpoint", "http://el:8551", "--execution-jwt-secret", "jwt"}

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
		{"no network", required, 1, "", "gean beacon: network files: "},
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
		NetworkDir: "net", DataDir: "data", ExecutionURL: "http://el:8551", JWTSecretFile: "jwt",
		Port: 9000, DiscoveryPort: 9001, Bootnodes: []string{"a", "b", "c"}, APIAddress: "127.0.0.1:5052",
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, %v, want %+v", got, err, want)
	}
}
