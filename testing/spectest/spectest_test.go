package spectest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// writeTree creates the case directories under a temporary root.
func writeTree(t *testing.T, paths ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, p := range paths {
		if err := os.MkdirAll(filepath.Join(root, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

var tree = []string{
	"minimal/izar/operations/randao/pyspec_tests/valid",
	"minimal/izar/operations/randao/pyspec_tests/invalid",
	"minimal/izar/ssz_static/Checkpoint/ssz_random/case_0",
	"minimal/izar/sanity/blocks/pyspec_tests/one",
	"mainnet/izar/operations/randao/pyspec_tests/valid",
}

// Cases are the directories six levels down; a file at that depth and a directory above it are
// not cases.
func TestDiscover(t *testing.T) {
	root := writeTree(t, append(slices.Clone(tree), "minimal/izar/sanity/slots")...)
	stray := filepath.Join(root, "minimal/izar/operations/randao/pyspec_tests/README.md")
	if err := os.WriteFile(stray, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	cases, err := discover(root)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range cases {
		got = append(got, c.Path())
	}
	slices.Sort(got)
	want := slices.Sorted(slices.Values(tree))
	if !slices.Equal(got, want) {
		t.Fatalf("cases = %v, want %v", got, want)
	}
}

func TestCheck(t *testing.T) {
	cases, err := discover(writeTree(t, append(slices.Clone(tree),
		"minimal/heze/sanity/blocks/pyspec_tests/one",
		"mainnet/heze/sanity/blocks/pyspec_tests/one",
	)...))
	if err != nil {
		t.Fatal(err)
	}
	r := registry{
		forks: map[string]handlers{
			"gloas": {"ssz_static": func(*testing.T, Case) {}},
			"izar": {
				"operations/randao":  func(*testing.T, Case) {},
				"operations/deposit": func(*testing.T, Case) {},
				"ssz_static":         func(*testing.T, Case) {},
			},
		},
		excluded: map[string]string{"sanity": "later", "light_client": "not in Izar"},
	}
	tests := []struct {
		name  string
		cases []Case
		want  []string
	}{
		{"tree", cases, []string{
			`exclusion light_client matches no case`,
			`fork directory "heze" is not one gean runs`,
			`fork gloas matches no case: delete spectests/ if it is from before gean ran it`,
			`handler operations/deposit of izar matches no case`,
		}},
		{"empty", nil, []string{"no case found"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := r.check(tt.cases); !slices.Equal(got, tt.want) {
				t.Fatalf("check = %q, want %q", got, tt.want)
			}
		})
	}
}

// Every case runs as a subtest: a handled one passes, the others skip with their reason, and
// the summary counts each handler's outcomes.
func TestRun(t *testing.T) {
	root := writeTree(t, tree...)
	r := registry{
		forks: map[string]handlers{"izar": {
			"operations/randao": func(*testing.T, Case) {},
			"ssz_static":        func(t *testing.T, _ Case) { t.Skip("type not modelled") },
			"sanity":            func(t *testing.T, _ Case) { t.Error("sanity ran though excluded") },
		}},
		excluded: map[string]string{"sanity/blocks": "not yet", "izar operations/randao/invalid": "not this one"},
	}
	var out strings.Builder
	t.Run("registry", func(t *testing.T) { r.run(t, root, &out) })
	for _, want := range []string{
		"spec tests: 2 passed, 0 failed, 3 skipped\n",
		"  minimal/izar/operations/randao: 1 passed, 0 failed, 1 skipped (excluded: 1)\n",
		"  minimal/izar/sanity/blocks: 0 passed, 0 failed, 1 skipped (excluded: 1)\n",
		"  minimal/izar/ssz_static/Checkpoint: 0 passed, 0 failed, 1 skipped " +
			"(skipped by handler: 1)\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("summary is missing %q:\n%s", want, out.String())
		}
	}
}

func TestSummary(t *testing.T) {
	s := &summary{counts: map[string]*counts{}}
	key := "minimal/izar/operations/randao"
	s.add(key, func(n *counts) { n.passed++ })
	s.add(key, func(n *counts) { n.failed += 2 })
	s.add(key, func(n *counts) { n.skips[skipNotImplemented]++ })
	want := "spec tests: 1 passed, 2 failed, 1 skipped\n" +
		"  minimal/izar/operations/randao: 1 passed, 2 failed, 1 skipped (not implemented: 1)\n"
	if got := s.String(); got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}
}

func TestPin(t *testing.T) {
	dir := t.TempDir()
	pins := filepath.Join(dir, "pins.env")
	pinsFile := []byte("# comment\nCONSENSUS_SPECS_COMMIT=abc123\nCONSENSUS_SPECS_VERSION=def456\n")
	if err := os.WriteFile(pins, pinsFile, 0o644); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"CONSENSUS_SPECS_COMMIT": "abc123", "CONSENSUS_SPECS_VERSION": "def456"} {
		if got, err := pin(pins, name); err != nil || got != want {
			t.Errorf("pin %s = %q, %v; want %s", name, got, err, want)
		}
	}
	if _, err := pin(pins, "MISSING"); err == nil {
		t.Error("pin read a name pins.env does not set")
	}
	if _, err := pin(filepath.Join(dir, "missing"), "CONSENSUS_SPECS_COMMIT"); err == nil {
		t.Error("pin read a missing file")
	}
}

func TestFixturesProblem(t *testing.T) {
	current := t.TempDir()
	if err := os.WriteFile(filepath.Join(current, ".commit-abc123"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	stale := t.TempDir()
	missing := filepath.Join(current, "missing")
	tests := []struct {
		name, root, stamp string
		want              string // a part of the problem, or "" for none
	}{
		{"missing", missing, "abc123", "make spec-tests"},
		{"missing, unstamped", missing, "", "make spec-tests"},
		{"current", current, "abc123", ""},
		{"stale", stale, "abc123", "abc123"},
		{"unstamped", stale, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := fixturesProblem(tt.root, tt.stamp)
			if tt.want == "" {
				if got != "" {
					t.Fatalf("fixturesProblem = %q, want none", got)
				}
				return
			}
			if !strings.Contains(got, tt.want) {
				t.Fatalf("fixturesProblem = %q, want one containing %q", got, tt.want)
			}
		})
	}
}
