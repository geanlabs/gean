// Package speclinks checks the links into the consensus specs that comments and documents have.
package speclinks

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	link    = regexp.MustCompile("https://github.com/ethereum/consensus-specs/blob/([0-9A-Za-z._-]+)/([^ )>\"`#]+)(?:#([^ )>\"`]+))?")
	heading = regexp.MustCompile(`(?m)^#+ +(.*)$`)
	dropped = regexp.MustCompile(`[^\p{L}\p{N}_\- ]`)
)

// anchors returns what GitHub names the headings of a document.
func anchors(document string) map[string]bool {
	names := map[string]bool{}
	for _, match := range heading.FindAllStringSubmatch(document, -1) {
		name := strings.ReplaceAll(dropped.ReplaceAllString(strings.ToLower(strings.TrimSpace(match[1])), ""), " ", "-")
		numbered := name
		for n := 1; names[numbered]; n++ {
			numbered = fmt.Sprintf("%s-%d", name, n)
		}
		names[numbered] = true
	}
	return names
}

func TestAnchors(t *testing.T) {
	got := anchors("# Modified `a_b`\n\ntext\n\n## A (new) one\n## A new one\n")
	for _, want := range []string{"modified-a_b", "a-new-one", "a-new-one-1"} {
		if !got[want] {
			t.Errorf("no anchor %s in %v", want, got)
		}
	}
}

// TestLinks needs the specs of the pinned commits, which make spec-links downloads. Izar has its own.
func TestLinks(t *testing.T) {
	specs := os.Getenv("GEAN_SPECS_DIR")
	if specs == "" {
		t.Skip("run by make spec-links")
	}
	documents := map[string]map[string]bool{}
	checked := 0
	err := filepath.WalkDir(filepath.Join("..", ".."), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", "bin", "specs", "spectests", "spectests.download":
				return filepath.SkipDir
			}
			return nil
		}
		if extension := filepath.Ext(path); extension != ".go" && extension != ".md" {
			return nil
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for number, line := range strings.Split(string(text), "\n") {
			for _, match := range link.FindAllStringSubmatch(line, -1) {
				checked++
				at, document, anchor := match[1], match[2], match[3]
				commit := os.Getenv("CONSENSUS_SPECS_COMMIT")
				if strings.HasPrefix(document, "specs/izar/") {
					commit = os.Getenv("IZAR_SPECS_COMMIT")
				}
				if at != commit {
					t.Errorf("%s:%d links to %s, not to the pinned commit", path, number+1, at)
					continue
				}
				if _, ok := documents[document]; !ok {
					content, err := os.ReadFile(filepath.Join(specs, "consensus-specs-"+commit, document))
					if err != nil {
						t.Errorf("%s:%d: %v", path, number+1, err)
						continue
					}
					documents[document] = anchors(string(content))
				}
				if anchor != "" && !documents[document][anchor] {
					t.Errorf("%s:%d: %s has no heading %s", path, number+1, document, anchor)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked == 0 {
		t.Error("found no links")
	}
	t.Logf("%d links to %d documents", checked, len(documents))
}
