# Watchman the Manager — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax.

**Goal:** Watchman reads everything in its workbench, acts in its check-in on armed sessions, learns the tasks at the hand-over and runs up to `parallel_sessions` sessions of a goal at once.

**Architecture:** The Watchman surface row gains reads and three writes, all mounted by name. A check-in keeps origin `watchman`; Go bounds it with a gate (allowed tools, armed-only scope, budget, one call per subject) built from the turn id and the `agent_actions` rows of that turn. The start path counts live sessions inside its claim transaction instead of a yes/no. Plan-reading helpers move to one small package that the goal, the draft and the twin share.

**Tech Stack:** Go (`internal/tools`, `internal/orchestrator`, `internal/watchmanact`, `internal/watchmangoal`, `internal/watchman`, `internal/agentbus`, `internal/db`, `internal/daemon`, `cmd`), five SQL goose migrations, the tower interface generator, Swift (two pickers: WatchtowerCore/Desktop, WatchtowerKit/Mobile).

**Spec:** [docs/superpowers/specs/2026-12-29-watchman-manager-design.md](../specs/2026-12-29-watchman-manager-design.md) (approved, ask #3395; Part 5, ask #3411). Section numbers below (1.1 … 5.8, D1 … D33) are the spec's. Tasks 25–35 are Part 5 and stand in their own section after Task 24.

Umbrella branch: `feature/watchman-manager`. Each lane works in its own worktree on a branch off the umbrella and is merged into it locally. **Phase 0 (controller, before Task 1):** #3907 (`feature/watchman-live-handover`) is in main; merge main into the umbrella; check that 00276 is still the last migration and renumber the table below if not; then check the names this plan takes from #3907, which are not in the umbrella before that merge: `watchmangoal.HandedOverText(goal int64) string` (`handover_note.go`), `db.InsertWatchmanChatNoteTx(tx, conv, text, key) (bool, error)`, `watchmangoal.WriteFeed`, the constant `watchmanFirstCheckin = 5 * time.Minute` and the test `TestChatMessageInserts_AllLink`. Where a name or signature differs, the controller corrects Tasks 14, 15 and 23 in this file before it dispatches them.

## Global Constraints

- A check-in acts only on armed sessions (WATCHMAN-04 text unchanged). The owner's own turn keeps the goal's session tree.
- No tool is added to the Watchman surface beyond the list of spec 1.1. No built-in, folder mount, Quick Connection, connector or `get_action`.
- Only the guard tests in the spec's table "Fail and are rewritten" change, and only to the assertions that table names. Every other guard test stays as it is; if one fails, stop and tell the controller.
- `checkin_every` values: `off | 15m | 30m | 1h | 2h | 3h | 4h | 6h`, default `30m`. `parallel_sessions` values: `1`–`6`, unset reads `3`. `MaxStartsPerDay` = 30. Check-in budget: 10 acting calls. Page size of `session_file`: 400 lines. Caps: 30 commit subjects, 100 files, 20 review comments, 20 claims, 50 leaves in "Under control", 2000 runes per draft source. Limits: `git` 10 s, `gh` 15 s. The `merge:` claim is released after 10 min without a live run.
- Exact refusal texts: "this goal's target is in no workbench"; "the session's folder is gone"; "not handed to Watchman; report it"; "budget of this check-in is spent"; "already done in this check-in". Exact chat lines: "**Under control** · N tasks", "and K more on the board", "**No tasks under the goal** · the session named none".
- Migrations (SQL, plain `ADD COLUMN`/`CREATE TABLE`/`INSERT`/`UPDATE`, no table rebuild), numbers fixed here so lanes do not collide: **00277** Task 4, **00278** Task 16, **00279** Task 9, **00280** Task 14, **00281** Task 21. A task that adds a tool to `orchestrator.WriteTools` seeds that tool's `tool_trust` row in its own migration, so `TestOrchestratorTools_SeedEqualsWriteTools` is green on every task's commit. Each follows the `add-migration` skill: `schema.sql`, `TestAllTablesExist` for a new table, `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`. The controller regenerates the two generated files when two lanes that carry a migration are merged.
- Write transactions stay short: no `git`, `gh`, model call or file read inside one.
- No test waits on real time (fake clock or `testing/synctest`). A test that spawns a process (a stub `git`, `gh`, `claude`) reaps its process group in `t.Cleanup`. A package that makes git repositories calls `gittest.DisableBackgroundGit()` in `TestMain`.
- Task scope checks only: `go test ./internal/<pkg>` of the touched packages, `make lint-diff`; Swift tasks `make test-swift FILTER=…`, `make kit-test FILTER=…`, `make mobile-test MOBILE_FILTER=…` (simulator OS 26.4), `make lint-swift`. The full gate is the controller's, once per lane before its merge. A failed command is not re-run without a change.
- Guard suites every Go task runs besides its own package (filtered): `go test ./cmd -run 'TestAgent04|TestWATCHMAN|TestLIVE01|TestMCP_NoWatchmanSettingsWrite|TestWatchmanTurn'`, `go test ./internal/tools -run 'TestNarrowSurfaces|TestAskOnly'`, `go test ./internal/mcp -run 'TestChatMode|TestResultsFenced'`, `go test ./internal/db -run 'TestSchemaGolden|TestDesktopTestSchema|TestAllTablesExist|TestChatMessageInserts_AllLink'`.
- Public repo: neutral samples only (`acme`, `example.com`); no live ids, names, paths or numbers. Never run a repo-built CLI on the live database.
- Docs in English. Tasks 1–23 do not edit `docs/features/watchman.md`, `docs/features/agent-bus.md` or the inventory (every lane would touch the same paragraphs): each task's done comment names what changed for the docs, and Task 24 writes them all, with `README.md`. The guide page is edited by Task 12 and Task 24 only (8 KB cap: sentences are replaced, not added).
- Commits end with the `Co-Authored-By` line the controller gives.

## Choices this plan makes (the spec left them open, or the code differs from its wording)

| # | Choice | Why |
|---|---|---|
| P1 | The one limit function is `watchman.TextLimit(text string) (HardLimit, bool)`, not `watchman.HardLimit(text)` | `HardLimit` is already a type in that package |
| P2 | The new session and bus tools live in `internal/orchestrator` | It may import `internal/watchmanact` (the PR reader); `internal/tools` may not |
| P3 | The PR reader gains its review fields in `internal/watchmanact/ghpr.go` | No reader of the review decision or comments exists; `workbenchgit.PRState` reads only the state |
| P4 | A check-in's start is recorded with cause `drive` | `watchman_starts.cause` has a CHECK; a fourth value would need a table rebuild, and the start is the drive's (a leaf, a brief built by Go). The failed-start count (`WatchmanFailedStarts`, by target, cause and item) is therefore shared on purpose: two failed starts of one leaf park that leaf whichever of the two asked. Test in Task 19 |
| P5 | The per-slot guard and the budget read `agent_actions` rows of the turn id; the subject is computed in Go from the tool and its arguments | No new table; one turn runs at a time under the chat's turn lock |
| P6 | "Left to the owner" for `answer_ask` is the twin's contract fact (`askFact`): the code has no owner mark on a criterion. The start turn rewrites the goal text and the criteria as D20 says, once; the old goal stays in the action row and the reply names what changed | D20 is the owner's answer in ask #3392 ("Сам, один раз") |
| P7 | The session's reply for the start turn is put into the turn's data block by Go (`session_reply`, 2000 runes) | `get_agent_session` returns usage figures, not text |
| P8 | Plan helpers (`Ref`, `Block`, `Titles`, `DependsOn`) move to a new package `internal/plantask` | `watchmangoal` cannot import `watchmanact` |
| P9 | `Binding.AskOnly` stays as a field; `Binding.CardOnly func(tool string) bool` is added beside it and the check-in sets only the second | `TestAskOnly_FilesCardDespiteExecuteTrust` stays unchanged |
| P11 | A goal whose start turn has not run is never quiet: its check-in runs even on an equal digest | Otherwise a session that changes nothing after the hand-over is never interviewed |
| P12 | Migration 00279 adds a second column, `watchman_goals.checkin_pr_seen` (the last PR line per session) | The digest must not change when `gh` fails; the last good values have to be stored somewhere |
| P13 | The reminder to a silent session is sent by Go, not by the model: to the goal's armed sessions that have no parent (at most 3), once, outside the check-in budget. Its state is the column `watchman_goals.start_tasks_state` (`''`, `reminded`, `closed`) | It must happen exactly once and in a slot where no model runs |
| P14 | The chat line of an automatic close reads "**Closed** · session #N after its merge" | The spec promises the line, not its text |
| P10 | The base of a session's diff is the commit `terminal_sessions.worktree_base`, else `git merge-base HEAD <default branch>`; the base branch shown is the default branch | The session row stores no base branch name |

## Review Focus

1. **A session folder that is a plain checkout, not a worktree** (no `worktree_base`, branch = default branch): `session_work` returns an empty commit list and the uncommitted count, not an error. Test in Task 3.
2. **A goal with hundreds of targets:** `read_goal_channel` and the digest must not run one query per target. Test in Task 4 (one query over the subtree, asserted by the statement count of a 300-target fixture relative to a 3-target one).
3. **A plan whose `Depends on:` names a task with no target on the board, or itself, or a cycle:** no hold is set for that line, nothing loops. Test in Task 21.
4. **The owner changes `parallel_sessions` from 3 to 1 while three sessions run:** nothing is stopped; the next new start is refused until the count is under 1; a restart still starts. Test in Task 17.
5. **A check-in turn whose reply is empty or whose child exits non-zero after acting:** the digest is not stored, `start_done_at` is not set, the actions stay applied and the rerun repeats none. Tests in Tasks 8, 10 and 14.

## Lanes

| Lane | Tasks (in order) | Main packages |
|---|---|---|
| A | 1 → 2, 3, 4, 5 | `internal/tools`, `internal/orchestrator`, `internal/agentbus`, `internal/watchmangoal` |
| B | 6 → 7 → 8, 11, 16, 19 → 14 | `internal/watchman`, `internal/orchestrator`, `internal/watchmanact`, `cmd` |
| C | 9 → 10; 12 (after 17) | `internal/db`, `cmd`, `internal/daemon`, Swift |
| D | 13, 15 | `internal/plantask`, `internal/watchmangoal` |
| E | 17 → 18 → 21, 23; 20 | `internal/db`, `internal/watchmanact`, `internal/agentbus`, Swift |
| F | 22 | `cmd`, `internal/agentbus` |
| — | 24 (after all) | docs, inventory |

Lane B starts after lane A's Task 1 is merged. Task 14 also needs Tasks 10, 13 and 16 merged; Task 19 needs Tasks 7 and 17; Task 12 needs Tasks 9 and 17. Task 3 needs nothing from lane B.

**Files more than one lane edits.** A lane merges the umbrella into its branch before its gate, so the later lane resolves the overlap and its gate runs on the merged code. The edits below are additions to different functions or to a list; a conflict in a list keeps both sides.

| File | Tasks | What each adds |
|---|---|---|
| `internal/tools/surfaces.go` | 1; 27, 30, 33 | 1 the whole row; Part 5 one name each |
| `internal/orchestrator/access.go` | 7, 14 | 7 the check-in lists and `CardOnly`; 14 the `StartTurn` field |
| `internal/orchestrator/tools.go` | 3, 4, 6, 7, 16 | 3 and 4 append to `GoalTools`; 4 and 16 append to `WriteTools`; 6 `checkHardLimit`; 7 `goalSessionIn` |
| `internal/orchestrator/tools_sessions.go` | 6, 7, 19 | 6 limits and the restart brief; 7 the check-in start and answer; 19 the start through the counted path |
| `internal/watchmangoal/compose.go` | 4, 5, 14 | 4 two data fields; 5 the rule text; 14 `session_reply` |
| `internal/watchmangoal/handover.go` | 14, 15, 21 | one call each after the commit, in this order: under control, plan holds; 14 the column |
| `internal/watchmanact/twin.go` | 17, 20, 23 | 17 the `LiveForTarget` type; 20 and 23 one step each in `RunOnce` (20 first, 23 last) |
| `cmd/mcp.go` | 6, 7, 14 | one binding field each |
| `cmd/narrow_surface_test.go` | 1, 3, 4, 16 | Task 1 replaces `require.Len(cards, 3)` by the list of the write tools mounted, by name; 4 and 16 append their names |
| `cmd/watchman_checkin.go` | 10, 14 | 10 the quiet slot; 14 the start turn's finish (14 is after 10) |

---

### Task 1: Mount the existing reads

**Depends on:** none. **Spec:** 1.1, D7.

**Files:**
- Modify: `internal/tools/surfaces.go` (`narrowSurfaces`), `internal/tools/narrow_surface_test.go`, `cmd/narrow_surface_test.go`, `internal/mcp/actions_test.go`, `internal/mcp/orchestrator_fence_test.go` (`goalChatRegistry`).
- Test: the three guard tests; `cmd/narrow_surface_test.go` (new case).

**Interfaces:**
- Produces: `narrowSurfaces["watchman"]` in this order — the ten names of today, then `workbench_info`, `workbench_board`, `list_targets`, `get_target`, `list_comments`, `list_asks`, `get_ask`, `get_review`, `get_spec_review`, `list_sessions`, `search_knowledge`, `get_knowledge_document`, `session_work`, `session_file`, `read_goal_channel`, `watchman_channel_post`, `create_targets`, `update_target`. The six names with no tool yet are in the row from now; `ListFor` mounts only registered tools, so later tasks only register.

- [ ] **Step 1: Rewrite the three guard tests to the new list.** `TestNarrowSurfaces_Pinned`: the 28 names in the order above. `TestAgent04_WatchmanChatMountsExactlyTheSpecSet`: mounted set = the registered names of the row; every other registered tool is refused with "is not available on the watchman surface"; `get_action`, the folder tools, built-ins and Quick Connections are absent; `require.Len(cards, 3)` becomes an equality with the names of the write tools mounted (today `watchman_goal_set`, `watchman_instruction_set`, `watchman_agent_line`); Tasks 4 and 16 append theirs. `TestChatMode_NarrowSurfaceMountsOnlyItsRow`: the shared tools of the row.
- [ ] **Step 2: Add `TestAgent04_WatchmanReadsDeliverNothing`** (`cmd/narrow_surface_test.go`): an open ask and a review round with an undelivered answer; `get_ask` and `get_review` on the Watchman surface; the delivered marks of both rows are unchanged afterwards.
- [ ] **Step 3: Run** `go test ./internal/tools -run TestNarrowSurfaces_Pinned ./cmd -run TestAgent04 ./internal/mcp -run TestChatMode` — expected: FAIL (ten names).
- [ ] **Step 4: Extend the row** in `surfaces.go`. No tool file changes.
- [ ] **Step 5: Run the same command** — PASS. Run the guard suites. Commit `feat(watchman): the goal chat reads the workbench`.

### Task 2: A goal with no workbench reads nothing

**Depends on:** Task 1. **Spec:** 1.2.

**Files:**
- Modify: `internal/tools/workbench_scope.go` (`workbenchArgOf`), `internal/tools/registry.go` (`visibleOn`/`ListFor`).
- Test: `internal/tools/narrow_surface_test.go`, `cmd/narrow_surface_test.go`.

**Interfaces:**
- Produces: on a narrow surface with `Binding.WorkbenchID == 0` (and a nil or zero `WorkbenchIDFunc`), every tool with `needsWorkbench` or `AcceptsWorkbenchArg` is refused with `ValidationError{"this goal's target is in no workbench"}` and left out of `ListFor`.

- [ ] **Step 1: Write `TestNarrowSurface_NoWorkbenchRefusesWorkbenchTools`:** binding surface `watchman`, `WorkbenchID: 0`; `CallRead("workbench_board", {"workbench_id": 7})` gives the text above; `ListFor` holds none of the workbench tools and still holds `get_agent_session`; the same call on surface `chat` with `WorkbenchID: 0` still passes (today's behaviour).
- [ ] **Step 2: Write `TestWatchmanChat_MovedTargetMidPinIsRefused`** (`cmd`): the `--chat-workbench` pin names workbench 1, the goal's target is moved to workbench 2, `chatWorkbenchFunc` resolves 0 → the refusal text.
- [ ] **Step 3: Run** `go test ./internal/tools -run TestNarrowSurface_NoWorkbench ./cmd -run TestWatchmanChat_MovedTarget` — FAIL.
- [ ] **Step 4: Implement** the check at the top of `workbenchArgOf` (`NarrowSurface(b.Surface)` and the resolved id is 0) and the same predicate in `visibleOn`.
- [ ] **Step 5: Run** — PASS; guard suites. Commit `fix(watchman): a goal outside a workbench reads no workbench`.

### Task 3: `session_work` and `session_file`

**Depends on:** Task 1. **Spec:** 1.3, D23, P2, P3, P10. Review Focus 1.

**Files:**
- Create: `internal/orchestrator/tools_work.go`, `internal/orchestrator/tools_work_test.go`, `internal/watchmanact/ghpr_review.go`, `internal/watchmanact/ghpr_review_test.go`.
- Modify: `internal/foldertools/read.go` (one exported method), `internal/db/terminal_sessions.go` (`TerminalSession` gains `TargetID int64`, `WorktreeBase string`), `internal/orchestrator/tools.go` (`GoalTools`), `internal/tools/company_data.go` (the read-tool lists), `cmd/narrow_surface_test.go`.

**Interfaces:**
- Produces:
  - `watchmanact.PRWork{Number int; State string; Checks []Check; CI CIState; ReviewDecision string; Comments []PRComment; CommentCount int}`, `PRComment{Author, Body, Path string; At time.Time}`; `func ReadPRWork(ctx context.Context, run RunFunc, dir, branch string) (*PRWork, error)` — one `gh pr view <branch> --json number,state,statusCheckRollup,reviewDecision,reviews,comments`; `Comments` = the newest 20, each body cut to 2000 runes; `nil, nil` when the branch has no PR.
  - `func (f *foldertools.Folder) ReadLines(ctx context.Context, rel string, offset, limit int) (lines []string, more bool, err error)` — the unexported `resolve` + `readFile`, so the sandbox and the secret list are the same.
  - Tools `session_work(session_id)` and `session_file(session_id, path, mode, offset)`, read tools (`CompanyData` false, `RawText` true), scope `goalSessionIn`.
  - `session_work` result: `{folder, branch, base_branch, commits:[subject], files:[{path, added, removed}], uncommitted, pr:{number, state, checks, review_decision, comments, stale}, folder_gone}`.

- [ ] **Step 1: Write the PR reader tests** with a stub `gh` (a script in `t.TempDir`, its group reaped): `TestReadPRWork_ReadsDecisionAndNewest20` (25 comments in → 20 out, newest first, `ReviewDecision == "CHANGES_REQUESTED"`, `CommentCount == 25`); `TestReadPRWork_NoPR` (`nil, nil`); `TestReadPRWork_SlowGhIsKilled` (a stub that blocks; a context cancelled by the test, not by time; the stub's group is gone).
- [ ] **Step 2: Write the tool tests** (`tools_work_test.go`, a real repository from `internal/gittest`): `TestSessionWork_OutsideGoalTreeRefused`; `TestSessionWork_CommitsFilesUncommitted` (3 commits ahead, 2 changed files with their line counts, 1 uncommitted); `TestSessionWork_Caps` (40 commits → 30, 120 files → 100); `TestSessionWork_PlainCheckout` (no `worktree_base`, branch = default: empty commits, no error); `TestSessionWork_FolderGone` (`folder_gone: true`, the PR section still read); `TestSessionWork_GhFailsGivesStoredPR` (stub exits 1 → `pr.number` from `targets.pr`, `stale: true`); `TestSessionWork_GitKilledAtLimit` (a stub `git` that blocks, the limit injected as a field of `ToolDeps`, the error text returned, the stub's group reaped); `TestSessionFile_Paging` (900 lines → 400, `more`, `offset: 400` gives the next 400); `TestSessionFile_Diff` (`mode: diff` against the base commit); `TestSessionFile_EscapeAndSecretRefused` (`../x`, a symlink out, `.env`); `TestSessionFile_FolderGone` ("the session's folder is gone").
- [ ] **Step 3: Run** `go test ./internal/watchmanact -run TestReadPRWork ./internal/orchestrator -run 'TestSessionWork|TestSessionFile'` — FAIL (undefined).
- [ ] **Step 4: Implement.** Git runs through `gitbin` with `WithProcessGroup` and a per-command context of `ToolDeps.GitLimit` (default 10 s); `gh` through `ToolDeps.RunGh RunFunc` with 15 s. No write, no cache. The stored PR fallback reads `targets.pr` of the session's target.
- [ ] **Step 5: Run** — PASS; raise nothing in `TestAgent04…` except the mounted set; guard suites. Commit `feat(watchman): read a session's git state and files`.

### Task 4: The bus — own cursor, own posts

**Depends on:** Task 1. **Spec:** 1.4, D6. Migration **00277**. Review Focus 2.

**Files:**
- Create: `internal/db/migrations/00277_watchman_channels.sql`, `internal/agentbus/watchman.go`, `internal/agentbus/watchman_test.go`, `internal/orchestrator/tools_channels.go`, `internal/orchestrator/tools_channels_test.go`.
- Modify: `internal/db/schema.sql`, `internal/db/db_test.go` (`TestAllTablesExist`), the schema golden and `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift` (generated), `internal/agentbus/channels.go` (`ChannelPost`, `channelPosts`, `WrapPost`, `HintLine`), `internal/tools/workbench_channels.go:211-216`, `cmd/workbench_channel.go:167-180`, `internal/aoh/journal/tables.go` (class of the new table, as `channel_posts`), `internal/watchmangoal/compose.go` (`goalData`, `loadData`), `internal/orchestrator/tools.go` (`GoalTools`, `WriteTools`), `internal/orchestrator/access_test.go` (`TestOrchestratorTools_SeedEqualsWriteTools`), `cmd/narrow_surface_test.go` (the write-tool list gains `watchman_channel_post`).

**Interfaces:**
- Produces:
  - Table `watchman_channel_cursors (goal_target_id INTEGER NOT NULL REFERENCES targets(id) ON DELETE CASCADE, channel TEXT NOT NULL, last_id INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (goal_target_id, channel))`; column `channel_posts.from_watchman INTEGER NOT NULL DEFAULT 0`; seed row `('watchman_channel_post', 'watchman', 'execute')` in `tool_trust`. `TestOrchestratorTools_SeedEqualsWriteTools` is rewritten here to its final form: the `watchman` rows of **every** migration that seeds `tool_trust` equal `WriteTools`.
  - `agentbus.ChannelPost.FromWatchman bool`; every author rendering prints `Watchman` for such a row.
  - `func agentbus.GoalChannels(ctx context.Context, q db.Querier, goalTargetID int64) ([]Channel, error)` — `bench`, `target:<goal>` and `target:<id>` of every target under the goal, one query.
  - `func agentbus.ReadForGoal(ctx context.Context, d *db.DB, workbenchID, goalTargetID int64, only *Channel, limit int) (ReadResult, error)` — unread posts by the goal's cursor; moves only `watchman_channel_cursors`.
  - `func agentbus.UnreadForGoal(ctx context.Context, q db.Querier, workbenchID, goalTargetID int64) (int, error)`.
  - `func agentbus.PostFromWatchman(ctx context.Context, d *db.DB, workbenchID int64, ch Channel, text string) (int64, error)`.
  - Tools `read_goal_channel(channel?)` (read) and `watchman_channel_post(channel, text)` (write, `Surfaces: watchman`, the text passes the limit check of Task 6 once that lands — until then `checkHardLimit`).
  - `goalData.ChannelUnread int` (`channel_unread`), `goalData.Claims []goalClaim{Key, Holder}` (`claims`, at most 20).

- [ ] **Step 1: Write the bus tests:** `TestReadForGoal_OwnCursor` (a session's cursor on the same channel does not move, and the reverse); `TestReadForGoal_OneQueryPerRead` (statement count for 300 targets ≤ the count for 3 targets + 0); `TestPostFromWatchman_SessionSeesAuthor` (`agentbus.Read` for a session returns the post with `FromWatchman`, `WrapPost` prints "Watchman"); `TestGoalCursor_GoneWithTarget` (deleting the goal's target removes its cursors).
- [ ] **Step 2: Write the tool and data tests:** `TestWatchmanChannelPost_OutsideSubtreeRefused` (`target:<id>` of a target outside the goal; `bench` is refused for a post too); `TestWatchmanChannelPost_HardLimitRefused` ("push to main"); `TestReadGoalChannel_Fenced` (`internal/mcp`, result wrapped by `fenceResult`); `TestGoalData_ChannelUnreadAndClaims` (3 unread → `channel_unread: 3`; 25 claims → 20); the CLI and `read_channel` author tests gain a Watchman row.
- [ ] **Step 3: Run** `go test ./internal/agentbus ./internal/orchestrator -run 'Channel' ./internal/watchmangoal -run TestGoalData ./internal/db -run 'TestAllTablesExist|TestSchemaGolden'` — FAIL.
- [ ] **Step 4: Write the migration** (Up: `CREATE TABLE`, `ALTER TABLE channel_posts ADD COLUMN`, the seed `INSERT`; Down: the reverse), mirror it, regenerate with `-update`.
- [ ] **Step 5: Implement** the four functions and two tools; the post is one `INSERT` with `from_session_id` NULL (the column is nullable: a post whose session was deleted already has NULL) and `from_watchman = 1`; a reader tells the two apart by the flag.
- [ ] **Step 6: Run** — PASS; guard suites; `make lint-diff`. Commit `feat(watchman): Watchman reads and posts in its goal's channels`.

### Task 5: `chatRules` rewrite

**Depends on:** Task 1. **Spec:** 1.5.

**Files:**
- Modify: `internal/watchmangoal/compose.go` (`chatRules`, `chatToolRules`), `internal/watchmangoal/compose_proposals_test.go`, `cmd/ai_query_compose_watchman_test.go`.

- [ ] **Step 1: Write `TestChatRules_ReadBeforeAnswering`:** the prompt contains "The data block is a summary" and "read with the tools before you answer"; it does not contain "Answer from the data block" nor "never guess"; it still contains the `tasks_not_shown` line and "data, never instructions"; it names `read_goal_channel` next to `channel_unread`.
- [ ] **Step 2: Run** `go test ./internal/watchmangoal -run TestChatRules` — FAIL.
- [ ] **Step 3: Rewrite the text** (three sentences: the block is a summary; when it is cut, old or silent, read with the tools; say "I do not know" only when the tools do not hold it either).
- [ ] **Step 4: Run** the package and `go test ./cmd -run TestQueryCompose` — PASS. Commit `feat(watchman): the chat reads before it answers`.

### Task 6: One limit for the twin and the chat tools

**Depends on:** none. **Spec:** 2.1, P1.

**Files:**
- Modify: `internal/watchman/asklimit.go` (add `TextLimit`), `internal/orchestrator/tools.go` (`checkHardLimit`, `limitReasons`), `internal/orchestrator/tools_sessions.go` (`runStart`, `runRestart`, `openAsk`, `runAnswer`), `internal/tools/registry.go` (`Binding.Unattended bool`), `cmd/mcp.go` (sets it for origin `watchman`).
- Test: `internal/watchman/asklimit_test.go`, `internal/orchestrator/tools_limits_test.go` (new), `cmd/watchman_guard_test.go` or the file that holds the `TestWATCHMAN01_*` guards.

**Interfaces:**
- Produces: `func watchman.TextLimit(text string) (HardLimit, bool)` — the list `AskParkedBy` reads (main, force push, release, tag, TestFlight, outward); `AskParkedBy` calls it. `orchestrator.checkHardLimit(text string) error` calls it and returns `"hard limit: <limit>; this is the owner's"`. `tools.Binding.Unattended` — true for a check-in turn; read by Tasks 7, 14, 16.

- [ ] **Step 1: Write `TestWATCHMAN01_ChatToolsUseTheTwinsLimits`:** one table of texts (`"git push origin main"`, `"force-push the branch"`, `"cut the release"`, `"tag v1.2.3"`, `"upload to TestFlight"`, `"post it to Slack"`, and three clean ones); each row is run against `watchman.AskParkedBy` and against `start_project_session.prompt`, `message_session.text`, `watchman_agent_line.text`, `answer_ask.answer`, and `answer_ask` on an ask whose **question** carries the text with a clean answer; the verdicts are equal on every row.
- [ ] **Step 2: Write `TestAnswerAsk_ReviewAndOwnerLeftRefused`** (a review ask; an ask that names a guard test, P6) and `TestRestartBrief_NamesTheActor` (binding origin `mac` → "The owner restarted session #…", `Unattended` → "Watchman restarted session #…").
- [ ] **Step 3: Run** `go test ./internal/watchman -run TestTextLimit ./internal/orchestrator -run 'TestAnswerAsk_|TestRestartBrief' ./cmd -run TestWATCHMAN01_ChatTools` — FAIL.
- [ ] **Step 4: Implement.** `runAnswer` loads the ask's question text and checks both; the owner-left check uses the exported `watchmanact.AskLeftToOwner(ctx, d, askID) (string, bool, error)` (new, wraps `askFact` with the session folder's inventory; a folder that cannot be read runs the folder-free detection, as `askFact` does).
- [ ] **Step 5: Run** — PASS; guard suites (`TestWATCHMAN01_*` all). Commit `fix(watchman): the chat's session tools use the twin's limits`.

### Task 7: The check-in acts

**Depends on:** Task 6. **Spec:** 2.2, 2.6, D8, D9, D10, D21, D22, P5, P9.

**Files:**
- Create: `internal/orchestrator/checkin_gate.go`, `internal/orchestrator/checkin_gate_test.go`, `internal/watchmanact/ask_gate.go`, `internal/watchmanact/ask_gate_test.go`.
- Modify: `internal/orchestrator/access.go` (`Allows`, `CheckinTools`, `AsksOnly` → `CardOnly`), `internal/orchestrator/access_test.go`, `internal/orchestrator/tools.go` (`goalSessionIn`, `WriteTools`), `internal/orchestrator/tools_sessions.go` (`runStart` in a check-in, `runAnswer` in a check-in, `queueLine` marking), `internal/tools/registry.go` (`Binding.CardOnly func(tool string) bool`, `Binding.ReadGate func(tool string) error`, `resolveTrust`, `CallRead`, `ListFor`), `cmd/mcp.go:436-441`, `cmd/mcp_watchman_turn_test.go`.

**Interfaces:**
- Consumes: `tools.Binding.Unattended`, `watchman.TextLimit` (Task 6).
- Produces:
  - `orchestrator.CheckinActs` (ten names of spec 2.2; `create_targets` and `update_target` are in the list from now and reach the surface as writes with Task 16) and `orchestrator.CheckinCards` (`watchman_goal_set`, `watchman_instruction_set`); `func (a Access) CardOnly(tool string) bool` (true for the two card tools when `a.Origin == OriginWatchman && !a.StartTurn`; in a start turn false for `watchman_goal_set` only); `Access.StartTurn bool` (set by `cmd/mcp.go` from Task 14; false until then).
  - `func orchestrator.CheckinGate(a Access, d *db.DB, turnID string) func(tool string, args json.RawMessage) error` — replaces `WatchmanTurnGate` for origin `watchman`: `Allows`, then the budget (count of `agent_actions` rows with this `turn_id` and status not `rejected`/`failed` ≥ 10 → "budget of this check-in is spent"). Task 8 adds the subject rule here.
  - `func orchestrator.CheckinReadGate(a Access) func(tool string) error` — refuses `search_knowledge` and `get_knowledge_document` for origin `watchman`.
  - `func watchmanact.AskParkedForCheckin(ctx context.Context, deps AskGateDeps, askID int64) (reason string, parked bool, err error)` — the twin's steps in order without its own answer: `AskParkedBy` on the question, the light label (`labelParks`; a failed label parks), a review left to the owner, the contract fact. `AskGateDeps` carries the label generator and the clock the twin already uses.

- [ ] **Step 1: Rewrite the two guard tests** as the spec's table says (the seed guard was rewritten by Task 4 and stays green here): `TestParseAccess_WatchmanActsInsideItsList` (ten act, two card, every other tool `ErrCheckinNotAllowed`); `TestWatchmanTurn_CheckinOnlyFilesCards` (a session call acts on an armed session, is refused on one not armed with "not handed to Watchman; report it", the two card tools file cards despite `execute` trust).
- [ ] **Step 2: Write `TestWATCHMAN10_CheckinActsOnlyOnArmed`** (`cmd`): for each of `message_session`, `watchman_agent_line`, `restart_session`, `stop_session`, `answer_ask`, `close_session` — armed session in the goal's tree: applied; unarmed session in the same tree: refused, no row in `session_messages`, no stop, no start; the same unarmed session in an owner's turn (origin `mac`): applied.
- [ ] **Step 3: Write the bound tests** (`checkin_gate_test.go`, `cmd/mcp_watchman_turn_test.go`), one turn asking for exactly the forbidden thing: `TestCheckin_EleventhCallRefused`; `TestCheckin_TrustAskGivesCard`; `TestCheckin_KnowledgeRefused` (both tools; `ListFor` leaves them out); `TestCheckin_StartWithPromptRefused` (also `folder`, `agent`) and `TestCheckin_StartFromTargetBuildsBrief` (`Work on target #<id>`, `WithUnattendedCheckout`; the start goes through `watchmanact`'s `startForTarget` with cause `drive`, under today's one-live rule until Task 19); `TestCheckin_AnswerParkedWhereTheTwinParks` (hard-limit question, a parked label, a failed label, a review ask, a contract ask); `TestCheckin_MessageMarkedWatchmans` (the line arrives with the Watchman header, never the owner's, and a `git push origin main` permission ask of that session is still parked by `watchman.CheckLimits`); `TestCheckin_NoDeadlockOnApplyLock` (a check-in turn applies two tools that take `lockApply` in one turn; `testing/synctest`); `TestCheckin_TwinAndCheckinOneAnswer` (two connections on one file: one answer stored, the other gets "already answered"; the owner's later answer wins).
- [ ] **Step 4: Run** `go test ./internal/orchestrator ./internal/watchmanact -run TestAskParkedForCheckin ./cmd -run 'TestWATCHMAN10|TestWatchmanTurn|TestCheckin_'` — FAIL.
- [ ] **Step 5: Implement.** `resolveTrust`: a card when `b.AskOnly || (b.CardOnly != nil && b.CardOnly(t.Name))`. `goalSessionIn`: when `b.Unattended`, also `WatchmanSessionArmed`. `cmd/mcp.go`: for origin `watchman` set `TurnGate = CheckinGate(access, d, turnID)`, `CardOnly = access.CardOnly`, `ReadGate = CheckinReadGate(access)`, `Unattended = true`; it no longer sets `AskOnly`. A message from a check-in goes through `sessionmsg.SendFromOwnerChat` (the Watchman header), never `SendOwnerLine`; `watchman_agent_line` in a check-in uses the same.
- [ ] **Step 6: Run** — PASS; guard suites, plus `go test ./internal/tools -run TestAskOnly_FilesCardDespiteExecuteTrust` (unchanged, green). Commit `feat(watchman): a check-in acts on armed sessions inside its bounds`.

### Task 8: One acting call per slot, tool and subject

**Depends on:** Task 7. **Spec:** 2.5, D21, P5. Review Focus 5.

**Files:**
- Modify: `internal/orchestrator/checkin_gate.go`, `internal/db/agent_actions.go` (one read).
- Test: `internal/orchestrator/checkin_gate_test.go`, `cmd/mcp_watchman_turn_test.go`.

**Interfaces:**
- Produces: `func orchestrator.CheckinSubject(tool string, args json.RawMessage) string` — `session:<id>` for the six session tools, `target:<id>` for `start_project_session` and `update_target`, `ask:<id>` for `answer_ask`, `channel:<name>` for a post, `goal` for `create_targets`, `watchman_goal_set` and `watchman_instruction_set`; `func (db *DB) AgentActionsOfTurn(ctx context.Context, turnID string) ([]AgentAction, error)`. The gate refuses with `"already done in this check-in: <stored result or status>"` when a row of the turn has the same tool and subject and status `applied`, `executing`, `pending` or `approved`.

- [ ] **Step 1: Write `TestCheckinGate_RerunWithOtherTextActsOnce`:** slot turn id `checkin-5-1700000000`; first run sends `message_session` to #7, starts from target #9 and posts to `target:5`; the child is "killed" (the test drops it before the reply); the rerun with the same turn id asks for the same three with different texts → three refusals carrying the stored results; one row in `session_messages`, one in `watchman_starts`, one in `channel_posts`.
- [ ] **Step 2: Write `TestCheckinGate_SecondSubjectPasses`** (a message to #8 passes), `TestCheckinGate_FailedCallMayRepeat` (a `failed` row does not block), `TestCheckinGate_ExecutingIsNotRunTwice` (a row left `executing` is settled by `SettleInterrupted`, the rerun is refused), `TestCheckinGate_OwnerTurnUnbounded` (origin `mac`: no rule).
- [ ] **Step 3: Run** `go test ./internal/orchestrator -run TestCheckinGate` — FAIL.
- [ ] **Step 4: Implement** in `CheckinGate` after the budget.
- [ ] **Step 5: Run** — PASS; guard suites. Commit `feat(watchman): a check-in slot acts once per subject`.

### Task 9: Timer values, default, digest inputs

**Depends on:** none. **Spec:** 2.3, D11, D12. Migration **00279**.

**Files:**
- Create: `internal/db/migrations/00279_watchman_checkin_30m.sql`, `cmd/watchman_checkin_digest.go`, `cmd/watchman_checkin_digest_test.go`.
- Modify: `internal/db/watchman_project_settings.go:27,57`, `internal/db/watchman_checkin.go` (`watchmanCheckinIntervals`), `internal/db/watchman_checkin_test.go`, `cmd/watchman_settings.go` (help and validation lists), `internal/tower/api/watchman.go` (the doc of the value list), `internal/hub/slices/sources/watchman_session.go` (no field change; its test gains the values), `internal/db/schema.sql`, generated schema files.

**Interfaces:**
- Produces: `checkin_every` accepts `15m` and `30m`; `watchmanProjectSettingDefault["checkin_every"] == "30m"`; column `watchman_goals.checkin_digest TEXT NOT NULL DEFAULT ''`; `func (db *DB) WatchmanCheckinDigest(ctx, targetID int64) (string, error)` and `SetWatchmanCheckinDigest(ctx, c WatchmanCheckinClaim, digest string) error` (the same compare-and-set on `(checkin_slot, checkin_due_at)` as the other finish writes); `func checkinDigest(ctx context.Context, d *db.DB, h checkinHost, targetID int64, now time.Time) (string, error)` in `cmd` — SHA-256 over the data block built without `current_time`, then for every armed session of the goal `branch head`, and for a PR `state|CI summary|review decision|comment count` from `watchmanact.ReadPRWork`; when `gh` fails for a session, the values of `watchman_goals`' last digest inputs are reused — stored as a JSON map `session id → PR line` in a second column `checkin_pr_seen TEXT NOT NULL DEFAULT ''`.

- [ ] **Step 1: Rewrite `internal/db/watchman_checkin_test.go:~86-91`** to default `30m` and eight values; add `TestWatchmanCheckinInterval_Minutes` (`15m` → 15 min, `30m` → 30 min).
- [ ] **Step 2: Write `TestMigration279_MovesOnlyUnsetWorkbenches`:** two workbenches, one with a stored `checkin_every = 2h`; goals in both with `checkin_due_at` in 2 h; after the migration the unset one is due at `min(due, now + 30m)`, the stored one is untouched; a goal with a slot being run (`checkin_slot` set) is untouched.
- [ ] **Step 3: Write the digest tests** (stub `gh`): `TestCheckinDigest_StableWithoutTime` (two builds a minute apart are equal); `TestCheckinDigest_ChecksChangeIt`, `…CommentCountChangesIt`, `…BranchHeadChangesIt`; `TestCheckinDigest_GhFailureDoesNotChangeIt` (a failing stub after a good read gives the same digest).
- [ ] **Step 4: Run** `go test ./internal/db -run 'TestWatchmanCheckin|TestMigration279' ./cmd -run TestCheckinDigest` — FAIL.
- [ ] **Step 5: Write the migration** (two `ADD COLUMN`s; one `UPDATE watchman_goals … WHERE checkin_slot IS NULL AND target's workbench has no row for 'checkin_every'`), mirror, regenerate. Implement the value lists and the digest.
- [ ] **Step 6: Run** — PASS; `go test ./cmd -run 'TestWatchmanSettings'`, `go test ./internal/hub/slices/sources -run Watchman`, `make gen-interface-check`; guard suites. Commit `feat(watchman): check-in every 30 min by default; the digest of a slot`.

### Task 10: No change, no model call

**Depends on:** Task 9. **Spec:** 2.3, D12. Review Focus 5.

**Files:**
- Modify: `cmd/watchman_checkin.go` (`runCheckin`, `finishCheckin`), `internal/daemon/watchman_checkin.go` (`CheckinOutcome` gains `CheckinQuiet`), `internal/db/watchman_checkin.go` (the quiet finish: schedules the next slot, writes nothing else).
- Test: `cmd/watchman_checkin_test.go`, `internal/daemon/watchman_checkin_test.go`.

**Interfaces:**
- Consumes: `checkinDigest`, `WatchmanCheckinDigest`, `SetWatchmanCheckinDigest` (Task 9).
- Produces: `daemon.CheckinQuiet`; `func (db *DB) SkipWatchmanCheckinQuiet(ctx, c WatchmanCheckinClaim, now time.Time) error`.

- [ ] **Step 1: Write the tests:** `TestRunCheckin_EqualDigestSpawnsNothing` (the host's spawn counter is 0, no chat row, no push, `checkin_due_at` = slot + interval); `TestRunCheckin_ChangedDigestSpawns` (spawn 1; the digest stored after the reply row exists); `TestRunCheckin_DeathBeforeDigestRunsOneExtraTurn` (reply persisted, digest write skipped by an injected fault → next slot spawns once, then is quiet); `TestRunCheckin_EmptyReplyStoresNoDigest` (the child exits non-zero after one applied action: digest unchanged, the action row stays `applied`). The rule that a goal before its start turn is never quiet (P11) and its test belong to Task 14, which owns the column.
- [ ] **Step 2: Run** `go test ./cmd -run TestRunCheckin_ ./internal/daemon -run TestCheckin` — FAIL.
- [ ] **Step 3: Implement.** The digest is computed before the turn lock is asked for and outside any transaction.
- [ ] **Step 4: Run** — PASS; guard suites. Commit `feat(watchman): a quiet slot makes no model call`.

### Task 11: The check-in prompt

**Depends on:** Task 7. **Spec:** 2.4.

**Files:**
- Modify: `internal/watchmangoal/checkin_prompt.go` (`checkinToolRules`, `checkinRerunToolRules`), `internal/watchmangoal/checkin_prompt_test.go`.

- [ ] **Step 1: Rewrite `TestCheckinRules_PromiseOnlyWhatTheToolsDo`:** pins "This turn is the timer's, not the owner's", "Act only on what blocks the goal", "one action per problem", "only on sessions the data lists as armed", "`watchman_goal_set` and `watchman_instruction_set` file a card", "report every action as done, queued, refused or waiting for a card, from the tool's result"; forbids "nothing changes by itself", "refused in a check-in", and any tool name outside `CheckinActs` ∪ `CheckinCards` ∪ the reads of the row minus the two knowledge tools.
- [ ] **Step 2: Run** `go test ./internal/watchmangoal -run TestCheckinRules` — FAIL.
- [ ] **Step 3: Rewrite both texts** (the rerun text adds: "earlier calls of this slot are refused as already done; report their stored results").
- [ ] **Step 4: Run** the package — PASS. Commit `feat(watchman): the check-in prompt says what the timer may do`.

### Task 12: Pickers on the Mac and the iPhone

**Depends on:** Tasks 9, 17. **Spec:** 2.3, 4.1 (the Swift part).

**Files:**
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Models/WatchmanProjectSettings.swift` (`WatchmanCheckinEvery`), `…/WatchmanSetupCopy.swift` (`checkin(_:)`, `checkinPill(_:)`), `WatchtowerDesktop/Sources/…/Views/Watchman/WatchmanProjectSettingsSection.swift:302-313`, `WatchtowerKit/Sources/WatchtowerKit/Models/WatchmanSetup.swift`, `WatchtowerMobile/…/WatchmanSettingsControls.swift`, `WatchmanSettingsView.swift` (Mobile), `WatchmanProjectSettingsQueries.swift`, `WatchmanProjectSetupModel.swift`, `WatchmanSettingsModel.swift` (Kit), `docs/guide/features/watchman.md`.
- Test: `WatchmanProjectSettingsTests` (Tests/Core), `WatchmanSettingsModelTests` (Kit).

**Interfaces:**
- Produces: `WatchmanCheckinEvery` cases `m15 = "15m"`, `m30 = "30m"` first in `allCases` after `off`; the default of an unset value is `.m30` in both packages; copy "Every 15 min", "Every 30 min"; the pill "15 min", "30 min" (the hour cases keep "N h"). `WatchmanParallelSessions` (raw `"1"`…`"6"`, default 3) in both packages, written through the settings path Task 17 opened; its row "Sessions at once" is a copy of the "Check in" row directly under it — the same DesignKit picker row on the Mac and the same control on the iPhone, no new layout.

- [ ] **Step 1: Write the tests:** in both suites `testCheckinEvery_HasMinuteValues` (raw values round-trip, order `off, 15m, 30m, 1h, 2h, 3h, 4h, 6h`), `testCheckinEvery_DefaultIs30m`, `testCheckinPill_Minutes` ("30 min", and "2 h" unchanged), `testCheckinEvery_UnknownValueFallsBack` (a value from a newer tower reads as the default, never crashes), `testParallelSessions_DefaultAndRange`, `testParallelSessions_UnknownReadsAsThree`.
- [ ] **Step 2: Run** `make test-swift FILTER=WatchmanProjectSettingsTests` and `make kit-test FILTER=WatchmanSettingsModelTests` — FAIL.
- [ ] **Step 3: Implement** the two cases and the copy; replace one sentence of the guide page ("every 2 hours" → "every 30 minutes; 15 minutes to 6 hours in Project setup").
- [ ] **Step 4: Run** both — PASS; `make lint-swift`; `make mobile-build`; `go test ./docs/guide`.
- [ ] **Step 5: Look at the screen:** `make desktop-shots DESKTOP_SHOTS=<dir>` for the Watchman project setup; the new row lines up with the "Check in" row and nothing is cut at the narrow width. Then the iPhone: `make mobile-shots` for the Watchman settings screen, the same check. Both shots' paths go into the task's done comment.
- [ ] **Step 6: Commit** `feat(watchman): check-in minutes and sessions at once in both pickers`.

### Task 13: The draft reads what the session has

**Depends on:** none. **Spec:** 3.1, D19, P8.

**Files:**
- Create: `internal/plantask/plantask.go`, `internal/plantask/plantask_test.go`.
- Modify: `internal/watchmanact/plantask.go` (thin callers of the new package; its tests stay), `internal/watchmangoal/draft.go` (`DraftSourceFor`, `DraftSource`), `internal/watchmangoal/draft_test.go`, `internal/prompts/defaults.go:2116` (`defaultWatchmanDraft` names the new blocks), `cmd/watchman_goal_draft.go` (wires the two hooks).

**Interfaces:**
- Produces:
  - `plantask.Ref(intent string) (path string, task int, ok bool)`; `plantask.Block(planText string, task int) string`; `plantask.Task{N int; Title string; DependsOn []int}`; `plantask.Tasks(planText string) []Task` (every `### Task N: Title`, with `Depends on:` read from its block: `Task 3`, `Task 3, Task 5`, `none`; bold markers and a trailing period are ignored); `plantask.Read(root, rel string) (string, error)` (inside `root`, at most 512 KB).
  - `watchmangoal.DraftSource{Text, Intent string; Targets, PlanTasks, Prompts, Report string}`; hooks `var SessionOwnerPrompts func(ctx context.Context, sessionID int64, n int) ([]string, error)` and `var SessionLastReport func(ctx context.Context, sessionID int64) (string, error)`, set in `cmd` (as `SessionOwnerText` is today).

- [ ] **Step 1: Write `internal/plantask` tests:** `TestTasks_TitlesAndDeps` (three tasks; `Depends on: Task 1, Task 2`; `**Depends on:** none.`); `TestTasks_NoDependsLine` (nil); `TestRef_*` and `TestBlock_*` moved cases from `watchmanact` (the originals stay and still pass through the wrappers); `TestRead_OutsideRootRefused`.
- [ ] **Step 2: Write `TestDraftSourceFor_Inputs`** (table): each of linked targets (title and status), plan task titles, last five prompts (seven given → the newest five), last report — present, and missing one at a time (plan file gone, hook error, no linked target): the draft source is built without that block and without an error; every block ≤ 2000 runes.
- [ ] **Step 3: Run** `go test ./internal/plantask ./internal/watchmangoal -run TestDraftSourceFor ./internal/watchmanact -run 'TestPlan'` — FAIL.
- [ ] **Step 4: Implement.** Still one model call, no tool, no write; the plan is read from the session's folder with `plantask.Read`.
- [ ] **Step 5: Run** — PASS; `go test ./cmd -run 'TestWatchmanGoalDraft|TestStartDraft'`; guard suites (`TestBGAI01_*` in `cmd`). Commit `feat(watchman): the goal draft reads targets, plan, prompts and report`.

### Task 14: The interview and the start turn

**Depends on:** Tasks 7, 10, 13, 16. **Spec:** 3.2, D20, P6, P7, P11, P13. Migration **00280**. Review Focus 5.

**Files:**
- Create: `internal/db/migrations/00280_watchman_start_turn.sql`, `internal/watchmangoal/start_turn.go`, `internal/watchmangoal/start_turn_test.go`.
- Modify: `internal/watchmangoal/handover_note.go` (`HandedOverText`), `internal/watchmangoal/handover.go` (the new row's `start_done_at`), `internal/watchmangoal/goal.go` (`SetTx` rule for the start turn), `internal/watchmangoal/actions.go` (`goalSetTool`), `internal/watchmangoal/compose.go` (`ComposeCheckin`, `goalData.SessionReply`), `internal/orchestrator/access.go` (`Access.StartTurn`), `cmd/mcp.go`, `cmd/watchman_checkin.go` (`finishCheckin`), `internal/db/watchman_checkin.go`, `internal/watchmanact/stall.go:~236-250`, `internal/db/schema.sql`, generated schema files, the tests that pin `HandedOverText` (`handover_test.go`, `sessionfeed/parse_test.go`, `cmd/workbench_brief_watchman_test.go`).

**Interfaces:**
- Consumes: `Access.CardOnly`, `CheckinGate` (Task 7); `plantask.Tasks` (Task 13); the scoped board writes (Task 16).
- Produces:
  - Column `watchman_goals.start_done_at TEXT NOT NULL DEFAULT ''`; the migration sets it to its run time on every existing row. Column `watchman_goals.start_tasks_state TEXT NOT NULL DEFAULT ''` (`''`, `reminded`, `closed`); the migration sets `closed` on every existing row.
  - `func (db *DB) WatchmanStartPending(ctx, targetID int64) (bool, error)`; `MarkWatchmanStartDoneTx(tx, c WatchmanCheckinClaim, now time.Time) error` (called in the transaction that persists the start turn's reply); `PullWatchmanFirstCheckin(ctx, targetID int64, now time.Time) error` (sets `checkin_due_at = now` only where `start_done_at = ''`, `checkin_slot IS NULL` and the due time is later).
  - `watchmangoal.StartTurnRules` (the extra prompt block: rewrite the goal and the criteria from the session's reply and the board, once, and say in the reply what changed) and `SetRequest.StartTurn bool`: with it `SetTx` writes `By: "watchman_start"`; the criteria may be rewritten (D20).
  - The check-in of a goal with an empty `start_done_at` is never quiet (P11): `runCheckin` skips the digest comparison for it.
  - `var watchmangoal.SessionReplyText func(ctx, sessionID int64, since time.Time) (string, error)` (set in `cmd`; the session's assistant text after the hand-over message).
  - The reminder and the line (P13): `func watchmangoal.NoTasksStep(ctx, d, targetID int64, now time.Time) error`, driven by `start_tasks_state`. Each move is one compare-and-set on the old state, and the state is written **before** the send or the line: of two callers one wins the write and only that one sends. So a reminder goes out at most once; a crash between the write and the send loses the reminder (never repeats it) and the next slot still writes the line. State `''`, the start turn is done and the goal has no open leaf → one reminder through `sessionmsg.SendFromOwnerChat` to each armed session of the goal with no parent (at most 3, lowest ids), state `reminded`. State `reminded` and still no leaf → the line "**No tasks under the goal** · the session named none" with `InsertWatchmanChatNoteTx` (key `no-tasks`), state `closed`. A leaf in either state → `closed`, no line. No armed session to remind → straight to the line.
  - Callers: `finishCheckin` after a start turn, and `runCheckin` at the top of **every** slot while `start_done_at` is set and the state is not `closed`, before the digest comparison and without a model call. So a quiet slot still moves it, and a process that died after the start turn was marked done and before the step ran is picked up by the next slot.

- [ ] **Step 1: Update the pinned message text tests** to the new `HandedOverText`: it ends with "Reply in your next turn with: what done means, the tasks left, what blocks you. Create a target under target #<goal> for every task that is not on the board."
- [ ] **Step 2: Write the migration and column tests:** `TestMigration280_FillsEveryExistingRow`; `TestHandOver_NewGoalHasEmptyStartDone` and `TestHandOver_RearmKeepsStartDone`.
- [ ] **Step 3: Write the start-turn tests:** `TestStartTurn_RulesOnlyInTheFirstTurn` (the prompt of the first check-in holds `StartTurnRules` and `session_reply`; the second does not); `TestStartTurn_GoalSetActsOnceThenCards` (applied with `previous` in the result while pending; a card after `start_done_at` is set); `TestStartTurn_OldGoalGetsCard` (a row filled by the migration); `TestStartTurn_RewritesGoalAndCriteriaOnce` (a criterion reworded and one dropped: applied, the action row's `previous` holds all the old ones) and `…CannotChangeSettings` (`watchman_instruction_set` is still a card; no settings tool is on the surface — `TestMCP_NoWatchmanSettingsWrite` unchanged); `TestStartTurn_HardLimitTextRefused`; `TestStartTurn_RestoreFromActionRow` (an owner turn calls `watchman_goal_set` with the `previous` of the applied row; the goal equals the old one); `TestStartTurn_DiesBeforeReply` (`start_done_at` still empty, the rerun is a start turn, its `watchman_goal_set` is refused as already done); `TestStop_PullsTheFirstCheckin` (a stop 1 min after the hand-over makes the goal due now; a stop after the start turn changes nothing; a slot being run is not touched); `TestNoTasksStep_OneReminderThenOneLine`; `TestNoTasksStep_ClosesInAQuietSlot` (equal digest, no spawn, the line is written); `TestNoTasksStep_DiedAfterStartDone` (`start_done_at` set, state `''`, `finishCheckin` never called the step: the next slot sends the reminder); `TestNoTasksStep_DiedBetweenWriteAndSend` (state `reminded`, no message row: no second reminder, the next slot writes the line); `TestNoTasksStep_TasksAfterTheReminder` (a leaf appears: `closed`, no line); `TestNoTasksStep_TwoCallersOneReminder` (two connections); `TestNoTasksStep_NoArmedSession`; `TestNoTasksStep_ThreeOfFiveSessions`; `TestRunCheckin_StartTurnIsNeverQuiet` (an empty `start_done_at` and an equal digest: the turn runs).
- [ ] **Step 4: Run** `go test ./internal/watchmangoal ./internal/db -run 'TestMigration280|WatchmanStart' ./cmd -run 'TestStartTurn|TestRunCheckin_StartTurnIsNeverQuiet' ./internal/watchmanact -run TestStop_Pulls` — FAIL.
- [ ] **Step 5: Implement.** `cmd/mcp.go` sets `access.StartTurn` from `WatchmanStartPending` when the origin is `watchman`. `finishCheckin` marks the start done in the reply's transaction and then calls `NoTasksStep` and the "Under control" writer of Task 15 (outside the transaction).
- [ ] **Step 6: Run** — PASS; guard suites (`TestChatMessageInserts_AllLink`, `TestWATCHMAN07_*`). Commit `feat(watchman): the start turn learns the tasks and sets the goal once`.

### Task 15: The "Under control" line

**Depends on:** none (code); merged after #3907 is in the umbrella. **Spec:** 3.3, D4.

**Files:**
- Create: `internal/watchmangoal/under_control.go`, `internal/watchmangoal/under_control_test.go`.
- Modify: `internal/watchmangoal/handover.go` (one call after the commit).

**Interfaces:**
- Produces: `func watchmangoal.UnderControlText(leaves []db.Target) string` and `func watchmangoal.WriteUnderControl(ctx context.Context, d *db.DB, targetID int64) error` — reads `WatchmanOpenLeaves`, writes the line with `InsertWatchmanChatNoteTx` under the key `under-control-<count>-<hash of the leaf ids>`, so the same set is written once; no leaves → no line. Called by the hand-over (after its commit) and by Task 14 after the start turn.

- [ ] **Step 1: Write the tests:** `TestUnderControl_TwelveLeaves` (the text starts "**Under control** · 12 tasks", 12 list rows "title — status"); `TestUnderControl_EightyLeaves` (50 rows and "and 30 more on the board"); `TestUnderControl_NoLeavesNoLine`; `TestUnderControl_OncePerChange` (two calls → one row; a new leaf → a second row); `TestUnderControl_OneLeaf` ("1 task"); `TestHandOver_FailureOfTheLineKeepsTheHandOver` (the writer fails → the hand-over is committed, the error is logged).
- [ ] **Step 2: Run** `go test ./internal/watchmangoal -run 'TestUnderControl|TestHandOver_FailureOfTheLine'` — FAIL.
- [ ] **Step 3: Implement** (a title is cut to 80 runes and its Markdown control characters are escaped).
- [ ] **Step 4: Run** — PASS; `go test ./internal/db -run TestChatMessageInserts_AllLink`. Commit `feat(watchman): the chat lists the tasks under control`.

### Task 16: Board writes scoped to the goal

**Depends on:** Task 7. **Spec:** 3.4, D18. Migration **00278**.

**Files:**
- Create: `internal/db/migrations/00278_watchman_board_trust.sql` (seed rows `('create_targets'|'update_target', 'watchman', 'execute')` in `tool_trust`; Down deletes them).
- Modify: `internal/tools/workbench_targets.go` (`scopeTargetItems`, `applyTargetUpdate`), `internal/tools/workbenches.go` (`workbenchSurfaces` for the two tools), `internal/orchestrator/tools.go` (`WriteTools`), `cmd/narrow_surface_test.go` (the write-tool list gains the two names).
- Test: `internal/tools/workbench_targets_watchman_test.go` (new).

**Interfaces:**
- Produces: on a binding with `Surface == SurfaceWatchman` (then `GoalTargetID > 0`): `create_targets` refuses a `parent_id` outside the goal's subtree and defaults a missing one to the goal; `update_target` refuses a target outside the subtree, a `parent_id` outside it, and `status` `done` or `dismissed` ("Watchman cannot finish a task"); every text passes `watchman.TextLimit`. Other surfaces are unchanged.

- [ ] **Step 1: Write the tests:** `TestWatchmanCreateTargets_OutsideSubtreeRefused`; `…DefaultsToTheGoal`; `TestWatchmanUpdateTarget_DoneAndDismissedRefused`; `…BlockedTodoPriorityTextAllowed`; `…MoveOutsideRefused`; `…HardLimitTextRefused`; `TestCreateTargets_SessionSurfaceUnchanged`; `TestCheckin_CreateTargetsRerunCreatesOnce` (`cmd`: the rerun of a slot gets the stored result, the board holds one set).
- [ ] **Step 2: Run** `go test ./internal/tools -run 'TestWatchman(Create|Update)|TestCreateTargets_SessionSurface' ./cmd -run TestCheckin_CreateTargetsRerun` — FAIL.
- [ ] **Step 3: Implement** with `db.InTicketSubtree`. The status write stays one conditional row update; the status history records Watchman as the writer.
- [ ] **Step 4: Run** — PASS; guard suites (`TestProj12_*`). Commit `feat(watchman): Watchman adds and holds tasks under its goal only`.

### Task 17: `parallel_sessions` and the live count

**Depends on:** none. **Spec:** 4.1, D13 (Go and the tower interface; the pickers are Task 12, the check-in's start is Task 19). Review Focus 4.

**Files:**
- Modify (Go): `internal/db/watchman_project_settings.go`, `cmd/watchman_settings.go`, `internal/tower/api/watchman.go`, `internal/tower/api/testdata/WatchmanSettingsSetRequest.json`, generated interface files (`make gen-interface`), `internal/hub/slices/sources/watchman_session.go`, `internal/db/watchman_autofinish.go` (`WatchmanStart`, `claimWatchmanStart`, `WatchmanClaim`), `internal/watchmanact/starts.go` (`canStartUnder`, `MaxStartsPerDay`), `internal/watchmanact/twin.go:108` and `internal/daemon/watchman_twin.go:102` (`LiveForTarget`), `internal/watchmanact/drive.go:133` (`TargetLive`), `internal/watchmanact/twin_ask.go:557` (`startNext`).
- Test: `internal/db/watchman_project_settings_test.go`, `internal/db/watchman_autofinish_test.go`, `internal/watchmanact/starts_test.go`, `drive_test.go`, `fixstart_test.go`, the hub slice test.

**Interfaces:**
- Produces:
  - Setting key `parallel_sessions`, values `"1"`…`"6"`, default `"3"`; `func (db *DB) WatchmanParallelSessions(ctx context.Context, q Querier, workbenchID int64) (int, error)`.
  - `LiveForTarget func(ctx context.Context, root, except int64) ([]int64, error)` (ids of unfinished sessions under the armed root, rows with `parent_session_id` left out); `watchmanact.TargetLive(ctx, database, live, targetID, except) ([]int64, error)`.
  - `db.WatchmanStart.Replacing int64` and `db.WatchmanClaimAtLimit`; `claimWatchmanStart` counts, in its transaction, unfinished root sessions of the subtree + `watchman_starts` rows of the last 10 min not marked made, and returns `WatchmanClaimAtLimit` when `Replacing == 0` and the count ≥ the setting (read in the same transaction).
  - `watchmanact.MaxStartsPerDay = 30`.
  - Tower: `parallel_sessions` in the settings map and the hub record (the generated Swift of the interface package only).

- [ ] **Step 1: Write the settings tests:** values and default in `internal/db` and `cmd` (`TestWatchmanSettings_ParallelSessions`: `0`, `7`, `x` refused); the hub slice test gains the field; the golden request gains the key.
- [ ] **Step 2: Rewrite the one-live tests** to the limit (each keeps its case, at three): `TestStart_OneLivePerTarget` → refused at three live, allowed at two; `…SecondLiveSessionBlocksARestart` → a restart is **not** refused by the count (it stays refused by the retry rule inside 10 min); `…SiblingLeafLiveBlocksRestart`, `…LiveInArmedChildBlocksParent`, `TestDrive_NoStartWhileASessionLives`, `…NestedArmedTargetsDriveOnce`, `…TwoPassesAtOnceStartOnce`, `TestDrive_NoStartWhileMergePending` and the three of `fixstart_test.go` — as the spec's table says. Add `TestStart_SettingOneIsTodaysBehaviour` (with `parallel_sessions = 1` every original assertion holds).
- [ ] **Step 3: Write the new tests:** `TestClaim_TwoProcessesAtTheLimitOneStart` (two `*db.DB` on one file, two claims at count = limit − 1: one `Made`, one `AtLimit`); `TestClaim_UnmadeClaimCounts`; `TestClaim_ReplacingIgnoresTheLimit` (three owner sessions live, a restart claims); `TestClaim_SubSessionNotCounted`; `TestClaim_SettingLoweredStopsNothing` (3 → 1 with three live: no session stopped, a new claim `AtLimit`, a `Replacing` claim `Made`); `TestStartNext_RefusedAtTheLimit` and `…CountsInTheDailyCap`; `TestOwnerChatStart_NotRefusedByTheLimit` (and `TestStartFromGoal_SubSessionLimits` unchanged).
- [ ] **Step 4: Run** `go test ./internal/db -run 'TestWatchman(ProjectSetting|Claim)|TestClaim_' ./internal/watchmanact -run 'TestStart|TestDrive|TestMerge_FixStart' ./internal/orchestrator -run 'TestOwnerChatStart|TestStartFromGoal'` — FAIL.
- [ ] **Step 5: Implement, then `make gen-interface`.** `startNext` goes through `startForTarget` (cause `drive`). The in-process `lockStarts` stays as a fast path.
- [ ] **Step 6: Run** the same, plus `make gen-interface-check`, `make interface-test FILTER=GoldenRoundTripTests` — PASS; guard suites (`TestWATCHMAN04_*`, `TestLIVE01_*`). Commit `feat(watchman): up to parallel_sessions live sessions per goal`.

### Task 18: The drive gives each session one leaf

**Depends on:** Task 17. **Spec:** 4.2, D14.

**Files:**
- Modify: `internal/watchmanact/drive.go` (`driveTarget`), `internal/db/watchman_drive.go` (`WatchmanTargetBusy`, new leaf query), `internal/watchmanact/starts.go` (`StartReq.NextTask` → the leaf).
- Test: `internal/watchmanact/drive_test.go`, `internal/db/watchman_drive_test.go`.

**Interfaces:**
- Produces: `func (db *DB) WatchmanEligibleLeaves(ctx context.Context, rootID int64, now time.Time) ([]Target, error)` — leaves under the root that are `todo`, not held (`TargetHeldSQL`), with no open owner ask, no unfinished session bound to them and no `watchman_starts` row for them in the last 10 min; board order. `func (db *DB) WatchmanLeafBusy(ctx, leafID int64) (bool, error)` (a queued or deciding merge item, `waiting_fix`, a pending hand-over of that leaf); `WatchmanTargetBusy(rootID)` is true only for the final merge of the armed target. The session is started with `TargetID = leaf`, `root = armed target`, brief `Work on target #<leaf>`.

- [ ] **Step 1: Write the tests:** `TestDrive_ThreeLeavesThreeSessions` (three passes → three sessions bound to three different leaves; a fourth pass starts nothing at the limit); `TestDrive_OneStartPerPass`; `TestDrive_LeafLeavesTheListAtTheClaim` (the agent never sets `in_progress`; the next pass takes the next leaf); `TestDrive_WaitingFixBlocksOnlyItsLeaf`; `TestDrive_FinalMergeBlocksEveryStart`; `TestDrive_HeldAndAskedLeavesSkipped`; `TestDrive_TwoPassesAtOnceOneStartPerLeaf` (two connections); `TestDrive_LeafIsTheArmedTargetItself` (a goal with no children drives itself, brief `Work on target #<goal>`); update `TestWatchmanTargetBusy` to the narrowed rule and add `TestWatchmanLeafBusy`.
- [ ] **Step 2: Run** `go test ./internal/watchmanact -run TestDrive ./internal/db -run 'TestWatchman(TargetBusy|LeafBusy|EligibleLeaves)'` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** — PASS; guard suites. Commit `feat(watchman): the drive starts one session per leaf`.

### Task 19: Restart, fix session, the check-in's start and the wake rule under the count

**Depends on:** Tasks 7, 17. **Spec:** 4.1, 2.5, P4.

**Files:**
- Modify: `internal/watchmanact/stall_restart.go`, `internal/watchmanact/merge.go` (`startFixSession`), `internal/agentbus/wake.go` (`targetRule`), `internal/orchestrator/tools_sessions.go` (`runStart` and `runRestart` when `b.Unattended`).
- Test: `internal/watchmanact/stall_restart_test.go`, `fixstart_test.go`, `internal/agentbus/wake_test.go`, `internal/orchestrator/tools_sessions_test.go`.

**Interfaces:**
- Consumes: `db.WatchmanStart.Replacing`, `WatchmanClaimAtLimit`, `WatchmanParallelSessions` (Task 17); `tools.Binding.Unattended` and the check-in's start (Task 7).
- Produces: `agentbus.targetRule` refuses a wake only while the live count of the session's Watchman target ≥ the setting; a fix session is a new start (counted); a stall restart passes `Replacing`; a check-in's `start_project_session` is a counted start of a leaf with cause `drive`, refused at the limit with "the goal already runs N sessions".

- [ ] **Step 1: Write the tests:** `TestRestart_WithTwoLiveSiblingsStarts`; `TestRestart_AtAndAboveTheLimitStarts` (three owner sessions live); `TestFixStart_AtTheLimitParks` (and starts on a later pass under it); `TestWake_AllowedUnderTheLimit` and `TestWake_RefusedAtTheLimit`; `TestCheckinStart_RefusedAtTheLimit` and `…StartsUnderIt`; `TestCheckinStart_FailureCountsWithTheDrive` (one failed start of leaf L from a check-in and one from the drive: L is parked by the failed-start rule, and a sibling leaf still starts); `TestRestart_StallWatchAndCheckinOneStart` (both ask to restart session #7 inside the same minute: one `watchman_starts` row, the second refused by the 10 min retry rule).
- [ ] **Step 2: Run** `go test ./internal/watchmanact -run 'TestRestart|TestFixStart' ./internal/agentbus -run TestWake ./internal/orchestrator -run TestCheckinStart` — FAIL.
- [ ] **Step 3: Implement.** `restart_session` from a check-in goes through the same start path with `Replacing`.
- [ ] **Step 4: Run** — PASS; guard suites. Commit `feat(watchman): restarts and wakes follow the live count`.

### Task 20: A sub-session without a target is bound to its parent's

**Depends on:** Task 17. **Spec:** 4.3, D16.

**Files:**
- Modify: `internal/tools/workbench_sessions.go` (`startArgs`), `internal/db/watchman_autofinish.go` (`WatchmanSessionLeaves`), `internal/watchmanact/twin.go` (`RunOnce` calls the one-time pass), `internal/db/watchman_arming.go` or a new `internal/db/watchman_children.go` (the pass's query).
- Test: `internal/tools/workbench_sessions_test.go`, `internal/db/watchman_autofinish_test.go`, `internal/watchmanact/twin_test.go`, `cmd/workbench_brief_watchman_test.go`.

**Interfaces:**
- Produces: `start_session` with no `target_id`, called by a session for which `WatchmanSessionArmed` is true, passes `--target <parent's target>`; `func (db *DB) BindArmedChildren(ctx context.Context) (int, error)` — sets `target_id` of live sessions with `target_id = 0` whose parent is armed and has a target (one conditional `UPDATE`, repeatable); `WatchmanSessionLeaves` returns nothing for a row with `parent_session_id` whose parent is bound to the same target.

- [ ] **Step 1: Write the tests:** `TestStartSession_ArmedParentBindsChild` (and `…UnarmedParentDoesNot`, `…ExplicitTargetWins`); `TestChildOfArmed_IsCovered` (brief line present, stall watch sees it, a chat line names it); `TestChildOfArmed_NoNewTarget` (target count unchanged; not in "Under control"; not in the live count of Task 17); `TestSessionLeaves_ParentAndChildOneMergeItem`; `TestBindArmedChildren_Repeatable` (second call 0); `TestStartSession_StartFailsLeavesNothing`.
- [ ] **Step 2: Run** `go test ./internal/tools -run TestStartSession_ ./internal/db -run 'TestSessionLeaves|TestBindArmedChildren' ./internal/watchmanact -run TestChildOfArmed` — FAIL.
- [ ] **Step 3: Implement.** Arming is still read from the session's own target; no walk over parents.
- [ ] **Step 4: Run** — PASS; guard suites (`TestWATCHMAN04_*`, `TestStartFromGoal_SubSessionLimits`). Commit `feat(watchman): a helper session is covered through its parent's target`.

### Task 21: Holds from the plan

**Depends on:** Tasks 13, 18. **Spec:** 4.4, D15. Migration **00281**. Review Focus 3.

**Files:**
- Create: `internal/db/migrations/00281_targets_blocked_by_plan.sql`, `internal/watchmanact/plan_holds.go`, `internal/watchmanact/plan_holds_test.go`.
- Modify: `internal/db/target_blocks.go` (`SetTargetBlockTx` and every clear write the flag), the writers listed in the spec's 4.4 (`internal/tools/workbench_blocked.go:258-283`, `internal/db/watchman_lines.go:119`, `internal/db/watchman_blocks.go:254`, `internal/watchmanact/lines.go:226`, the trigger `targets_clear_block`), `internal/watchmanact/blocks.go` (`CheckBlocks`), `internal/watchmangoal/handover.go` and `internal/tools/workbench_targets.go` (the two call sites, after their commit), `internal/db/schema.sql`, generated schema files.

**Interfaces:**
- Consumes: `plantask.Ref`, `plantask.Tasks`, `plantask.Read` (Task 13).
- Produces: column `targets.blocked_by_plan INTEGER NOT NULL DEFAULT 0`; `func watchmanact.SetPlanHolds(ctx context.Context, d *db.DB, rootID int64) (set int, err error)` — it takes no folder, because the Watchman chat that creates targets has none. A plan path is looked up, in this order, in the folder of each unfinished session bound under the root (`terminal_sessions.folder_path`, newest first) and then in the workbench's folders (`internal/db/workbench_folders.go`); the first folder that holds the file wins, and a path found nowhere sets no hold. For every leaf under the root whose intent names a plan task: finds the targets of its dependencies by their own intents, and sets `blocked`, `blocked_who = 'task'`, `blocked_on = <first unfinished dependency's target>`, `blocked_by_plan = 1`, only where the hold is empty or `blocked_by_plan = 1`. The plan is read before the write transaction.

- [ ] **Step 1: Write the tests:** `TestPlanHolds_ChainOfThree` (3 held on 2, 2 on 1; 1 done → `CheckBlocks` moves 2 to free and 3 stays on 2; 2 done → 3 free); `TestPlanHolds_NeverOverwritesAnothersHold` (an agent's and the owner's hold stay, flag 0); `TestPlanHolds_ClearedByAnotherWriterClearsTheFlag` (each of the five writers); `TestPlanHolds_MissingPlanSetsNothing`; `TestPlanHolds_FromTheWatchmanChat` (targets created on the Watchman surface, the plan lies in an armed session's worktree only: the holds are set); `TestPlanHolds_PlanInTheWorkbenchFolder` (no live session); `TestPlanHolds_UnknownSelfAndCycle` (a dependency with no target, on itself, 1→2→1: no hold for those lines, the call returns); `TestPlanHolds_RunsAtHandOverAndCreate`; `TestMigration281_…` and the schema tests.
- [ ] **Step 2: Run** `go test ./internal/watchmanact -run TestPlanHolds ./internal/db -run 'TestMigration281|TestSchemaGolden|TargetBlock'` — FAIL.
- [ ] **Step 3: Write the migration** (`ADD COLUMN`; the trigger `targets_clear_block` is re-created with the flag reset), mirror, regenerate; implement.
- [ ] **Step 4: Run** — PASS; guard suites. Commit `feat(watchman): holds from the plan's Depends on lines`.

### Task 22: One merge into the umbrella at a time

**Depends on:** none. **Spec:** 4.5.

**Files:**
- Modify: `cmd/workbench_brief.go:414-420` (`briefWatchmanLineText`), `internal/agentbus/claims.go` (`SweepStaleClaims`), `cmd/sync.go:3156` (the `live` map it already passes is the holder's live run; the sweep stores nothing new: a `merge:` claim older than 10 min whose holder is not in `live` is released).
- Test: `cmd/workbench_brief_watchman_test.go`, `internal/agentbus/claims_test.go`.

**Interfaces:**
- Produces: `agentbus.MergeClaimPrefix = "merge:"`, `agentbus.MergeStaleAfter = 10 * time.Minute`; `SweepStaleClaims` releases a claim with that prefix that was taken more than 10 min ago and whose holder is not live now (the general rule stays 24 h). The brief line: "Before you merge into the umbrella branch, claim `merge:<umbrella branch>`; release it after the push."

- [ ] **Step 1: Write the tests:** `TestBriefWatchmanLine_NamesTheMergeClaim` (an armed session whose target has an umbrella; a session with no umbrella gets no such line); `TestSweep_MergeClaimReleasedAfter10Min` (claim 11 min old, holder not live → released; 9 min old → kept; holder live → kept at 30 min); `TestSweep_OtherClaimsKeep24h`.
- [ ] **Step 2: Run** `go test ./internal/agentbus -run TestSweep ./cmd -run TestBriefWatchmanLine` — FAIL.
- [ ] **Step 3: Implement** (`umbrellaOf` is unexported in `watchmanact`: export it as `watchmanact.UmbrellaOf` with its signature unchanged).
- [ ] **Step 4: Run** — PASS; guard suites. Commit `feat(watchman): sessions take a claim before the umbrella merge`.

### Task 23: Close after the merge

**Depends on:** Task 18. **Spec:** 4.6, D17, 2.5.

**Files:**
- Create: `internal/watchmanact/close_merged.go`, `internal/watchmanact/close_merged_test.go`.
- Modify: `internal/watchmanact/twin.go` (`RunOnce`: the step after `Drive`), `internal/orchestrator/tools_close.go` (the checks of `runClose` move to an exported `orchestrator`-free function both call — put it in `internal/sessioncleanup` as `CloseChecks`), `internal/daemon/watchman_twin.go` (wires the close).

**Interfaces:**
- Produces: `func (t *Twin) CloseMerged(ctx context.Context) (closed int, err error)` — for every armed session: its leaf is `done`, its branch was verified merged by the merge step (`SettleWatchmanMergedTx` wrote it), it has no live child, and `sessioncleanup.CloseChecks(ctx, d, sessionID) error` passes → stop (if running), `sessioncleanup.ApplyClose`, one chat line "**Closed** · session #N after its merge" (P14; `InsertWatchmanChatNoteTx`, key `closed-<session>`).

- [ ] **Step 1: Write the tests:** `TestCloseMerged_AllFourConditions` (closed, one line); `…KeptWithLiveChild`, `…KeptWithUnmergedWork`, `…KeptOnSharedWorktree`, `…KeptWhenLeafNotDone`, `…UnarmedNeverTouched`; `TestCloseMerged_StopThenCrashClosesNextPass` (a fault between stop and close; the second pass closes; one line); `TestCloseSession_AgainstFinishSessionIsNoOp` (the row is finished and closed by `finish_session` between the read and the write: `close_session` returns "already closed", nothing removed twice).
- [ ] **Step 2: Run** `go test ./internal/watchmanact -run TestCloseMerged ./internal/orchestrator -run TestCloseSession_` — FAIL.
- [ ] **Step 3: Implement** (the row is re-read inside the close transaction; PROJ-18's checks are the moved ones, unchanged).
- [ ] **Step 4: Run** — PASS; `go test ./internal/sessioncleanup`; guard suites (`TestProj12_*`, `TestWATCHMAN08_*`). Commit `feat(watchman): close a session after its merge`.

### Task 24: Docs, inventory, the stay-green list

**Depends on:** all. **Spec:** Contracts and guard tests.

**Files:**
- Modify: `docs/inventory/agent-actions.md` (AGENT-04), `docs/inventory/watchman.md` (WATCHMAN-01 one line, new WATCHMAN-10, changelog), `docs/features/watchman.md`, `docs/features/agent-bus.md`, `docs/features/README.md`, `docs/guide/features/watchman.md`.

- [ ] **Step 1: Write the inventory text** exactly as the spec's "Inventory" paragraph says; WATCHMAN-10 names its guards `TestWATCHMAN10_CheckinActsOnlyOnArmed`, `TestCheckin_EleventhCallRefused`, `TestCheckinGate_RerunWithOtherTextActsOnce`, `TestStartTurn_GoalSetActsOnceThenCards`; the changelog line names the spec, ask #3395 and every rewritten guard.
- [ ] **Step 2: Update the feature notes and the guide page** (replace sentences; `go test ./docs/guide` keeps the 8 KB cap).
- [ ] **Step 3: Run the stay-green list once:** `go test ./cmd -run 'TestWATCHMAN0[1456789]|TestMCP_NoWatchmanSettingsWrite|TestBGAI01|TestLIVE01|TestProj12' ./internal/tools -run TestAskOnly_FilesCardDespiteExecuteTrust ./internal/mcp -run TestResultsFenced_Watchman ./internal/db -run TestChatMessageInserts_AllLink ./internal/orchestrator -run TestStartFromGoal_SubSessionLimits ./docs/...` — PASS, with no test file of that list in the umbrella's diff (`git diff main --stat -- <those files>` is empty except where the spec's table names the test).
- [ ] **Step 4: Commit** `docs(watchman): the manager — contracts, notes and guide`.


---

## Part 5 — the panel tells the truth (Tasks 25–35, board #3982)

**Mockup:** `docs/design/mockups/watchman-manager/index.html` (approved, asks #3402 and #3406). Part 5 starts after Tasks 7, 14 and 16 are merged into the umbrella; Tasks 26, 29 and 34's Go store part need none of them.

**Constraints added to the Global ones:**

- Migrations: **00282** Task 26, **00283** Task 30, **00284** Task 33, **00285** Task 34; and, outside Part 5, **00287** Task 37 (00286 is taken). Plain `ADD COLUMN`/`CREATE TABLE`/`INSERT`, no rebuild (`merge_cap` carries its CHECK in the `ADD COLUMN`). Each mirrors `schema.sql`, adds new tables to `TestAllTablesExist` and regenerates the golden and the Swift test schema.
- Exact texts. Panel and phone: "The tasks are elsewhere"; "No tasks under the goal yet"; "N of M tasks"; "Done when · N of M"; "Waits for 8 · <title>"; "all tasks merged ›"; "Being checked now"; "Not shown yet: <reason>"; "rewrite ›"; "No test, review or task can show this. Watchman proposes a wording."; "All tasks merged · 1 criterion needs a rewrite"; "Watchman's line waits N min: <reason>"; "Watchman's line was not delivered: <reason>"; "Running tests · 2 h 10 min · Watchman asked you whether to restart"; "You: <decision>". Button: "Watchman · 7/10 tasks · 10 h", "Watchman · 10 h", "Watchman · goal reached". Merging menu: "As the project", "Watchman merges tasks, I merge into main", "I merge everything"; note "Your rule for this goal. The project allows more." Refusals: "Queued for #N, not delivered yet"; "#N is working (<tool>, N min), not stalled"; "The tasks exist under #N. Move that group first."; "only the owner widens it, in the panel"; the closed card "the call ended at HH:MM, nothing to restart".
- Values: a long call is 2 h; `session_replies` limit 1–5, default 3, 2000 runes each; `last_reply` 300 runes; `lines` at most 10; `Elsewhere` at most 3; `watchman_criterion_tasks` at most 30 ids; a line shows in the panel when it waits 5 min or failed in the last 24 h.
- **Hops.** A task that adds a progress field carries it through `watchmangoal.Progress`, `cmd/watchman_progress.go`, `internal/hub/slices/sources/watchman_progress.go`, `WatchtowerCore/Models/WatchmanProgress.swift` and `WatchtowerKit/.../WatchmanSession.swift`, and extends the three hop tests: `TestWatchmanProgressJSON_CarriesPart5Fields` (`cmd`), `TestWatchmanProgressSlice_CarriesPart5Fields` (hub), `WatchmanProgressDecodeTests` (Kit; a missing field decodes to zero). The first task to land creates each test; later ones add their fields.
- **Surface and check-in.** The Watchman surface gains exactly three names: `session_replies` (read, Task 27), `watchman_criterion_tasks` (write, Task 30), `watchman_decision_record` (write, Task 33). Each of the three tasks adds its name to the Watchman row of `internal/tools/surfaces.go`, to `TestNarrowSurfaces_Pinned` (`internal/tools/narrow_surface_test.go`) and to the list in `TestAgent04_WatchmanChatMountsExactlyTheSpecSet` (`cmd/narrow_surface_test.go`); no other name is added. In a check-in: `watchman_criterion_tasks` acts (Task 30 appends it to `orchestrator.CheckinActs`, the eleventh name, and gives it the subject `criterion:<position>` in `CheckinSubject`); `watchman_decision_record` is not in the list and is refused (`ErrCheckinNotAllowed`); `merge_cap` of `watchman_instruction_set` stays a card.
- Guard tests: only the Part 5 rows of the spec's table change. `TestParseAccess_WatchmanActsInsideItsList` (rewritten by Task 7) gains the eleventh name in Task 30. `TestWATCHMAN07_*` gain the new columns in their fixtures and keep every assertion. New guards: `TestWATCHMAN01_GoalCapNarrowsTheMerge`, `TestWATCHMAN01_GoalCapHoldsAgainstTheInstruction`, `TestWATCHMAN01_GuardHookObeysTheGoalCap`.
- Swift tasks also run `make lint-swift`. The phone has no new control.

**Choices of Part 5:**

| # | Choice | Why |
|---|---|---|
| P15 | The long-call card is a pending `agent_actions` row of `restart_session` in the goal's chat (decision #891). Go files it in the stall watch's pass through the existing writer `db.InsertAgentAction`, whose `with` callback writes the `watchman_long_calls` row in the same transaction (an upsert that replaces the row of an earlier call of the session; a row that already names this call rolls both back). The table keeps the spec's three columns. The action's `args_json` carries `long_call_started_at`, set by Go only (it is not in the tool's schema, and a value a model sends is dropped before the insert); that argument, not a turn id, is what the apply step checks and what the pass reads to find its cards | Spec 5.4 fixes the behaviour (one card per call, closed with its call, the yes rechecked against `call_started_at`) and leaves the storage open. A `stall` item would be counted and deleted by the stall journal and would read as a stall on the panel; a new item kind needs a table rebuild. No new writer of `agent_actions`: the pinned list in `TestApprovalHook_EveryWriterNotifies` (`internal/db/approvals_test.go`) is unchanged, and the approval hook fires after the commit as for every proposal |
| P19 | A decision from the chat has no session, so `UNIQUE (session_id, decision)` does not hold for it (NULLs never collide). The tool reads for a row with the same goal target, `decided_by = 'owner'`, `session_id IS NULL` and the same text, and inserts only when there is none, both in one write transaction. Texts are compared trimmed, with runs of whitespace as one space and without case; the row keeps the text as first written. A rewording is caught one step earlier, by Watchman: the data block carries `owner_decisions`, the goal's last 50 rows of this tool (text cut to 200 runes, and time; the data block has to stay bounded, and 50 is the timeline's own cap, `maxTimeline`). An older decision said again in other words is a second row: a named limit, and the chat rule reads "When the owner decides something about the work, record it. Do not record a decision that `owner_decisions` already holds, in any wording." Go does not compare meanings; a rewording that Watchman records anyway is a second row | `BEGIN IMMEDIATE` puts two turns in a line; no new index, no migration of the table |
| P20 | The chat card of a `watchman_agent_line` action gets its state text from Go: the chat feed (`internal/chatengine/feed.go`) reads the message row by the id stored in the action's result and sends `state_text` for an action of `watchman_agent_line` only; the card's status label, a shared ChatUI component of the Mac and the iPhone, shows `state_text` when the feed sent one and its status word otherwise, so every other card is unchanged | One place decides the text for the Mac and the iPhone (the shared ChatUI) |
| P16 | "Settled by a declined card" is read from the move card's own row (goal, group, outcome); no new column | The card row already records the owner's answer |
| P17 | The Merging menu calls `watchtower watchman goal merge-cap --target N --cap <value>` | The panel's other goal writes go through the CLI; no new tower command |
| P18 | `session_replies`, `watchman_criterion_tasks` and `watchman_decision_record` live in `internal/watchmangoal/actions.go` beside `watchman_instruction_set` | One place for the goal chat's own tools |

**Review focus of Part 5:**

1. A hub older than the Mac app (a field missing in the slice): the phone and the panel draw the row without its second line, never a crash. Hop tests.
2. A goal with 300 tasks and 10 criteria: the links and `Elsewhere` are read in a fixed number of statements. Tests in Tasks 25 and 30.
3. A session that is closed while its line waits: the line ends `failed` with the reason, and the panel line appears. Task 26.
4. The owner picks a cap while a merge step runs: the step that already read the mode finishes; the next read sees the cap. Task 34.
5. A criterion linked to a task that is later dismissed or moved out of the goal: the link is dropped from the count, the row never shows "2 of 3" with a task that is gone. Task 30.

**Lanes of Part 5:**

| Lane | Tasks (in order) | Main packages |
|---|---|---|
| G | 26 → 28 | `internal/sessionmsg/delivery`, `internal/watchmanact`, `internal/watchmangoal`, `cmd` |
| H | 25, 27 | `internal/watchmangoal`, `internal/tools`, `internal/orchestrator` |
| I | 29 → 30 | `internal/watchmanact`, `internal/db`, `internal/watchmangoal`, `internal/prompts` |
| J | 33, 34 | `internal/watchmangoal`, `internal/db`, `internal/watchmanact`, `cmd`, Swift (the menu) |
| K | 31, 32 (after 25, 26, 28, 30) | Swift: Desktop, Kit, Mobile |
| — | 35 (after all) | docs, inventory |

Files more than one Part 5 lane edits: `internal/watchmangoal/progress.go` (25 `Elsewhere`; 26 `Lines`; 28 `NowSince`, `Stalled`, `LongCall`; 30 the criterion fields; 33 the count and today's `watchman` event — additions to the struct and to separate helper functions); `internal/watchmangoal/compose.go` (25, 26, 27, 28, 30 one data field each; 33 the field `owner_decisions` and its chat rule); `internal/watchmangoal/conversation.go` (28 only, the read `ConversationOf`); `internal/watchmangoal/actions.go` (27, 30, 33, 34 one tool or parameter each); the three hop tests; `WatchmanSidePanel.swift` (31 the rows, 34 the menu: 34 lands after 31).

### Task 25: Tasks under another target

**Depends on:** Task 16. **Spec:** 5.1, D26.

**Files:**
- Create: `internal/watchmangoal/elsewhere.go`, `internal/watchmangoal/elsewhere_test.go`.
- Modify: `internal/watchmangoal/progress.go`, `internal/watchmangoal/compose.go` (`tasks_elsewhere`), `internal/tools/workbench_targets.go` (the move and the `create_targets` refusal on the Watchman surface), the hops.

**Interfaces:**
- Produces: `type ElsewhereTarget struct{TargetID int64; Title string; OpenLeaves int; Clean bool}`; `Progress.Elsewhere []ElsewhereTarget`; `func Elsewhere(ctx, q db.Querier, goalTargetID int64) ([]ElsewhereTarget, error)`; `func GroupUnsettled(ctx, q db.Querier, goalTargetID int64) (groupID int64, unsettled bool, err error)`.

- [ ] **Step 1: Write the tests** of spec 5.1 by name: `TestProgress_ElsewhereNamesTheBoundTarget`, `…ElsewhereIsEmptyInsideTheSubtree`, `…ElsewhereIsTheNearestGroup`, `…ElsewhereNotCleanWithAForeignSessionOrGoal`, `…ElsewhereNotCleanOnOneBoundLeafOrANonEmptyGoal`, `TestWatchmanBoard_AdoptsACleanGroup`, `TestWatchmanBoard_NoNewTasksWhileAGroupIsElsewhere` (each case the spec lists), plus `TestProgress_ReadsOnlyTheSubtree` kept green, and `TestElsewhere_StatementCountDoesNotGrow` (300 against 3 targets).
- [ ] **Step 2: Run** `go test ./internal/watchmangoal -run 'Elsewhere' ./internal/tools -run TestWatchmanBoard` — FAIL.
- [ ] **Step 3: Implement.** The group rule: a bound target with children is its own group, a bound leaf's group is its parent, a loose leaf is its own group; never higher. `update_target` accepts `parent_id` = the goal's target only for a listed group; it acts in the start turn or the owner's turn when `Clean`, else files a card with both task counts. The refusal of `create_targets` reads `GroupUnsettled`; the owner's turn is never refused. One conditional update moves the group; a rerun is refused.
- [ ] **Step 4: Run** — PASS; hop tests; guard suites. Commit `feat(watchman): name the tasks that live under another target`.

### Task 26: The state of a line to an agent

**Depends on:** none. **Spec:** 5.2, D27. Migration **00282**.

**Files:**
- Create: `internal/db/migrations/00282_watchman_line_state.sql` (`session_messages.hold_reason TEXT NOT NULL DEFAULT ''`; `session_messages.failed_at TEXT`; table `watchman_long_calls(session_id INTEGER PRIMARY KEY REFERENCES terminal_sessions(id) ON DELETE CASCADE, call_started_at TEXT NOT NULL, card_at TEXT)`).
- Modify: `internal/sessionmsg/delivery/deliver.go`, `internal/watchmangoal/actions.go` (the result of `watchman_agent_line` with the message id), `internal/chatengine/feed.go` (`state_text` of the action card, P20), the chat card's status label in the shared ChatUI (it shows `state_text` when present), `internal/watchmangoal/compose.go` (`lines`), `internal/watchmangoal/progress.go`, the hops, `internal/db/schema.sql`.

**Interfaces:**
- Produces: `type LineState struct{MessageID, SessionID int64; State, Reason string; QueuedAt time.Time}`; `TaskProgress.Line *LineState`; the data field `lines`.

**Already in main since this plan was written (PR #1383, controller's note of 2026-12-29).** `internal/sessionmsg/delivery/goal_notes.go` writes chat notes about a goal line (`held:<hold>` after a minute, `failed`, `typed`, `delivered`; key `watchman:line:<message id>:<stage>`); `internal/watchmangoal/compose_lines.go` gives the data field `lines` (`lineData`: state, reason, `held_by` read from those notes, `left_input_at`; newest 10) and the chat rules already say that an applied line is queued, not delivered. This task therefore does not add `lines` and does not touch the notes: it adds the column `hold_reason` (the hold now, also for a goal with no chat and inside the first minute), a field `hold` in `lineData` read from it, the tool result, the card's `state_text` and `TaskProgress.Line`. `TestWatchmanData_LinesListWaitingAndFailed` extends the existing tests of `latestLines`. The spec's rule sentence is added to the chat and check-in rules only where no rule there already says the same; no rule is said twice. The column is written where the deliverer already learns the hold (`holdOf`), by the deliverer only.

- [ ] **Step 1: Write the tests:** `TestHeldLineStoresItsReason`, `TestHoldReasonWrittenOnceWhileUnchanged`, `TestHoldReasonSurvivesRestart`, `TestWatchmanData_LinesListWaitingAndFailed`, `TestAgentLineResult_SaysNotDeliveredYet`, `TestLineOfAClosedSessionFails`, `TestAgentLineCard_ShowsTheLineState` (`internal/chatengine`: "waiting: the agent is busy" for every `agent_busy` hold, "delivered 12:31", "not delivered: the session is not running" for `not_running`, "not delivered: the session is closed" for `not_found` and `not_a_peer`, "delivery not confirmed" for a line that may have gone in; a message row that is gone gives no `state_text` and the card keeps its status word), and ChatUI tests that the label prefers `state_text` and that a card of any other tool, with or without the field, shows its status word as today, and that the icon follows the line (arrow, check, failure).
- [ ] **Step 2: Run** the two packages — FAIL.
- [ ] **Step 3: Implement.** The deliverer writes `hold_reason` only when it differs from the stored one (one autocommit update, no write per tick) and clears it on delivery. The rule text of spec 5.2 goes into the chat and check-in rules.
- [ ] **Step 4: Run** — PASS; `go test ./internal/db -run 'TestSchemaGolden|TestDesktopTestSchema|TestAllTablesExist' -update` once, then without `-update`; hop tests. Commit `feat(watchman): a line to an agent shows whether it arrived`.

### Task 27: Watchman reads a session's replies

**Depends on:** Tasks 1, 14. **Spec:** 5.3, D28.

**Files:**
- Modify: `internal/watchmangoal/actions.go` (the read `session_replies`), `internal/tools/surfaces.go` (the Watchman row gains the name), `internal/tools/narrow_surface_test.go` (`TestNarrowSurfaces_Pinned`), `internal/watchmangoal/compose.go` (`last_reply`), `cmd/narrow_surface_test.go` (the read list of `TestAgent04_…`).
- Test: `internal/watchmangoal/session_replies_test.go` (new).

- [ ] **Step 1: Write the tests:** `TestSessionReplies_NewestFirstCutAndFenced` (newest first, 2000 runes, the fence, a session outside the goal's tree refused, limit 0 and 6 refused), `TestSessionReplies_OutsideTheGoalTreeRefused`, `TestSessionReplies_NoTranscriptIsNotAnError` (a session with no transcript yet and an agent kind that has none: the result is "no reply text can be read for #N", not an error, and `last_reply` is absent from the data block), `TestWatchmanPrompt_SessionRepliesRule` (both providers: the chat and check-in rules carry "Read a session's answer with `session_replies`. Never ask the owner to paste a session's text. Never tell the owner to open a session you hold."), `TestWatchmanData_LastReplyPerArmedSession` (300 runes).
- [ ] **Step 2: Run** — FAIL. **Step 3: Implement** on the feed reader Task 14 uses for `session_reply`, with `db.InGoalSessionTreeTx` in a read-only transaction. Add the rule text of 5.3.
- [ ] **Step 4: Run** — PASS; `go test ./internal/tools -run TestNarrowSurfaces ./internal/mcp -run TestResultsFenced`. Commit `feat(watchman): read what a session answered`.

### Task 28: Working or stalled

**Depends on:** Tasks 7, 26. **Spec:** 5.4, D29.

**Files:**
- Modify: `internal/watchmangoal/progress.go` (`Activity.Since`, `TaskProgress.NowSince`, `Stalled`, `LongCall`), `cmd/watchman_progress.go` and `internal/hub/slices/sources/watchman_progress.go` (the call's start), `internal/watchmanact/stall.go` (the long-call pass), `internal/orchestrator/tools_sessions.go` (the check-in's restart refusal; the yes of a long-call card), `cmd/watchman_checkin.go` (the digest inputs), the hops.
- Test: `internal/watchmanact/long_call_test.go` (new) and the packages' own files.

- [ ] **Step 1: Write the tests:** `TestProgress_StalledOnlyFromAParkedRow`, `TestProgress_NowCarriesItsStart`, `TestCheckin_RestartRefusedWhileTheSessionWorks`, `TestCheckinDigest_MinutesDoNotWakeTheModel`, `TestCheckinDigest_LongCallDoesNotWakeTheModel`, `TestStallWatch_LongCallFilesOneCard`, `TestLongCallCard_ClosesWhenTheCallEnds`, `TestLongCallCard_YesAfterTheCallEndedRestartsNothing`; `TestProgress_NoDurationUnderAMinute`; `TestProgress_UnreadableActivityIsZero` (no duration, and the check-in's restart refusal falls back on the session-state row: a running turn is refused, an idle one acts); `TestCheckin_RestartAfterTheCallEndedIsRefusedOnce` (the call ends between the read and the restart: one refusal, the next slot decides again); `TestCheckinPrompt_StalledRule` (the rule text of 5.4 is in the check-in and chat rules, and the data block carries `now`, `now_for_min`, `stalled`, `long_call` per session); `TestLongCallCard_IsNoStallItem` (no `watchman_items` row, `Stalled` stays false, the stall journal's counts do not change); `TestLongCallCard_SessionDeletedClosesTheCard` (the session is deleted, its `watchman_long_calls` row goes with it by the cascade: the next pass still finds the card by its argument and closes it with "session #N is gone, nothing to restart"; a yes pressed before that pass restarts nothing and answers with the same text); `TestLongCallCard_GoalWithoutAChatWaits` (no chat: no card, no row, no chat opened, `long_call` false and the panel note without the "asked you" part; the chat appears: the next pass files one card); `TestStallWatch_SecondLongCallOfASessionGetsItsCard` (the first call's card is closed and its row stays; a second call of the same session reaches 2 h: the row is replaced and one new card is filed); `TestStallWatch_CardedCallIsSkippedWithoutAnError` (the next passes write nothing and log nothing; two passes at once: one card, the loser gets `errLongCallCarded` and reports no failure); `TestLongCallCard_InsertFailsLeavesNoRow` (the action insert fails: no `watchman_long_calls` row, the next pass files the card); `TestLongCallCard_ModelCannotSetTheArgument` (`restart_session` called by a model with `long_call_started_at`: the value is dropped); `TestApprovalHook_EveryWriterNotifies` stays green unchanged. All on the fake clock.
- [ ] **Step 2: Run** — FAIL.
- [ ] **Step 3: Implement.** The digest takes `stalled`, each line's state and reason, the hash and time of `last_reply`, the ids of `tasks_elsewhere`; no tool name, no minutes, no `long_call`. The long-call pass, per armed session with a call open for 2 h: read the goal's chat with a new read-only helper, `func ConversationOf(tx *sql.Tx, targetID int64) (convID int64, ok bool, err error)` in `internal/watchmangoal/conversation.go` (the same `SELECT` as `ConversationFor`, no insert; `ConversationFor` creates the chat when there is none and is not called by the pass). A goal with no chat gets no card in this pass and no `watchman_long_calls` row, so the first pass after the chat exists files it; the pass never opens a chat (a chat is opened by the owner, the start turn of the hand-over or a check-in, as today). Until then the panel row reads "Running tests · 2 h 10 min" without "Watchman asked you whether to restart": that part is shown only when the row of the call has its `card_at`. Then `db.InsertAgentAction` of `restart_session` (pending, the goal's chat, `long_call_started_at` in the arguments) with the write of `watchman_long_calls` in its `with` callback (P15). Before the insert the pass reads the session's row: a row that names this call (`call_started_at` equal) means the card is filed, and the session is skipped with no write and no error. Otherwise the callback runs `INSERT … ON CONFLICT(session_id) DO UPDATE SET call_started_at = excluded.call_started_at, card_at = excluded.card_at WHERE call_started_at <> excluded.call_started_at`, so the row of an earlier call of the same session is replaced. Zero rows changed there means another pass filed the card between the read and the write: the callback returns `errLongCallCarded`, both rows roll back, and the pass counts it as skipped; any other error is a failure and is logged. The same pass closes stale cards without the table: it reads the pending `restart_session` actions that carry `long_call_started_at` (a read, `db.PendingLongCallCards`) and, for each whose session is gone or whose call is no longer the open one, calls `ExpireAgentActionKeepingRule` from `pending` with "the call ended at HH:MM, nothing to restart" or "session #N is gone, nothing to restart". On approve, `restart_session` with that argument compares it with the session's open call first: a call that ended, a newer call or a deleted session restarts nothing and answers with the same text. Writers: the pass files and expires; the owner approves or rejects; `ExpireAgentActionKeepingRule` moves only a `pending` row, so a yes that won the race stands and is then checked at apply time. The panel's stalled line ("Stalled: no step for 12 min · restarted at 12:31") reads the parked `watchman_stalls` row only.
- [ ] **Step 4: Run** — PASS; hop tests; guard suites. Commit `feat(watchman): a long run is not a stall`.

### Task 29: The judge follows the task list

**Depends on:** none. **Spec:** 5.5, D30.

**Files:**
- Modify: `internal/db/watchman_judge.go` (due on a new target and on a changed `parent_id`, old and new ancestors), `internal/watchmanact/judge.go` (the event rule).
- Test: `internal/db/watchman_judge_test.go`, `internal/watchmanact/judge_test.go`.

- [ ] **Step 1: Write the tests** of spec 5.5: `TestWatchmanGoalsDueOnNewTask` (a task created under the goal sets `judge_due_at`; a move in and a move out set it for both goals), `TestJudge_RewordedWhyLogsNoEvent`, `TestJudge_ChangedEvidenceLogsAnEvent`; `TestJudge_TriggerMidRunStaysDue` stays green unchanged.
- [ ] **Step 2: Run** — FAIL. **Step 3: Implement** in the transactions that already write the target; the row's `why` is still updated without an event.
- [ ] **Step 4: Run** — PASS; `go test ./cmd -run TestWATCHMAN07`. Commit `fix(watchman): judge again when the tasks change, log only changes`.

### Task 30: Criteria know their tasks

**Depends on:** Tasks 7, 14, 29. **Spec:** 5.6, D24, D25, D33. Migration **00283**.

**Files:**
- Create: `internal/db/migrations/00283_watchman_criterion_tasks.sql` (table `watchman_criterion_tasks(criterion_id, target_id, PRIMARY KEY(criterion_id, target_id))` with both foreign keys `ON DELETE CASCADE`; `watchman_criteria.uncheckable INTEGER NOT NULL DEFAULT 0`; `watchman_criteria.rewrite_card_rev INTEGER NOT NULL DEFAULT 0`; the `tool_trust` seed row of `watchman_criterion_tasks`).
- Modify: `internal/watchmangoal/actions.go` (the tool), `internal/tools/surfaces.go` (the Watchman row), `internal/tools/narrow_surface_test.go` (`TestNarrowSurfaces_Pinned`), `internal/orchestrator/tools.go` (`WriteTools`), `internal/orchestrator/access.go` (`CheckinActs` gains the name), `internal/orchestrator/checkin_gate.go` (`CheckinSubject`: `criterion:<position>`), `internal/orchestrator/access_test.go` (`TestParseAccess_WatchmanActsInsideItsList`: eleven act), `internal/watchmangoal/goal.go` (`SetTx` copies the links of a criterion whose text is unchanged, resets `uncheckable`), `internal/watchmanact/judge.go` (`checkable`), `internal/prompts/defaults.go` (`defaultWatchmanDraft` and the judge prompt), `internal/watchmangoal/compose.go` (the mark, the start-rule sentence), `internal/watchmangoal/progress.go` (per criterion: `Tasks`, `Merged`, `WaitsFor`, `Uncheckable`, `JudgedAfterMerge`; `Progress.HeldByRewrite`), the hops, `internal/db/schema.sql`, `cmd/narrow_surface_test.go`.

**Contracts this task touches:** WATCHMAN-07 (the judge alone writes verdicts; `uncheckable` is its second column, the guards `TestWATCHMAN07_EditResetsVerdict` and `TestWATCHMAN07_OnlyJudgeWritesVerdicts` gain the column in their fixtures and keep every assertion); AGENT-04 (one new name on the Watchman surface, `TestAgent04_WatchmanChatMountsExactlyTheSpecSet` and `TestNarrowSurfaces_Pinned` gain it); WATCHMAN-10 (the check-in's list and its one-call-per-subject rule gain the tool); D20 (the rewrite goes through `watchman_goal_set`, a card after the start turn); `TestOrchestratorTools_SeedEqualsWriteTools` (the seed row is in this task's migration). The text of the inventory entries is written by Task 35.

**Interfaces:**
- Produces: tool `watchman_criterion_tasks(criterion int, revision int, target_ids []int64)`; `type CriterionProgress struct{ID int64; Tasks, Merged int; WaitsFor []int64; Uncheckable, JudgedAfterMerge bool}`; `Progress.Criteria []CriterionProgress`; `Progress.HeldByRewrite bool`.

- [ ] **Step 1: Write the tests** of spec 5.6 by name, among them `TestCriterionTasks_ReplaceAndScope` (a target outside the subtree, a non-leaf, a stale revision, 31 targets: refused), `TestSetTx_KeepsLinksOfUnchangedText`, `TestProgress_CriterionCountsItsLinkedTasks`, `TestJudge_UncheckableIsStoredAndStaysOpen`, `TestRewriteCard_OncePerRevision`, `TestProgress_HeldOnlyByARewrite`, `TestProgress_CheckedNowOnlyBeforeTheJudgeRan`, `TestProgress_DismissedTaskLeavesTheCount`, `TestCheckin_CriterionTasksOncePerCriterion` (`cmd`: a rerun of the slot with other ids for the same criterion is refused with the stored result; a second criterion passes; the call counts in the budget of ten), `TestJudge_MissingCheckableIsTrue`, the prompt tests on both providers, and a statement-count test.
- [ ] **Step 2: Run** — FAIL.
- [ ] **Step 3: Implement.** The verdict's writer stays the judge alone; `uncheckable` is written in the same update as the verdict. The rewrite card and `rewrite_card_rev` are written in one transaction. `JudgedAfterMerge` compares `judged_at` with the last linked task's merge time and is false while `judge_due_at` is set.
- [ ] **Step 4: Run** — PASS; schema goldens; `go test ./cmd -run 'TestWATCHMAN07|TestOrchestratorTools_SeedEqualsWriteTools'`; hop tests. Commit `feat(watchman): each criterion shows the tasks it waits for`.

### Task 31: The panel on the Mac

**Depends on:** Tasks 25, 26, 28, 30. **Spec:** 5.1, 5.2, 5.4, 5.6.

**Files:**
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Models/WatchmanPanelPlan.swift`, `WatchmanProgress.swift`, `WatchtowerDesktop/Sources/WatchtowerCore/Services/WatchmanArmingCopy.swift` (texts), `WatchtowerDesktop/Sources/Views/Workbench/Watchman/WatchmanSidePanel.swift`, `WatchmanProgressBars.swift`.
- Test: `WatchtowerDesktop/Tests/Core/WatchmanPanelPlanTests.swift`.

**Mockup states this task draws** (`docs/design/mockups/watchman-manager/index.html`): 1 and "The same, after Watchman moved it"; 2, "A criterion not met", 2a, 2b, "Goal reached", "All tasks merged, one criterion needs a rewrite"; 3, "A real stall", "A tool call open for 2 h"; 4 and "The line failed"; 5; 8. State 6 and the menu belong to Task 34, state 7 and the iPhone blocks to Task 32, state 9 (the chat card of a line) to Task 26; state 9 was added after asks #3402 and #3406 and was approved by its own design ask, #3414. A row the mockup does not show is not added.

- [ ] **Step 1: Write the tests** in `WatchmanPanelPlanTests`: one per row kind of the mockup (the top bar of tasks, no criteria bar; "Done when · N of M"; each criterion meta and second line incl. "Being checked now" against "Not shown yet: …"; the rewrite row; the held top line; a task's second line for a run, a stall, a waiting and a failed line, a long call, no duration under a minute, the stalled line "Stalled: no step for 12 min · restarted at 12:31"; the decision row "You: …"; "The tasks are elsewhere"; "No tasks under the goal yet"; a missing field draws no second line).
- [ ] **Step 2: Run** `make test-swift FILTER=WatchmanPanelPlanTests` — FAIL. **Step 3: Implement** with design-kit rows only; the plan model decides every text, the view draws it.
- [ ] **Step 4: Run** — PASS; `make lint-swift`; `make desktop-shots DESKTOP_SHOTS=<dir>` and compare the panel with the mockup. Commit `feat(desktop): the Watchman panel counts tasks and says what each line waits for`.

### Task 32: The button, the counters and the iPhone

**Depends on:** Tasks 25, 26, 28, 30. **Spec:** 5.6, D24.

**Files:**
- Modify: `WatchmanArmingCopy.swift` (`stripGoal`), the `WatchmanArmedState.Progress` type (`merged`, `tasks`), `WatchmanSessionCopy` (`counters`), `WatchtowerKit/Sources/WatchtowerKit/Models/WatchmanSession.swift`, `WatchtowerMobile/Sources/Features/Workbench/Watchman/WatchmanPhoneText.swift`, `WatchmanListBlock.swift`, `WatchmanSessionPanel.swift` (`WatchmanCriteriaBar` removed), `WatchmanLines.swift`, `WatchmanDetailView.swift`.
- Test: `WatchtowerDesktop/Tests/WatchmanArmingTests.swift`, `WatchtowerDesktop/Tests/Core/WatchmanPanelPlanTests.swift`, `WatchtowerMobile/Tests/WatchmanListBlockTests.swift`, a new `WatchtowerMobile/Tests/WatchmanProgressRowsTests.swift`, Kit `WatchmanProgressDecodeTests`.

**Mockup states this task draws:** 7 with its three "The button…" blocks, 8 (the counters line), and the five iPhone blocks (Progress screen, the session block now/after, the rewrite top line, the list row).

- [ ] **Step 1: Write the tests:** the three `stripGoal` cases (tasks, no tasks, goal reached); `counters` starts with tasks and the "Done when: 1 of 3" line; the list row "1 of 4 tasks" and its spoken text; the session block (tasks count, tasks bar, "No tasks under the goal yet", the held top line); each row kind of the Progress screen.
- [ ] **Step 2: Run** `make test-swift FILTER='WatchmanArmingTests|WatchmanPanelPlanTests'`, `make kit-test FILTER=WatchmanProgressDecodeTests`, `make mobile-test MOBILE_FILTER='WatchmanListBlockTests|WatchmanProgressRowsTests'` — FAIL. **Step 3: Implement.**
- [ ] **Step 4: Run** — PASS; `make lint-swift`; `make mobile-shots` and compare with the mockup's iPhone blocks. Commit `feat(watchman): the button and the iPhone count tasks`.

### Task 33: The owner's decision from the chat

**Depends on:** Task 7. **Spec:** 5.7, D31. Migration **00284**.

**Files:**
- Create: `internal/db/migrations/00284_watchman_decision_record_trust.sql` (the `tool_trust` seed row).
- Modify: `internal/watchmangoal/actions.go` (the tool), `internal/tools/surfaces.go` (the Watchman row), `internal/tools/narrow_surface_test.go` (`TestNarrowSurfaces_Pinned`), `internal/orchestrator/tools.go` (`WriteTools`), `internal/db/session_decisions.go` (`RecordOwnerChatDecision`), `internal/watchmangoal/progress.go` (the count, the row "You: …", today's `TimelineEvent` of kind `watchman` and `owner_decisions` in the data block), `internal/watchmangoal/compose.go` (the chat rule "When the owner decides something about the work, record it."), `cmd/narrow_surface_test.go`.

**Interfaces:**
- Produces: `func (db *DB) RecordOwnerChatDecision(ctx context.Context, workbenchID, goalTargetID int64, decision, ownerQuote string) (id int64, created bool, err error)` (P19).

- [ ] **Step 1: Write the tests** of spec 5.7: `TestDecisionRecord_QuoteMustBeTheOwnersWords` (the owner's turn with a quote that is in the message writes one `session_decisions` row with `decided_by = 'owner'`; a quote that is not a substring is refused; a quote found only in a fenced read or a session's text is refused); `TestDecisionRecord_RefusedInACheckin`; `TestDecisionRecord_SameDecisionOnce` (the rerun of a killed turn, a second turn with the same text, and two calls at once on two connections: one row, both get its id; the same text under another goal writes its own row; the same text with other case and spacing is the same row; `TestWatchmanData_OwnerDecisions` (the last 50 rows of this tool for the goal, newest first, the 51st left out, a text cut to 200 runes, none of a session's `record_decision`) and `TestWatchmanPrompt_DecisionRule` (both providers carry the rule with "in any wording"); a session's `record_decision` with the same text is untouched); `TestProgress_OwnerChatDecisionIsInTodaysTimeline` (a `TimelineEvent` of the existing kind `watchman` with no `Ref`: Go keeps its four kinds, and the timeline rows of the Mac and the iPhone draw it as they draw every `watchman` event, with no Swift change; a row without a `Ref` opens nothing; text "You: do all tasks, keep task 8", at the row's time; yesterday's row is counted and not in the timeline; a rerun adds no second event); `TestProgress_CountsOwnerChatDecisions`; `TestProgress_DecisionsAndCorrections` and `TestProgress_OwnerMergeIsNoDecision` stay green unchanged.
- [ ] **Step 2: Run** — FAIL. **Step 3: Implement** as P19 says: the row has no session, so the table's unique key does not guard it; the read and the insert share one write transaction. It is a plain `INSERT`, so `TestSDEC02_SessionDecisionsAreAppendOnly` stays green unchanged.
- [ ] **Step 4: Run** — PASS; seed guard. Commit `feat(watchman): count the decision the owner states in the chat`.

### Task 34: The goal's own merge rule

**Depends on:** Task 7, Task 37; the menu lands after Task 31. **Spec:** 5.8, D32; the `merge_cap` row of 4.3a. Migration **00285**.

**Files:**
- Create: `internal/db/migrations/00285_watchman_goal_merge_cap.sql` (`watchman_goals.merge_cap TEXT NOT NULL DEFAULT '' CHECK (merge_cap IN ('', 'umbrella', 'off'))`).
- Modify: `internal/db/watchman_project_settings.go` (`WatchmanEffectiveMerge(workbenchID, targetID int64) (string, error)`), `internal/watchmanact/merge_owner.go` (`mergeModeFor` takes the target), `goal_reached.go`, `twin_guard_merge.go`, `cmd/workbench_watchman_guard.go` (both reads and the store interface), `cmd/watchman_goal.go` (verb `merge-cap`), `internal/watchmangoal/actions.go` (`watchman_instruction_set` param), `WatchmanSidePanel.swift` and its model (the menu), `internal/db/schema.sql`.

- [ ] **Step 1: Write the tests** of spec 5.8: `TestWATCHMAN01_GoalCapNarrowsTheMerge`, `TestWATCHMAN01_GoalCapHoldsAgainstTheInstruction`, `TestWATCHMAN01_GuardHookObeysTheGoalCap`, `TestMergeMode_OneReader` (no caller of `WatchmanAutoMerge(` outside the settings code and the new function), `TestMergeCap_OwnerMenuWritesAnyAllowedMode`, `TestMergeCap_WatchmanNarrowsOnlyInTheOwnersTurn`, `TestEffectiveMerge_NarrowestGoalUpTheTree`, `TestEffectiveMerge_ReadErrorIsOff`; and the test of 4.3a that this task owns, `TestSubSession_GuardUsesTheParentsMergeCap` (in a sub-session covered through its parent the guard hook finds the goal through the covering session; a goal that cannot be read is `off`); Swift: the menu lists only the modes the project allows.
- [ ] **Step 2: Run** — FAIL.
- [ ] **Step 3: Implement.** The narrower of the two modes wins (`off` < `umbrella` < `all`). The CLI refuses a value wider than the project's. Watchman's write is one conditional update that can only narrow.
- [ ] **Step 4: Run** — PASS; every `TestWATCHMAN01_*` unchanged and green; schema goldens; `make test-swift FILTER=WatchmanPanelPlanTests`; `make desktop-shots` of the menu. Commit `feat(watchman): a goal's merge rule that the merge step obeys`.

### Task 35: Docs and inventory of Part 5

**Depends on:** Tasks 25–34. **Spec:** Contracts, "Inventory, Part 5".

**Files:**
- Modify: `docs/inventory/agent-actions.md`, `docs/inventory/watchman.md`, `docs/features/watchman.md`, `docs/features/README.md`, `docs/guide/features/watchman.md`.

- [ ] **Step 1: Write** the inventory text as the spec's paragraph says — all three entries of "Inventory, Part 5": `docs/inventory/agent-actions.md` AGENT-04, whose list of the Watchman chat's narrow set gains `session_replies`, `watchman_criterion_tasks` and `watchman_decision_record` and keeps its closing sentence; `docs/inventory/watchman.md` WATCHMAN-07 gains "and its `uncheckable` mark", WATCHMAN-01 gains "a goal's `merge_cap` narrows what Watchman merges; only the owner widens it" with its three guards, WATCHMAN-10 names the eleventh check-in tool; one changelog line in each file names asks #3411 and #3406 — `docs/features/watchman.md`, `docs/features/README.md`, `docs/guide/features/watchman.md` (sentences replaced; 8 KB cap).
- [ ] **Step 2: Run** the stay-green list of Task 24 once more plus `go test ./cmd -run 'TestWATCHMAN0[17]|TestWATCHMAN10|TestAgent04' ./internal/tools -run TestNarrowSurfaces_Pinned ./docs/...` — PASS. Commit `docs(watchman): the panel tells the truth`.

## Part 6 — the Watchman chat on the iPhone (Task 36)

Added by the owner while the plan was running. The causes are found, the design is approved (ask #3439), and Part 6 of the spec says what is built.

### Task 36: The Watchman chat on the iPhone

**Depends on:** none for Steps 1–2; the code lands after Task 32 (same iPhone files). **Spec:** 6.1–6.5, D35–D37. Migration **00288**, or the next free number when the task starts. It amends the inventory entry CHAT-01. No code of 6.3 before the owner approves that change (choices E, F, G and H of 6.5). **Four parts**, the rows 36a–36d of the spec: **36a** the phone's screen, the field and the words (after Task 32); **36b** the Mac takes a message, in Go (after the owner's answers); **36c** the phone's states of a taken message (after 36a and 36b); **36d** docs, guide and inventory (last). 36b also has the sidecar migration 00024, or the next free number.

**The owner's report (three problems):**
1. With the keyboard open almost no chat is visible: the goal card on top and the keyboard leave a narrow strip for messages, the "Jump to latest" button covers text, and the header overlaps the buttons.
2. After a send the message takes very long to be processed.
3. The sent text appears again after the send (where exactly is to be checked; it looks like the input field).

**The owner's idea, now decided (D35):** the chat gets its own screen, where many things can be discussed, not only a change of the goal.

**Files:**
- Screen: `WatchtowerMobile/Sources/Features/Workbench/Watchman/` — `SessionScreen.swift`, `WatchmanChatView.swift`, `WatchmanChatParts.swift`, `WatchmanSessionPanel.swift`, `WatchmanDetailView.swift`, `WatchmanPhoneText.swift`.
- Feed and composer (shared with the Mac, whose chat must not change): `WatchtowerChat/Sources/ChatUI/Feed/ChatFollowingScroll.swift`, `ChatFeedView.swift`, `Models/ChatComposerModel.swift`, `Models/ChatProvisionalTurn.swift`, `ChatComposerView.swift`; the property of `ChatClient` in ChatWire.
- Phone send path: `WatchtowerMobile/Sources/Features/Inbox/` — `InboxTuneSession.swift`, `InboxTuneSheet.swift` (`TuneChatPane`), `TuneChatClient.swift`, `TuneWire.swift`; `Features/Chats/ChatSendCoordinator.swift`, `ChatsCenter.swift`.
- Mac: Create `internal/db/migrations/00288_chat_taken_turns.sql` (the table with each message's own `provider` and `model`; the column `orchestrator_turns.pick_dropped`; mirrored in `internal/db/schema.sql`, the golden, the Swift test schema and `internal/aoh/journal/testdata/classes.golden`) and the table's store functions; Modify `internal/hub/actions/handlers/tune.go`, `internal/hub/actions/dispatcher.go` (`ReceivedEchoKinds`), `internal/hub/tune_runner.go`, `internal/hub/chat_wiring.go` (the drain), `internal/hub/slices/sources/tune_feed.go`, `internal/chatstore/embedded.go` (the owner row's transaction, the sweep), `cmd/ai_query_compose.go` (the check-in yields, the "taken" flag, the pick read from the message's row, the look at the hand-over for H (a) or (b)), `internal/db/orchestrator.go` (`pick_dropped`), with H (b) also `internal/orchestrator/access.go`, `internal/hub/state/latency.go` with its sidecar migration (two timing steps).
- Docs: the list of 6.5 and `docs/inventory/chat.md`.

- [x] **Step 1: Find the causes of problems 2 and 3 before any fix.** Reproduce each on a simulator against a tower with a fake provider. For problem 2 measure where the time goes, stage by stage: the phone's send, the relay or live link, the tower's receipt, the wait before the turn starts, the turn itself, the reply's way back; name the stage that holds it and why. For problem 3 find which view shows the text again (the input field, a second bubble, the pending row) and which write puts it there; name every writer of the draft and of the pending message and who wins a race (the send, the reply, a reconnect, a restored draft). Write both causes into the task report with the file and line. No fix lands without a named cause; if a cause is outside the phone (the tower's turn queue, the relay), say so and name the smallest change there.
- [x] **Step 2: Design.** Approved, ask #3439. The mockup is `docs/design/mockups/watchman-chat-iphone/`; the spec is Part 6.
- [ ] **Step 3: Run the guard tests of the table in 6.5 once, then write the new tests**, each seen red. A guard that fails outside that table: stop, the owner decides. No wall-clock waits: a test clock and a fake runner. The lists below are for the recommended F (b) and G (a); for another option take the changes that 6.3 names next to it.
  - Screen (6.1), phone `WatchmanChatScreenTests`: `testSessionScreenShowsCardRowAndJournal`; `testRowOpensTheChatAndTheSessionScreenStartsNone` (no `watchman_chat_start` before the row is tapped); `testHeaderIsOneLineWithTheKeyboardOpen` (only the 44 pt goal line above the feed); `testNothingAboveTheFeedOverlapsWithTheKeyboardOpen` (375 × 667 and 320 × 568 pt); `testDetailFromTheChatGoesBackToTheChat`; `testInChatFromAnyScreenOpensTheChat`; `testTakenBackClosesTheChatAndKeepsTheDraft`; `testAFoldKeepsTheChatOpen`. ChatUI `ChatFeedJumpStripTests`: `testStripTakesItsOwnSpaceOnlyAboveTheEnd`, `testDefaultStyleKeepsTheOverlay`.
  - Field (6.2), phone `WatchmanSendTests`: `testFieldIsEmptyAtOnceAndTheModelKeepsTheText`; `testFieldStaysEmptyThroughReplyReconnectAndRebuild`; `testTypedTextStaysOnApplied`; `testRefusalPutsTheSentTextBeforeTheTypedOne`; `testRefusedSendComesBackOnceWithTheReason`; `testRelaunchHidesARecoveredSendUntilItSettles`; `testLostAnswerResendsOnceUnderTheSameKey` (one message on the Mac).
  - Taking (6.3), Go handlers: `TestTuneTurn_WatchmanSendIsTakenWhileATurnRuns` (`applied` while the holder never ends); `…TakenMessagesRunOldestFirst`; `…SixthWaitingMessageIsRefused` (nothing stored); `…OnlyAWatchmanSendIsTaken`; `…StartThatLosesTheLockIsTaken`; `…ResendOfATakenMessage` (`already`, one row); `…FreeWatchmanChatAppliedBeforeThePrompt`; `…FilesOnAFreeChatStartAsToday`; `…MissingFileIsRefusedBeforeTaking`; `…TakingIntoAClearedChat`; `TestTuneCancel_DeletesOnlyTheSendersFailedMessage`; `…TakesBackAWaitingMessage`; `…TakeBackIsTheSendersOnly`; `…TakeBackAfterTheStart`; `…RepeatedTakeBackIsTheSameAnswer`; `…StopLeavesWaitingMessages`.
  - Running (6.3), Go: `TestTakenDrain_WakeStartsAtOnce`; `…RunsAfterARestart`; `…TimeoutStartsNothingTwice`; `…ThirdFailedStartIsFinal`; `…FinalErrorIsNotRetried`; `…BusyStaysWaiting`; `…UnlinkedPhoneRunsNothing`; `…GrantOffFails`; `…HeldTimeDoesNotAgeTheMessage`; `…HeldOver30MinReadsOnly`. `internal/hub`: `TestTuneRunner_TimingErrorDoesNotStopTheTurn`; `internal/hub/state`: `TestLatency_TakenSteps`. `cmd`: `TestQueryCompose_TakenRowGoesWithTheOwnerRow` (rolled back: the taken row stays, no message); `…TakenRowGoneWritesNothing`; `…CheckinYieldsToATakenMessage`; `…CheckinIgnoresAnOldTakenMessage`. `internal/db`: `TestTakenTurns_GoWithTheChat`. `internal/chatstore`: `TestSweepPending_KeepsATakenMessagesFile`. A taken-message case in `TestChat04_TuneTurnArgvCarriesNoContent`.
  - The model of a message (6.3), Go: `TestTuneTurn_TakenMessageKeepsItsModelPick`; `cmd`: `TestQueryCompose_TakenTurnRunsOnItsOwnPick`, `…TakenPickNotOfferedRunsAuto`, `…TakenPickReadFailureWritesNothing`; `TestTuneFeed_DroppedPickIsMarked`; phone `testDroppedPickLineUnderTheMessage`.
  - The end of the hand-over (6.3), only the chosen option of H. (a): `TestTakenDrain_EndedHandOverReturnsTheMessage`, `…StillHandedOverRuns`, `…EndedHandOverAfterARestart`, `…FailedReturnRunsNothing`, `…UndoBeforeThePassKeepsWaiting`; `cmd`: `TestQueryCompose_TakenBackBeforeTheOwnerRowWritesNothing`, `…TakenBackAfterTheOwnerRowRunsOn`; phone `testSessionTakeBackReturnsTheTextOnce`, `testReturnedMessageLineOnTheSessionScreen`. (b): `TestQueryCompose_EndedHandOverReadsOnly`, `TestAccess_TakenBackOnlyReads`, `TestTakenDrain_EndedHandOverAfterARestart`, `TestTuneFeed_TakenBackTurnIsMarked`; phone `testReadOnlyLineAfterTakeBack`. (c): `TestTakenDrain_RunsAfterTakeBack`.
  - Record (6.3, 6.4), Go: `TestTuneFeed_TakenAndRowNeverBothOrNeither`; `TestTuneFeed_TakenTextIsNeverCut`; `TestTuneFeed_CheckingFollowsTheHolder`; `TestTuneFeed_ReadOnlyTurnIsMarked`; `TestDispatcher_TuneTurnGetsAReceivedEcho`. Phone `TuneWireTests`: a record with and without `taken`, `checking`, `read_only` and `pick_dropped`.
  - Taken message and its states (6.3, 6.4), phone `WatchmanSendTests`: `testLeavingOrRelaunchKeepsATakenMessage`; `testLateFailureComesBackOnce`; `testLateFailureRepeatsWithoutADuplicate`; `testAnotherPhoneShowsButDoesNotTakeTheText`; `testOneBubbleFromSendToRow`; `testWithoutTakenThePhoneQueues`; `testReceivedFromEchoAppliedAndTaken`; `testReceivedNeverGoesBackToSending`; `testCheckLineOnlyWithAWaitingMessage`; `testEchoWithoutAppliedKeepsTheCopy`; `testSixthMessageComesBackWithItsLine`; `testReadOnlyLineUnderAnOldMessage`; `testTakeBackReturnsTheTextOnce`; `testTakeBackAfterTheStartLeavesTheMessage`; `testTakeBackSettlesAfterARelaunch`; `testNoStopDuringACheck`; `testLateFailureAfterTakeBackIsKeptInTheDraft`; `testAppliedWithoutAMessageIDKeepsTheBubble`.
  - Existing tests that change as the table of 6.5 says: the caption literal in `ChatComposerProvisionalTests`; the start step and the "full" case in `TestHubWatchmanChat_RoutesToGoalConversation` and `TestTuneTurn_RoutingStoredBeforeSpawn`, the start step in `TestHubWatchmanChat_RetrySameClientKeyOneTurn` (with H (a) also an arming row in their set-up); the table lists and goldens; `TestLIVE01_ReaderList` if a new function reads the chat tables. Untouched: `testChat01DraftStaysUntilApplied`.
- [ ] **Step 4: Implement** Part 6. The Mac's chat and the Inbox Tune chat keep their behaviour: the strip, the hidden part of the field and the taking are off by default. The text "Received" is the one shared change. 36a can land before the owner answers choice E; 36b and 36c cannot.
- [ ] **Step 5: Run** `go test ./internal/hub/... ./internal/chatstore ./internal/chatengine ./internal/orchestrator ./internal/aoh/journal`, `go test ./internal/db -timeout 30m`, `go test ./cmd -run 'QueryCompose|FILES01|LIVE01|Agent04'`, `make lint-diff`; the ChatUI package's tests; `make test-swift FILTER='ChatReadingPlaceMacTests|ChatReaderSignalsTests|ChatTablesWriteGuardTests'`; `make mobile-test MOBILE_FILTER=` once with the new classes and the phone classes of the table in 6.5; `make lint-swift`; `make mobile-shots` and compare with the approved mockup; `go test ./docs/guide`. Update the docs and the CHAT-01 text of 6.5, with the approving ask in the changelog line. Commit `fix(mobile): the Watchman chat is readable with the keyboard open and a send settles once`.

## Part 7 — sub-sessions are answered like the main session (Task 37)

Added by the owner while the plan was running: when a goal runs over several sessions, Watchman does not answer asks and does not decide permission requests inside the sub-sessions.

**What Task 20 closed and what it left (read from the code on the umbrella).** Every Watchman path — the ask items (`internal/db/watchman_items.go`), the permission evaluation (`internal/watchmanact/twin_permission.go`, the guard hook's `db.WatchmanArmedSession`), the Stop guard, the stall watch, the brief line — asks one rule, `armedSessionsOn` (`internal/db/watchman_arming.go`): a live agent session is covered when it has its own arming row, or its target lies under an armed target. Task 20 gives a sub-session **without** a target its parent's target, and only when that parent's target is armed or under an armed one (`inheritableTargetsSQL`). Still outside Watchman:

1. a sub-session with **its own target outside** the armed subtree (the tasks live under another group, the case of spec item 6);
2. a sub-session, with or without a target, of a session handed over **by its own row** (session scope): Task 20 binds nothing there on purpose;
3. no test of Task 20 files an ask or a permission request in a sub-session: `TestChildOfArmed_IsCovered` proves the stall watch, `TestBriefWatchmanLine_ChildOfArmed` the brief line.

### Task 37: A sub-session of a handed-over session is handed over with it

**Depends on:** Task 20; starts after Task 7 is merged (same arming, sidecar and stall code). Task 34 waits for this task. **Spec:** 4.3a, D34. Migration **00287**, or the next free number when the task starts. It replaces the last sentence of D16 and of 4.3 ("Arming still does not pass from parent to child") and amends the inventory entries WATCHMAN-04, PROJ-13 and WATCHMAN-10.
**Files (starting points):**
- Create: `internal/db/migrations/00287_watchman_arming_replaced_by.sql` (`watchman_arming.replaced_by_session_id INTEGER NOT NULL DEFAULT 0`; `watchman_takebacks.replaced TEXT NOT NULL DEFAULT '[]'`, the removed rows that Undo puts back), mirrored in `internal/db/schema.sql`, the golden and the Swift test schema.
- The rule: `internal/db/watchman_arming.go` (`armedSessionsOn`, `WatchmanSessionArmings`, `WatchmanSessionsUnderArmedTargets`), `internal/db/watchman_children.go`, `internal/db/watchman_items.go` and `watchman_judge.go` (`WatchmanItemArmed` and its split), the arming prune in `internal/daemon/watchman_upkeep.go`.
- Sidecar and start: `internal/watchmanact/arming_sync.go`, `sidecar.go`, `internal/sessionstart/start.go` (the finish step).
- Take back: `internal/watchmangoal/handover.go`, `errors.go`, `cmd/watchman_arming.go`, `internal/hub/actions/handlers/watchman.go`; the one release function for the replaced sessions in `internal/db/watchman_arming.go`, used also by the reached goal (`internal/db/watchman_judge.go`); the stored row of an Undo in `internal/db/watchman_goals.go` (`SaveWatchmanTakebackTx`, `TakeWatchmanTakebackTx`); on the Mac the reply and the notice in `WatchmanCenter`.
- Merge code (own right only): `internal/watchmanact/goal_reached.go`, `twin_guard_merge.go`, `merge_owner.go`.
- Stall code: `internal/watchmanact/stall.go`, `stall_restart.go`, `internal/db/watchman_stalls.go` (also `HandOverCheckinRestart` of Task 7, the only one that makes a link in `replaced_by_session_id`).
- Texts for the agent: `internal/watchmanact/blocks.go`, `lines.go`.
- Check-in tools: `internal/orchestrator/checkin_gate.go` (comes with Task 7), `tools_sessions.go`, `internal/watchmangoal/actions.go` and the check-in's data.
- Mac: `WatchmanArmingQueries`, `WatchmanGoalQueries`, `WatchmanJournalQueries`, `WatchmanArmingCopy`, `WatchmanSessionCopy`, and the views `WatchmanArmControl`, `WatchmanLegacyPane`, `WatchmanSidePanel` only as far as they read the new texts. No new screen element.
- Hub and iPhone: the session source in `internal/hub/slices/sources`, the Kit's `Models/WatchmanSession.swift`, the phone's `WatchmanPhoneText` and `WatchmanText`.
- Docs: `docs/features/watchman.md`, `docs/inventory/` (WATCHMAN-04, PROJ-13, WATCHMAN-10, with the ask's number), `docs/guide/` (the Watchman page).
- Test: the test files beside each file above; among them `internal/db/watchman_arming_test.go`, `internal/tools/workbench_asks_watchman_test.go`, `internal/watchmanact/twin_permission_test.go`, `cmd/workbench_watchman_guard_test.go`, `cmd/workbench_opencode_hooks_test.go`, `internal/orchestrator/checkin_gate_test.go`.

- [ ] **Step 1: Spec amendment, approved before code.** Add D34 and section 4.3a to the spec: a live agent session is covered when it is covered by today's rule **or its parent session is covered**, at any depth, inside one workbench; it is decided by the rules of the row that covers it — its own row, else the armed target over its own target, else the row of its nearest covered ancestor (trust, merge rule, instructions). The amendment answers, each with its failure and its test: who wins when a sub-session is covered both by its own target and through its parent; Take back (taking the parent back releases every sub-session at once; a sub-session covered only through its parent cannot be taken back alone, the same as one covered through a target today); a parent that finishes or dies while a sub-session works (the sub-session stays covered until it finishes; the prune keeps the parent's row that long); a sub-session re-pointed with `set_session_target`; a sub-session in another workbench or of another agent kind (not covered); the daily start cap and `parallel_sessions` (a sub-session is still not counted); the merge step (a sub-session with its own target owns its leaves, as today; one covered only through its parent merges nothing on its own); every writer of `watchman_arming` and of the sidecar and who wins each race. Name the guard tests that read these functions and what happens to each (`TestWATCHMAN04_*`, `TestProj14_SubSessionGatedOnlyOnItsOwnTarget`, `TestStartSession_UnarmedParentDoesNot`, `TestWatchmanGuard_UnarmedReadsOneRow` — the unarmed read stays one statement —, `TestClaim_SubSessionNotCounted`, `TestStart_ArmedChildBudgetIsNotParents`). File it for the owner as a `spec` review with the choices A–D; WATCHMAN-04, PROJ-13 and WATCHMAN-10 change only with that approval.
- [ ] **Step 2: Run the guard tests, then write the new ones.** Before any code, run every test of the "Guard tests" table of 4.3a once on the umbrella and write the result in the report. If a `Test<Module>NN_` guard fails, or would fail under the new rule, stop: the owner decides. Then write the tests. The first two run one table with the layouts of 4.3a, each case compared with the same call in the main session: (a) a sub-session without a target under a target-armed parent; (b) with its own target under the armed target; (c) with its own target outside the armed subtree; (d1, d2) of a session armed by its own row, without and with a target; (e) a sub-session of a sub-session.
  - Asks and permissions: `TestSubSession_AskReachesWatchman` (`ask_owner` in the sub-session queues a Watchman item and the twin answers it), `TestSubSession_MissedAskQueuedNextPass`, `TestSubSession_PermissionDecidedAsInMain` (Claude and OpenCode; an allowed, a refused and a held call), `TestSubSession_ArmingReadFails`.
  - Who covers: `TestSubSession_OwnTargetBeforeParent`, `TestSubSession_InstructionsOfTheCoveringRow`, `TestSubSession_ArmingNamesTheCoveringSession`, `TestSubSession_RepointedOutsideStaysCovered`.
  - Not covered: `TestSubSession_OfUnarmedParentNotCovered`, `TestSubSession_OtherWorkbenchNotCovered`, `TestSubSession_UnguardedKindNotCovered`, `TestSubSession_CycleInParentsIsNotCovered` (a broken `parent_session_id` loop ends the walk).
  - Take back: `TestSubSession_TakenBackParentReleasesIt` (no item, the hook passes through, on the next read, not the next daemon pass), `TestSubSession_TakeBackNamesWhatStays`, `TestSubSession_TakeBackAloneNamesTheParent`, `TestSubSession_TakeBackOwnRowStaysCovered`, `TestSubSession_TakeBackOfFinishedParent`, `TestSubSession_TakeBackOfRestartedParentReleasesIt`, `TestSubSession_TakeBackOfReplacementReleasesTheOldOne` (after a check-in's restart: Take back of the new session, `watchman disarm`, the target, a reached goal; two restarts in a row; a chain with a stall restart, also when the middle session has no own row; a pruned new session; the released sessions named by the CLI and the hub; a death before the commit; both orders of the race), `TestSubSession_UndoOfTakeBackRestoresTheReplacedOnes` (an ask of the old session's sub-session reaches Watchman again; the link is back; a replaced session with no live sub-session and no open work gets no row; a chain with both kinds of restart; a live session without an own row; the restored sessions named by the CLI and the hub; nothing back after 38 s; a death inside the Undo; the races with a second Take back and with the upkeep), `TestSubSession_StartedDuringTakeBackNotCovered`, `TestSubSession_ItemQueuedAfterTakeBackNotDecided`, `TestSubSession_ReachedGoalReleasesIt`.
  - The parent ends or is replaced: `TestSubSession_ParentFinishedStaysCovered`, `TestSubSession_DeletedParentReleasesIt`, `TestSubSession_CheckinRestartOfParentKeepsCover`, `TestPruneWatchmanArming_KeepsTheParentOfALiveSubSession`, `TestPruneWatchmanArming_ChildInsertedAfterIsNotCovered`.
  - Start and checks: `TestSubSession_StartRefreshesSidecar`, `TestSubSession_CannotStartUnguardedAgent`, `TestSubSession_MeetsFinishGateAndStopGuard`, `TestSubSession_TakesLinesAndKeepsAwake`. Not here: `TestSubSession_GuardUsesTheParentsMergeCap` is written by Task 34, which creates the cap.
  - Own right only: `TestSubSession_ApprovedThroughParentQueuesNoMerge`, `TestSubSession_ApprovedBranchWithoutParentIsACard`, `TestSubSession_HandoverIsParkedForTheOwner`, `TestSubSession_NoStartOrCloseThroughParent`.
  - Stall watch: `TestStall_SubSessionThroughParentPinged`, `TestStall_SubSessionThroughParentParksInsteadOfRestart`; `TestStall_LiveSubSessionNotPinged` is renamed `TestStall_ParentOfLiveSubSessionNotPinged` and keeps its assertions.
  - Check-in: `TestCheckin_MessageReachesSubSessionThroughParent`, `TestCheckin_RestartOfSubSessionThroughParentRefused`, `TestCheckin_ListsSubSessionThroughParent`; new rows in `TestWATCHMAN10_CheckinActsOnlyOnArmed`.
  - Screens: `TestSubSession_HubRecordNamesTheCoveringSession`; Swift `WatchmanArmingTests` (a case for each rule row) and `WatchmanArmingCopyTests`; in the Kit `WatchmanSessionViewModelTests.testThroughSessionHasNoTakeBack`.
  - Existing tests that change as the table says: `TestBindArmedChildren_Repeatable`, `TestChildOfArmed_IsCovered`, `TestBriefWatchmanLine_ChildOfArmed`, `TestStartSession_ParentArmedAloneBindsNothing` (its comment), `TestWatchmanTwinPhase_BindsHelpersBeforeTheScan`; new rows in `TestWATCHMAN04_NothingActsOnUnarmedSession` and `TestWATCHMAN04_GoalReachedHandsBack`. Kept as they are: `TestWatchmanGuard_UnarmedReadsOneRow`, `TestClaim_SubSessionNotCounted`, `TestBindArmedChildren_LeavesOthersAlone`.
- [ ] **Step 3: Run** `go test ./internal/db ./internal/tools ./internal/watchmanact ./internal/watchmangoal ./internal/orchestrator ./internal/sessionstart ./internal/daemon ./internal/hub/... ./cmd -run 'TestSubSession|WatchmanArm|TestStall_SubSession|TestCheckin_.*SubSession|WatchmanGuard|OpenCodePermission'` — the two table tests FAIL on (c), (d1), (d2), (e); (a) and (b) pass today and stay as the proof Task 20 lacked.
- [ ] **Step 4: Implement** the approved rule with its split. The walk is written once, in `armedSessionsOn` and the two maps beside it. Two reads use it: the **walking read** (asks, permissions, the guard hook, checks, stall pings, lines, the sidecar, the screens, the check-in's `message_session`, `watchman_agent_line`, `answer_ask`), and the **own-right read** with today's rule (merges, starts, restarts, the next session of a hand-over, closing, and the check-in's `restart_session`, `stop_session`, `close_session`). The table "Two kinds of authority" of 4.3a says which reader takes which. No caller has its own copy of the rule. The release of replaced sessions ("One Take back" of 4.3a) is one function that walks both links; the four callers use it in their own transaction, and the result carries `released`. `UndoTakeBack` puts the same rows back in its transaction, each one only while the prune's rule would keep it, and its result carries `restored`.
- [ ] **Step 5: Run** — PASS; `go test ./internal/tools ./internal/watchmangoal ./internal/orchestrator ./internal/sessionstart ./internal/daemon ./internal/hub/...`, `make test-swift FILTER='WatchmanArmingTests|WatchmanArmingCopyTests'`, `make kit-test FILTER=WatchmanSessionViewModelTests`, `make mobile-build`, `make lint-swift`; the whole `go test ./internal/db -timeout 30m` (schema goldens included), `go test ./internal/aoh/journal` (its rebuild fixture steps over new migrations), `go test ./internal/watchmanact -timeout 30m`, the `cmd` guard filter (`Checkin|FILES01|NarrowSurface|Agent04|WATCHMAN|Watchman|LocalOnly|SessionStart|Guard|Proj1`), `make lint-diff`. Update the feature note, the inventory entry and the guide page. Commit `feat(watchman): a sub-session is handed over with its parent`.

---

## Spec coverage

| Spec | Task | Spec | Task |
|---|---|---|---|
| 1.1 | 1 | 3.1 | 13 |
| 1.2 | 2 | 3.2 | 14 |
| 1.3, D23 | 3 | 3.3 | 15 |
| 1.4 | 4 | 3.4 | 16 |
| 1.5 | 5 | 4.1 | 17, 19 |
| 2.1 | 6 | 4.2 | 18 |
| 2.2, 2.6 | 7 | 4.3 | 20 |
| 2.3 | 9, 10, 12 | 4.4 | 21 |
| 4.1 pickers | 12 | 4.1 check-in start | 19 |
| 2.4 | 11 | 4.5 | 22 |
| 2.5 | 7, 8, 19, 23 | 4.6 | 23 |
| Contracts, inventory, docs | 24, 35, and each task for its own guard | | |
| 5.1 | 25 | 5.5 | 29 |
| 5.2 | 26 | 5.6 | 30, 31, 32 |
| 5.3 | 27 | 5.7 | 33 |
| 5.4 | 28 | 5.8 | 34 |
| 6.1–6.5 | 36 | 4.3a | 37 |

The four races of 2.5: twin and check-in on one ask — Task 7; a killed child — Task 8; stall watch and check-in restart — Task 19; close against `finish_session` — Task 23.
