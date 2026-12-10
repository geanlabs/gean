---
name: devnet-spec-diff
description: Find the consensus-specs commit a PQ devnet runs, compare it with the commit pins.env pins, and report what changed fork by fork and which gean code each change touches. Use when asked what changed for a devnet ("what changed for pq-devnet-3?"), whether a devnet's spec moved, or before re-pinning.
---

# Devnet spec diff

Answer three questions about a PQ devnet: which consensus-specs commit it runs, whether that is
the commit gean pins, and what changed between the two. The answer is a report; the skill
changes no code. Moving the pin is its own change, made after the report.

## 1. Find the devnet's pin

Each devnet's page lists its pins in a table, in a row headed `Consensus spec`
(`ethereum/consensus-specs@<commit>`) and one headed `leanVM`:

- A launched devnet: `md/pq-devnet-<N>.md` in `ethpandaops/pq-devnets`
  (`gh api repos/ethpandaops/pq-devnets/contents/md/pq-devnet-<N>.md -H 'Accept: application/vnd.github.raw'`).
  `md/` lists every launched devnet; the highest number is the current one.
- A devnet not launched yet: its draft at
  `https://notes.ethereum.org/@ethpandaops/pq-devnet-<N>/download` (raw Markdown). A pin marked
  tentative there can still move: say so in the report.

Take the full commit from the row's link. Note when the page last changed
(`gh api 'repos/ethpandaops/pq-devnets/commits?path=md/pq-devnet-<N>.md&per_page=1'`), and if
the user asked whether the pin moved, compare it with the pin of the last report or of
`pins.env`.

## 2. Compare with gean's pin

`CONSENSUS_SPECS_COMMIT` in `pins.env` is gean's pin, and `CONSENSUS_SPECS_RUN` the
consensus-specs run whose reference tests `make spec-pq` downloads. If the devnet's commit equals
the pin, report that and stop.

Find the consensus-specs run that generated tests at a commit; empty output means there is none,
and the report says gean has no reference tests for that commit yet:

```bash
gh run list --repo ethereum/consensus-specs --workflow tests.yml --commit <commit> --status success \
  --json databaseId --jq '.[0].databaseId'
```

If the commits differ, in a consensus-specs clone make sure both commits are present:
`git cat-file -e <commit>^{commit}`, and `git fetch origin <commit>` only for one that is
missing. Then run:

```bash
python3 -I .agents/skills/devnet-spec-diff/spec_diff.py <clone> <pinned commit> <devnet commit>
```

It prints the fork lineage at both commits (what PQ builds on, from
`pysetup/md_doc_paths.py`), then every changed spec, preset and config file with the items in it
that are new, modified or removed: functions, containers, constants and other definitions. Files
of the forks PQ builds on come first, other forks after.

For context on why things changed, list the commits:
`git log --oneline <pinned>..<devnet> -- specs presets configs pysetup`. Their subjects name the
pull requests.

## 3. Read the changes that matter

The script names items; it doesn't explain them. For each item in PQ's lineage, read the diff
(`git diff <pinned> <devnet> -- <file>`) and state the change in one line: a new field, a
changed constant value, a new `assert`, a reordered hash input. Group them as gean is built:

- **Lineage.** A fork added to or removed from PQ's chain changes the forks the spec-test runner
  supports and which fork packages gean needs.
- **Containers and constants** (`beacon-chain.md`, presets, configs): SSZ layout and values.
- **State transition** (`beacon-chain.md` functions).
- **Fork choice** (`fork-choice.md`).
- **Networking** (`p2p-interface.md`): topics and gossip validation.
- **Validator** (`validator.md`, `builder.md`): duties, signing, aggregation.
- **Crypto**: XMSS, STARK and VRF functions, and the leanVM version the devnet pins.

Changes to forks before Gloas matter only where PQ still uses them: a constant PQ reads, or a
function no later fork restates.

Then find the gean code each change touches. gean names functions after the spec, so
`git grep -n '<SpecName>\|<GoName>' -- internal testing` finds them; a change with no code yet
is "not implemented yet", not a gap. Check `docs/spec_deviations.md` for entries the change
makes obsolete.

## 4. Report

```
## pq-devnet-<N> spec diff

Devnet pin: consensus-specs <short> (<launched | draft, tentative>; page updated <date>)
gean pin:   consensus-specs <short> (pins.env)
leanVM:     devnet <version>
Lineage:    <old chain> -> <new chain>

### What changed
<grouped as in step 3: one line per change, with the spec file and item>

### gean impact
- <file:line or package>: <what has to change>
- Not implemented yet: <items>
- spec_deviations.md: <entries to revisit, or none>

### To re-pin
- pins.env: CONSENSUS_SPECS_COMMIT=<full commit>; CONSENSUS_SPECS_RUN=<run id, or none yet>
- testing/spectest: the forks in `supported`
- then `make spec-pq` and `make spectest`
```

Keep the "What changed" list to changes in PQ's lineage; list other forks (decoupled consensus,
`eip8453`, among them) in one line each at the end, since gean doesn't run them yet.
