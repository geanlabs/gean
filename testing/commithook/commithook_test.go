// Package commithook tests the hook that has a change go through the prep-commit skill before it is committed.
package commithook

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const changeID = ".agents/skills/prep-commit/change-id.sh"

func TestHook(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("the hook needs jq")
	}
	hook, err := filepath.Abs("../../.claude/hooks/require-prep-commit.sh")
	check(t, err)
	const clean, unprepared, differs = "", "hasn't been through", "differ from the working copy"
	for _, tt := range []struct {
		name string
		// setup runs in the second worktree. The command runs in the first, and has WORKTREE for the path of the second.
		setup, command, want string
	}{
		{"clean", "", "git -C 'WORKTREE' commit -m x", clean},
		{"another command", "echo two > f", "git -C 'WORKTREE' log", clean},
		{"a change in another worktree", "echo two > f", "git commit -m x", clean},
		{"named", "echo two > f", "git -C 'WORKTREE' commit -m x", unprepared},
		{"named after an option", "echo two > f", `git -c user.name="A B" -C "WORKTREE" commit -m x`, unprepared},
		{"gone to", "echo two > f", `cd "WORKTREE" && git add -A && git commit -m x`, unprepared},
		{"another repository", "echo two > f", `cd "WORKTREE/../other" && git commit -m x`, clean},
		{"prepared", "echo two > f; " + changeID + ` > "$(git rev-parse --git-dir)/prep-commit-done"`, "git -C 'WORKTREE' commit -m x", clean},
		{"staged and changed back", "echo two > f; git add f; echo one > f", "git -C 'WORKTREE' commit -m x", differs},
		// The times are the same if it is quick. The time of a file's status cannot be set, so git is not to look at it.
		{"staged and changed back at once", `git config core.trustctime false; echo two > f; touch -t 202001010000 f; git add f
			touch -t 202001010000 "$(git rev-parse --git-path index)"; echo one > f; touch -t 202001010000 f`, "git -C 'WORKTREE' commit -m x", differs},
		{"staged as deleted and made again", "git rm -q --cached f", "git -C 'WORKTREE' commit -m x", differs},
		{"staged as deleted", "git rm -q f", "git -C 'WORKTREE' commit -m x", unprepared},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			first, second := filepath.Join(dir, "first"), filepath.Join(dir, "the second")
			script, err := os.ReadFile("../../" + changeID)
			check(t, err)
			check(t, os.MkdirAll(filepath.Join(first, filepath.Dir(changeID)), 0o750))
			check(t, os.WriteFile(filepath.Join(first, changeID), script, 0o700)) //nolint:gosec // It is run.
			run(t, first, `git init -q . && git init -q ../other && echo one > f && git add -A &&
				git -c user.name=t -c user.email=t -c commit.gpgsign=false commit -qm one && git worktree add -q -b second "../the second"`)
			run(t, second, tt.setup)

			input, err := json.Marshal(map[string]any{
				"cwd": first, "tool_input": map[string]string{"command": strings.ReplaceAll(tt.command, "WORKTREE", second)},
			})
			check(t, err)
			var stderr bytes.Buffer
			command := exec.CommandContext(t.Context(), hook)
			command.Stdin, command.Stderr = bytes.NewReader(input), &stderr
			err = command.Run()
			if exit := (*exec.ExitError)(nil); tt.want != clean && (!errors.As(err, &exit) || exit.ExitCode() != 2) || tt.want == clean && err != nil ||
				!strings.Contains(stderr.String(), tt.want) {
				t.Errorf("%v, %q, want %q", err, stderr.String(), tt.want)
			}
		})
	}
}

func run(t *testing.T, dir, script string) {
	t.Helper()
	command := exec.CommandContext(t.Context(), "sh", "-ec", script)
	command.Dir = dir
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", script, err, out)
	}
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
