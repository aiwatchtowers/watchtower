---
name: module-review
description: Use when the owner asks to review modules of the product as they are now — "/module-review pilot", "c1", "c2", "c3", named modules, or "resume" an unfinished run. Agents read the code against its documents, and the result is a private report. Not for a diff, a branch, a PR or a release range; use code-review, debate-review or release-audit for those.
---

# Module review

`/module-review pilot | c1 | c2 | c3 | <module> … [--architecture] | resume`

You are the controller. You start agents, check their files and write the report. You do not review code and you do not change it. This is no review of a diff, so no `codex-review` agent runs beside it.

- `<skill>`: the folder of this file. `<state>`: `~/.local/state/watchtower/module-review`.
- `<run>`: `<state>/runs/<name>`. `<worktree>`: `<state>/worktrees/<name>`. `<name>`: `<UTC time>-<short sha>`, for example `20260102T030405Z-1a2b3c4`.
- `run.py` is `python3 <skill>/run.py`. Shell variables do not live between calls: write absolute paths, and begin each command that creates a file in `<run>` with `umask 077`.

Files you keep in `<run>`:

- `notes.md`: each fact that the report must name and no other file holds. Write it when it happens.
- `cost.tsv`: one line for each finished agent, `<unit> <role> <model> <tokens> <ok|bad|limit>`. The refuter's role is `verdicts`; the access check has no line. `<tokens>` is `subagent_tokens` from the notification that the agent ended, or `-`. It is the size of the agent's last request, not its use: the real use is many times more. Never add these numbers up and call the sum a cost.

**Private.** Findings stay in `<run>`: never in git, the board, a comment, an ask, a PR or a published page. To copy a run, use `cp -Rp`: `run.py` compares file times.

## 1. Model and agent type

State your model. If it is not Fable, stop and ask the owner to switch with `/model`. If the agent type `module-reviewer` is not in your list of agent types, stop and ask for a new session. Never use another agent type: it would have more tools.

## 2. Map

The map is `docs/modules.md` at the commit of the run. Only `plan` reads it. So before `plan`, in a new run (after step 1 below) and in a `resume` without `units.json`, `git cat-file -e <commit>:docs/modules.md` must pass. If it does not, stop and name the path and the commit. Do not invent levels and do not take the map of another commit. A run that has `units.json` goes on without the map.

## 3. Prepare

**New run.** In this order, so that a crash at any point can be resumed:

1. `git fetch origin main`. The commit is `git rev-parse origin/main`; it gives `<name>`. Take the claim (below).
2. `umask 077; mkdir -p <state>/worktrees <run>`, then `cp <skill>/briefs.md <run>/`.
3. Write `<run>/run.json`: `{"commit", "wave", "modules": [], "architecture": false, "worktree", "started"}`. `wave` is `pilot`, `c1`, `c2`, `c3` or `modules`; `modules` holds the names as the owner typed them; `started` is the UTC time of `<name>`.
4. `git worktree add --detach <worktree> <commit>`
5. `run.py plan --run <run> --map <worktree>/docs/modules.md --repo <worktree> --wave <wave>`. For named modules: `--wave modules --module <name> …`, and `--architecture` if the owner asked for it.
6. Write `<run>/known-security.md` (below).

**Resume.** Take the newest folder in `<state>/runs` with a `run.json` and no `report.md`. Take the claim before anything else. Then do only what is missing:

- `<worktree>` is a folder, but `git -C <worktree> rev-parse HEAD` is not the commit in `run.json`, or `git -C <worktree> status --porcelain --untracked-files=no` fails, or still prints something after one `git -C <worktree> restore --staged --worktree .` (name the changes in `notes.md`): `mv <worktree> <worktree>.broken-<UTC time>`, and write in `notes.md` its path and what was wrong. Do not run git in a moved folder again and do not delete it: it may hold gigabytes, so the report names it for the owner.
- `<worktree>` is gone, or you just moved it: `git worktree add --force --force --detach <worktree> <commit>`.
- `units.json` is missing: check the map (step 2), then run `plan` with the values from `run.json`.
- `briefs.md` is missing: copy it from `<skill>`. `known-security.md` is missing: write it.

Then go on with every step below. Each one skips what is done.

**Claim.** Only in a workbench: `claim` with key `module-review:<name>`. On `held_by`, look for the holder in `list_sessions`. It is live: stop and tell the owner. It is not: write that in `notes.md` when the run folder exists, and go on without the claim. Release your claim at the end of step 12 and at each stop.

**`known-security.md`.** Read every `~/.local/state/watchtower/security-review/runs/*/report.md`, not only the newest. Write one line for each finding key, in English: `<KEY> | <disposition> | <path:line> at <commit of the report> | <claim>`. When a finding names several places, take the main one. The disposition is `open`, `accepted`, `rejected` or `fixed`, from the latest report that records one; order the reports by the time in their `Run` section, not by folder name. When none records it, write `open`.

- `runs` does not exist or holds no `report.md`: write "no earlier report" in the file and in `notes.md`.
- A report has no readable `Findings` section: name the report in `notes.md` as not used.
- A folder or a report cannot be read: do not write the file. Stop, and tell the owner to run `/add-dir ~/.local/state/watchtower/security-review`, then `/module-review resume`.

**Access check**, for a new run and for `resume`. Delete `<run>/raw/probe.json` if a crash left it. Start one `module-reviewer` agent with model `opus`: read the first line of `<worktree>/go.mod`, write `{"line": "<that line>"}` to `<run>/raw/probe.json`, read it back, reply with it. If a tool is refused or waits for permission, stop before the wave, and tell the owner to run `/add-dir ~/.local/state/watchtower/module-review`, then `/module-review resume`. Delete the file after.

## 4. Size and start

Show the owner: units, agents, estimated cost. Count from `units.json`; on `resume`, only what `status` still lists, plus one refuter for each unit that has a reviewer role left.

- Agents: one for each entry in `roles` of each unit (seam, UI and architecture included), plus one refuter for each unit at most.
- Cost: $3 for each reviewer agent and $1.20 for each refuter, your own work included. These are API list prices, measured on 25 agents in a run of three small modules, so they are a lower bound: a full unit of `c1` has up to 6,000 lines (`lines` in `units.json`) and costs more. When an earlier run had units of this size and its real cost is known, use that. With a subscription they are no bill, but they show how much of the usage limit a wave takes. Say "at least", and that it is a rough estimate.
- Time: `make desktop-shots` alone took 45 minutes and 8 GB of disk, because it renders every screen of the app.

A few named modules can bring many seam units, because a seam unit covers a whole business part. Say so when seams are more than half of the agents.

The pilot and named modules start at once. For `c1`, `c2` and `c3` ask with `ask_owner` (kind `question`) first, and start only after a yes. On a no, stop and leave the run folder: a later `resume` takes it up as an unfinished run and asks again. On `resume` of `c1`, `c2` or `c3` ask only when `raw/` has no results. Outside a workbench, ask in the session.

## 5. Coverage

Skip it when `coverage.json` exists. If `go_packages` in `units.json` is empty, write `{}` to `coverage.json` yourself. Otherwise, in the background:

`umask 077; cd <worktree> && GOMAXPROCS=4 nice -n 10 go test -trimpath -cover -timeout 20m ./<package> … > <run>/cover.log 2>&1`

Go on with step 6 when it ends, also when tests fail. Then `run.py coverage --run <run> <run>/cover.log`. In `coverage.json` a `null` is "not measured", with its reason. The packages of `c3` include those of C4.

## 6. Screens

Only for `ui` units. In the background, in `<worktree>`, one app after the other. Do not wait for it: go on with step 7. Skip an app whose `.done` file exists, also after a failure. To make its pictures again, the owner deletes that file, and with it `raw/<unit>.ui.json`, `verdicts/<unit>.json`, `failed/<unit>.ui.json` and `failed/<unit>.verdicts.json` of the `ui` units; else their old results stay. Then take the old line about missing pictures out of `notes.md`.

- a module path in `WatchtowerDesktop` or `WatchtowerChat`: `make desktop-shots DESKTOP_SHOTS=<run>/shots/mac > <run>/shots-mac.log 2>&1; echo "exit $?" > <run>/shots-mac.done`
- a module path in `WatchtowerMobile` or `WatchtowerChat`: the command below

`mobile-shots` uninstalls the Watchtower app from its simulator, with its data. So it gets a simulator of its own, never the owner's:

```
S=module-review-<name>; xcrun simctl delete "$S" 2>/dev/null
{ xcrun simctl create "$S" "iPhone 18 Pro" && make mobile-shots SIM="$S" SHOTS_DIR=<run>/shots/iphone; } > <run>/shots-iphone.log 2>&1
E=$?; xcrun simctl shutdown "$S" 2>/dev/null; xcrun simctl delete "$S"
echo "exit $E" > <run>/shots-iphone.done
```

If a `.done` file, new or old, has an exit other than 0 and `notes.md` has no line for that app, write in `notes.md`: "<app>: screens without a picture are not seen", with the reason from the log, or "cause not known", and the number of pictures that exist. The `ui` agents use those pictures. Go on.

## 7. Review

Read `<run>/briefs.md` once: the checks below need its "Read first" lists and its table of engine files.

`run.py status --run <run>` prints `todo <unit> <role>` for each result that is missing or not valid. It and `check` need a worktree with no changed tracked files. A message `run.py: the worktree … has changed files` says nothing about a result: never count it as `bad`. A build can make such changes: write them in `notes.md`, run `git -C <worktree> restore --staged --worktree .`, and run the same command again. When it says that the worktree is gone or at another commit, repair it as in "Resume".

Start a `module-reviewer` for each `todo` of a reviewer role, at most 6 agents at a time in the whole run; the commands of steps 5 and 6 do not count. If its result file already exists, it is broken or cut off: delete it first. Order: module units, then seams, then `architecture`, and a `ui` unit as soon as the `.done` files of the apps it needs exist (step 6); the notification of the background task tells you, do not poll. Never leave a place free while a role that can start is left; refuters (step 9) take free places too. Model:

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

When an agent ends, run `run.py check --run <run> <file>`, then add its line to `cost.tsv`.

- **Valid, but required reading is missing**: a line of `not_reviewed` names a document that the brief of the role lists under "Read first", or an engine file that its codes ask for. Send the same agent one message: read these files, complete the result, write the file again. Check it again. Do this once, and not when the agent can no longer be reached; what is still missing stays in `not_reviewed`. This is not a failed attempt, and the agent has one line in `cost.tsv`, written after the last `check`. Until the second `check`, the role is not done, whatever `status` prints: start no refuter for this unit.
- **Not valid, first time** (`bad`): delete the file and start a new agent with the same prompt and the errors that `check` printed.
- **Not valid, second time**: `run.py fail --run <run> <unit> <role> --reason "<why>"`. The role goes to "not reviewed". The other roles of the unit go on, and their findings still get a refuter.
- **Stopped by a usage limit** (`limit`): this is not a failed attempt. Stop, and tell the owner to run `/module-review resume` after the reset. On `resume`, count the `bad` lines in `cost.tsv`.

## 8. Seams and architecture

The same as step 7, one agent for each `seam` unit. The modules of the unit are the subject; the agent looks in the whole code. There is an `architecture` unit only in `c2` and with `--architecture`.

## 9. Refuters

When all roles of a unit are done or failed, `status` prints `todo <unit> verdicts` if the unit has findings. Only then, and when no role of the unit was sent back and is still at work (step 7), start one new `module-reviewer`, never an agent that wrote a result: verdicts older than a result are refused. Delete an old `<run>/verdicts/<unit>.json` first. The prompt is that of step 7 with role `refuter`; in place of the line "Write your result to" it has:

```
Findings to check: <run>/raw/<unit>.<role>.json …
Write your verdicts to: <run>/verdicts/<unit>.json
```

Name only files that `check` accepts; leave out a failed role. Check, repeat and give up as in step 7; for `run.py fail` the role is `verdicts`.

The wave is done when `status` prints no `todo` and no agent is at work.

## 10. Worktree

`git -C <worktree> status --porcelain` must print nothing. If it prints something, name it in the report, also when it is an untracked file.

## 11. Report

Write `<run>/report.tmp.md`, in the owner's language. First the commit, the wave and the counts by severity, then seven sections:

1. **Top 10** problems in plain words.
2. **Findings** with verdict `confirmed`, by severity, each with `path:line`, scenario, fix and test. Name a finding by unit and id: the id alone is not unique. Merge duplicates and keep the higher severity. When the refuter disputes the severity in `reason`, keep the author's and add the refuter's words. In each severity: first those with `known` = `fixed:…`, marked "regression"; then new ones; then other known ones, marked "known". Say once that "confirmed" means "confirmed by reading the code".
3. **Modules**: a table with level, coverage number, coverage gaps (`tests_seen` with an empty `test`, by its `module`), number of findings.
4. **Seams and architecture.**
5. **Unproven**, with what would settle each one. The findings of a unit whose `verdicts` failed go here, marked "no second check".
6. **Not reviewed**, with reasons: failed roles (from `status`); every `not_reviewed` line; screens not seen; `ui_as_code` from `units.json` ("read as code only, no screen review", by folder); coverage not measured; from `units.json` `missing`, `unmapped` ("not in the map": "reviewed as C2" only when a unit with the role `full` holds a module of that name and that role is done, else "not in this run"), `empty` ("no code of its own"), `not_taken` (counts of files that no unit holds) and `unread` (C4); all of `notes.md`. Copy the `not_reviewed` lines as they are, in English, grouped by unit. Write also: "`ui_as_code` finds SwiftUI only; screens built with AppKit or UIKit alone are not detected."
7. **Cost**: agents for each level and role from `cost.tsv`, the estimate of step 4 for them, and the estimate for the next wave. The waves go `pilot`, `c1`, `c2`, `c3`; after named modules there is no next wave. To count its agents, run `plan` as in step 3 with `--run` on `<run>/next-wave`, made empty with `umask 077`, and delete that folder after. When the commit of the run has no `docs/modules.md`, do not run it: write "no estimate for the next wave: the commit of this run has no map".

Give only the count of rejected findings.

`unread` gives the importers of each C4 module. `0` is "no importer found", `null` is "use not checked". Commands and test helpers have no importer by nature: write "possibly dead" only after you searched the worktree for the name and found no use.

Then `git worktree remove <worktree>`, without force. If git refuses, name the worktree in the report and leave it. Last, `mv <run>/report.tmp.md <run>/report.md`: this marks the run as finished.

## 12. Finish

Give the owner the path of the report, the counts by severity and the number of agents with their estimated cost. Release the claim. If there is a next wave, ask about it with `ask_owner`, outside a workbench in the session; name counts there, not findings. Never start it yourself. Create no targets: the owner names the findings that become targets.
