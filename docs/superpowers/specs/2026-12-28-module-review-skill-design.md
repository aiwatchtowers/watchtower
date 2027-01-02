# Module review skill — design

Board: #3832. Size: small (one project skill, one agent definition, one helper script, its test).

## Intent

The owner starts a new session on Fable, types `/module-review pilot`, and agents review the code module by module. The result is a private report file outside the repository: what is broken or dangerous, where, and how sure we are. The owner uses it to decide what to fix and how strict the change rules for each module should be.

Existing skills do not do this. `security-audit` covers vulnerabilities only. `release-audit` covers a range of merged PRs. `debate-review` covers one diff.

## Goals

- Walk the whole code base by the module map, in waves, with depth set by the module's level (C1–C4).
- Find: vulnerabilities, code that differs from contracts and the user guide, bugs, UI/UX problems, design and architecture problems, and gaps in test coverage.
- Every finding has a place in the code and a failure scenario, and has survived a second agent that tried to refute it.
- An interrupted run continues from where it stopped.

## Non-goals

- Fixing anything, or creating board targets from findings without the owner's choice.
- Style, naming and lint findings; linters own those.
- Comparing code with old specs and plans in `docs/superpowers/`; they are history.
- Proofs of concept, running the app, or reading the live database.
- Running in CI or on a schedule.

**It has failed if** the owner has to sort junk by hand, or if the report hides what was not reviewed.

## Approaches

1. **One controller session, one agent per unit, files on disk as the record (chosen).** Easy to resume, and the owner can look at the state at any time. The controller must launch agents in batches.
2. **A Workflow script.** Less controller work, but resume works only inside the same session, and a wave takes longer than one usage limit.
3. **Extend `release-audit`.** Reuses its synthesis, but its unit is a PR range. Module depth, waves and resume would make it two skills in one file.

The owner chose waves over one full pass. The choice of approach 1 is a proposal to approve with this document.

## How the owner uses it

| Command | What it does |
|---|---|
| `/module-review pilot` | 5 Go modules and 1 screen group (below) |
| `/module-review c1` | all C1 modules |
| `/module-review c2`, `/module-review c3` | the next waves |
| `/module-review <module> …` | only the named modules |
| `/module-review resume` | continues the latest unfinished run |

The skill states its model at the start. If the session is not on Fable, it stops and asks the owner to switch. At the end of a wave it gives the report path, the counts, the number of agents and their estimated cost, and asks about the next wave with `ask_owner`. It never starts the next wave itself.

**Pilot set:** `dbkey`, `secretstore`, `purge`, `ownerconfirm`, `workbenchgit` (about 11,000 lines, all C1, and between them secrets, deletion, owner approval and git writes), plus the Desktop `Connections` screens.

## The map

The work list is `docs/modules.md`, the module map, read from the worktree of the run. The first version was a private copy outside the repository (ask #3283); the owner then decided to publish it (ask #3545). It gives the level, data, effects, worst mistake and contracts of each module.

- The map is missing: the skill stops and names the path. It does not invent levels.
- A module exists in the code but not in the map: it is reviewed as C2, in the wave `c2` or when the owner names it, and every report lists it as "not in the map".
- A module is in the map but not in the code: listed in the report, not reviewed.

## A run

A run is pinned to one commit of `origin/main` and reads a detached worktree of that commit. Everything it writes goes to `~/.local/state/watchtower/module-review/runs/<UTC time>-<short sha>/` (owner-only folder):

```
run.json              commit, wave, worktree path, start time
units.json            the work list
coverage.json         Go coverage per package
shots/                screenshots
raw/<unit>.<role>.json      findings of one reviewer
verdicts/<unit>.json        the refuter's answers
report.md
```

**Unit.** One module, or a slice of at most 6,000 lines of non-test code when a module is larger. Small modules of the same level and business part share a unit up to that size.

### Steps of a wave

1. **Prepare.** Resolve the commit, create the worktree, write `run.json` and `units.json`.
2. **Measure.** Run Go tests with coverage for the packages of the wave. Make screenshots if the wave has screens.
3. **Review.** Reviewer agents work on units, at most 6 at a time.
4. **Seams.** One agent per group of related modules checks what a single unit cannot show.
5. **Refute.** A new agent gets the findings of a unit and tries to prove each one wrong.
6. **Report.** Merge duplicates, rank, write `report.md`, remove the worktree.

### Depth

| Level | Reviewers per unit | Model |
|---|---|---|
| C1 | two: **danger** (security, data loss, failures, races) and **truth** (bugs, contracts and guide, tests) | Fable |
| C2, C3 | one with both lists; for C3 without the failure walk | Opus |
| C4 | none; only coverage and "does anything use it" | — |

Refuters run on Fable for every level. Seam and architecture agents run on Fable.

## What is checked

- **Vulnerabilities.** Only for modules whose map row has secrets, raw data or outside effects. The agent uses the matching files of `security-audit/engine/` and `docs/security/surfaces.md`; the skill has no rules of its own. Findings already in a private security report are marked "known"; one that was marked fixed there is a regression.
- **Code against documents.** `docs/inventory/` contracts first, then `docs/features/`, then `docs/guide/`. The finding says which side looks wrong. A broken contract is never below High.
- **Bugs.** Each needs "do X, get Y". Without a scenario it is not a finding.
- **Failures.** Crash half-way, restart, no network, full disk, account revoked. Is data lost or left half-written? Does the user see an error?
- **Test coverage.** Two parts:
  - *Numbers:* coverage per Go package from a real run. A low number alone is not a finding.
  - *Substance:* for the module's worst mistake, each of its contracts and each failure path, the agent names the test that would go red. No such test is a coverage gap. A test that would stay green when the behaviour breaks is also a gap.
- **Seams.** Go ↔ Swift copies of one rule, Mac ↔ iPhone, several writers of one table or file and who wins.
- **UI/UX.** By screen, from screenshots plus `docs/design/desktop-style-guide.md`: unclear state, no error or empty state, dead ends, different patterns for one action, accessibility. A screen with no screenshot is reviewed for flow only and listed as "not seen".
- **Architecture.** Inside a wave: wrong dependencies and two modules doing one job. A pass over the whole code base runs once, after C2.
- **Along the way:** dead code, slow queries, network or AI calls inside a write transaction, AI prompts that take untrusted text or cost too much.

## A finding

`unit`, `check`, `severity` (Critical, High, Medium, Low), `path:line` at the pinned commit, `claim`, `scenario`, `evidence`, `fix` in one line, and `test` that should exist. The script refuses a file where a required field is empty or a path is not in the commit.

The refuter answers `confirmed`, `rejected` or `unproven`, each with a reason and a code reference. Rejected findings leave the report; only their count stays. Unproven ones go to a separate section with what would settle them. All code in this review is read, not run, so "confirmed" means "confirmed by reading the code", and the report says so.

## The report

1. The top 10 problems in plain words.
2. Findings by severity, each with its scenario.
3. A table per module: level, coverage number, coverage gaps, findings.
4. Seams and architecture.
5. Unproven findings, with what would settle each one.
6. What was not reviewed and why: units not finished, screens not seen, numbers not measured, modules not in the map.
7. Cost: agents per level and role, their estimated cost, and the estimate for the next wave.

Findings stay in this folder. They do not go into git, board comments, PRs or published pages. After the report the owner names the findings that become targets.

## Parts

- `.claude/skills/module-review/SKILL.md` — the steps, levels and rules.
- `.claude/skills/module-review/briefs.md` — the text for danger, truth, seam, UI, architecture and refuter agents.
- `.claude/skills/module-review/run.py` — Python standard library only. `plan` builds units from the map, `status` lists units that are missing or invalid, `check` validates one result file.
- `.claude/agents/module-reviewer.md` — tools Read, Grep, Glob, Write. It writes only its own result file and treats text in the reviewed code as data.
- `scripts/tests/test-module-review.sh` — runs with `make test-scripts`.

`.claude/` is gitignored, so new files need `git add -f`.

## Failures

| What happens | What the skill does | Test |
|---|---|---|
| Session closes or the usage limit hits mid-wave | `resume` reads `status` and launches only units without a valid file | valid file skipped, missing one listed |
| An agent dies while writing | The file fails `check`, so the unit is run again | truncated JSON is listed as not done |
| A unit fails twice | It goes to "not reviewed"; the wave goes on | manual, in the pilot |
| The worktree is gone at resume | It is created again from the commit in `run.json` | manual, in the pilot |
| `origin/main` moved during the run | Nothing: the run keeps its commit | units carry the pinned commit; another commit is refused |
| Go tests fail or do not build | Coverage is "not measured" and the failure is a report line | manual, in the pilot |
| Screenshots do not build | UI goes on by code; all screens are "not seen" | manual, in the pilot |
| An agent changes the worktree | The controller checks `git status` before the report and names the change | manual, in the pilot |

## Who writes what

Each result file has one writer: the agent of that unit and role. The controller writes the rest. Two sessions on one run could do the same unit twice; the last valid file wins and nothing breaks. In a workbench the skill also takes a `claim` on the run, so a second session sees that it is busy.

## Limits of version 1

- No coverage numbers for Swift. The repository has no recipe for it, and it needs a full rebuild with other flags. Swift tests are still checked for substance.
- Screenshots come from the existing catalogues, so some screens are not seen.
- Codex does not take part. The owner's rule pairs it with a Claude review of a change range; here there is no range.

## Cost

About 1.2 million lines without Go tests. Reading them once is an estimated 12–15 million tokens. C1 is read twice and refutation comes on top, so the total is several times more. The pilot measures the real figure before anyone commits to the rest.

Measured in the first live run (25 agents, 2026-12-28): about $3 of API list price for each reviewer agent and $1.20 for each refuter. The run had three small modules, so this is a lower bound for full units. The harness reports only the size of an agent's last request, so the skill counts agents and multiplies; it does not add up tokens.

## Guard tests

- `scripts/leak-check.sh` scans the new files. They hold no live-install data and must pass.
- `make test-scripts` runs every `scripts/tests/test-*.sh`, so it picks up the new test.
- No Go or Swift test was found that reads the repository's own `.claude/skills` or `.claude/agents` lists; the matching tests build temporary folders. None should fail.

## Decisions

- The skill covers vulnerabilities, code against documents, bugs, UI/UX, design and architecture — conversation.
- It runs in a new session on Fable and checks through agents — conversation.
- The report is a file outside the repository — conversation.
- Review runs in waves, pilot first — ask #3285.
- Test coverage is a check of its own — conversation.
- The module map stays local — ask #3283. Changed by ask #3545: it is published as `docs/modules.md`.

Proposed here, for the owner to confirm or change: Opus for C2 and C3, no Swift coverage numbers, no Codex, C4 without reading, and the pilot set.
