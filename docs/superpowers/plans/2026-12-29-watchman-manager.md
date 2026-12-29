# Watchman the Manager — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax.

**Goal:** Watchman reads everything in its workbench, acts in its check-in on armed sessions, learns the tasks at the hand-over and runs up to `parallel_sessions` sessions of a goal at once.

**Architecture:** The Watchman surface row gains reads and three writes, all mounted by name. A check-in keeps origin `watchman`; Go bounds it with a gate (allowed tools, armed-only scope, budget, one call per subject) built from the turn id and the `agent_actions` rows of that turn. The start path counts live sessions inside its claim transaction instead of a yes/no. Plan-reading helpers move to one small package that the goal, the draft and the twin share.

**Tech Stack:** Go (`internal/tools`, `internal/orchestrator`, `internal/watchmanact`, `internal/watchmangoal`, `internal/watchman`, `internal/agentbus`, `internal/db`, `internal/daemon`, `cmd`), five SQL goose migrations, the tower interface generator, Swift (two pickers: WatchtowerCore/Desktop, WatchtowerKit/Mobile).

**Spec:** [docs/superpowers/specs/2026-12-29-watchman-manager-design.md](../specs/2026-12-29-watchman-manager-design.md) (approved, ask #3395). Section numbers below (1.1 … 4.6, D1 … D23) are the spec's.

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
| `internal/tools/surfaces.go` | 1 only | the whole row |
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
| Contracts, inventory, docs | 24, and each task for its own guard | | |

The four races of 2.5: twin and check-in on one ask — Task 7; a killed child — Task 8; stall watch and check-in restart — Task 19; close against `finish_session` — Task 23.
