# Watchman v2 — settings for the product and for each project

**Target:** #2730 (umbrella #2729 "Watchman v2"). **Umbrella branch:** `feature/watchman-v2`.
**Status:** draft for review. **Siblings:** #2731 (the orchestrator interface), #2732 (Watchman mode inside a session).

## 1. Problem

Today every Watchman setting lives in one place, Settings → Profile → Watchman (`WatchmanSettingsSection`). That page mixes three kinds of thing:

- **Per-project data:** learning, the backtest and the learned rules, per workbench.
- **Data about the owner:** the sleep window. It is learned and stored per workbench (`watchman_profile` key `sleep_window`), though it describes the owner, not the project.
- **Global data:** the owner's hard limits (`watchman_extra_limits`).

What Watchman may do on its own is hard-coded and always on:
- starting the next task of a handed target (the drive);
- merging approved PRs into the umbrella or main (the merge step);
- closing a task that main already holds (relevance).

The owner cannot turn any of these off, for one project or for all of them. A project also has no instruction of its own for Watchman: only sessions and targets have one (`watchman_instructions`).

## 2. Decisions

| # | Decision | Source |
|---|---|---|
| D1 | **Product level** (Settings → a new **Watchman** tab) holds the hard limits, the sleep window and the defaults of the project switches. **Project level** (a Watchman section on the workbench's Agent settings screen) holds on/off, learning, backtest, learned rules, a project instruction and the switches. | ask #2226 "split" |
| D2 | A project inherits per key: each switch is **As in product (On/Off)**, **On** or **Off**. | ask #2226 "inherit" |
| D3 | Three switches become settings: **Start the next task** (drive), **Merge approved work** (merge step into the umbrella or main, one switch for both), **Close tasks already done** (relevance). The numeric caps (10 starts a day, 3 pings, 3 fix requests, 3 review rounds, 10 relevance checks a pass) stay constants. | ask #2226 "knobs" |
| D4 | The switches are separate toggles, not one autonomy level. | ask #2226 "level" |
| D5 | The defaults keep today's behaviour: with no row stored, every switch is On, and the project is On once learning has started. An upgrade changes nothing. | this spec (no new behaviour without an owner action) |
| D6 | The hard limits do not move: `watchman_extra_limits` and `watchman.CheckLimits(extra)` keep their input. #2731's orchestrator reads them as today. | agreed with #385 |
| D7 | Arming, the session and target instructions, and any session view stay with #2732. #2731 links to the project settings (`vm.openAgentSettingsScreen`) and owns no switch. | agreed with #385 and #386 |
| D8 | The sleep window becomes one product value, learned from the owner's activity across all learned workbenches. An owner-set value always wins over a learned one. | follows D1 |
| D9 | The phone gets both screens. It can edit the switches, on/off, the project instruction and the sleep window. Learning, the backtest and the learned rules are shown as one status line, and the hard limits are read-only. Removing a limit stays a Mac action, so a tap on the phone cannot loosen a guard. | this spec, from the proposal accepted in ask #2226 |
| D10 | Migration **00218** is this target's; #2731 has 00219, #2732 has 00220. | agreed with #385 and #386 |
| D11 | The project's **default criteria** for Watchman mode (#2732; the owner in ask #2228: "asks the first time and remembers") live here as the project key `default_criteria`: a JSON array of strings; no row means never asked. #2732's hand-over sheet asks and writes it through this writer (`watchman.settings_set`); the project screen shows and edits it. #2732 drops its own PR/umbrella/main finish line: that is `auto_merge`, with the base taken from the target's branch. | agreed with #386 |

## 3. What each switch does when Off

The check sits where the action is claimed, so a switch turned off mid-way stops the next action, never one already issued.

| Switch (key) | Off means | Where it is checked | What the owner sees |
|---|---|---|---|
| Start the next task (`auto_start_next`) | The drive starts no session on the next leaf and no umbrella session. Fix sessions and the stall restart are not the drive and keep working: they finish work already started. | Inside `claimWatchmanStart`'s statement for cause `drive` (the same statement that re-checks the arming). | Journal: one drive card per target, "Starting the next task is off on this project". Written once, like the drive's park card. |
| Merge approved work (`auto_merge`) | The merge step does not run `gh pr merge` or the umbrella merge. The item parks with "Merging is yours on this project". | In the transaction that writes the merge-call mark (`WatchmanMergeCallPrefix`) before the `gh` call, and before `mergeIntoUmbrella`. | A merge card waiting for the owner, under **WAITING FOR YOU**. |
| Close tasks already done (`auto_close_done`) | The relevance pass skips the project's tasks: it makes no model call and closes nothing. The merge gate does not wait for a verdict there and skips its obsolete-task park, as when it fails open today. | The relevance pass's list of armed workbenches, plus a re-check inside `CloseWatchmanLeafForRelevance`'s transaction. | Nothing new: the task stays open. |
| Watchman on this project (`enabled`) | Learning stops at its next pass and keeps its data. `watchman arm` is refused for the workbench ("Watchman is off on this project"). Every arming row of the workbench's sessions and targets is deleted in the same transaction as the switch. | The `settings set` transaction. The arm statement checks it too. | The arm control is hidden in sessions (#2732 reads `enabled`). |

The twin's prompt follows the merge switch. `watchmanMergesFact` reads "Watchman merges this session's PR itself …" only when `auto_merge` is in effect. Otherwise the line becomes `The owner merges this session's PR; the agent does not merge it.`, so `watchman.decide` v6 applies its merge exception only when Watchman really merges. The prompt template does not change; only the instruction text it is given does.

The project instruction goes into the same block, first: `Project: <text>`, then `Target:`, `Session:`, then the merge fact. It is read only for an armed item, like the others.

## 4. Data

Migration `00218_watchman_settings.sql` adds two plain tables. There is no rebuild, so existing data is not touched.

```sql
-- The owner's product-wide Watchman settings; a missing row is the default.
CREATE TABLE watchman_product_settings (
    key        TEXT PRIMARY KEY CHECK (key IN ('auto_start_next','auto_merge','auto_close_done','sleep_window')),
    value      TEXT NOT NULL,            -- 'on'|'off'; sleep_window 'HH:MM-HH:MM' or '' (not learned)
    set_by     TEXT NOT NULL CHECK (set_by IN ('owner','learned')),
    updated_at TEXT NOT NULL
);
-- A project's own values; a missing row inherits the product value.
CREATE TABLE watchman_project_settings (
    workbench_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    key          TEXT NOT NULL CHECK (key IN ('enabled','auto_start_next','auto_merge','auto_close_done','instruction','default_criteria')),
    value        TEXT NOT NULL,          -- 'on'|'off'; instruction: trimmed, at most 2000 runes
                                         -- default_criteria: JSON array, at most 20 strings of 300 runes
    updated_at   TEXT NOT NULL,
    PRIMARY KEY (workbench_id, key)
);
```

The migration also copies the old sleep-window rows:
- an owner-pinned `watchman_profile` row `sleep_window` (the newest one, when several workbenches have one) becomes the product row with `set_by='owner'`;
- every `sleep_window` profile row is then deleted.

The learner recomputes the learned value on its next pass. The Down migration drops both tables; the old per-workbench rows are not restored, since the learner writes them again.

Both tables are mirrored in `schema.sql`, added to `TestAllTablesExist`, and the snapshot and the Swift test schema are regenerated.

**Resolver.** `watchman.EffectiveSettings(d, workbenchID) (Settings, error)` returns, per key, `Value` and `Source` (`project` | `product` | `default`). It also returns the product sleep window with its `set_by`, and `DefaultCriteria []string` with `CriteriaAsked bool` (project only, not inherited). One read transaction (`ReadOnly: true`), no cache: every actor reads it when it acts.

## 5. Writers and races

| Data | Writers | Who wins |
|---|---|---|
| `watchman_product_settings` switches | The owner, through `watchman settings set --product` (the Mac via `WatchmanCenter`, the phone via tower command `watchman.settings_set`; both call one db function) | The last write, per key. A write names one key, so the Mac and the phone never undo each other's other keys. |
| `watchman_product_settings.sleep_window` | The owner (as above) and the daemon learner (`UpdateSleepWindow`) | The owner. The learner writes `ON CONFLICT(key) DO UPDATE … WHERE set_by='learned'`, so it never overwrites an owner row. **Relearn** deletes the owner row, and the next pass writes a learned one. |
| `watchman_project_settings` | The owner only (same CLI and tower command, `--workbench N`); #2732's hand-over sheet writes `auto_merge` and `default_criteria` through the same command | The last write, per key. "As in product" deletes the row. |
| `watchman_arming` vs `enabled=off` | `watchman arm` (owner) vs `settings set enabled off` (owner) | Both are `BEGIN IMMEDIATE`. If the switch commits first, the arm statement sees `enabled='off'` and is refused. If the arm commits first, the switch transaction deletes that arming row. |
| A switch vs an actor mid-action | The owner vs the drive, merge and relevance steps | Checked in the claim statement (§3). An action already claimed finishes; a merge already sent to GitHub completes, and its card says so. |

Agents cannot write either table. `watchman settings set` is an owner verb, refused under an AI agent's markers like `arm` and `limits`. The tower command is the phone, which is the owner. No MCP tool writes them. An agent therefore cannot turn its own autonomy up.

## 6. Failure paths

| Situation | Behaviour | Test |
|---|---|---|
| The host dies during `settings set` | One transaction: the switch and the arming deletes are both applied or both rolled back. | `TestWatchmanSettings_OffDisarmsInOneTx` (failure injected after the arming delete → nothing changed) |
| The daemon restarts | Nothing is cached, and every actor reads at its next claim. A merge item whose call mark exists finishes through `reconcileCalled` as today, whatever the switch now says. | `TestWatchmanMerge_OffAfterCallMarkReconciles` |
| Settings cannot be read | The actor does nothing this pass and logs it once per pass, then retries next pass. It fails closed: no start, merge or close. The twin decides without the project instruction, as it does with a session instruction it cannot read. | `TestWatchmanDrive_SettingsReadErrorStartsNothing`, `TestLiveDecide_ProjectInstructionReadError` |
| The phone is offline or the Mac is unreachable | The tower command fails, the phone shows the error on the row and keeps the old value. A set is idempotent, so a retry is safe. | Kit `WatchmanSettingsModelTests.testFailedSetRestoresValue` |
| The Mac and the phone edit the same key | The last write wins. The Mac's screen reloads on its next status read; the phone reloads on appear and after each write. | `TestWatchmanSettings_LastWriteWinsPerKey` |
| A workbench is deleted | `ON DELETE CASCADE` removes its rows. | `TestWatchmanSettings_CascadeOnWorkbenchDelete` |
| The owner set the sleep window and the learner runs | The owner row is kept. | `TestUpdateSleepWindow_KeepsOwnerRow` |
| Turned off while a twin item is deciding | The lease re-checks the arming; the arming is gone, so no new lease. An item already deciding finishes and races normally (WATCHMAN-02, unchanged). | `TestWatchmanSettings_OffStopsLeasing` |

## 7. CLI and tower interface

- `watchman settings get [--workbench N] --json` returns the effective settings: `{"workbench_id", "enabled", "auto_start_next", "auto_merge", "auto_close_done", "instruction", "default_criteria", "criteria_asked", "sleep_window", "sleep_window_set_by", "sources": {key: source}}`. Without `--workbench` it returns the product values. The keys are pinned by `TestWatchmanSettings_JSONKeysPinned`.
- `watchman settings set (--product | --workbench N) --key K (--value V | --inherit)` is an owner verb. `--inherit` is project only. `--value ''` with key `sleep_window` relearns it.
- `watchman profile --key sleep_window set|unpin` becomes a thin alias of the product setting, so the existing Desktop calls keep working until Task 5 moves them. `watchman status --json` keeps `sleep_window` and `sleep_window_pinned` (`pinned` = `set_by='owner'`), so `TestWatchmanStatus_JSONKeysPinned` and `WatchmanStatusDecodingTests` stay green.
- Tower commands, registered beside `watchman.undo_relevance` in `inboxfeed/screens.go`:
  - `watchman.settings` (read: product plus one workbench);
  - `watchman.settings_set` (one key);
  - `watchman.limits` (read-only list).
  After them, `make gen-interface` runs, with golden round-trip testdata.

## 8. Screens

Mockup: `docs/design/mockups/watchman-settings/index.html`, rendered as `mockups.png` beside it (Mac product tab, Mac project section, two iPhone screens). Built with the design kit (`SettingsSection`, `SettingRow`, `.kitSecondary`, `Tone`), then registered as `watchman-settings-*` shots in `DesignShotCatalog` on fixture data (`acme-app`, `beta-api`) and looked at before review.

**Mac, Settings → Watchman** (a new `SettingsTab.watchman`, icon `shield.lefthalf.filled`). The Home tile's anchor `.watchman` opens this tab instead of Profile.
1. *What Watchman may do on its own.* Three toggles with one caption line each. Footer: "Defaults for every project. A project can set its own in its Agent settings."
2. *Your sleep window.* "23:30–07:15 · learned from your activity" (or "· set by you"), with **Edit** and **Relearn**.
3. *Your hard limits.* The existing `WatchmanLimitsSection`, moved here unchanged.
4. *Projects.* One row per workbench: a state chip (On · Learning 42% · Off · Not started) and "N own settings". **Open** goes to that project's Agent settings. **Start learning** appears for a project not started.

**Mac, Agent settings → Watchman** (new sections on `AgentSettingsScreen`, below "Your instructions"):
1. *Watchman.* **Watchman on this project** toggle. Three pickers, `As in product (On)` / `On` / `Off`, using the screen's existing picker row. **Instruction for Watchman on this project** (a multi-line field, 2000-rune limit, Save). **Default criteria** (one per line, Save; "Not asked yet" until the first hand-over sets them).
2. *Watchman learning.* The progress line, backtest and learned rules (`WatchmanProfileSection` and the backtest block, moved from Settings for this workbench only).

**iPhone.**
- Settings → **Watchman**: the three toggles, the sleep window (tap to edit), the hard limits as a read-only list with "Edit on your Mac".
- Workbench → ⋯ → **Watchman**: on/off, three pickers, the instruction, and one learning status line.

Each screen uses `WatchmanSettingsModel`, which reads `watchman.settings` and writes `watchman.settings_set` over the live link.

## 9. Guard and pinned tests touched

| Test | Fails? | Fix |
|---|---|---|
| `TestWATCHMAN04_NothingActsOnUnarmedSession` | No. The switches only remove actions. | Add rows: armed but switch off → no drive start, no merge call, no close. |
| `TestWATCHMAN01_MergeOnlyThroughGate` | No. "Off" parks before the gate. | None. |
| `TestWATCHMAN01_HardLimitsDeniedWhileArmed`, `…TwinNeverDecidesHardLimit`, `…TwinNeverApprovesContractChange` | No. The limits are not touched (D6). | None. |
| `TestWATCHMAN02_*`, `TestWATCHMAN03_*`, `TestWATCHMAN05_*`, `TestWATCHMAN06_NoActingImports` | No. Learning gains only an `enabled` skip, and `internal/watchman` imports nothing acting (the resolver lives there and reads db only). | None. |
| `TestWatchmanProfile_JSONKeysPinned` | No. The `sleep_window` key is kept, now filled from the product value. | None. |
| `TestWatchmanStatus_JSONKeysPinned`, `WatchmanStatusDecodingTests` | No (keys kept, §7). | None. |
| `internal/watchman/sleep_test.go`, `status_test.go`, `internal/daemon/watchman_test.go` | Yes, where they read the per-workbench `sleep_window` profile row. | Rewritten to the product row; the behaviour asserted (learn, keep owner value) is the same. |
| `WatchmanCenterTests` (sleep window unpin/edit) | Yes (the CLI call changes). | Call `settings set --product --key sleep_window`. |
| `WatchmanSettingsCopyTests` | Yes (copy moves and new strings). | Updated with the moved copy. A new `WatchmanSettingsMockCopyTests` pins the mockup strings. |
| `HomeCenterTests` (Turn On link) | Yes, if it asserts `SettingsTab.profile`. | Asserts `.watchman`. |
| `TestSchemaGolden`, `TestDesktopTestSchema`, `TestAllTablesExist` | Yes (new tables). | Regenerate with `-update`; add the tables. |
| Interface `gen-interface-check`, `GoldenRoundTripTests` | Yes (new commands). | `make gen-interface` plus testdata. |

**Inventory:** WATCHMAN-04 gains one sentence and no relaxation: "A project's switches (`auto_start_next`, `auto_merge`, `auto_close_done`, `enabled`) can only stop an action of an armed scope, never start one." Owner approval is requested in this spec's review.

## 10. Tasks

| Task | What | Depends on | Tests (named above, plus) |
|---|---|---|---|
| 1 | Migration 00218, the db layer (get/set per key, `default_criteria` validation, learner upsert, `enabled` off with disarm, arm refusal), schema mirror, goldens | none | `TestWatchmanSettings_*` in `internal/db`, `TestAllTablesExist`, the goldens |
| 2 | `watchman.EffectiveSettings`; product sleep window learned over all learned workbenches; status JSON from it | 1 | `internal/watchman` sleep/status tests |
| 3 | Actor gates: drive claim, merge call mark and umbrella merge, relevance pass and close, merge fact, project instruction line, learning skip when off | 2 | WATCHMAN-04 rows, `TestWatchmanMerge_OffAfterCallMarkReconciles`, `TestWatchmanDrive_SettingsReadErrorStartsNothing`, `TestLiveDecide_ProjectInstruction*` |
| 4 | CLI `watchman settings get|set` (owner verb), profile alias; tower commands plus gen-interface | 2 | `TestWatchmanSettings_JSONKeysPinned`, agent-marker refusal test, interface goldens |
| 5 | Mac Settings → Watchman tab (product), sections moved, Home anchor | 4 | `WatchmanCenterTests`, `WatchmanSettingsCopyTests`, `HomeCenterTests`, shots |
| 6 | Mac Agent settings → Watchman sections (project) | 4 | new `WatchmanProjectSettingsTests`, shots |
| 7 | iPhone: `WatchmanSettingsModel` (Kit) plus both screens | 4 | Kit `WatchmanSettingsModelTests`, `make mobile-test` |
| 8 | Docs: `docs/features/watchman.md` section, README summary, guide page, inventory sentence | 3–7 | `go test ./docs/guide` |

Tasks 5, 6 and 7 can run in parallel lanes after Task 4.

## 11. Out of scope

- Numeric caps as settings (D3).
- An autonomy level (D4).
- The orchestrator's own screen (#2731).
- The session's Watchman mode and arming (#2732).
- Per-project hard limits: ask #2226 kept them product-wide.
