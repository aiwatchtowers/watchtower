---
name: module-review
description: Use when the owner asks to review modules of the product as they are now — "/module-review pilot", "c1", "c2", "c3", named modules, or "resume" an unfinished run. Agents read the code against its documents, and the result is a private report. Not for a diff, a branch, a PR or a release range; use code-review, debate-review or release-audit for those.
---

# Module review

`/module-review pilot | c1 | c2 | c3 | <module> … [--architecture] | resume`

You are the controller. You start agents, check their files and write the report. You do not review code and you do not change it.

- `<skill>`: the folder of this file. `<state>`: `~/.local/state/watchtower/module-review`.
- `<run>`: `<state>/runs/<name>`. `<worktree>`: `<state>/worktrees/<name>`. `<name>`: `<UTC time>-<short sha>`, for example `20260102T030405Z-1a2b3c4`.
- `run.py` is `python3 <skill>/run.py`. Shell variables do not live between calls: write absolute paths, and begin each command that creates a file in `<run>` with `umask 077`.

Files you keep in `<run>`:

- `notes.md`: each fact that the report must name and no other file holds. Write it when it happens.
- `cost.tsv`: one line for each finished agent, `<unit> <role> <model> <tokens> <ok|bad|limit>`. The refuter's role is `verdicts`.

**Private.** Findings stay in `<run>`: never in git, the board, a comment, an ask, a PR or a published page. To copy a run, use `cp -Rp`: `run.py` compares file times.

## 1. Model and agent type

State your model. If it is not Fable, stop and ask the owner to switch with `/model`. If the agent type `module-reviewer` is not in your list of agent types, stop and ask for a new session. Never use another agent type: it would have more tools.

## 2. Map

`<state>/modules.md` must exist. If it does not, stop and name the path. Do not invent levels.

## 3. Prepare

**New run.** In this order, so that a crash at any point can be resumed:

1. `git fetch origin main`. The commit is `git rev-parse origin/main`; it gives `<name>`. Take the claim (below).
2. `umask 077; mkdir -p <state>/worktrees <run>`, then `cp <skill>/briefs.md <run>/`.
3. Write `<run>/run.json`: `{"commit", "wave", "modules": [], "architecture": false, "worktree", "started"}`. `wave` is `pilot`, `c1`, `c2`, `c3` or `modules`.
4. `git worktree add --detach <worktree> <commit>`
5. `run.py plan --run <run> --map <state>/modules.md --repo <worktree> --wave <wave>`. For named modules: `--wave modules --module <name> …`, and `--architecture` if the owner asked for it. Keep its output for step 4.
6. Write `<run>/known-security.md` (below).

**Resume.** Take the newest folder in `<state>/runs` with a `run.json` and no `report.md`. Take the claim before anything else. Then do only what is missing:

- `<worktree>` is a folder, but `git -C <worktree> rev-parse HEAD` is not the commit in `run.json`, or `git -C <worktree> status --porcelain --untracked-files=no` prints something or fails: `mv <worktree> <worktree>.broken-<UTC time>`, and write in `notes.md` its path and what was wrong. Never repair it, run git in it again or delete it by force.
- `<worktree>` is gone, or you just moved it: `git worktree add --force --force --detach <worktree> <commit>`.
- `units.json` is missing: run `plan` with the values from `run.json`.
- `briefs.md` or `known-security.md` is missing: write it.

Then go on with every step below. Each one skips what is done.

**Claim.** Only in a workbench: `claim` with key `module-review:<name>`. On `held_by`, look for the holder in `list_sessions`. It is live: stop and tell the owner. It is not: write that in `notes.md` when the run folder exists, and go on without the claim. Release your claim at the end of step 12 and at each stop.

**`known-security.md`.** Read every `~/.local/state/watchtower/security-review/runs/*/report.md`, not only the newest. Write one line for each finding key: `<KEY> | <disposition> | <path:line> | <claim>`. The disposition is `open`, `accepted`, `rejected` or `fixed`, from the latest report that records one; order the reports by the time in their `Run` section, not by folder name. When none records it, write `open`.

- `runs` does not exist or holds no `report.md`: write "no earlier report" in the file and in `notes.md`.
- A report has no readable `Findings` section: name the report in `notes.md` as not used.
- A folder or a report cannot be read: do not write the file. Stop, and tell the owner to run `/add-dir ~/.local/state/watchtower/security-review`, then `/module-review resume`.

**Access check**, for a new run and for `resume`. Delete `<run>/raw/probe.json` if a crash left it. Start one `module-reviewer` agent: read the first line of `<worktree>/go.mod`, write `{"line": "<that line>"}` to `<run>/raw/probe.json`, read it back, reply with it. If a tool is refused or waits for permission, stop before the wave, and tell the owner to run `/add-dir ~/.local/state/watchtower/module-review`, then `/module-review resume`. Delete the file after.

## 4. Size and start

Show the owner: units, agents, estimated tokens.

- Agents: the results of every `role` line that `plan` printed (seam, UI and architecture included), plus one refuter for each unit at most.
- Tokens: 12 for each line on the `role` lines, 70,000 for each seam or architecture agent, 30,000 for each refuter. When an earlier run has a `cost.tsv`, use its mean for each role, and say so.

The pilot and named modules start at once. For `c1`, `c2` and `c3` ask with `ask_owner` (kind `question`) first, and start only after a yes. On a no, stop and leave the run folder: a later `resume` takes it up as an unfinished run and asks again. On `resume` ask only when `raw/` has no results. Outside a workbench, ask in the session.

## 5. Coverage

Skip it when `coverage.json` exists. If `go_packages` in `units.json` is empty, write `{}` to `coverage.json` yourself. Otherwise, in the background:

`umask 077; cd <worktree> && GOMAXPROCS=4 go test -trimpath -cover -timeout 20m ./<package> … > <run>/cover.log 2>&1`

Go on with step 6 when it ends, also when tests fail. Then `run.py coverage --run <run> <run>/cover.log`. In `coverage.json` a `null` is "not measured", with its reason. The packages of `c3` include those of C4.

## 6. Screens

Only for `ui` units. In the background, in `<worktree>`, one app after the other; skip an app whose `.done` file exists:

- a module path in `WatchtowerDesktop` or `WatchtowerChat`: `make desktop-shots DESKTOP_SHOTS=<run>/shots/mac > <run>/shots-mac.log 2>&1; echo "exit $?" > <run>/shots-mac.done`
- a module path in `WatchtowerMobile` or `WatchtowerChat`: `make mobile-shots SHOTS_DIR=<run>/shots/iphone > <run>/shots-iphone.log 2>&1; echo "exit $?" > <run>/shots-iphone.done`

If the exit is not 0, write in `notes.md`: "<app>: screens without a picture are not seen", with the reason from the log. Go on.

## 7. Review

`run.py status --run <run>` prints `todo <unit> <role>` for each result that is missing or not valid. It needs a worktree with no changed tracked files. If it names changes (a build can make them), write them in `notes.md`, run `git -C <worktree> restore --staged --worktree .` and go on.

Start a `module-reviewer` for each `todo` of a reviewer role, at most 6 agents at a time in the whole run. If its result file already exists, it is broken or cut off: delete it first. Order: module units, then `ui`, then step 8. Model:

| Role | `model` |
|---|---|
| `danger`, `truth`, `seam`, `architecture`, refuter | `fable` |
| `full`, `light` | `opus` |
| `ui` | `fable` when the unit's `level` is C1, else `opus` |

The prompt, with absolute paths:

```
Role: <role>. Unit: <unit>. Commit: <commit>.
Worktree: <worktree>
Run folder: <run>
Read <run>/briefs.md: the sections "Every role" and "<role>".
Your unit, its files and tests: <run>/units/<unit>.json
Write your result to: <run>/raw/<unit>.<role>.json
```

When an agent ends, add its line to `cost.tsv`, then `run.py check --run <run> <file>`.

- **Not valid, first time** (`bad`): delete the file and start a new agent with the same prompt and the errors that `check` printed.
- **Not valid, second time**: `run.py fail --run <run> <unit> <role> --reason "<why>"`. The role goes to "not reviewed". The other roles of the unit go on, and their findings still get a refuter.
- **Stopped by a usage limit** (`limit`): this is not a failed attempt. Stop, and tell the owner to run `/module-review resume` after the reset. On `resume`, count the `bad` lines in `cost.tsv`.

## 8. Seams and architecture

The same as step 7, one agent for each `seam` unit. The modules of the unit are the subject; the agent looks in the whole code. There is an `architecture` unit only in `c2` and with `--architecture`: start it last.

## 9. Refuters

When all roles of a unit are done or failed, `status` prints `todo <unit> verdicts` if the unit has findings. Only then start one new `module-reviewer`, never an agent that wrote a result: verdicts older than a result are refused. Delete an old `<run>/verdicts/<unit>.json` first. The prompt is that of step 7 with role `refuter`; in place of the line "Write your result to" it has:

```
Findings to check: <run>/raw/<unit>.<role>.json …
Write your verdicts to: <run>/verdicts/<unit>.json
```

Name only files that `check` accepts; leave out a failed role. Check, repeat and give up as in step 7; for `run.py fail` the role is `verdicts`.

The wave is done when `status` prints no `todo`.

## 10. Worktree

`git -C <worktree> status --porcelain` must print nothing. If it prints something, name it in the report, also when it is an untracked file.

## 11. Report

Write `<run>/report.tmp.md`, in the owner's language, with seven sections:

1. **Top 10** problems in plain words.
2. **Findings** with verdict `confirmed`, by severity, each with `path:line`, scenario, fix and test. Merge duplicates. In each severity: first those with `known` = `fixed:…`, marked "regression"; then new ones; then other known ones, marked "known". Say once that "confirmed" means "confirmed by reading the code".
3. **Modules**: a table with level, coverage number, coverage gaps (`tests_seen` with an empty `test`, not from `ui`), number of findings.
4. **Seams and architecture.**
5. **Unproven**, with what would settle each one. The findings of a unit whose `verdicts` failed go here, marked "no second check".
6. **Not reviewed**, with reasons: failed roles (from `status`); every `not_reviewed` line; screens not seen; UI code that no `ui` unit holds (below); coverage not measured; from `units.json` `missing`, `unmapped` ("not in the map", reviewed as C2), `empty` ("no code of its own"), `not_taken` (counts of files that no unit holds) and `unread` (C4); all of `notes.md`.
7. **Cost**: agents and tokens for each level and role from `cost.tsv`, and the estimate for the next wave.

Give only the count of rejected findings.

`unread` gives the importers of each C4 module. `0` is "no importer found", `null` is "use not checked". Commands and test helpers have no importer by nature: write "possibly dead" only after you searched the worktree for the name and found no use.

UI code that no `ui` unit holds is read as code, but nobody judged it as a screen. Name its folders: `git -C <worktree> grep -lE '^import (SwiftUI|AppKit|UIKit)' -- 'Watchtower*.swift'`, without `Tests`, `WatchtowerDesktop/Sources/Views`, `WatchtowerMobile/Sources/Features` and `WatchtowerChat/Sources/ChatUI`.

Then `git worktree remove <worktree>`, without force. If git refuses, name the worktree in the report and leave it. Last, `mv <run>/report.tmp.md <run>/report.md`: this marks the run as finished.

## 12. Finish

Give the owner the path of the report, the counts by severity and the real cost. Release the claim. Ask about the next wave with `ask_owner`; name counts there, not findings. Never start it yourself. Create no targets: the owner names the findings that become targets.
