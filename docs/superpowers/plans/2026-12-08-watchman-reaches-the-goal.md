# Watchman reaches the goal — plan

**Spec:** [docs/superpowers/specs/2026-12-08-watchman-reaches-the-goal-design.md](../specs/2026-12-08-watchman-reaches-the-goal-design.md) (approved, ask #2200)
**Umbrella:** `feature/2705-watchman-reaches-goal` (task branches off it, merged back locally; one PR umbrella → main). **Target:** #2705.

Lanes: Task 1 then Task 3 in one lane (both edit `internal/watchmanact/twin_review.go`); Task 2 in a parallel lane.

Every task: TDD; inner loop only (`go test ./internal/<pkg>`, `make test-swift FILTER=…`, `make lint-diff`, `make lint-swift` for Swift); self-review against `docs/review/review-rules.md` before hand-back; tests never wait on wall-clock (fakes/test clock); no `sleep` polling.

## Task 1 — contracts and guard tests are the twin's, with an `owner` choice (#2706)

**Depends on:** none.

Files: `internal/watchmanact/protected.go`, `twin_review.go`, `twin_ask.go`, `answer_map.go`, `merge.go`, `twin.go` (`labelParkReason`); `internal/watchman/asklimit.go` (+ `MentionsContract`), the label prompt and `watchman.decide` in `internal/prompts/defaults.go` (decide → v7); `docs/inventory/watchman.md` (WATCHMAN-01 text, test list, Changelog), `docs/features/watchman.md` (+ its summary line in `docs/features/README.md`).

Steps:
1. Tests first (red): `TestWATCHMAN01_TwinDecidesContractChange` replaces `TestWATCHMAN01_TwinNeverApprovesContractChange` (`twin_review_test.go`): a diff touching `docs/inventory/**`, a diff with a guard-test body edit, and a plan naming `docs/inventory` all reach the model, their situation carries the fact line, `approve` is honoured (round approved / ask approved); the other hard-limit rows still park. `TestWATCHMAN01_MergeOnlyThroughGate`: drop the "protected change" row. `TestAskParkedBy`: inventory cases → not parked. New: `owner` offered only with the fact line (code review, doc review, single-question ask, free-text ask); `owner` → item `parked` with `the goal leaves this to the owner`, an ask answered `Parked for the owner: the goal leaves this to the owner`; `answerFromDecision` never maps `owner` onto an option; an unresolved doc folder → fact line `may edit a behavior contract (inventory unreadable)`, no park.
2. `protectedPlace` returns only `reasonDiffUnchecked`; a new `contractFact(place)` gives the fact line from `ProtectedChange`/`GuardEdit`. `reviewSituation` puts it right after the first line (before the summary, so the clip never drops it).
3. `review_doc`: drop the `ProtectedDoc`/`errDocFolderUnresolved` parks; build the fact line from `ProtectedDoc` (or the unreadable variant) into the item's situation before `decide`.
4. Options: `withOwner(opts []string, fact string) []string` appends `owner` when fact != ""; used for both reviews and `decideQuestion` (`questionOptions`). After `decide`, `j.dec.Choice == "owner"` → `j.park(ctx, reasonGoalLeavesToOwner)` before any mapping.
5. `AskParkedBy`: remove the `inventory` row and `LimitInventory`; move its regex into `watchman.MentionsContract`; `decideQuestion` uses it on `checkText` for the fact line. `labelParkReason` and the label prompt drop "an inventory contract".
6. `merge.go`: remove the protected-change refusal.
7. `watchman.decide` v7: the `owner` choice ("only when the project, target or session goal keeps such changes for the owner"), and the session block's `Project:` line (Task 2 fills it). Version comment in `defaults.go`.
8. Docs: WATCHMAN-01 Observable/Why/guard list + Changelog line `2026-12-08 — contract changes are the twin's (ask #2196)`; `docs/features/watchman.md` and the README summary.

Verify: `go test ./internal/watchmanact ./internal/watchman ./internal/prompts ./cmd -run 'WATCHMAN|Watchman|Protected|AskParkedBy|Prompt'`, `go test ./internal/watchmanact ./internal/watchman ./internal/prompts`, `make lint-diff`.

## Task 2 — project goal (#2707)

**Depends on:** none.

Files: `internal/db/migrations/00218_watchman_workbench_instruction.sql`, `internal/db/schema.sql`, golden + `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift` (`go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`), `internal/db/watchman_instructions.go`, `cmd/watchman_instruct.go`, `internal/watchman/status.go` (+ JSON), `internal/watchmanact/twin.go` (`sessionInstructions`), Swift: `WatchmanInstructionQueries.swift`, `WatchmanCenter.swift`, `Views/Settings/WatchmanSettingsSection.swift` (+ a `WatchmanGoalSection`), `WatchmanSettingsCopy.swift`; docs: `docs/features/watchman.md`, `docs/guide/` Watchman page.

Steps:
1. Migration (follow the `add-migration` skill and `00150_builtin_automations.sql`): rebuild `watchman_instructions` with `scope IN ('session','target','workbench')` in one `BEGIN IMMEDIATE … COMMIT` block, `-- +goose NO TRANSACTION`, foreign keys off/on around it; Down rebuilds without `workbench` and drops its rows. Test: up/down/up on a populated table.
2. DB: `WatchmanSessionInstructions` → `(project, target, session string, err error)`; project = the row `scope='workbench'` of the session's workbench (the session's `workbench_folder_id` → folder's workbench). `PruneWatchmanInstructions` drops workbench rows whose workbench is gone. Tests incl. a session with no workbench row.
3. CLI: `watchman instruct --workbench N` (mutually exclusive with `--session/--target`; owner verb, refused under an agent like the others); `watchman status --json` → each workbench's `instruction`. Tests in `cmd/`.
4. Twin: `sessionInstructions(project, target, session)` renders `Project:` first. Test.
5. Swift: `WatchmanInstructionQueries.workbenchText(_:workbenchID:)` + Core test; `WatchmanCenter.saveGoal(workbench:text:)` (CLI `--text-file -`), error kept on screen; `WatchmanGoalSection` per learned workbench with `SettingsSection`, multi-line field, Save, saved-at line, error text — per the mockup `docs/design/mockups/watchman-goal/goal-section.html` and `docs/design/desktop-style-guide.md`. `make desktop-shots` for the screen.
6. Docs: feature note (scope, CLI, Settings), guide page.

Verify: `go test ./internal/db ./internal/watchmanact ./internal/watchman ./cmd -run 'Watchman|Schema|Migration'`, `go test ./internal/db`, `make test-swift FILTER='WatchmanInstruction|WatchmanCenter|WatchmanSettings'`, `make lint-diff`, `make lint-swift`.

## Task 3 — no silent wait (#2708)

**Depends on:** Task 1 (same files).

Files: `internal/watchmanact/twin_review.go` (park line), `internal/db/watchman_stalls.go` (`WatchmanSessionItemsPending`), `internal/db/testdata/` shared cases, `docs/features/watchman.md`.

Steps:
1. Tests first: the 374 deadlock end to end in `stall_test.go` — a held handover, the session's `review_code` item finished parked, the session stopped `StallAfter` → a ping goes; with the `review_code` item still `queued`/`deciding` → no ping. `watchman_stalls_test.go` SQL rows for the same. Park line tests: a parked `review_code` delivers `Watchman: the review of your changes waits for the owner (<reason>). finish_session passes now — call it, with handover_ask_id for anything left.`; a parked `review_doc` delivers `Watchman: the review of ask #N waits for the owner (<reason>). Keep working on what does not depend on it.`; an unarmed session gets nothing (WATCHMAN-04).
2. `WatchmanSessionItemsPending`: the held-handover clause holds only `AND EXISTS (SELECT 1 FROM watchman_items r WHERE r.session_id = i.session_id AND r.kind = 'review_code' AND r.state IN ('queued','deciding'))`.
3. Park line: in the review park path (code and doc, every reason incl. `owner`), after the item's finish, `Answerer.DeliverLine` with the text above; delivery result logged, never retried (the stall watch is the backstop).
4. Docs: the stall-watch and review sections of `docs/features/watchman.md`.

Verify: `go test ./internal/watchmanact ./internal/db ./internal/tools -run 'Stall|Pending|Handover|Park|WATCHMAN04|Finish'`, `go test ./internal/watchmanact ./internal/db`, `make lint-diff`.

## Phase gate (controller, once)

Full gate on the umbrella before its PR: `make test`, `make test-swift`, `make lint-all`, `go test ./cmd/...`, `scripts/leak-check.sh`, every job of `.github/workflows/*.yml` locally. Then one PR umbrella → main, review (debate-review + codex), merge on green CI.
