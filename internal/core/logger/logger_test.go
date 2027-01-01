package logger

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"
)

func TestTimestampUsesUTC(t *testing.T) {
	before := time.Now().UTC().Add(-time.Second)
	got := timestamp()
	parsed, err := time.Parse("2006-01-02T15:04:05.000Z", got)
	if err != nil {
		t.Fatalf("parse timestamp %q: %v", got, err)
	}
	after := time.Now().UTC().Add(time.Second)

	if parsed.Before(before) || parsed.After(after) {
		t.Fatalf("timestamp %q parsed as %s, outside UTC window %s..%s",
			got, parsed, before, after)
	}
}

func TestLogLevelsWriteFormattedLines(t *testing.T) {
	var buf bytes.Buffer
	restoreLogger(t, &buf)

	Info(Gossip, "peers=%d", 12)
	Warn(Network, "peer=%s", "abc")
	Error(Network, "failed=%v", true)

	got := buf.String()
	for _, want := range []string{
		" INFO [gossip] peers=12\n",
		" WARN [network] peer=abc\n",
		" ERROR [network] failed=true\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("log output %q does not contain %q", got, want)
		}
	}
	if lines := strings.Count(got, "\n"); lines != 3 {
		t.Fatalf("lines=%d, want 3 in %q", lines, got)
	}
}

func TestNilOutputSuppressesLogs(t *testing.T) {
	restoreLogger(t, nil)

	Info(Network, "hidden")
	Warn(Network, "hidden")
	Error(Network, "hidden")
	Debug(Network, "hidden")
}

func TestLevelsShown(t *testing.T) {
	tests := []struct {
		name    string
		level   Level
		want    []string
		notWant []string
	}{
		{"info", LevelInfo, []string{" INFO ", " WARN ", " ERROR "}, []string{" DEBUG "}},
		{"debug", LevelDebug, []string{" INFO ", " WARN ", " ERROR ", " DEBUG "}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			restoreLogger(t, &buf)
			SetLevel(tt.level)
			t.Cleanup(func() { SetLevel(LevelInfo) })

			Info(Network, "line")
			Warn(Network, "line")
			Error(Network, "line")
			Debug(Network, "line")

			got := buf.String()
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Fatalf("log output %q does not contain %q", got, want)
				}
			}
			for _, notWant := range tt.notWant {
				if strings.Contains(got, notWant) {
					t.Fatalf("log output %q contains %q", got, notWant)
				}
			}
		})
	}
}

func restoreLogger(t *testing.T, w io.Writer) {
	t.Helper()
	mu.Lock()
	oldOutput := output
	mu.Unlock()

	SetOutput(w)
	t.Cleanup(func() {
		SetOutput(oldOutput)
	})
}
