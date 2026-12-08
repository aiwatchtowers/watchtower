# Watchman v2 — settings for the product and for each project

**Target:** #2730 (umbrella #2729 "Watchman v2"). **Umbrella branch:** `feature/watchman-v2`.
**Status:** draft for review, round 2. **Siblings:** #2731 (the orchestrator interface), #2732 (Watchman mode inside a session).

## 1. Problem

Today every Watchman setting lives in one place, Settings → Profile → Watchman (`WatchmanSettingsSection`). That page mixes three kinds of thing:

- **Per-project data:** learning, the backtest, the learned rules and the project goal (#2707, `watchman_instructions` scope `workbench`), per workbench.
- **Data about the owner:** the sleep window. It is learned and stored per workbench (`watchman_profile` key `sleep_window`), though it describes the owner, not the project. No actor reads it; it is shown only (`watchman.Mode` reads only the arming, WATCHMAN-04).
- **Global data:** the owner's hard limits (`watchman_extra_limits`).

What Watchman may do on its own is hard-coded and always on:
- starting the next task of a handed target (the drive);
- merging approved work into the umbrella or main (the merge step);
- closing a task that main already holds (relevance).

The owner cannot turn any of these off, for one project or for all of them, and cannot turn Watchman off on one project.

## 2. Decisions

| # | Decision | Source |
|---|---|---|
| D1 | **Product level** (Settings → a new **Watchman** tab) holds the hard limits, the sleep window and the defaults of the project switches. **Project level** (Watchman sections on the workbench's Agent settings screen) holds on/off, learning, backtest, learned rules, the project goal, the default criteria and the switches. | ask #2226 "split" |
| D2 | A project inherits per key: each switch is **As in product (…)** or its own value. | ask #2226 "inherit" |
| D3 | Three switches become settings: **Start the next task** (drive, On/Off), **Close tasks already done** (relevance, On/Off) and **Merge approved work** (the merge step) with three values: **Off**, **Into the umbrella** (Watchman lands task branches in the umbrella; the umbrella's PR into main, and a PR with no umbrella, are the owner's), **Into the umbrella and main** (today). The numeric caps (10 starts a day, 3 pings, 3 fix requests, 3 review rounds, 10 relevance checks a pass) stay constants. | ask #2226 "knobs"; the three merge values from the owner in ask #2228: "some want to merge into main themselves, others don't — needs a flexible solution". **New since round 1 — confirm in this review.** |
| D4 | The switches are separate controls, not one autonomy level. | ask #2226 "level" |
| D5 | The defaults keep today's behaviour: with no row stored, `auto_start_next` and `auto_close_done` are On, `auto_merge` is Into the umbrella and main, and `enabled` is On. An upgrade changes nothing. | this spec (no new behaviour without an owner action) |
| D6 | The hard limits do not move: `watchman_extra_limits` and `watchman.CheckLimits(extra)` keep their input. #2731's orchestrator reads them as today. | agreed with #385 |
| D7 | Arming, the session and target instructions, and any session view stay with #2732. #2731 links to the project settings (`vm.openAgentSettingsScreen`) and owns no switch. Its summary and chat are the owner's console and work whatever `enabled` says: `enabled` stops the twin and its actions only. | agreed with #385 and #386 |
| D8 | The sleep window becomes one product value, learned from the owner's activity pooled over all learned workbenches. An owner-set value always wins over a learned one. | follows D1 |
| D9 | The phone gets both screens. It edits the switches, on/off, the project goal, the default criteria and the sleep window. Learning, the backtest and the learned rules show as one status line there; the hard limits are read-only. Removing a limit stays a Mac action. | **this spec, not asked in #2226 — confirm in this review** |
| D10 | Migration **00222** is this target's; #2731 has 00223, #2732 has 00224 (00218–00221 are taken on main). | #385 confirmed 00223 and #386 confirmed 00224 in their replies after the renumbering |
| D11 | The project's **default criteria** for Watchman mode live here as the project key `default_criteria`: a JSON array of strings; no row means never asked. The owner in ask #2228: "I think it asks the customer the first time and remembers". #2732 has no finish line of its own: where a handed target's work lands is `auto_merge` (D3). | ask #2228 (both answers), agreed with #386 |
| D12 | #2732's hand-over sheet writes `auto_merge` and `default_criteria` only at the **first** hand-over on a project, labelled **for this project** ("asks the first time and remembers"). A later hand-over shows them read-only with a link to the project settings, so one hand-over never silently changes the others. | follows D11 (round 1 review), agreed with #386 |
| D13 | The project goal is the existing one (#2707: `watchman_instructions` scope `workbench`, written by `watchman instruct --workbench`, read by `readProjectGoal` into the twin's `Project:` line). This spec adds no second instruction; its editor moves from Settings to the project section. | the code (round 1 review) |

## 3. What each setting does

Every switch is read **per item**, from the workbench of the target or session it acts on. A target tree lies on one board (`checkParentBoard` refuses a parent on another workbench, `ErrParentOtherBoard`), so a project's switches cover all of its work and nothing else. A switch turned off stops the next action, never one already issued.

| Setting (key) | Off means | Where it is checked | What the owner sees |
|---|---|---|---|
| Start the next task (`auto_start_next`) | The drive starts no session on the next leaf and no umbrella session. Fix sessions and the stall restart are not the drive and keep working: they finish work already started. | `startForTarget`, cause `drive`, returns before `canStartUnder` (so no cap card and no failure card). Inside `ClaimWatchmanStartArmed` the transaction re-reads it from `targets.project_id` of the leaf; a switch turned off between the two gives the new outcome `WatchmanClaimSwitchedOff` (no start, no card). | One journal card per target and off-period, "Starting the next task is off on this project", idempotent on (target, the switch's `updated_at`), like `ParkWatchmanCap`'s one card a day. When it is On again the next pass starts the leaf; the card stays as history. |
| Merge approved work (`auto_merge`) | **Off:** Watchman does not merge anything: no `gh pr merge`, and for a task under an umbrella no request to the agent to merge it (`requestFix` with `notInUmbrellaLine`). **Into the umbrella:** task branches go into the umbrella as today; the umbrella's PR into main and a PR with no umbrella wait. Everything before the merge still runs: the CI wait, the fix requests for red CI and conflicts, and the relevance wait. So a merge that is the owner's reaches the owner green, conflict-free and approved. A merge that waits stays a queued merge item, deferred, never parked. | In the merge job, after `mergeOwed` (armed first, superseded never parked — WATCHMAN-04 order kept), after both call-mark reconcile paths (`reconcileCalled` in `mergePR`, `reconcileOtherCall`) and after the landing checks (`inUmbrella`; `ownerLanded` for main), after the CI wait, its fix requests and the relevance wait, and right **before** the merge itself: the umbrella merge request (`requestFix` with `notInUmbrellaLine`) or the call mark. The call mark is written by a new `NoteWatchmanMergeCall(item, lease, mark)`: one `UPDATE … WHERE` lease **and** the switch still allows this merge, so a switch turned off after the first check still stops the `gh` call. | A merge card under **WAITING FOR YOU**: "PR #N is approved and green; merging into <base> is yours on this project" (or the branch, for an umbrella). The owner merges the usual way; the next pass's landing check sees it and settles the item, and the drive goes on. Turning the switch back On merges on the next pass. |
| Close tasks already done (`auto_close_done`) | The relevance pass skips the project's tasks: no model call, nothing closed, and no relevance line is sent at a leaf's start. The merge gate does not wait for a verdict there. | The pass's list of armed leaves (per leaf workbench). `oweSweep` still queues a sweep; the pass skips it. The merge job returns early before its relevance wait. Inside `CloseWatchmanLeafForRelevance`'s transaction a re-read from the leaf's own `targets.project_id` (not the caller's). | Nothing new: the task stays open. |
| Watchman on this project (`enabled`) | Turning it off is **Take back everything** on the project. The Mac and the phone confirm first: "Takes back N hand-overs on acme-app. Turning it on again does not hand them back." In one transaction every arming row of the workbench's sessions and targets is deleted: the same deletion as Take back, which every actor already stops on (WATCHMAN-04). After the commit, the same cleanup as `watchman disarm` runs for each deleted arming: sidecar rewrite and guard hooks restored. The learner skips the workbench and keeps its data. `watchman arm` is refused ("Watchman is off on this project") until it is on again. While it is off, **Start learning** is hidden. A pause that kept the armings was rejected: every actor (lease, starts, merge, relevance, drive, stall, guard hook) would need a second predicate, and armings that came back on their own at On would act without a fresh hand-over. #2731's summary and chat keep working (D7). | The `settings set` transaction. `ArmWatchmanSet` reads it in its own transaction, per row: `--all-running` skips the off workbenches' sessions and names them. | A confirmation; the arm control is hidden in sessions (#2732 reads `enabled`). |

`enabled` and `watchman_workbenches`: a `watchman_workbenches` row still means "learning has started" (it is written by **Start learning** and by the first `arm`, as today). `enabled='off'` overrides it. With no `enabled` row, the project is On whether or not it has learned, so arming a project that is still learning works as today.

**Validation.** The writer accepts `on`/`off` for the two On/Off switches and `enabled`, `off`/`umbrella`/`all` for `auto_merge`, and a JSON array of at most 20 strings of 300 runes for `default_criteria`. Anything else is refused. The resolver reads an unknown stored value as Off (fail closed).

**The twin's prompt follows the merge switch.** `sessionInstructions` takes the session's merge mode. It appends today's `watchmanMergesFact` only when Watchman will land this session's branch on its base: the base is the umbrella and the mode is `umbrella` or `all`, or the base is main and the mode is `all`. Otherwise it appends `The owner merges this session's work; the agent does not merge it.`, so `watchman.decide` v7 applies its merge exception only when Watchman really merges. A settings read that fails gives the owner's line (fail closed: no merge exception). The prompt template does not change; the project goal line stays as #2707 made it.

**The agent's own umbrella merge.** The house flow has the agent merge a task branch into the umbrella locally, and that is not a hard limit (only main is, `main_ref`). When merging into the umbrella is the owner's (mode `off`), the merge step tells the session once, at the point where it would have asked for the merge: `Merging into <umbrella> is the owner's on this project: do not merge it; the owner will.` The twin's fact line says the same. This is an instruction to the agent, not a block. A hard limit on umbrella merges would also stop the owner's own merge flow in sessions that are not handed over, so it stays out of scope (§11). The settings screen says so in the merge caption: "Off: Watchman does not merge and asks the agent not to."

## 4. Data

Migration `00222_watchman_settings.sql` adds two plain tables. There is no rebuild, so existing data is not touched.

```sql
-- The owner's product-wide Watchman settings; a missing row is the default.
-- Each key has one writer: the owner, except sleep_window_learned (the learner).
CREATE TABLE watchman_product_settings (
    key        TEXT PRIMARY KEY CHECK (key IN
                 ('auto_start_next','auto_merge','auto_close_done','sleep_window','sleep_window_learned')),
    value      TEXT NOT NULL,   -- on|off; auto_merge off|umbrella|all; sleep_window* 'HH:MM-HH:MM' or ''
    updated_at TEXT NOT NULL    -- RFC 3339 UTC
);
-- A project's own values; a missing row inherits the product value.
CREATE TABLE watchman_project_settings (
    workbench_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    key          TEXT NOT NULL CHECK (key IN
                   ('enabled','auto_start_next','auto_merge','auto_close_done','default_criteria')),
    value        TEXT NOT NULL, -- as above; default_criteria a JSON array of strings
    updated_at   TEXT NOT NULL,
    PRIMARY KEY (workbench_id, key)
);
```

The sleep window has two keys so that each key has one writer:
- `sleep_window` is the owner's pin;
- `sleep_window_learned` is the learner's value.

The effective window is the pin if it exists, else the learned value. **Relearn** deletes the pin, so the learned value shows at once and there is never a gap.

The migration moves the old rows, so nothing goes blank:
- the newest owner-pinned `watchman_profile` row `sleep_window` becomes the product `sleep_window`. When several workbenches have pinned rows, the newest wins. They are one owner's windows, and no actor reads them, so nothing behaves differently;
- the newest non-empty learned row becomes `sleep_window_learned`;
- every `sleep_window` profile row is then deleted.

The Down migration drops both tables. The old per-workbench rows are not restored; the learner writes them again.

The learner (`phaseWatchmanProfile`, weekly) computes the window once per pass from the activity of all learned workbenches with `enabled` not off, pooled (`ActivityTimes` per workbench, then one `SleepWindow` over the union). If reading any workbench fails, it writes nothing that pass. The old value stays, and the existing failure stamp retries in 24 h.

Both tables are mirrored in `schema.sql` and added to `TestAllTablesExist`; the snapshot and the Swift test schema are regenerated. `internal/workbenchfolders/merge.go` gains `watchman_project_settings` as `opDedupe`: on a workbench merge the surviving workbench keeps its own row per key. The product table has no workbench column.

**One resolver, in `internal/db`.** `db.WatchmanEffectiveSettings(q, workbenchID)` holds the only inheritance SQL (project row, else product row, else default). The claim and the relevance close call it inside their own transactions; the merge job, the drive, the twin, the CLI and the tower command call it directly. `internal/watchman` has no copy, so `TestWATCHMAN06_NoActingImports` is untouched. It returns per key `Value` and `Source` (`project` | `product` | `default`), the effective sleep window with `Pinned`, the learned window, `DefaultCriteria []string` and `CriteriaAsked bool` (project only, not inherited). Nothing is cached: every actor reads it when it acts.

## 5. Writers and races

| Data | Writers | Who wins |
|---|---|---|
| Product switches and `sleep_window` (pin) | The owner, through `watchman settings set --product` (the Mac via `WatchmanCenter`, the phone via tower command `watchman.settings_set`; both call one db function) | The last write, per key. A write names one key, so the Mac and the phone never undo each other's other keys. |
| `sleep_window_learned` | The daemon learner only | The only writer; the pin is a different key, so the learner never overwrites the owner. |
| `watchman_project_settings` | The owner only (same command, `--workbench N`): the project screen on the Mac or phone, and #2732's hand-over sheet at the first hand-over (D12) | The last write, per key. "As in product" deletes the row. |
| Project goal (`watchman_instructions` scope `workbench`) | Unchanged: `watchman instruct --workbench` (owner), now also reached from the project screen and the phone | As today. |
| `watchman_arming` vs `enabled=off` | `watchman arm` / `ArmWatchmanSet` (owner) vs `settings set enabled off` (owner) | Both run `BEGIN IMMEDIATE`. If the switch commits first, the arm transaction reads `enabled='off'` and refuses. If the arm commits first, the switch transaction deletes that arming row and the post-commit cleanup undoes its hooks. |
| A switch vs an actor mid-action | The owner vs the drive, merge and relevance steps | Checked at the claim, the call mark and the close (§3). An action already claimed finishes; a merge already sent to GitHub completes, and its card says so. |

**Only the owner writes.**
- `watchman settings set` is an owner verb: like `arm` and `limits`, it is refused under an AI agent's markers (`refuseUnderAgent`).
- The tower commands are reached only by the paired phone over the live link, the same path and trust as `watchman.undo_relevance`. No MCP tool dispatches tower commands or writes these tables; `TestMCP_NoWatchmanSettingsWrite` pins the tool list.

An agent therefore cannot turn its own autonomy up, so a prompt-injected agent cannot loosen `auto_merge`.

## 6. Failure paths

| Situation | Behaviour | Test |
|---|---|---|
| The host dies during `settings set enabled off` | One transaction: the switch and the arming deletes are both applied or both rolled back. If the process dies after the commit but before the hook cleanup, the hooks stay installed for sessions that are no longer armed: the same window as `watchman disarm` today, and the guard hook already reads the arming, so it does nothing for them. | `TestWatchmanSettings_OffDisarmsInOneTx` (failure injected after the arming delete → nothing changed); `TestWatchmanSettingsOff_RunsDisarmCleanup` (cmd) |
| The daemon restarts | Nothing is cached; every actor reads at its next claim. A merge item whose call mark exists settles through `reconcileCalled` or `reconcileOtherCall` whatever the switch now says, because the gate sits after both. | `TestWatchmanMerge_OffAfterCallMarkReconciles`, `TestWatchmanMerge_OffAfterOtherCallReconciles` |
| Merging is turned off between the gate and the call mark | `NoteWatchmanMergeCall` refuses the mark; no `gh` call; the item defers with its card. | `TestWatchmanMerge_OffAtCallMarkMakesNoCall` |
| Merging is off and the owner merges by hand | The next pass's landing check (`inUmbrella` / `ownerLanded`) sees it and settles the item; the drive goes on. | `TestWatchmanMerge_OffOwnerMergedSettles` (PR and umbrella rows) |
| Merging is off, then on again | The deferred item merges on the next pass. | `TestWatchmanMerge_OnAgainMerges` |
| Merging is off, task under an umbrella | The session gets the "do not merge it" line once (idempotent on the item); no merge request. | `TestWatchmanMerge_OffTellsAgentNotToMergeOnce` |
| Merging is off, CI red or conflicting | Fix requests run as with merging on; the card appears only once the PR is green and approved. | `TestWatchmanMerge_OffStillFixesCI` |
| Merging into the umbrella only, task under an umbrella | Lands in the umbrella as today; the umbrella's own PR waits with its card. | `TestWatchmanMerge_UmbrellaModeStopsAtMain` |
| The drive is off | No start, no cap card, one switch card per off-period; on again → the next pass starts. | `TestWatchmanDrive_OffStartsNothingOneCard`, `TestClaimWatchmanStart_SwitchedOff` |
| Relevance is off | No model call, no close, no relevance line; the merge does not wait. | `TestRelevance_OffSkipsProject`, `TestCloseWatchmanLeafForRelevance_OffRefuses` |
| Settings cannot be read | The actor does nothing this pass, logs it once per pass and retries next pass: no start, merge or close. The twin gets the owner's merge line (§3); the project goal keeps its own fail-soft read (#2707). | `TestWatchmanDrive_SettingsReadErrorStartsNothing`, `TestSessionInstructions_SettingsReadErrorOwnerMerges` |
| The phone is offline or the Mac unreachable | The tower command fails; the phone shows the error on the row and keeps the old value. A set is idempotent, so a retry is safe. | Kit `WatchmanSettingsModelTests.testFailedSetRestoresValue` |
| The Mac and the phone edit the same key | The last write wins. The Mac's screen reloads on its next status read; the phone on appear and after each write. | `TestWatchmanSettings_LastWriteWinsPerKey` |
| A workbench is deleted or merged | `ON DELETE CASCADE` removes its rows; a merge keeps the survivor's rows. | `TestWatchmanSettings_CascadeOnWorkbenchDelete`, `workbenchfolders` merge test row |
| The learner fails on one workbench | It writes nothing that pass; the old learned value stays. | `TestPhaseWatchmanProfile_PooledFailureKeepsWindow` |
| Turned off while a twin item is deciding | The arming is gone, so there is no new lease; an item already deciding finishes and races normally (WATCHMAN-02, unchanged). | `TestWatchmanSettings_OffStopsLeasing` |
| Arming an off project | Refused with "Watchman is off on this project"; `--all-running` skips the project and names it. | `TestArmWatchmanSet_RefusesOffWorkbench` |

## 7. CLI and tower interface

- `watchman settings get [--workbench N] --json` returns the effective settings: `{"workbench_id", "enabled", "auto_start_next", "auto_merge", "auto_close_done", "default_criteria", "criteria_asked", "sleep_window", "sleep_window_pinned", "sleep_window_learned", "sources": {key: source}}`. Without `--workbench`, the product values. The keys are pinned by `TestWatchmanSettings_JSONKeysPinned`.
- `watchman settings set (--product | --workbench N) --key K (--value V | --inherit)` is an owner verb. `--inherit` is project only. `--product --key sleep_window --inherit` is Relearn (deletes the pin).
- `watchman profile --key sleep_window set|unpin` becomes a thin alias of the product pin, whatever `--workbench` it names; the Desktop calls keep working until Task 5 moves them. `watchman profile` and `watchman status` (JSON and text, `cmd/watchman.go`) fill `sleep_window` and `sleep_window_pinned` from the product value for every workbench, so `TestWatchmanProfile_JSONKeysPinned`, `TestWatchmanStatus_JSONKeysPinned` and `WatchmanStatusDecodingTests` keep their keys. Their fixtures are rewritten to seed the product row.
- The project goal keeps `watchman instruct --workbench N`.
- Tower commands, registered beside `watchman.undo_relevance` in `inboxfeed/screens.go`:
  - `watchman.settings` (read: product plus one workbench, including the goal);
  - `watchman.settings_set` (one key, or the goal);
  - `watchman.limits` (read-only list).
  `settings_set enabled off` runs the same post-commit disarm cleanup as the CLI (one shared Go function). After them, `make gen-interface` runs, with golden round-trip testdata.

## 8. Screens

Mockup: `docs/design/mockups/watchman-settings/index.html`, rendered as `mockups.png` beside it (Mac product tab, Mac project sections, two iPhone screens). Built with the design kit (`SettingsSection`, `SettingRow`, `.kitSecondary`, `Tone`), then registered as `watchman-settings-*` shots in `DesignShotCatalog` on fixture data (`acme-app`, `beta-api`) and looked at before review.

**Mac, Settings → Watchman** (a new `SettingsTab.watchman`, icon `shield.lefthalf.filled`). The Home tile's anchor `.watchman` opens this tab instead of Profile.
1. *What Watchman may do on its own.* Two toggles and the merge picker (`Off` / `Into the umbrella` / `Into the umbrella and main`), each with one caption line. Footer: "Defaults for every project. A project can set its own in its Agent settings."
2. *Your sleep window.* "23:30–07:15 · learned from your activity" (or "· set by you"), with **Edit** and **Relearn**.
3. *Your hard limits.* The existing `WatchmanLimitsSection`, moved here unchanged.
4. *Projects.* One row per workbench: a state chip (On · Learning 42% · Off · Not started) and "N own settings". **Open** goes to that project's Agent settings; **Start learning** shows for a project not started and not off.

**Mac, Agent settings → Watchman** (new sections on `AgentSettingsScreen`, below "Your instructions"):
1. *Watchman.* **Watchman on this project** toggle (off asks to confirm, §3). Three pickers in the screen's existing picker row: `As in product (On)` / `On` / `Off`, and for merging `As in product (…)` / `Off` / `Into the umbrella` / `Into the umbrella and main`.
2. *Goal for Watchman on this project.* The existing goal editor (#2707), moved from Settings (multi-line, 2000-rune limit, Save).
3. *Default criteria.* One per line, Save; "Not asked yet" until the first hand-over sets them.
4. *Watchman learning.* The progress line, backtest and learned rules (`WatchmanProfileSection` and the backtest block, moved from Settings for this workbench only).

**iPhone.**
- Settings → **Watchman**: the two toggles and the merge picker, the sleep window (tap to edit), the hard limits as a read-only list with "Edit on your Mac".
- Workbench → ⋯ → **Watchman**: on/off (with the same confirmation), three pickers, the goal, the default criteria (a list, one row per criterion), and one learning status line.

Each phone screen uses `WatchmanSettingsModel` (Kit), which reads `watchman.settings` and writes `watchman.settings_set` over the live link.

## 9. Guard and pinned tests touched

| Test | Fails? | Fix |
|---|---|---|
| `TestWATCHMAN04_NothingActsOnUnarmedSession` (`internal/watchmanact/twin_test.go`) | No. The switches only remove actions. | Add rows: armed but switch off → no drive start, no merge call, no close. |
| `TestWATCHMAN01_MergeOnlyThroughGate` | No. The switch gate sits inside the merge step, before the call. | None. |
| `TestWATCHMAN01_HardLimitsDeniedWhileArmed`, `…TwinNeverDecidesHardLimit`, `…TwinDecidesContractChange` | No. The limits are not touched (D6). | None. |
| `TestWATCHMAN02_*`, `TestWATCHMAN03_*`, `TestWATCHMAN05_*`, `TestWATCHMAN06_NoActingImports` | No. The resolver lives in `internal/db`; learning gains only an `enabled` skip. | None. |
| `twin_instructions_test.go` (`sessionInstructions`) | Yes: the signature gains the merge mode. | Callers pass the mode; the existing rows assert today's fact under `all`. New rows for `off` and `umbrella`. |
| Starts tests over the claim outcome switch (`starts.go`) | Yes, where they enumerate outcomes. | Add `WatchmanClaimSwitchedOff`. |
| `TestWatchmanProfile_JSONKeysPinned`, `TestWatchmanStatus_JSONKeysPinned`, `WatchmanStatusDecodingTests` | Keys no; fixtures yes, where they seed the profile row. | Fixtures seed the product row; keys unchanged (§7). |
| `internal/watchman/sleep_test.go`, `status_test.go`, `internal/daemon/watchman_test.go` | Yes, where they read the per-workbench `sleep_window` row. | Rewritten to the product keys; the behaviour asserted (learn, keep the owner's value) is the same, plus the pooled read. |
| `WatchmanCenterTests` (sleep window, goal) | Yes: the CLI calls change. | `settings set --product --key sleep_window`; the goal call is unchanged. |
| `WatchmanSettingsCopyTests` | Yes: copy moves and new strings. | Updated with the moved copy; a new `WatchmanSettingsMockCopyTests` pins the mockup strings. |
| `HomeCenterTests` (Turn On link) | Yes, if it asserts `SettingsTab.profile`. | Asserts `.watchman`. |
| `TestSchemaGolden`, `TestDesktopTestSchema`, `TestAllTablesExist` | Yes: new tables. | Regenerate with `-update`; add the tables. |
| `workbenchfolders` merge table-list test | Yes: a new per-workbench table. | Add the `opDedupe` entry and a row. |
| Interface `gen-interface-check`, `GoldenRoundTripTests` | Yes: new commands. | `make gen-interface` plus testdata. |

**Inventory (owner approval asked in this review).** WATCHMAN-04 gains one sentence, with no relaxation: "A project's settings (`auto_start_next`, `auto_merge`, `auto_close_done`, `enabled`) can only stop an action of an armed scope, never start one; `enabled` off takes back every hand-over of the project." The Changelog gets the dated line: "2026-12-xx — Watchman settings (#2730, spec `docs/superpowers/specs/2026-12-08-watchman-settings-design.md`): WATCHMAN-04 gains the settings sentence; additive, no guard relaxed; `TestWATCHMAN04_NothingActsOnUnarmedSession` gains the switch-off rows." The Owner approval line cites this review's ask.

## 10. Tasks

| Task | What | Depends on | Tests (named above, plus) |
|---|---|---|---|
| 1 | Migration 00222; the db layer: get/set per key with validation, `WatchmanEffectiveSettings`, `enabled` off with disarm in one tx, arm refusal in `ArmWatchmanSet`, claim outcome `WatchmanClaimSwitchedOff`, `NoteWatchmanMergeCall`, the relevance-close re-check; schema mirror, goldens, `workbenchfolders` entry | none | `TestWatchmanSettings_*`, `TestClaimWatchmanStart_SwitchedOff`, `TestArmWatchmanSet_RefusesOffWorkbench`, `TestCloseWatchmanLeafForRelevance_OffRefuses`, `TestAllTablesExist`, goldens |
| 2 | The product sleep window: pooled learner, migration copy, status/profile fill | 1 | sleep/status/daemon tests, `TestPhaseWatchmanProfile_PooledFailureKeepsWindow` |
| 3 | Actor gates: drive (`startForTarget` + card), merge gate and call mark, relevance pass and merge early return, `sessionInstructions` merge mode, learner skip when off | 1 | WATCHMAN-04 rows and every `TestWatchmanMerge_*`, `TestWatchmanDrive_*`, `TestRelevance_OffSkipsProject`, `TestSessionInstructions_*` in §6 |
| 4 | CLI `watchman settings get|set` (owner verb) with the shared disarm cleanup, profile alias; tower commands plus gen-interface | 1 | `TestWatchmanSettings_JSONKeysPinned`, agent-marker refusal, `TestWatchmanSettingsOff_RunsDisarmCleanup`, `TestMCP_NoWatchmanSettingsWrite`, interface goldens |
| 5 | Mac Settings → Watchman tab (product), sections moved, Home anchor | 4 | `WatchmanCenterTests`, `WatchmanSettingsCopyTests`, `HomeCenterTests`, shots |
| 6 | Mac Agent settings → Watchman sections (project, goal editor moved) | 4 | new `WatchmanProjectSettingsTests`, shots |
| 7 | iPhone: `WatchmanSettingsModel` (Kit) plus both screens | 4 | Kit `WatchmanSettingsModelTests`, `make mobile-test` |
| 8 | Docs: `docs/features/watchman.md` section, README summary, guide page, inventory sentence and changelog | 3–7 | `go test ./docs/guide` |

Tasks 2, 3 and 4 can run in parallel lanes after Task 1; Tasks 5, 6 and 7 in parallel after Task 4.

## 11. Out of scope

- Numeric caps as settings (D3).
- An autonomy level (D4).
- A hard limit on an agent's own local merge into an umbrella (§3: an instruction, not a block).
- The orchestrator's own screen (#2731).
- The session's Watchman mode and arming (#2732).
- Per-project hard limits: ask #2226 kept them product-wide.
