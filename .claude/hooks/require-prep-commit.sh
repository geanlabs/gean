#!/bin/sh
# PreToolUse hook: blocks a `git commit` while gean has changes that haven't been through the
# prep-commit skill. The skill records the change it prepared in .git/prep-commit-done.
input=$(cat)
case $input in *commit*) ;; *) exit 0 ;; esac
command=$(printf '%s' "$input" | jq -r '.tool_input.command')
# word matches an argument, parts of which may be in quotes. It has two groups.
word="(([^[:space:];&|\"']|\"[^\"]*\"|'[^']*')+)"
printf '%s' "$command" |
	grep -Eq "(^|[;&|(]|[[:space:]])git([[:space:]]+-[cC][[:space:]]+$word)*[[:space:]]+commit([[:space:]]|\$)" || exit 0

# The commit may be in another worktree than this hook: one that the command names or goes to, or
# else the one that it runs in.
cwd=$(printf '%s' "$input" | jq -r '.cwd // empty')
cd "${cwd:-$(dirname "$0")}" || exit 0
target=$(printf '%s' "$command" | sed -nE "s/.*git[[:space:]]+(-c[[:space:]]+$word[[:space:]]+)*-C[[:space:]]+$word.*[[:space:]]commit.*/\\4/p" | tail -n 1)
[ -n "$target" ] || target=$(printf '%s' "$command" | sed -nE "s/^[[:space:]]*cd[[:space:]]+$word.*/\\1/p" | head -n 1)
target=$(printf '%s' "$target" | tr -d "\"'")
[ -z "$target" ] || cd "$target" 2>/dev/null
cd "$(git rev-parse --show-toplevel 2>/dev/null)" 2>/dev/null || exit 0
[ -x .agents/skills/prep-commit/change-id.sh ] || exit 0 # It is another repository.

# The skill prepares the files as they are, so staging what is staged again must change nothing.
index=$(git rev-parse --git-path index)
again=$(git rev-parse --git-dir)/prep-commit-staged
# Git reads a file again if it is no older than the index, so the copy needs the time of the index.
if [ -f "$index" ] && cp -p "$index" "$again"; then
	git diff --cached --name-only --no-renames -z -- . ':!*.md' |
		GIT_INDEX_FILE=$again git update-index --add --remove -z --stdin
	if [ "$(git write-tree)" != "$(GIT_INDEX_FILE=$again git write-tree)" ]; then
		echo "Some staged files differ from the working copy, which is what the prep-commit skill checks. Stage them again, then commit." >&2
		exit 2
	fi
fi

id=$(.agents/skills/prep-commit/change-id.sh) || exit 0
[ "$id" = "$(git rev-parse 'HEAD^{tree}')" ] && exit 0
[ "$(cat "$(git rev-parse --git-dir)/prep-commit-done" 2>/dev/null)" = "$id" ] && exit 0

echo "The current change hasn't been through the prep-commit skill (.agents/skills/prep-commit/SKILL.md) since its last edit. Run it, then commit." >&2
exit 2
