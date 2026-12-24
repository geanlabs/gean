#!/usr/bin/env python3
"""List what changed in consensus-specs between two commits, item by item.

Usage: spec_diff.py <consensus-specs clone> <old commit> <new commit>

Prints the fork lineage at each commit, then, for every spec file that changed, the spec items
(functions, containers, constants and other definitions in code blocks, and table rows of
constants) that are new, modified or removed. Preset and config YAML files are compared key by
key. Files of the forks Izar builds on come first; other forks, such as decoupled consensus
(eip8453), follow.
"""

import re
import subprocess
import sys

FORK_LINEAGE_FILE = "pysetup/md_doc_paths.py"
CODE_BLOCK = re.compile(r"```python\n(.*?)```", re.S)
TOP_LEVEL = re.compile(r"^(?:def|class)\s+(\w+)|^(\w+)\s*(?::[^=]*)?=", re.M)
TABLE_ROW = re.compile(r"^\|\s*`?([A-Z][A-Z0-9_]+)`?\s*\|(.*)\|\s*$", re.M)
YAML_KEY = re.compile(r"^([A-Z][A-Z0-9_]+):\s*(.*?)\s*(?:#.*)?$", re.M)


def git(repo, *args):
    return subprocess.run(
        ["git", "-C", repo, *args], check=True, capture_output=True, text=True
    ).stdout


def show(repo, commit, path):
    try:
        return git(repo, "show", f"{commit}:{path}")
    except subprocess.CalledProcessError:
        return None


def lineage(repo, commit):
    text = show(repo, commit, FORK_LINEAGE_FILE) or ""
    block = text.split("PREVIOUS_FORK_OF", 1)[-1]
    return dict(re.findall(r"^\s*(\w+):\s*(\w+|None),", block, re.M))


def chain(parents, fork):
    out = []
    while fork and fork != "None" and fork not in out:
        out.append(fork.lower())
        fork = parents.get(fork)
    return out


def fork_of(path):
    """The fork a spec, preset or config file belongs to; None for files every fork shares."""
    parts = path.split("/")
    if parts[0] == "specs":
        return parts[2] if parts[1] == "_features" else parts[1]
    if parts[0] == "presets":
        return parts[-1].removesuffix(".yaml")
    return None


def items(markdown):
    """Spec items in a Markdown file: code-block definitions, and constant table rows."""
    found = {}
    for block in CODE_BLOCK.findall(markdown):
        starts = [(m.start(), m.group(1) or m.group(2)) for m in TOP_LEVEL.finditer(block)]
        for i, (start, name) in enumerate(starts):
            end = starts[i + 1][0] if i + 1 < len(starts) else len(block)
            found[name] = block[start:end].strip()
    for name, rest in TABLE_ROW.findall(markdown):
        found.setdefault(name, rest.strip())
    return found


def yaml_items(text):
    return dict(YAML_KEY.findall(text))


def compare(old, new):
    added = sorted(set(new) - set(old))
    removed = sorted(set(old) - set(new))
    modified = sorted(k for k in set(old) & set(new) if old[k] != new[k])
    return added, modified, removed


def changed_files(repo, old, new):
    out = git(repo, "diff", "--name-status", old, new, "--", "specs", "presets", "configs")
    return [line.split("\t") for line in out.splitlines()]


def report(repo, old, new, entries):
    for status, path, old_path in entries:
        before = show(repo, old, old_path) or ""
        after = show(repo, new, path) or ""
        parse = items if path.endswith(".md") else yaml_items
        added, modified, removed = compare(parse(before), parse(after))
        if not (added or modified or removed):
            if status != "M":
                print(f"### {path} ({status})\n")
            continue
        print(f"### {path} ({status})")
        for label, names in (("new", added), ("modified", modified), ("removed", removed)):
            if names:
                print(f"- {label}: {', '.join(names)}")
        print()


def main():
    if len(sys.argv) != 4:
        sys.exit(__doc__)
    repo, old, new = sys.argv[1:]

    old_parents, new_parents = lineage(repo, old), lineage(repo, new)
    old_chain, new_chain = chain(old_parents, "IZAR"), chain(new_parents, "IZAR")
    print(f"## Fork lineage\n\n- {old[:8]}: {' <- '.join(old_chain)}")
    print(f"- {new[:8]}: {' <- '.join(new_chain)}")
    for fork in sorted(set(old_parents) | set(new_parents)):
        if old_parents.get(fork) != new_parents.get(fork):
            print(f"- {fork}: parent {old_parents.get(fork)} -> {new_parents.get(fork)}")

    entries = []
    for entry in changed_files(repo, old, new):
        status, path = entry[0], entry[-1]
        if path.endswith((".md", ".yaml")):
            entries.append((status, path, entry[1] if status.startswith("R") else path))
    lineage_forks = set(old_chain) | set(new_chain)
    ours = [e for e in entries if fork_of(e[1]) in lineage_forks or fork_of(e[1]) is None]
    others = [e for e in entries if e not in ours]

    print("\n## Izar and the forks it builds on\n")
    report(repo, old, new, ours)
    print("## Other forks\n")
    report(repo, old, new, others)


if __name__ == "__main__":
    main()
