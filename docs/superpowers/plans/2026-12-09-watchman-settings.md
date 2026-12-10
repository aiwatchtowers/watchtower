# Watchman project setup — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A project's Watchman is set up in its Watchman tab (card + section, Mac and iPhone), and the owner chooses per project who merges (`auto_merge`: off | umbrella | all).

**Architecture:** One table `watchman_project_settings` read through one resolver in `internal/db`; the merge job gains a gate right before the merge that defers the item with an owner-merge card instead of merging; owner gestures (Save, I merged it, Settle anyway) are conditional writes served by the leased merge pass.

**Tech Stack:** Go 1.26 (`internal/db`, `internal/watchman`, `internal/watchmanact`, `cmd`, tower commands), SwiftUI (Desktop design kit, `WatchtowerKit`, `WatchtowerMobile`).

**Spec:** `docs/superpowers/specs/2026-12-08-watchman-settings-design.md` (approved, ask #2312). Every task's implementer reads the spec sections named in its brief.

## Global Constraints

- Branch: task branches off `feature/watchman-v2`, merged into it locally after the full local CI; never into main.
- Migration number **00222** (00223 is #2731's, 00224 is #2732's).
- `auto_merge` values exactly `off` | `umbrella` | `all`; missing row = `all`; unknown stored value = `off`.
- `ownerMergeDefer` = 10 min. Owner-merge columns: `owner_merge_since`, `owner_merge_card` (JSON `pr`, `base`, `branch`, `title`, `has_ci`, `not_landed_at`), `owner_merge_ask` (`check` | `settle` | NULL), `owner_merge_ask_at` (the gesture's token: `wmNanoTime(now)#<16 hex>`, unique per write, equality only); `watchman_extra_limits.added_via` (`chat` | `cli` | NULL).
- Copy is fixed by the spec and the mockup (`docs/design/mockups/watchman-settings/index.html`); tests pin it verbatim: "Merging it into <umbrella> is yours:", "PR #N is approved and green. Merging into <base> is yours on this project.", "approved (this repo has no CI)", "Not in <base> yet", "Settle anyway", "Watchman could not see this merge. Settle it on your word?", "Changed since · undo not applied", "Already a limit · nothing changed", "Now: Watchman merges everything, as before. Pick another and Save to change it.", "Pre-filled from your last project. Skip it and the first hand-over asks. Anything else — tell it in the chat below.", "Skip it and the first hand-over asks. Anything else — tell it in the chat below.", "Off: Watchman does not merge and asks the agent not to.", "The owner merges this session's work; the agent does not merge it.", "Merging into <umbrella> is the owner's on this project: do not merge it; the owner will.", outcomes "merged by the owner" and "settled by the owner without a check".
- `internal/watchman` never imports `db`/acting packages (`TestWATCHMAN06_NoActingImports`).
- No write transaction holds a network, `gh`/`git` or sidecar call.
- Inner loop only per task (`go test ./internal/<pkg>`, `make test-swift FILTER=…`, `make kit-test FILTER=…`, `make lint-diff`, `make lint-swift`); the full gate once per target before the umbrella merge.
- Tests never wait on wall-clock: fake clocks (`j.now`, test `Clock`).
- Public repo: fixtures use `acme-web`, `feature/billing`, `example.com`.

## Review Focus

1. **A gate stops a merge mid-ladder and leaves stale state** — a marker from an earlier pass survives a CI-red/conflict/head-moved pass, so the card lies. Pinned by Task 2's `TestWatchmanMerge_MarkerCleared*` (one row per exit path, table-driven over every non-gate exit of `mergePR`/`mergeIntoUmbrella`).
2. **An owner gesture on an item whose pass is running is lost or double-served** — compare-and-clear. Pinned by Task 1's `TestRequestWatchmanOwnerMergeCheck_RaceWithPass` and Task 2's `TestWatchmanMerge_AskServedOnceAcrossPasses`.
3. **An unknown/garbled stored value or a missing workbench row loosens anything** — fail closed everywhere: resolver, `NoteWatchmanMergeCall`, `sessionInstructions`. Pinned by Task 1's `TestWatchmanEffectiveSettings_UnknownValueIsOff`, `TestNoteWatchmanMergeCall_UnknownValueRefused`, Task 2's `TestSessionInstructions_SettingsReadErrorOwnerMerges`.
4. **The Mac card's Save partly lands** (merge choice without goal, or the reverse). Pinned by Task 3's `TestWatchmanSettingsSet_MergeAndGoalOneTx` (goal write forced to fail).
5. **A session agent writes the settings** through its MCP or a CLI run under agent markers. Pinned by Task 3's `TestMCP_NoWatchmanSettingsWrite` and `TestWatchmanSettingsSet_RefusedUnderAgent`, `TestWatchmanMerged_RefusedUnderAgent`.

---

### Task 1: Data, resolver and writers

**Depends on:** none. Merges into `feature/watchman-v2` on its own, ahead of the rest of the target, because #2731 and #2732 build on it: the full gate (see the end) runs on Task 1 alone before that merge and again on the whole target. Notify both (send_to_session 385, 386) once merged.

**Files:**
- Create: `internal/db/migrations/00222_watchman_project_settings.sql`, `internal/db/watchman_project_settings.go`, `internal/db/watchman_project_settings_test.go`, `internal/db/watchman_owner_merge.go`, `internal/db/watchman_owner_merge_test.go`, `internal/watchman/projectsettings.go`, `internal/watchman/projectsettings_test.go`
- Modify: `internal/db/schema.sql`, `internal/db/watchman_items.go` (`WatchmanItem` gains the three columns; `AddWatchmanExtraLimit` gains `via`), `internal/db/db_test.go` (`TestAllTablesExist`), goldens (`go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`), `internal/workbenchfolders/merge.go` (+ test)

**Interfaces — Produces:**
- `watchman.ProjectSettingKeys map[string][]string` (`"auto_merge": {"off","umbrella","all"}`); `watchman.ValidProjectSetting(key, value string) error`; `watchman.IsLoosening(key, from, to string) bool` (order off < umbrella < all; `""` = no row = `all`; an unknown `to` is loosening, an unknown `from` reads as `off`).
- `type db.WatchmanSetting struct { Value, Source string }` (`Source`: `project` | `default`)
- `type db.WatchmanSettings struct { Values map[string]WatchmanSetting; LastSaved string; Armed bool; PreFill string; PreFillHint string }`
- `db.WatchmanEffectiveSettings(q Querier, workbenchID int64) (WatchmanSettings, error)` — no projects row → `ErrWorkbenchNotFound`; `PreFill`: `all` + hint "Now: Watchman merges everything, as before. Pick another and Save to change it." when `Armed` and no row; else `LastSaved` (newest `updated_at` row across workbenches) with hint "Pre-filled from your last project. Skip it and the first hand-over asks. Anything else — tell it in the chat below.", else `umbrella` with hint "Skip it and the first hand-over asks. Anything else — tell it in the chat below." (no project saved yet, so no claim about a last project)
- `db.SetWatchmanProjectSetting(q Querier, workbenchID int64, key, value string, now time.Time) (prev string, err error)` — `value == ""` deletes the row; read + write in one tx (`q`'s own `*sql.Tx`, else `WithTx`); `updated_at = wmNanoTime(now)` (fixed-width nanoseconds); validates through `watchman.ValidProjectSetting`.
- `db.SetWatchmanProjectSettingIf(q Querier, workbenchID int64, key, expect, value string, now time.Time) (applied bool, err error)`
- `type db.MergeCallResult int` with `MergeCallMarked`, `MergeCallLeaseLost`, `MergeCallRefused`; `(*DB).NoteWatchmanMergeCall(item int64, lease time.Time, mark string, allowed []string) (MergeCallResult, error)` — one `UPDATE … WHERE` lease holds and `COALESCE((SELECT value …), 'all') IN (allowed)`; a 0-row result is disambiguated by re-reading the lease.
- `type db.OwnerMergeCard struct { PR int; Base, Branch, Title string; HasCI bool; NotLandedAt string }` (JSON tags `pr`, `base`, `branch`, `title`, `has_ci`, `not_landed_at,omitempty`)
- `db.OwnerMergeAsk{Ask, At string}` — the gesture token a pass reads (`WatchmanItem.OwnerMergeAsk`; zero = none) and hands back as `served`; compared in SQL by `ownerMergeAskIs` = `(owner_merge_ask = ? AND COALESCE(owner_merge_ask_at,'') = ?)`.
- `(*DB).NoteWatchmanOwnerMerge(item int64, lease time.Time, card OwnerMergeCard, served OwnerMergeAsk, notBefore, now time.Time) (first bool, ok bool, err error)` — sets the marker (at `now`) only if NULL (`first` = it was NULL, for the once-only agent line), rewrites the card's facts but keeps the stored `not_landed_at` when the old card decodes whole (it is only dropped with the marker, by `ClearWatchmanOwnerMerge`, which every off-gate exit runs), defers to `notBefore` — or to `now` when a stored gesture is not `served`.
- `(*DB).ClearWatchmanOwnerMerge(item int64, lease time.Time) (bool, error)` — clears marker, card and the gesture (all four columns); callers fold it into their own state write where one exists (see Task 2).
- `(*DB).NoteWatchmanOwnerMergeNotLanded(item int64, lease, at time.Time, served OwnerMergeAsk) (bool, error)` — sets `not_landed_at` (a garbled card becomes `{not_landed_at}`), clears ask + token only when they still equal `served`.
- `(*DB).RequestWatchmanOwnerMergeCheck(item int64, ask string, now time.Time) (bool, error)` — `ask` ∈ {`check`,`settle`}; `UPDATE … SET owner_merge_ask=?, owner_merge_ask_at=<new token>, not_before=now WHERE id=? AND state IN ('queued','deciding') AND owner_merge_since IS NOT NULL` (a pass holds the item in `deciding`; its own writes clear only the token it read, so a gesture made mid-pass stays for the next pass; every lease-holding write that sets `not_before` (defer, not-landed, owner-merge stamp) uses `CASE WHEN owner_merge_ask IS NOT NULL AND NOT ownerMergeAskIs(served) THEN <now> ELSE ? END`, so a new gesture is not pushed back 10 min) and, for `settle`, `json_valid(owner_merge_card) AND json_extract(owner_merge_card,'$.pr')=0 AND json_extract(owner_merge_card,'$.not_landed_at') IS NOT NULL`.
- `(*DB).AddWatchmanExtraLimit(kind, pattern, via string) (id int64, created bool, err error)`; `WatchmanExtraLimit` gains `AddedVia string`.
- `db.WatchmanMergedByOwner = "merged by the owner"`, `db.WatchmanSettledByOwner = "settled by the owner without a check"`; the Watchman-merge filter in `watchman_autofinish.go` (today `rationale != WatchmanMergedBySomeoneElse`, line ~748) excludes all three owner rationales, so an owner merge stays the owner's precedent (WATCHMAN-03).
- `workbenchfolders`: a pre-step in `Merge` writing the stricter `auto_merge` onto `into`, then the table row `{table: "watchman_project_settings", column: "workbench_id", op: opDedupe}`.

- [ ] **Step 1: Write the failing tests** — `TestIsLoosening_AllPairs` (table over all 4×4 pairs incl. `""` and `"bogus"`: off→umbrella true, all→off false, x→bogus true); `TestWatchmanEffectiveSettings_UnknownValueIsOff` (stored `"bogus"` → `Value "off"`, `Source "project"`); `TestWatchmanEffectiveSettings_DefaultAll`; `TestWatchmanEffectiveSettings_PreFillArmed` (armed session, no row → `PreFill "all"`, hint "Now: Watchman merges everything, as before. Pick another and Save to change it."); `TestWatchmanEffectiveSettings_PreFillLastSaved` (bench A saved `off` later than bench B `all` → C's `PreFill "off"` with the "last project" hint; none saved → `umbrella` with the hint that names no last project); `TestSetWatchmanProjectSetting_PrevAndUndo` (first write prev `""`; undo with `""` deletes, `Source` back to `default`); `TestSetWatchmanProjectSetting_RejectsUnknown` (key `foo`, value `maybe` → error, nothing stored); `TestSetWatchmanProjectSettingIf_StaleRefused` (expect `off`, current `umbrella` → `applied false`, row unchanged); `TestWatchmanSettings_LastWriteWinsPerKey`; `TestWatchmanSettings_CascadeOnWorkbenchDelete`; `TestNoteWatchmanMergeCall_LeaseLostVsRefused` (wrong lease → `LeaseLost`; `off` with allowed `{all}` → `Refused`, `error` column untouched; `all` → `Marked`); `TestNoteWatchmanMergeCall_UnknownValueRefused`; `TestNoteWatchmanOwnerMerge_StoresCardFacts` (all five fields round-trip, `has_ci false` kept; second call `first false`; `ClearWatchmanOwnerMerge` nulls marker and card); `TestRequestWatchmanOwnerMergeCheck_RaceWithPass` (gesture `check` while the pass holds the lease → stored; pass's `NoteWatchmanOwnerMergeNotLanded(…, served "")` leaves it; served `check` clears it; a second gesture after the clear is stored again); `TestRequestWatchmanOwnerMergeCheck_RefusedWithoutMarker`; `TestRequestWatchmanOwnerMergeCheck_SettleOnlyFailedTask` (pr 7 → refused; pr 0 without `not_landed_at` → refused; pr 0 with it → ok); `TestAddWatchmanExtraLimit_CreatedAndVia` (second add of same kind+pattern → same id, `created false`, `added_via` of the first kept); `TestMergeWorkbench_WatchmanSettingsStricterWins` (from `off`, into `all` → into `off`; from `all`, into `umbrella` → `umbrella`; only one side has a row → that row's value survives if stricter than the other's default `all`); `TestWATCHMAN03_OwnerMergeRationalesAreOwners` (items settled with each of `merged by someone else`, `merged by the owner`, `settled by the owner without a check` are absent from Watchman's merges and present as owner precedents; a plain `merged` stays Watchman's); `TestNoteWatchmanOwnerMerge_KeepsNotLandedAcrossPasses` (card with `not_landed_at` rewritten by a second `NoteWatchmanOwnerMerge` → `not_landed_at` kept; `ClearWatchmanOwnerMerge` drops it); `TestRequestWatchmanOwnerMergeCheck_DuringPass` (item `deciding` with a live lease → stored); the pass's following `NoteWatchmanOwnerMerge(…, notBefore = now+10m)` leaves `not_before` at the gesture's now); `TestAllTablesExist` gains the table.
- [ ] **Step 2: Run** `go test ./internal/db ./internal/watchman ./internal/workbenchfolders` — Expected: FAIL (undefined names, missing table).
- [ ] **Step 3: Write the migration** exactly as spec §4 (table + three `watchman_items` columns + `added_via`), `-- +goose Down` drops them (SQLite ≥3.35 `DROP COLUMN`). Mirror into `schema.sql`; regenerate goldens with `-update`.
- [ ] **Step 4: Implement** the `watchman` and `db` functions above (the order and fail-closed rules are in the Interfaces block). Update every `AddWatchmanExtraLimit` caller to pass `"cli"` (the CLI moves to `AddOwnerLimit` in Task 3).
- [ ] **Step 5: Run** `go test ./internal/db ./internal/watchman ./internal/workbenchfolders`, then `go test ./cmd -run 'Limit'`, and `make lint-diff` — Expected: PASS, no new issues.
- [ ] **Step 6: Commit** `feat(watchman): project settings table, resolver and owner-merge writers (#2730)`.

---

### Task 2: The merge gate and the twin's merge line

**Depends on:** Task 1. Runs in parallel with Task 3.

**Files:**
- Create: `internal/watchmanact/merge_owner.go` (gate, card building, the "do not merge" line, serving the ask, content landing check), `internal/watchmanact/merge_owner_test.go`
- Modify: `internal/watchmanact/merge.go` (`mergePR` ~640–850, `mergeIntoUmbrella` 550, `inUmbrella` 592, every exit that records a new state clears the marker), `internal/watchmanact/twin.go` (`sessionInstructions` 704, its caller in `LiveDecide`), `internal/watchmanact/twin_instructions_test.go`, `internal/watchmanact/watchman04_test.go` (or wherever `TestWATCHMAN04_NothingActsOnUnarmedSession` lives: new `off` rows)

**Interfaces:**
- Consumes: Task 1's `WatchmanEffectiveSettings`, `NoteWatchmanMergeCall`, `NoteWatchmanOwnerMerge`, `ClearWatchmanOwnerMerge`, `NoteWatchmanOwnerMergeNotLanded`, `OwnerMergeCard`, `WatchmanItem.OwnerMergeSince/OwnerMergeCard/OwnerMergeAsk`.
- Produces (package-private): `const ownerMergeDefer = 10 * time.Minute`; `func (c mergeCase) allowedModes() []string` (task into umbrella → `{umbrella, all}`, else `{all}`); `func (j *job) ownerMerges(ctx, p mergePlace) (stop bool)` — reads the mode, on a read error `deferFor` without spending an attempt and logs once; `func (j *job) stopForOwner(ctx, p mergePlace, pr *PRInfo)` — writes the card, sends the agent line on `first`; `func landedByContent(ctx, run RunFunc, dir, umbrellaRef, head string) (bool, error)` (`git merge-tree --write-tree <umbrellaRef> <head>` == `git rev-parse <umbrellaRef>^{tree}`); `func mergeModeFor(ctx, it db.WatchmanItem) (string, error)` shared by the gate and `LiveDecide`; `sessionInstructions(project, target, session string, watchmanMerges bool) string`.

- [ ] **Step 1: Write the failing tests** — all `TestWatchmanMerge_*` rows of spec §6 on the existing fake `RunFunc`/`gh` harness of `merge_test.go`: `OffAfterCallMarkReconciles`, `OffAfterOtherCallReconciles`, `OffAtCallMarkMakesNoCall` (setting flipped between gate and mark via a hook in the fake → no `gh pr merge` in the recorded calls, item deferred, card present), `OnAgainMidWaitNoSecondLine`, `OffNoCIDefersNotParks`, `OffOwnerMergedSettles` (PR row: PR state merged → outcome "merged by the owner", no call mark; umbrella row: head ancestor of `origin/feature/billing`), `OnAgainMerges`, `OffTellsAgentNotToMergeOnce` (two passes → exactly one message "Merging into feature/billing is the owner's on this project: do not merge it; the owner will.", no `fix_head`), `OffStillFixesCI`, `UmbrellaModeStopsAtMain`, `SettingsReadErrorMergesNothing` (attempts unchanged), `OwnerSquashLandsByContent` (real temp git repo, squash commit on the umbrella → settles), `MarkerClearedWhenCIRed`, `MarkerClearedWhenConflict`, `MarkerClearedOnSwitchBack`, `MarkerClearedWhenHeadMoved`, `SettleAnywayWithoutCheck` (ask `settle`, pr 0, `not_landed_at` set → outcome "settled by the owner without a check", no git call), `SettleRefusedByPassOnPR` (row forced into the DB bypassing the writer → pass ignores it, clears the ask), `AskServedOnceAcrossPasses`, `NotLandedSurvivesNextPass` (check fails, next timed pass rewrites the card → `not_landed_at` still set, Settle anyway still accepted and served), `OwnerMergeIsOwnersPrecedent` (WATCHMAN-03: after an owner-merged settle the precedent list has it as the owner's, no call mark), `NotLandedChangesNothing` (ask `check`, nothing found → `not_landed_at` set, ask cleared, status still queued, no other column changed); `TestSessionInstructions_*`: `off` → owner line, `umbrella` with umbrella base → fact line, `umbrella` with main base → owner line, `all` → fact line, `SettingsReadErrorOwnerMerges`; `TestWATCHMAN04_NothingActsOnUnarmedSession` gains "armed but `off` → no merge call". Card copy: `TestOwnerMergeCard_*` builds `OwnerMergeCard` for a PR with and without CI and for a task (pr 0, base `feature/billing`, branch `wt/42-x`).
- [ ] **Step 2: Run** `go test ./internal/watchmanact -run 'WatchmanMerge|SessionInstructions|WATCHMAN04|OwnerMergeCard'` — Expected: FAIL.
- [ ] **Step 3: Implement the gate** at the place spec §3 "Where it is checked" names (after the relevance wait, before `requestFix(notInUmbrellaLine)` / the call mark; before `reasonNoCI` in a repo with no CI). Replace the call-mark write at `merge.go:815` with `NoteWatchmanMergeCall(…, p.mergeCase().allowedModes())`: `LeaseLost` → today's `errLeaseLost` path, `Refused` → `stopForOwner`.
- [ ] **Step 4: Serve the ask** at the top of the pass, after the landing checks: `settle` re-checks pr 0 + `not_landed_at` and settles through `finishMerged` with "settled by the owner without a check"; `check` runs the landing check (ancestor OR `landedByContent` for a task, PR state for a PR) — found → settle "merged by the owner", not found → `NoteWatchmanOwnerMergeNotLanded(…, served)`.
- [ ] **Step 5: Clear the marker** in every write that leaves the item off the gate: fold `owner_merge_since = NULL, owner_merge_card = NULL, owner_merge_ask = NULL, owner_merge_ask_at = NULL` into the existing `Defer`/`WaitFix`/`NoteFixRequest`/settle/park updates when `j.it.OwnerMergeSince` is set (one write, no second round-trip); a write there that sets `not_before` uses the token CASE above with `j.it.OwnerMergeAsk` as `served`.
- [ ] **Step 6: The twin's line** — `LiveDecide` reads `mergeModeFor(it)` and the base (umbrella parent → umbrella, else main, via the helper `mergePlaceOf` uses) and passes `watchmanMerges`; a read error passes `false`. Update every `sessionInstructions` caller and the existing rows under `all`.
- [ ] **Step 7: Run** `go test ./internal/watchmanact` and `make lint-diff` — Expected: PASS. Then `go test -race ./internal/watchmanact -run 'WatchmanMerge'` once.
- [ ] **Step 8: Commit** `feat(watchman): auto_merge gate, owner-merge card and the twin's merge line (#2730)`.

---

### Task 3: CLI, owner limits, tower commands

**Depends on:** Task 1. Runs in parallel with Task 2.

**Files:**
- Create: `cmd/watchman_settings.go`, `cmd/watchman_settings_test.go`, `internal/watchmanact/owner_limits.go` (+ test), `internal/watchmanact/settings_commands.go` (+ test), `internal/tower/api/testdata/watchman.settings_set*.json`, `internal/tower/api/testdata/watchman.merged*.json`
- Modify: `cmd/watchman_limits.go` (calls `AddOwnerLimit`/`RemoveOwnerLimit`), `cmd/watchman.go` (registers `settings`, `merged`), `internal/tower/api/*` (request/response types), `internal/tower/commands/commands.go` (registration), `cmd/mcp_test.go`, `internal/inboxfeed/screens_test.go` if its table coverage walks every command; then `make gen-interface`

**Interfaces:**
- Consumes: Task 1's `SetWatchmanProjectSetting`, `WatchmanEffectiveSettings`, `RequestWatchmanOwnerMergeCheck`, `AddWatchmanExtraLimit(kind, pattern, via)`, `SetWatchmanInstructionTx`.
- Produces: `watchmanact.AddOwnerLimit(ctx context.Context, workspace string, d *db.DB, kind, pattern, via string) (id int64, created bool, err error)`; `watchmanact.RemoveOwnerLimit(ctx context.Context, workspace string, d *db.DB, id int64) (bool, error)` (sidecar rewrite after the DB write; a sidecar error is logged and returned as a warning, the change stands); `watchmanact.SaveProjectSetup(d *db.DB, workbenchID int64, autoMerge string, goal *string) (prev map[string]string, err error)` (one `WithTx`: setting + `SetWatchmanInstructionTx`); CLI `watchtower watchman settings get --workbench N --json` → `{"workbench_id","auto_merge","sources":{…},"last_saved":{"auto_merge"},"armed","pre_fill":{"auto_merge","hint"}}`; `watchman settings set --workbench N [--key K (--value V | --inherit)] [--goal TEXT]` (prints previous values); `watchman merged --item N [--anyway]`; tower `watchman.settings_set` `{workbench_id, key?, value?, goal?}` → `{prev}` and `watchman.merged` `{item, anyway}` → `{requested bool}` (both `Grant: permissions`, `Idempotent`; ChangeTables per spec §7).

- [ ] **Step 1: Write the failing tests** — `TestWatchmanSettings_JSONKeysPinned` (exact key set of the `get --json` output); `TestWatchmanSettingsSet_RefusedUnderAgent`, `TestWatchmanMerged_RefusedUnderAgent` (agent marker env set → exit error, nothing written); `TestWatchmanSettingsSet_MergeAndGoalOneTx` (goal write made to fail through a closed-table trigger or an over-long goal the Tx path rejects → neither stored); `TestWatchmanMerged_RefusedWithoutMarker`; `TestWatchmanMerged_AnywayWritesSettle`; `TestAddOwnerLimit_ExistingIsNotCreated`; `TestAddOwnerLimit_RecordsVia` (`chat` stored); `TestAddOwnerLimit_SidecarFailureKeepsLimit` (sidecar dir read-only → row stays, warning returned); `TestWatchmanSettingsSet_NeedsPermissionsGrant` (tower call without the grant → `not_permitted`; with it → stored); `TestWatchmanMergedCommand_Refusals` (tower `anyway` on a PR → refused); `TestMCP_NoWatchmanSettingsWrite` (walks every tool registered for workbench sessions; none names `watchman_project_settings` or `watchman_extra_limits` in its change tables or calls the writers — assert by registry metadata, as the neighbouring MCP guard tests do); existing `cmd` limits tests keep their output.
- [ ] **Step 2: Run** `go test ./cmd -run 'WatchmanSettings|WatchmanMerged|MCP_NoWatchman|Limits'` and, as a separate command, `go test ./internal/watchmanact -run 'OwnerLimit|SettingsSet|MergedCommand'` — Expected: FAIL.
- [ ] **Step 3: Implement** the functions and verbs above; the CLI verbs use `refuseUnderAgent` like `arm`/`limits`; tower commands live in `internal/watchmanact`, registered from `internal/tower/commands`.
- [ ] **Step 4: Run** `make gen-interface`, add golden testdata, then `make gen-interface-check` and `make interface-test FILTER=GoldenRoundTripTests` — Expected: clean, PASS.
- [ ] **Step 5: Run** `go test ./internal/watchmanact ./internal/tower/... ./internal/inboxfeed`, then `go test ./cmd -run 'Watchman|MCP'` (packages before any `-run`; a flag ends the package list), and `make lint-diff` — Expected: PASS.
- [ ] **Step 6: Commit** `feat(watchman): settings and merged verbs, owner limits, tower commands (#2730)`.

---

### Task 4: Mac — setup card, Watchman section, Home route

**Depends on:** Task 3 and Task 5's Step 0 (Go: `learning_line`). Runs in parallel with the rest of Task 5.

**Files:**
- Create: `WatchtowerDesktop/Sources/Views/Watchman/WatchmanProjectSetupCard.swift`, `WatchtowerDesktop/Sources/Views/Watchman/WatchmanProjectSettingsSection.swift`, `WatchtowerDesktop/Sources/WatchtowerCore/Services/WatchmanProjectSetupModel.swift` (GRDB read of rows + one `settings get --json` run on open; Save/`merged` through the CLI runner), `WatchtowerDesktop/Tests/Core/WatchmanSetupCopyTests.swift`, `WatchtowerDesktop/Tests/Core/WatchmanProjectSetupModelTests.swift`
- Modify: `WatchtowerDesktop/Sources/Views/Settings/ProfileSettings.swift` (Watchman section removed), move `WatchmanProfileSection` pieces (backtest, learned rules Edit/Unpin, Start learning; no sleep window) under `Views/Watchman/`, delete `WatchmanSettingsSection.swift`/`WatchmanSettingsEditing.swift` parts that only served Profile, `WatchtowerCore/Models/Home.swift` + its Turn On handler (route to the most recently used workbench's Watchman tab via #2731's route; with no workbench at all, to the Workbenches screen where one is created), `DesignShotCatalog` (`watchman-setup-card`, `watchman-setup-card-armed`, `watchman-setup-section`), `WatchmanSettingsCopyTests`, `WatchmanCenterTests`, `HomeCenterTests`

**Interfaces:**
- Consumes: CLI `watchman settings get|set`, `watchman limits remove`, `watchman merged`, `watchman instruct --workbench` (Task 3); #2731's Watchman-tab route (ask #385 for its exact name before Step 3 if it is not in the umbrella yet).
- Produces: `WatchmanProjectSetupCard(workbenchID: Int64)` and `WatchmanProjectSettingsSection(workbenchID: Int64)` — public SwiftUI views #2731 mounts; `WatchmanProjectSetupModel.needsSetup: Bool` (`auto_merge` source is `default`).

- [ ] **Step 1: Write the failing tests** — `WatchmanSetupCopyTests` pins every mockup string of the card and the section (Global Constraints list) and `testArmedProjectPrefillsAll` (model fed `pre_fill {all, "Now: Watchman merges everything, as before. Pick another and Save to change it."}` → picker `all`, hint shown); `WatchmanProjectSetupModelTests`: `testSaveRunsOneSetCall` (one CLI invocation with `--key auto_merge --value …`; `--goal` only when the goal field differs from the goal loaded on open, which pre-fills the field), `testSaveKeepsUntouchedGoal` (project with goal "Ship billing" → Save without touching the field sends no `--goal`, goal stays), `testSaveFailureKeepsCard`, `testNeedsSetupFollowsSource`; `HomeCenterTests` Turn On asserts the Watchman-tab route, not `SettingsTab.profile`, and `testTurnOnWithoutWorkbenchOpensWorkbenches`; `HomeViewTests` (lines ~649/657, the `.watchmanSettings` link) updated if the link case is renamed; `WatchmanCenterTests`/`WatchmanSettingsCopyTests` rewritten for the new views.
- [ ] **Step 2: Run** `make test-swift FILTER='WatchmanSetupCopyTests|WatchmanProjectSetupModelTests|HomeCenterTests|HomeViewTests|WatchmanCenterTests'` — Expected: FAIL.
- [ ] **Step 3: Implement** the model and views from the design kit (`SettingsSection`/`SettingRow`, segmented picker), matching `docs/design/mockups/watchman-settings/index.html` screens 1 and 3; register the shots.
- [ ] **Step 4: Run** the filter above, `make lint-swift`, `make desktop-shots DESKTOP_SHOTS=/private/tmp/…/shots` and look at the three shots against the mockup — Expected: PASS, shots match.
- [ ] **Step 5: Commit** `feat(desktop): Watchman project setup card and section; Profile section removed (#2730)`.

---

### Task 5: iPhone — hub route, model, card, section

**Depends on:** Task 3. Runs in parallel with Task 4. The read comes from #2731's slice `orchestrator_setup` (record `orchestrator_setup-<workbench id>`; `goal` at the top level, the rest under `watchman`); if it is not in the umbrella yet, the model reads through a protocol and the tests use a fake.

**Files:**
- Create (Go, the route): `internal/hub/actions/handlers/watchman.go`, `internal/hub/actions/handlers/watchman_test.go`
- Modify (Go, the route): the handler registration and nudge list (`handlers/deps.go`, `handlers/nudge.go`), `WatchtowerKit/Sources/WatchtowerSync/Relay/ActionEffectKinds.swift`, and every guard that lists the action kinds (grep `inbox_act`)
- Create: `WatchtowerKit/Sources/WatchtowerKit/Models/WatchmanSettingsModel.swift`, `WatchtowerKit/Tests/WatchtowerKitTests/WatchmanSettingsModelTests.swift`, `WatchtowerMobile/Sources/Features/Workbench/WatchmanSetupCardView.swift`, `WatchtowerMobile/Sources/Features/Workbench/WatchmanSettingsView.swift`
- Modify: the workbench's Watchman segment (mount point agreed with #385), `WatchtowerMobile/project.yml` only if new files need it (then `make mobile-gen`)

**Interfaces:**
- Consumes: tower `watchman.settings_set`, `watchman.merged` (generated Swift from Task 3); #2731's `orchestrator.setup` payload (settings with sources, `pre_fill`, `armed`, goal, limits, learning line).
- Consumes (route): `tower.Origin.Grants []string` from Task 3; the hub store's device row (`PermissionsAllowed`, `ChatAllowed`).
- Produces (route, shared with #2731): one action kind `watchman_act`, params `{command, params}`, modelled on `inbox_act`. A closed table maps command → `{grant, idempotent}`; a command outside it is refused and never reaches the tower. Grants the table can name: `permissions`, `chat`. The grant is read from the device row at call time and passed on in `Origin.Grants`. Idempotency goes through `KindOptions.NonIdempotentFor`. Rows here: `watchman.settings_set` and `watchman.merged`, both `permissions`, both idempotent. #2731 adds its `orchestrator.*` rows after this merges.
- Produces (Go, for the Mac and #2731's slice): `watchman.LearningLine(d *db.DB, workbenchID int64) (string, error)` in `internal/watchman/learning_line.go`, also printed as `learning_line` by `watchman settings get --json`. Database reads only, no git. Texts, first match wins: Watchman not on → "Not learning on this project yet"; still learning → "Learning… 340 of 1 850" (written capped at the estimate; "Learning…" with no estimate); a finished backtest with scored decisions → "Agrees with you on 86% · backtest 6 Dec" (sum of `Agree` over sum of `Total` of the latest done run, local date); otherwise "Learned 1 850 decisions".
- Produces: `WatchmanSettingsModel` (`@Observable`): `autoMerge`, `preFill`, `hint`, `goal`, `limits` (read-only), `learningLine`, `save()`, `setAutoMerge(_:)`, `error`.

- [ ] **Step 0: The Go part, test first** — `TestWatchmanLearningLine` (table: each text above, plus a done run with `Total` 0, and a newer failed run that leaves the last done one standing) and the new key in `TestWatchmanSettings_JSONKeysPinned`; commit `feat(watchman): one learning line for the Mac and the phone (#2730)`. Then `RequestWatchmanOwnerMergeCheck` refuses a gesture on an item whose session or target is no longer handed to Watchman (it would never be served): `TestRequestWatchmanOwnerMergeCheck_DisarmedRefused`, nothing written. Then the hub route, `watchman_test.go`: `TestWatchmanAct_SettingsSetReachesTower` (a device with the grant saves; the row is in the DB), `TestWatchmanAct_NoGrantRefused` (`device_not_allowed`, nothing written), `TestWatchmanAct_GrantReadAtCallTime` (a grant revoked between two calls refuses the second), `TestWatchmanAct_UnknownCommandRefused`, `TestWatchmanAct_ChatGrantIsNotPermissions` (a device with only `chat` cannot run a `permissions` command), `TestWatchmanAct_DeviceReadErrorFailsClosed`, `TestWatchmanAct_RedeliveryWritesOnce`, `TestWatchmanAct_RevokedReplayGetsNoResult` (a device whose grant was revoked replays an old request id: refused, the stored `prev` with the old goal is not returned), `TestWatchmanAct_MobilePolicyOff`. Run `go test ./internal/hub/actions/... ./internal/hub` — Expected: FAIL, then PASS after the handler. Commit `feat(hub): watchman_act, the phone's route to Watchman commands (#2730)`.
- [ ] **Step 1: Write the failing tests** — `WatchmanSettingsModelTests`: `testFailedSetRestoresValue` (fake transport throws → `autoMerge` back to the old value, `error` set), `testNotPermittedShowsReason`, `testArmedPreFill` (setup payload `armed true`, `pre_fill all` → card picker `all` with "Now: Watchman merges everything, as before. Pick another and Save to change it."), `testSaveSendsMergeAndGoal`, `testSaveKeepsUntouchedGoal` (the goal field is pre-filled from `orchestrator.setup`; an untouched field sends no goal).
- [ ] **Step 2: Run** `make kit-test FILTER=WatchmanSettingsModelTests` — Expected: FAIL.
- [ ] **Step 3: Implement** the model and both views (mockup screen 4: limits read-only with "Remove on the Mac", one learning line).
- [ ] **Step 4: Run** `make kit-test FILTER=WatchmanSettingsModelTests`, `make mobile-build`, `make mobile-test MOBILE_FILTER=Watchman`, `make lint-swift` — Expected: PASS.
- [ ] **Step 5: Commit** `feat(mobile): Watchman setup card and section on the iPhone (#2730)`.

---

### Task 6: Docs and inventory

**Depends on:** Tasks 2–5.

**Files:**
- Modify: `docs/features/watchman.md` (new "Project setup" section: `auto_merge`, the gate, owner-merge card, gestures, the CLI verbs and tower commands), `docs/features/README.md` (summary line: migration 00222, the verbs, the commands), `docs/guide/features/watchman.md` and `docs/guide/features/watchman-finish.md` (both send the owner to Settings → Profile → Watchman today; point them at the workbench's Watchman tab) per `docs/guide/WRITING.md` (8 KB cap), `docs/inventory/watchman.md` (WATCHMAN-04 sentence, WATCHMAN-01 add path, merge exception note; WATCHMAN-03 lists its new guard `TestWATCHMAN03_OwnerMergeRationalesAreOwners` and WATCHMAN-04 its new `off` rows; changelog line — spec §9, additive only)

- [ ] **Step 1: Edit** the four files with the exact inventory sentences of spec §9.
- [ ] **Step 2: Run** `go test ./docs/guide` — Expected: PASS.
- [ ] **Step 3: Commit** `docs(watchman): project setup, auto_merge and the owner-merge card (#2730)`.

---

## Target gate (controller, once, before merging #2730 into `feature/watchman-v2`)

`make test`, `make test-swift`, `make lint-all`, `make mobile-test`, `go test ./cmd/...`, `scripts/leak-check.sh`, and every other job in `.github/workflows/*.yml` by its local command; a job that cannot run locally is named in the report.
