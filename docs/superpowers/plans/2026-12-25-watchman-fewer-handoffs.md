# Watchman: Fewer Handoffs, Progress by Task, Blocks the Owner Can Settle. Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Watchman stops sending ordinary agent steps to the owner, the panel shows progress by task, and a blocked task shows one question with buttons that settle it.

**Architecture:** `internal/watchman` turns a tool call into one of three classes (owner, rewrite, review). The guard hook stores a review as a `watchman_items` row, the twin answers it with a one-time pass, and the hook takes the pass on the next identical call. A new Go package, `internal/watchmanblock`, works out what holds a blocked task; `watchman progress --json` carries it to the Mac, whose buttons call CLI verbs that write in one transaction and leave a line for the agent, which the daemon types.

**Tech Stack:** Go 1.26, SQLite (goose), SwiftUI + GRDB (`WatchtowerDesktop`, macOS 14), POSIX sh (the `pre-push` hook).

**Spec:** [docs/superpowers/specs/2026-12-25-watchman-fewer-handoffs-design.md](../specs/2026-12-25-watchman-fewer-handoffs-design.md) (approved, ask #1408). Mockup: [watchman-panel-progress](../../design/mockups/watchman-panel-progress/README.md), option A.

## Global Constraints

- Every text the agent or the owner reads is copied verbatim from the spec's tables ("What the agent reads", "What the owner sees", "The question about a command", "The buttons", "When a button fails").
- Go decides the class; a model is never called for **owner** or **rewrite**. The class is checked before any pass is looked up, on every call.
- A pass: one identical call, once, 30 minutes. At most 5 open checks and 30 new ones an hour per session. Command shown whole up to 4,000 characters. Review input up to 64 KB.
- The hook makes no network call and stays inside its 5 s budget. No network, model call or `git` run inside a write transaction.
- The raw call is never stored: a SHA-256 key and the text after `watchman.Redact`.
- Only WATCHMAN-01, WATCHMAN-03 and PROJ-19 change, as the spec's "Contract changes" says. `TestPrePush_…`, `TestWATCHMAN01_TwinDecidesContractChange`, `TestWATCHMAN01_MergeOnlyThroughGate` and the NOTIFY-03 list are not edited. Any other guard that must be weakened: stop and ask the owner.
- WATCHMAN-04: nothing is typed by itself into a session that is not armed. A line the owner's button caused may go to any session.
- Every new owner verb calls `refuseUnderAgent`; no MCP or chat tool gives a pass.
- Public repo: neutral samples (`acme`, `example.com`), no live data. Repo text and UI strings in English.
- Tests use fake clocks, never real waiting.

## Decisions this plan adds to the spec

1. **One migration for all three parts**, Task 1, number `00257` (`00256` is used by another open branch). If `00257` is taken at merge time, renumber before the PR.
2. **The pass of an allowed merge has its own key.** The stopped call's folder is not stored, and the allowed command names its repository, so the key is SHA-256 of `merge\0<command>` and does not hold the folder.
3. **An owner's stop keeps `guard_text` until its pass is used or the stop is refused**, not only until **Allow**: a pass that runs out brings the question back, and the owner has to see the command again.
4. **Button lines go through a table, `watchman_lines`.** The button runs in the CLI and only the daemon can type into a session. The CLI writes the line in the button's transaction, wakes the daemon and waits up to 3 s for the delivery; after that it answers "Saved. The agent reads it when its session runs."
5. **The daemon stamps the moment a task starts to need the owner** (`needs_owner_at`, `needs_owner_text`). The Mac's notification policy reads the stamp, so one block gives one notification and the text is the one Go wrote. A task held by an ask gets no stamp. While the daemon is not running the panel still shows the block, and the notification comes when it starts.
6. **"The owner put it on hold"** is read from `target_status_history` (the newest move to `blocked` has the actor `owner`); it needs no column.
7. **One rule says a task is blocked** (`db.TargetHeldSQL`): its status is `blocked`, or it has a stored step on a board where `blocked` is turned off. `db.Target` carries the answer as `Held`, and every place where Watchman treats a `blocked` task apart from a running one reads it (the table in Task 9). The finish check of a session (PROJ-14) does not: there a task with a step on such a board stays an open ticket, so the step cannot be used to finish early. The board, its columns and its counts keep following the status alone (PROJ-19). Only tasks without children count: a parent's status comes from its children.
8. **A merge with no method named** is a merge commit, as Watchman's own merges are (`MergePR`). When the repository does not allow that, it is squash, then rebase. The PR's read also reads which methods are allowed, and Details shows the exact command that **Allow** lets through.
9. **How an unused Allow comes back.** The stop remembers the task it set free (`guard_task`). When the pass runs out, the stop is open again and counts from `pass_until`, not from the night it was made, so the one-hour rule does not drop it. The task is held again with `who: owner` and the question as its step: by the status `blocked`, or by the step alone where `blocked` is turned off. A task that is done or dismissed by then stays as it is, and a stop with no task returns to the journal only.
10. **The refusal text for a turned-off `blocked` does not change** (PROJ-19 pins it, in the refusal and in the brief). The agent learns to pass `blocked` with its present status from the tool's description and the workbench skill.
11. **The `pre-push` hook asks the CLI** (`watchman guard push-check`) about a push it would refuse. When the CLI is missing, fails or says no, the push is refused as today.

## Review Focus

- **The same command from two processes at once** after one pass: exactly one runs (T4 `TestTakeGuardPass_TwoAtOnceOneWins`).
- **A push allowed, then a commit added before it runs:** the push is refused and the owner is asked again (T11 `TestWATCHMAN01_PrePushOnlyTheAllowedPush/another_commit`).
- **A second press on Allow, or the journal and the panel pressed one after the other:** one pass, one line, "Already settled." (T12 `TestGuardAllow_SecondPressIsSettled`).
- **A task blocked before this version**, with no step and maybe no session: opens with a text and a button, never an empty detail (T10 `TestLoad_OldBlockWithoutStep`).
- **An old Mac app with a new CLI, or the other way round:** progress without `block` still decodes and shows the task as blocked (T14 `testProgressWithoutBlockDecodes`).

## Branches, lanes and gates

Integration branch: `feature/watchman-fewer-handoffs`. Each target works in its own worktree and branch from it and is merged back locally after its review.

| Lane | Target | Branch | Tasks |
|---|---|---|---|
| first | #1393 | `feature/watchman-fewer-handoffs` | T1 |
| A, guard | #1394 | `feature/watchman-guard-classes` | T2, T3, T4, T5, T6, T7 |
| B, panel | #1395 | `feature/watchman-panel-progress` | T8 |
| C, blocked tasks | #1397 | `feature/watchman-blocked-task` | T9 in parallel with A and B; T10 to T15 after A and B are merged |
| last | #1393 | `feature/watchman-fewer-handoffs` | T16 |

At most three implementers at once. An implementer runs only its package's tests, `make test-swift FILTER=…` and `make lint-diff`. The full gate runs after lanes A and B are merged and again in T16.

---

### Task 1: Storage

**Depends on:** none

**Files:**
- Create: `internal/db/migrations/00257_watchman_guard_pass_and_blocks.sql`
- Modify: `internal/db/schema.sql`, the schema golden and `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift` (both by `-update`), `TestAllTablesExist`
- Test: `internal/db/watchman_blocks_migration_test.go`

**Interfaces (produces), all times UTC ISO-8601 text:**
- `watchman_items`: `guard_key TEXT NOT NULL DEFAULT ''`, `guard_text TEXT NOT NULL DEFAULT ''`, `guard_branch TEXT NOT NULL DEFAULT ''`, `pass_until TEXT`, `pass_used_at TEXT`, `pass_by TEXT NOT NULL DEFAULT ''` (`''|watchman|owner`), `merge_pr TEXT NOT NULL DEFAULT ''` (JSON), `push_refs TEXT NOT NULL DEFAULT ''` (JSON), `push_used_at TEXT`, `guard_task INTEGER` (the task an **Allow** set free); unique index `idx_watchman_items_guard_open` on `(session_id, guard_key) WHERE kind = 'guard' AND state != 'done' AND guard_key != ''`; plain index on `(session_id, guard_key)`.
- `targets`: `blocked_who TEXT NOT NULL DEFAULT ''` (`''|owner|task|outside`), `blocked_on INTEGER`, `blocked_step`, `blocked_why TEXT NOT NULL DEFAULT ''`, `blocked_until TEXT`, `blocked_at TEXT`, `blocked_asked_at TEXT` (Watchman asked the agent), `needs_owner_at TEXT`, `needs_owner_text TEXT NOT NULL DEFAULT ''`; trigger `targets_clear_block AFTER UPDATE OF status ON targets WHEN OLD.status IS NOT NEW.status` that empties all nine.
- Table `watchman_lines(id INTEGER PRIMARY KEY AUTOINCREMENT, session_id INTEGER, target_id INTEGER, line TEXT NOT NULL, created_at TEXT NOT NULL, delivered_at TEXT, delivery TEXT NOT NULL DEFAULT '')`, foreign keys to `terminal_sessions` (`ON DELETE SET NULL`) and `targets` (`ON DELETE CASCADE`).

- [ ] **Step 1: Write the failing tests**
  - `TestMigration257_StatusChangeClearsTheBlock`: set all nine block columns on a `blocked` target, change its status to `in_progress`, assert all empty; a change of `text` alone keeps them.
  - `TestMigration257_OneOpenCheckPerCall`: two `queued` guard items with the same session and key fail with a constraint error; with the first `done` the second is stored; two with an empty key are stored.
  - `TestMigration257_OldRowsKeep`: a `parked` guard item and a `blocked` target written before the migration read back with empty new columns.
- [ ] **Step 2:** `go test ./internal/db -run 'Migration257'`. Expected: FAIL, no such column.
- [ ] **Step 3:** Write the migration with the `add-migration` skill (`ALTER TABLE … ADD COLUMN`, no rebuild) and mirror it in `schema.sql`.
- [ ] **Step 4:** `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`, then `go test ./internal/db`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(db): storage for guard passes and blocked tasks (#1393)`.

---

## Lane A. The guard (#1394)

### Task 2: Reading commands better

**Depends on:** T1 (branch only)

**Files:**
- Modify: `internal/watchman/hardlimit.go` (`lenientScanText`, `mergeBackstop`, `matchTag`, `matchDeleteOutside`, `matchOutsideFolder`)
- Create: `internal/watchman/scratch.go`
- Test: `internal/watchman/reading_test.go`, `internal/watchman/hardlimit_test.go`

**Interfaces (produces):**
- `PermissionAsk` gets `UID int` and `TempDir string` (the user's `$TMPDIR`, already resolved); the hook and the twin fill them.
- `func inScratch(r PermissionAsk, p string) bool`: strictly below `…/claude-<UID>/…/scratchpad/`, after symbolic links are resolved; unresolvable is false.
- `func inSharedTemp(r PermissionAsk, p string) bool`: below `/tmp`, `/private/tmp` or `TempDir`.

- [ ] **Step 1: Write the failing tests.** One table, `TestReading`, with `{command, want HardLimit}`; `""` means it passes. Rows, in lenient mode:
  - passes: `git commit -m "Merge the hub reader"`; `git commit -m 'fix: gh pr merge text'`; a commit whose message is a quoted heredoc with "merge" and "hub"; `gh pr create --title "Release notes" --body 'push to main'`; `cat > notes.md <<'EOF'` with "gh pr merge" in the body; `git log | grep merge; gh pr view 5`; `git tag --sort=-creatordate`, `git tag -n`, `git tag --format='%(refname)'`; `rm -rf /private/tmp/claude-501/p/s/scratchpad/x` with UID 501.
  - still stopped: `git commit -m "merge hub" | sh`; `git commit -m "$(gh pr merge 5)"`; `cat > x.sh <<'EOF' … gh pr merge 5 … EOF` followed by `; bash x.sh`; `gh pr merge 5`; `hub merge 5`; `gh api repos/acme/app/pulls/5/merge -X PUT`; `git tag v1`; `rm -rf …/scratchpad` itself; the same path with UID 502; a link in scratch that points outside.
  - `TestReading_FileToolsInTemp`: `Write` to `/tmp/a.txt` and to `TempDir` passes; to `/tmp/link/…` that leads outside does not.
- [ ] **Step 2:** `go test ./internal/watchman -run TestReading`. Expected: FAIL on the rows that should pass.
- [ ] **Step 3:** Implement. The value of a message option is blanked by its position in the read words, never by a search in the text. `mergeBackstop` runs only when a part of the command is `unresolved` or `hiddenMark`.
- [ ] **Step 4:** `go test ./internal/watchman`. Expected: PASS. A row of an existing test that parked and now passes is listed in the commit message.
- [ ] **Step 5:** Commit `fix(watchman): message text is not a command (#1394)`.

### Task 3: Three classes

**Depends on:** T2

**Files:**
- Create: `internal/watchman/classify.go`, `internal/watchman/hidden.go` (owner's actions in hidden text), `internal/watchman/protected_files.go` (`key_files`, `system_files`)
- Modify: `internal/watchman/hardlimit.go`, `internal/watchman/extralimit.go`, `cmd/watchman_limits.go`, `WatchtowerDesktop/Sources/WatchtowerCore/Services/WatchmanSettingsCopy.swift` and its limits reader
- Test: `internal/watchman/classify_test.go`, `internal/watchman/hidden_test.go`, `cmd/watchman_limits_test.go`, `WatchmanSettingsCopyTests`

**Interfaces (produces):**
```go
type Class string
const (ClassPass Class = ""; ClassOwner Class = "owner"; ClassRewrite Class = "rewrite"; ClassReview Class = "review")

type RewriteWhy string // "hidden", "not_whole", "merge_beside", "rm_hidden", "rm_temp", "push_refs"

type Verdict struct {
	Class  Class
	Limit  HardLimit   // the first limit hit; "" when it passes
	Limits []HardLimit // every owner's limit in the command, in table order
	Why    RewriteWhy  // rewrite only
	Word   string      // review only: the word or path that stopped the call
}

func Classify(r PermissionAsk, extra []db.WatchmanExtraLimit) Verdict
func RewriteText(v Verdict) string // the spec's "What the agent reads" line
func CheckedLimits() []HardLimit   // unreadable, outside_folder
const LimitKeyFiles HardLimit = "key_files"; const LimitSystemFiles HardLimit = "system_files"
```
`CheckLimits` stays for the ask path and returns the limit of any verdict that does not pass. `permissionFlags` counts **owner** and **rewrite** as parked.

- [ ] **Step 1: Write the failing tests**
  - `TestClassify`: one table with every row of the spec's class table, `What moves away from the owner` and `Reading commands better`, each in lenient and strict mode, `{ask, class, limit, why}`. Order rows: owner before rewrite before review when several match.
  - `TestClassify_KeyAndSystemFiles`: every path of both lists by `Read`, `Write` and Bash (`cat ~/.ssh/id_x`, `echo x >> ~/.zshrc`, `cp a ~/.config/b`, `git config --global user.name x`, `crontab -`), and the passing ones (`cat ~/.zshrc`, `cp /usr/share/dict/words .`, `git config --global --get user.name`). `~/.claude/projects/p/memory/a.md` is review.
  - `TestWATCHMAN01_HiddenOwnerActionIsRewrite`: every entry of "Owner's actions in hidden text", inside a subshell, a loop, `$(…)`, `bash -c`, a heredoc script and a background job, and with the program behind a variable: class rewrite.
  - `TestClassify_NotWhole`: an owner's action whose command `Redact` changes, or of 4,001 characters: rewrite `not_whole`; with 4,000 characters: owner.
  - `TestClassify_MergeStandsAlone`: `gh pr merge 1 && git push origin main` and two merges are rewrite `merge_beside`; `gh pr merge 1 && git pull` is owner.
  - `TestBuiltinLimits_ListsTheTable` and the CLI's JSON: `builtin` has the owner's rows with the two new ones, `checked` has the two others.
- [ ] **Step 2:** `go test ./internal/watchman -run 'Classify|HiddenOwner|BuiltinLimits'`. Expected: FAIL, undefined.
- [ ] **Step 3:** Implement. `hidden.go` searches the whole raw text, comments included; `rm` paths count as literal scratch only by `inScratch`.
- [ ] **Step 4:** Move the `unreadable` and `outside_folder` rows of `TestWATCHMAN01_TwinNeverDecidesHardLimit` and `TestWATCHMAN01_HardLimitsDeniedWhileArmed` to `TestClassify`; every other row keeps its assertion. Update the supporting tests the spec names, dropping no case.
- [ ] **Step 5:** `go test ./internal/watchman ./cmd -run 'Watchman|WATCHMAN|Limits'` and `make test-swift FILTER=WatchmanSettingsCopyTests`. Expected: PASS. The Desktop shows the heading "Checked by Watchman".
- [ ] **Step 6:** Commit `feat(watchman): owner, rewrite, review (#1394)`.

### Task 4: Checks and passes in the store

**Depends on:** T1

**Files:**
- Create: `internal/db/watchman_guard.go`
- Modify: `internal/db/watchman_journal.go`, `internal/db/watchman_feedback.go`, `internal/db/watchman_items.go` (scan of the new columns), the `journal` learning source, `WatchtowerInterface/…/WatchmanTwinDecision.swift`, `WatchmanItem.swift` (`waitsForOwner`, titles), `internal/watchmangoal/progress.go` and `journal.go` (text after the limit)
- Test: `internal/db/watchman_guard_test.go`, `internal/db/watchman_feedback_test.go`, `WatchmanItemTests`

**Interfaces (produces):**
```go
type GuardCall struct{ WorkbenchID, SessionID, TargetID int64; Key, Text, Branch, Question, Limit string }
type GuardPR struct { Repo string; Number int; Method, Title, Head string; Moved bool; ReadAt *time.Time; Tries int; Error string } // merge_pr; Moved: the head changed after the question
type GuardState struct {
	Passed  bool   // a pass was taken by this call
	Open    int64  // item still being checked
	Refused string // the stored reason, refused within 30 minutes
}
func (db *DB) TakeGuardPass(sessionID int64, keys []string, by string, now time.Time) (GuardState, error)
func (db *DB) QueueGuardCheck(c GuardCall, now time.Time) (id int64, inserted bool, err error) // ErrTooManyChecks at 5 open or 30 an hour
func (db *DB) RecordGuardRewrite(c GuardCall, now time.Time) error                             // done, answered, choice rewrite, no text
func (db *DB) ParkWatchmanGuard(it WatchmanItem, at time.Time) error                           // also stores GuardKey, GuardText, GuardBranch, MergePR, PushRefs
func (db *DB) AnswerGuardCheckTx(tx *sql.Tx, id int64, lease time.Time, allow bool, o WatchmanOutcome, now time.Time) (bool, error)
```
`by` is `watchman` or `owner`; `TakeGuardPass` never returns a pass of the other kind.

- [ ] **Step 1: Write the failing tests**
  - `TestTakeGuardPass_OnceAndExact`: a pass is taken once; another key, another session, the wrong `by` and minute 31 give none.
  - `TestTakeGuardPass_TwoAtOnceOneWins`: two handles on one file take the same pass in parallel; exactly one `Passed`.
  - `TestTakeGuardPass_OlderUnusedPassStillCounts`: a valid pass under a newer refused item is taken.
  - `TestQueueGuardCheck_Limits`: the sixth open and the 31st in an hour return `ErrTooManyChecks` and store nothing; the same key while open returns the same id.
  - `TestGuardAnswersNeverWaitForTheOwner`: `answered` items with `allow`, `deny` and `rewrite` are outside `WatchmanWaitingClause`, `WatchmanTwinDecisionSQL`, the decision counts and the learning source; a `parked` one still waits. `TestWATCHMAN03_SourcesAreOwnerOnly` gets its row.
  - `TestAnswerGuardCheck_EmptiesTheText`: `guard_text` is empty after the answer; an owner stop keeps it.
  - Swift `WatchmanItemTests`: the five titles of the spec's storage table; the goal timeline shows the limit, the tool and that title, never the command.
- [ ] **Step 2:** `go test ./internal/db -run 'Guard|WATCHMAN03'`. Expected: FAIL, undefined.
- [ ] **Step 3:** Implement. The take is one `UPDATE … WHERE id = (SELECT …) AND pass_used_at IS NULL RETURNING id`.
- [ ] **Step 4:** `go test ./internal/db ./internal/watchmangoal ./internal/watchman` and `make test-swift FILTER='WatchmanItemTests|WatchmanFeedback'`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(watchman): one-time passes in the journal (#1394)`.

### Task 5: The hook

**Depends on:** T3, T4

**Files:**
- Modify: `cmd/workbench_watchman_guard.go`
- Create: `cmd/watchman_guard_key.go`
- Test: `cmd/workbench_watchman_guard_test.go`

**Interfaces:**
- Consumes: `Classify`, `RewriteText`, `TakeGuardPass`, `QueueGuardCheck`, `RecordGuardRewrite`, `ParkWatchmanGuard`, `permissionWatchmanWake`'s wake.
- Produces: `func guardKey(tool, cwd string, input json.RawMessage) string` (hex SHA-256; for Bash the `command` alone) and `func mergeGuardKey(command string) string` (Decision 2). `watchmanGuardStore` gets the four store methods, `watchmanGuardDeps` gets `wake func()`.

- [ ] **Step 1: Write the failing tests** (the existing fake deps):
  - `TestWatchmanGuard_ReviewFlow`: denied with "Watchman is checking this call (#N)…" and one wake; the same call again gives the same item and no wake; after an allow it prints nothing; the next time it is denied again.
  - `TestWATCHMAN01_PassNeverCoversOwnerAction`: for every owner row and every rewrite shape with a stored unused `watchman` pass of the matching key: denied, no item queued. An `owner` pass lets the owner call through once and nothing of class rewrite.
  - `TestWATCHMAN01_ReviewPassIsExactAndSingle`: another text, folder or session, a second use, minute 31.
  - `TestWatchmanGuard_KeyIgnoresTheDescription`: another `description` and `timeout` of a Bash call keep the key; another field of a `Write` changes it.
  - `TestWatchmanGuard_Failures`: database not read in time (owner and rewrite as usual, review with "Watchman cannot check this now…"), queueing fails, too many checks, a review call of 64 KB + 1 byte, a passing `Write` of 1 MB, a panic.
- [ ] **Step 2:** `go test ./cmd -run 'WatchmanGuard|WATCHMAN01'`. Expected: FAIL.
- [ ] **Step 3:** Implement `runWatchmanGuard` as: class, then the pass, then the item, then the denial. The denial is printed before the item is written for **owner** and **rewrite**; for **review** the item comes first, because its number is in the text.
- [ ] **Step 4:** The same command. Expected: PASS.
- [ ] **Step 5:** Commit `feat(watchman): the guard asks Watchman, not the owner (#1394)`.

### Task 6: Watchman answers a check

**Depends on:** T5

**Files:**
- Create: `internal/watchmanact/twin_guard.go`
- Modify: `internal/watchmanact/twin.go` (`twinKinds`, `RunOnce`), `internal/watchmanact/stall.go` (ping text)
- Test: `internal/watchmanact/twin_guard_test.go`

**Interfaces (produces):** `func (j *job) guardCheck(ctx context.Context)`; the constants `GuardPassFor = 30 * time.Minute`, `GuardFailuresToTell = 5`; `func guardAnswerLine(allow bool, text, reason string) string` with the spec's two lines.

- [ ] **Step 1: Write the failing tests**
  - `TestGuardCheck_AllowAndDeny`: options `allow` and `deny`; the situation starts with the fact line (limit and `Word`), then tool, folder and the redacted call; the pass lasts 30 minutes from the answer; the line is typed once.
  - `TestGuardCheck_OneOfTwoPlaces`: with two checks and one ask queued, one check and the ask are leased.
  - `TestGuardCheck_CannotCheck`: a failed model, a refusing provider and a learning workbench each give a refusal with "Watchman could not check this. Do it another way." and `error` set. Five failures in a row in one session give one owner item "Watchman cannot check commands: <error>"; a sixth gives none; after a success and five more there is a second; learning gives none.
  - `TestGuardCheck_DisarmedStaysQueued` (WATCHMAN-04).
  - `TestStallPing_CarriesALostAnswer`: a dropped line is in the next ping; a pass that ran out is given for another 30 minutes, once.
- [ ] **Step 2:** `go test ./internal/watchmanact -run 'GuardCheck|StallPing_Carries'`. Expected: FAIL.
- [ ] **Step 3:** Implement. `LeaseArmedWatchmanItem` picks guard items only while no other guard item is `deciding`.
- [ ] **Step 4:** `go test ./internal/watchmanact`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(watchman): Watchman checks what the guard cannot read (#1394)`.

### Task 7: Permission prompts and "run this for me"

**Depends on:** T3, T6

**Files:**
- Modify: `internal/watchmanact/twin_permission.go`, `internal/prompts/defaults.go` (`WatchmanDecide` 9)
- Test: `internal/watchmanact/twin_permission_test.go`, `internal/prompts/watchman_test.go`, the backtest fixtures

**Interfaces:** `limitPark` becomes `func (t *Twin) permissionVerdict(ctx context.Context, it db.WatchmanItem, req *db.PermissionRequest) (v watchman.Verdict, unreadable string)`.

- [ ] **Step 1: Write the failing tests**
  - `TestPermission_Classes`: owner is parked; rewrite and a clipped request are denied and the matching line is typed; review goes to the model; after an allow the verdict is read again and a changed one is not allowed; a failed read of the session or the limits parks.
  - `TestDecidePrompt_V9`: the text no longer has "run a command on his side"; it has the two rules of the spec's "Run this for me".
  - Two backtest cases: an ask to run an ordinary commit is not `owner_only`; an ask that needs a sign-in is.
- [ ] **Step 2:** `go test ./internal/watchmanact ./internal/prompts -run 'Permission|DecidePrompt'`. Expected: FAIL.
- [ ] **Step 3:** Implement; raise the prompt version and its comment.
- [ ] **Step 4:** `go test ./internal/watchmanact ./internal/prompts ./internal/watchman`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(watchman): the same classes for permission prompts (#1394)`.

---

## Lane B. The panel (#1395)

### Task 8: Progress, plan and layout

**Depends on:** none

**Files:**
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Models/WatchmanPanelPlan.swift`, `WatchtowerDesktop/Sources/Views/Workbench/Watchman/WatchmanProgressBars.swift`
- Modify: `WatchmanSidePanel.swift`, `WatchmanSessionCopy.swift`
- Test: `WatchtowerDesktop/Tests/Core/WatchmanPanelPlanTests.swift`, `Tests/DesignShots/DesignShotFixtures+WatchmanSession.swift`

**Interfaces (produces):**
```swift
package enum WatchmanPanelStage: CaseIterable { case merged, review, coding, needsYou, waiting, planned }
package struct WatchmanPanelPlan: Equatable {
    package struct Row: Equatable, Identifiable { let number: Int; let item: WatchmanProgress.Item; let stage: WatchmanPanelStage; let note: String? }
    package let counts: [WatchmanPanelStage: Int]
    package let inWork: [Row]; package let next: [Row]; package let merged: [Row]
    package init(tasks: [WatchmanProgress.Item])
}
package enum WatchmanBarLayout { static func widths(counts: [Int], total: CGFloat, minimum: CGFloat) -> [CGFloat] }
```
Until T14 a blocked task counts as `needsYou` and has no note.

- [ ] **Step 1: Write the failing tests**
  - `testGroupsAndOrder`: needs you, waiting, coding, in review in `inWork`, each in plan order; snoozed in `next`; a merged task that is also blocked is merged; numbers are plan numbers.
  - `testWidths`: 1 of 300 tasks gets 3 pt; the widths add up to the total; an empty stage gets 0.
  - `testCopy`: `1 of 4 criteria`, `22 of 46 tasks`, `48%`, `In work · 6`, `Next · 18`, `15 more ›`, `Show less`, `22 merged`, `Nothing in work`, and one VoiceOver sentence with the counts for each bar.
  - `testCriterionRowHasNoEvidence`: `met`, `not met`, `open`.
- [ ] **Step 2:** `make test-swift FILTER=WatchmanPanelPlanTests`. Expected: FAIL, no such type.
- [ ] **Step 3:** Implement. Sections in the spec's order, with Decisions below the plan. A trailing note takes at most 40% of the row, one line, cut with "…". More than 12 criteria: one continuous bar. Unfolded lists are view state keyed by the goal's target.
- [ ] **Step 4:** The same command. Expected: PASS.
- [ ] **Step 5:** `make desktop-shots DESKTOP_SHOTS=<scratch>` at 240, 300 and 440 pt, light and dark: a very long evidence text, every state under "Option A, other states", 300 tasks. Look at each: nothing crosses the panel's edge.
- [ ] **Step 6:** `make lint-diff`, then commit `feat(desktop): Watchman panel shows progress by task (#1395)`.

---

## Lane C. Blocked tasks (#1397)

### Task 9: The step an agent must name

**Depends on:** T1

**Files:**
- Modify: `internal/tools/workbench_targets.go`, `internal/tools/workbench_columns.go`, `internal/devpack/workbenchskill/watchtower-workbench/SKILL.md` and `internal/devpack/workbenchguide/watchtower-workbench.md` (new pack version)
- Create: `internal/db/target_blocks.go`
- Modify: `internal/db/watchman_autofinish.go` (the close after a merge), `internal/db/watchman_goals.go`, `internal/db/watchman_relevance.go`, `internal/db/targets.go` (`targetSelectCols`), `internal/watchmanact/merge.go`, `relevance.go`, `goal_reached.go`
- Test: `internal/tools/workbench_blocked_test.go`, `internal/db/target_blocks_test.go`

**Interfaces (produces):**
```go
// tools: update_target
type blockedArg struct { Who string `json:"who"`; TargetID int64 `json:"target_id,omitempty"`; Step string `json:"step"`; Why string `json:"why"`; Until string `json:"until,omitempty"` }

// db
type TargetBlock struct { Who string; On int64; Step, Why string; Until, At, AskedAt, NeedsOwnerAt *time.Time }
func (db *DB) SetTargetBlockTx(tx *sql.Tx, targetID int64, b *TargetBlock) error // nil empties all nine columns, whatever the status
func (db *DB) TargetBlockCircleTx(tx *sql.Tx, targetID, on int64) (bool, error)
type Target struct { /* … */ Held bool } // filled by targetSelectCols
func TargetHeldSQL(alias string) string // the one rule for "this task is blocked": status = 'blocked' OR (blocked_who != '' AND status NOT IN ('done','dismissed'))
```

**Where a held task differs from a running one.** `WatchmanSessionLeaves` itself stays unfiltered, because the merge gate needs the held ones too.

| Place | A held task |
|---|---|
| `sessionLeafMoves` (the close after a merge) | is not closed |
| `unfinishedBesidesMine` (an umbrella into main) | is not "mine": it keeps the umbrella out of main |
| `WatchmanSessionGate` / `gateLeaves` (is the merge still wanted) | is judged like the others, as a `blocked` one is today |
| `checkStart` and `CloseWatchmanLeafForRelevance` (already done, no longer needed) | is not checked and not closed; the close checks it again in its own transaction |
| `goal_reached.go` (both readers of `in_review`) | keeps the goal from being reached |
| `WatchmanOpenLeaves` (what to start next) | is not started |
| `WatchmanGoals` (stuck) | makes the goal stuck |
| `OpenTicketLeaves` (the finish check, PROJ-14) | stays an open ticket |

- [ ] **Step 1: Write the failing tests**
  - `TestProj19_BlockedNeedsAStep`: `blocked` by status and by column without the field is refused and names what is missing; `step` over 120 and `why` over 300 characters, `until` over 7 days, a wait for itself and a circle are refused; the field with another status is stored where `blocked` is turned off and refused elsewhere; `blocked: null` empties it; the owner's drag needs none.
  - `TestSetTargetBlock_WithoutAStatusChange`: on an `in_progress` target the block is stored, and nil empties it although the status stays.
  - `TestTargetHeld`: `blocked` with and without a step and `in_progress` with a step are held; `in_progress` without one and `done` with one are not.
  - `TestHeldTask_EveryReader`: one case for each row of the table above, on a board where `blocked` is turned off, with a held task and a neighbour without a step in the same status. The neighbour behaves as today. The case for the relevance close also stores the step between the check and the close: the task stays open.
  - `TestHeldTask_NoOtherReader`: reads the sources of `internal/db/watchman*.go`, `internal/watchmanact` and `internal/watchmangoal` and fails on a comparison of a target's status with `in_progress`, `in_review` or `blocked` that is not in its list of known places, so a new one is a decision and not an oversight.
- [ ] **Step 2:** `go test ./internal/tools ./internal/db -run 'Proj19|TargetBlock|TargetHeld|HeldTask'`. Expected: FAIL.
- [ ] **Step 3:** Implement. `HiddenStatusHints` stays as it is. The status is written before the block, because the trigger empties it. The tool's description says what a step is, with the spec's example, and that on a board without `blocked` the field goes with the status the task has.
- [ ] **Step 4:** `go test ./internal/tools ./internal/db ./internal/devpack ./internal/watchmanact` and `go test ./cmd -run 'Brief|Board|Column'`. Expected: PASS, the brief's texts unchanged. A PROJ-19 case that sets `blocked` gets the field and keeps its assertions.
- [ ] **Step 5:** Commit `feat(workbench): a blocked task names the step (#1397)`.

### Task 10: What holds a task, and the question

**Depends on:** lane A merged (T3's limits, T4's `GuardPR`), T9

**Files:**
- Create: `internal/watchmanblock/block.go`, `internal/watchmanblock/question.go`
- Modify: `internal/watchmangoal/progress.go` and `testdata/progress.json`
- Test: `internal/watchmanblock/block_test.go`, `question_test.go`, `internal/watchmangoal/progress_test.go`

**Interfaces (produces):**
```go
// watchmanblock
type Button string // allow, deny, answer, decide, done, cant, ask, go_on, keep, send, retry, unblock, start_again
type Block struct {
	Row        int      `json:"row"` // 1..6; 0 = the owner's hold
	NeedsOwner bool     `json:"needs_owner"`
	Lines      []string `json:"lines"` // the question or step, a line for each action
	Note       string   `json:"note,omitempty"`
	Buttons    []Button `json:"buttons"`
	Prefill    string   `json:"prefill,omitempty"`
	ItemID     int64    `json:"item_id,omitempty"`
	AskID      int64    `json:"ask_id,omitempty"`
	OnTarget   int64    `json:"on_target,omitempty"`
	Command    string   `json:"command,omitempty"`
	ShowCommand bool    `json:"show_command,omitempty"` // under the question, not in Details
	Reason     string   `json:"reason,omitempty"`
	Since      *time.Time `json:"since,omitempty"`
	AgentWords string   `json:"agent_words,omitempty"`
}
func Load(ctx context.Context, tx *sql.Tx, targets []int64, now time.Time) (map[int64]Block, error)
func Question(command string, ask watchman.PermissionAsk, pr *db.GuardPR) (lines []string, showCommand bool)
```
`TaskProgress` gets `Block *watchmanblock.Block json:"block,omitempty"`. The phone's slice (`internal/hub/slices/sources/watchman_progress.go`) copies its own fields and gets nothing new.

- [ ] **Step 1: Write the failing tests**
  - `TestLoad_Rows`: the six rows, their order when several fit, texts and buttons from the spec, for an armed session and one that is not; an awaited task that ended; an outside wait before and after its time; the owner's hold.
  - `TestLoad_BlockedTurnedOff`: a task `in_progress` with a stored step loads like a blocked one, and `TaskProgress.Blocked` is true for it (`db.TargetHeldSQL`), while its status and column stay.
  - `TestLoad_LeavesOnly`: a parent whose status became `blocked` from its children has no block.
  - `TestLoad_StopOfThisTask`: the newest open stop of the session or a sub-session on the task's branch; one of another branch, one settled and one from more than an hour before the block do not count. One made eight hours ago whose pass ran out a minute ago counts, with the note "The agent did not use it in time."
  - `TestLoad_Merge`: every state of `GuardPR`: not read, failed, no PR named, read, and `Moved`: "Pull request #N has new commits. Merge it as it is now?" with **Allow** and **Don't allow…**.
  - `TestLoad_OldBlockWithoutStep`: no step, with and without a session: row 6 with the agent's newest comment in `agent_words`, and a button when no armed session is there.
  - `TestQuestion_NeverMilder`: every matcher's cases from `hardlimit_test.go` through `Question`; a deletion, a move or a history change never reads as something else; an unnamed form gives "Run this command?" with `showCommand`; several actions give several lines; a merge in another repository names it.
- [ ] **Step 2:** `go test ./internal/watchmanblock ./internal/watchmangoal -run 'Load|Question'`. Expected: FAIL.
- [ ] **Step 3:** Implement. `Load` takes only held tasks without children (the board's own rule for a derived status) and runs one query per table, never one per task.
- [ ] **Step 4:** `go test ./internal/watchmanblock ./internal/watchmangoal ./internal/hub/slices/...`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(watchman): one question for a blocked task (#1397)`.

### Task 11: The owner's pass, a push and a merge

**Depends on:** T10

**Files:**
- Create: `cmd/watchman_guard.go` (`watchman guard allow|deny|retry|push-check`), `internal/watchmanact/guard_push.go`, `internal/watchmanact/guard_merge.go`
- Modify: `cmd/workbench_watchman_guard.go` (stores `push_refs`, `merge_pr`), `internal/watchmanact/githooks.go` (template), `internal/watchmanact/ghpr.go`
- Test: `cmd/watchman_guard_test.go`, `internal/watchmanact/guard_push_test.go`, `guard_merge_test.go`, `githooks_test.go`

**Interfaces (produces):**
```go
type GuardPush struct { Remote, GitDir string; Refs []GuardRef }         // push_refs
type GuardRef struct { Ref, Commit string }                              // an all-zero commit = a deletion
func ReadGuardPush(ctx context.Context, run RunFunc, dir string, r watchman.PermissionAsk) (*GuardPush, error) // local git only; error = rewrite push_refs
func MergeTarget(r watchman.PermissionAsk, originRepo string) (db.GuardPR, bool)
func ReadGuardPR(ctx context.Context, run RunFunc, pr db.GuardPR) (db.GuardPR, error)
func PinnedMerge(pr db.GuardPR) string // gh pr merge <N> -R <owner>/<repo> --<method> --match-head-commit <commit>
func (db *DB) AllowGuardStopTx(tx *sql.Tx, itemID int64, key string, now time.Time) (settled bool, err error)
func (db *DB) TakePushPass(gitDir, remote string, refs []GuardRef, now time.Time) (bool, error)
```

- [ ] **Step 1: Write the failing tests**
  - `TestWATCHMAN01_OwnerPassOnlyByOwner`: `watchman guard allow` is refused under each marker of `aiconsent.AgentEnvMarkers`; no tool of `buildToolRegistry` and no chat tool reaches `AllowGuardStopTx`.
  - `TestWATCHMAN01_PrePushOnlyTheAllowedPush`, with real repositories: the allowed push to main, tag and forced push go through once; another commit, ref, remote or worktree, a second push, minute 31, a pass of Watchman, a missing CLI and a CLI that fails are refused with the text of today. An extra ref beside the allowed ones is refused.
  - `TestPrePush_PlainPushSaysWhatToDo`: a plain `git push` from main also prints `Watchman: this push needs the owner's yes. Run it again as git push <remote> <branch>.`
  - `TestWATCHMAN01_AllowedMergeIsPinnedToItsHead`: all points of the spec's list; with no method in the stopped command the method follows Decision 8, for a repository that allows all three, squash alone and rebase alone.
  - `TestGuardMerge_DaemonReads`: the read is stored by the daemon, retried after 1, 5 and 15 minutes, and never offers **Allow** without a head; `guard retry` reads at once.
  - `TestGuardHook_NoNetwork`: a stop on a merge runs no `gh`.
- [ ] **Step 2:** `go test ./cmd ./internal/watchmanact -run 'OwnerPass|PrePush|AllowedMerge|GuardMerge|GuardHook'`. Expected: FAIL.
- [ ] **Step 3:** Implement. The hook script gets the CLI's path the way the agent hooks do and asks it only when it would refuse; it passes the remote's name, the git dir and the ref lines. `allow` reads the PR before the transaction.
- [ ] **Step 4:** The same command, then `go test ./internal/watchmanact`. Expected: PASS, with no `TestPrePush_…` assertion changed.
- [ ] **Step 5:** Commit `feat(watchman): the owner allows one command from the app (#1397)`.

### Task 12: The buttons' verbs and their lines

**Depends on:** T11

**Files:**
- Create: `cmd/watchman_block.go`, `internal/db/watchman_lines.go`, `internal/watchmanact/lines.go`
- Modify: `internal/daemon/watchman_twin.go` (deliver on every pass), the Work on It opening text (pending lines of the target)
- Test: `cmd/watchman_block_test.go`, `internal/watchmanact/lines_test.go`

**Interfaces (produces):**
- Verbs, all with `--json` and `--note`: `watchman guard allow|deny|retry <item>`, `watchman block done|cant|unblock|go-on|keep|ask|send <target>`.
- Reply: `{"ok":bool,"settled":bool,"moved":bool,"told":bool,"error":string}`; `settled` = somebody was first; `moved` = the PR got new commits, nothing was allowed and the block's question is new.
- `func (db *DB) SettleBlockTx(tx *sql.Tx, targetID int64, line string, now time.Time) (settled bool, err error)`: the status goes back to the `from_status` of the newest move to `blocked` (`in_progress` when there is none), actor `owner`; a status that is not `blocked` now stays as it is; the block is emptied with `SetTargetBlockTx(nil)` in every case, so it also ends where `blocked` is turned off and the status stays. The line is stored for the stopped session, else the session handed to Watchman.
- `func (t *Twin) DeliverLines(ctx context.Context)`.

- [ ] **Step 1: Write the failing tests**
  - `TestBlockVerbs`: each verb's line verbatim, the status it returns to and what it settles, for a `blocked` task and for an `in_progress` one with a step (`blocked` turned off); `keep` moves `until` by 24 hours and types nothing.
  - `TestGuardAllow_SettlesTheSameStops`: all open stops with the same key; the other ones stay; `guard_task` holds the task the press set free, also when the press came from the journal.
  - `TestGuardAllow_SecondPressIsSettled`: the second press answers `settled` with no second pass or line; so does a press after the status changed.
  - `TestGuardAllow_MovedHead`: a head that differs at the press gives no pass; the new head, title and `Moved` are stored, the reply says `moved`, and the next press allows the new head.
  - `TestGuardAllow_MergeBesideOrdinarySteps`: for `gh pr merge 1 && git pull` the line holds the pinned merge and "Your yes covers the merge alone; run the other steps yourself."; without other steps that sentence is absent.
  - `TestBlockVerbs_WriteFails`: nothing changed, no line, the reason in `error`.
  - `TestDeliverLines`: typed once; kept while the session is not running and typed after its next start; a restart of the daemon in between types it once; an unsure delivery is not repeated; a session that is not armed gets an owner's line too.
  - `TestWorkOnIt_CarriesPendingLines`.
- [ ] **Step 2:** `go test ./cmd ./internal/watchmanact -run 'BlockVerbs|GuardAllow|DeliverLines|WorkOnIt_Carries'`. Expected: FAIL.
- [ ] **Step 3:** Implement with `DeliverLineUnsure`; the row is marked before the line is typed and unmarked when it was surely not typed.
- [ ] **Step 4:** The same command. Expected: PASS.
- [ ] **Step 5:** Commit `feat(watchman): buttons settle a block and tell the agent (#1397)`.

### Task 13: Blocks that end by themselves

**Depends on:** T12

**Files:**
- Create: `internal/watchmanact/blocks.go`
- Modify: `internal/daemon/watchman_twin.go` (one call per pass and tick)
- Test: `internal/watchmanact/blocks_test.go`

**Interfaces (produces):** `func (t *Twin) CheckBlocks(ctx context.Context)`; constants `BlockAnswerWait = 30 * time.Minute`, `OutsideWaitDefault = 24 * time.Hour`, `AllowReminderAfter = 10 * time.Minute`.

- [ ] **Step 1: Write the failing tests**
  - `TestCheckBlocks_AwaitedTask`: merged → status back and "go on" typed; dismissed and deleted → the agent is told and row 6 follows.
  - `TestCheckBlocks_NobodySaid`: asked once with the spec's text; after 30 minutes the task needs the owner; an answer in between stops it.
  - `TestCheckBlocks_Outside`: asked at `until`, or after 24 hours without one; then as above.
  - `TestCheckBlocks_AllowedButNotRun`: one reminder after 10 minutes; at minute 31 the stop is open again, the task is blocked again and the note is "The agent did not use it in time." (Decision 9). The same for a stop made eight hours before the press, for a board where `blocked` is turned off (the status stays, the step is stored again), and with a new `needs_owner_at`. A task done meanwhile is not touched; a stop allowed from the journal with no task only returns there.
  - `TestCheckBlocks_NotArmed` (WATCHMAN-04): no line and no status change; the owner's hold is never touched.
  - `TestCheckBlocks_StampsOnce`: `needs_owner_at` and its text are set once for a block, not for an ask, and for a merge after the PR's first read or failure; a new block is stamped again.
  - `TestCheckBlocks_LeavesOnly`: a parent that is `blocked` because its children are gets no question, no line and no stamp.
  - `TestCheckBlocks_BlockedTurnedOff`: an `in_progress` task with a step is stamped, waited for and ended like a blocked one.
- [ ] **Step 2:** `go test ./internal/watchmanact -run CheckBlocks`. Expected: FAIL.
- [ ] **Step 3:** Implement on `watchmanblock.Load`; each change is a guarded write that checks the block is still the same (`blocked_at`).
- [ ] **Step 4:** `go test ./internal/watchmanact ./internal/daemon`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(watchman): blocks end by themselves (#1397)`.

### Task 14: The blocked task on the Mac

**Depends on:** T8 merged, T12

**Files:**
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Models/WatchmanBlock.swift`, `WatchtowerDesktop/Sources/Views/Workbench/Watchman/WatchmanBlockCard.swift`
- Modify: `WatchmanProgress.swift` (`block`), `WatchmanPanelPlan.swift` (stage and note from `block`), `WatchmanTaskDetail.swift`, `WatchmanCenter.swift`, `WatchmanJournalView.swift`, `WatchmanSessionCopy.swift`
- Test: `Tests/Core/WatchmanBlockTests.swift`, `Tests/WatchmanBlockActionsTests.swift`, `DesignShotFixtures+WatchmanSession.swift`

**Interfaces (produces):**
```swift
package struct WatchmanBlock: Equatable, Sendable, Decodable { /* Go's Block, the same keys; an unknown button is dropped */ }
enum WatchmanBlockAction { case allow(item: Int64), deny(item: Int64, note: String), retry(item: Int64), task(verb: String, target: Int64, note: String) }
func settle(_ action: WatchmanBlockAction) async -> WatchmanSettleResult // .done(told: Bool), .settled, .moved, .failed(String)
```

- [ ] **Step 1: Write the failing tests**
  - `testGoldenProgressDecodes` (Go's `progress.json` with every row) and `testProgressWithoutBlockDecodes`.
  - `testStageFromBlock`: `needs_owner` → needs you, else waiting; the row's note is the first line; the count of rounds is gone.
  - `testAllowNeedsASecondPress`; `testNoteIsKeptAfterAFailure`; `testSettledShowsTheNewState`; `testMovedShowsTheNewQuestion` (progress is read again, the second press starts over); `testSavedWhenTheAgentCannotBeTold`; `testEndedSessionOffersStartAgain` (Allow and Done are replaced).
  - `testOneActionAtATime`: a second press while the first runs does nothing.
  - `testJournalRowHasTheSameButtons`.
- [ ] **Step 2:** `make test-swift FILTER='WatchmanBlockTests|WatchmanBlockActionsTests'`. Expected: FAIL.
- [ ] **Step 3:** Implement. The action's state lives in `WatchmanCenter`, so leaving the detail does not lose it. The question is the largest text; Details is folded and holds the command, the reason, since when, the agent's words marked as the agent's, **Copy** and **Unblock anyway…**.
- [ ] **Step 4:** The same command. Expected: PASS.
- [ ] **Step 5:** Shots of every panel under "A blocked task, opened" in the mockup, light and dark; compare them with the mockup one by one.
- [ ] **Step 6:** `make lint-diff`, then commit `feat(desktop): settle a blocked task in the panel (#1397)`.

### Task 15: The notification

**Depends on:** T13, T14

**Files:**
- Modify: `internal/notify/catalog.go` and its golden, `NotificationKind.swift`, `NoticeEmitting.swift`, `WorkbenchNotificationPolicy.swift` and its snapshot query, `DemoSeed+Notifications.swift`, `DesignShotFixtures+Notifications.swift`
- Test: `internal/notify/catalog_test.go`, `WorkbenchNotificationPolicyTests`, `WorkbenchNotificationCenterTests`, `LegacyNotificationImportTests`

**Interfaces (produces):** `both("agent.task_needs_you", "agents", "Task needs you", "")`; `WorkbenchNotice.Kind.taskNeedsYou`.

- [ ] **Step 1: Write the failing tests**
  - `testTaskNeedsYouOnce`: a new `needs_owner_at` gives one notice, "<task> needs you: <question>", that opens the task; the same stamp on the next poll and at the first poll after launch gives none; a new block gives another.
  - `testAskHasNoSecondNotice`.
  - The catalog's table gets the row: Mac on, iPhone off. The DefaultPhone list does not change (NOTIFY-03). Both existing kinds-off imports cover the new kind.
- [ ] **Step 2:** `go test ./internal/notify` and `make test-swift FILTER='WorkbenchNotification|LegacyNotificationImport'`. Expected: FAIL.
- [ ] **Step 3:** Implement; regenerate the golden with `go test ./internal/notify -run TestCatalog_Golden -update`.
- [ ] **Step 4:** The same commands. Expected: PASS.
- [ ] **Step 5:** Commit `feat(notify): a task needs you (#1397)`.

---

### Task 16: Documentation, review, gate

**Depends on:** all

**Files:**
- Modify: `docs/inventory/watchman.md` (WATCHMAN-01, WATCHMAN-03), `docs/inventory/workbench.md` (PROJ-19), `docs/features/watchman.md`, `docs/features/workbench.md`, `docs/features/notifications.md`, `docs/features/README.md` (summaries), `docs/guide/features/watchman.md`, `docs/guide/features/watchman-view.md`, `docs/guide/features/iphone-alerts.md`, `docs/guide/reference/settings.md`

- [ ] **Step 1:** Update the inventory with the exact points of the spec's "Contract changes" and the names of the new guard tests.
- [ ] **Step 2:** Update the feature notes and the guide by `docs/guide/WRITING.md`: what Watchman decides about commands, what each blocked state means and what each button does.
- [ ] **Step 3:** `go test ./docs/guide/...`. Expected: PASS.
- [ ] **Step 4:** Walk through the dev app (`make app-dev`) with a test workbench: a commit whose message says "merge hub" passes; an unreadable command is checked and runs once; a push to main asks, **Allow** lets exactly it through; a merge asks with its title; each blocked row opens with its text and buttons.
- [ ] **Step 5:** The full gate of `CLAUDE.md`: `make test`, `make test-swift`, `make lint-all`, `make mobile-test` (the demo seed changed), `scripts/leak-check.sh` and the other CI jobs that run locally, each to a log with its exit code.
- [ ] **Step 6:** The `local-review` skill with the deep panel for the final PR; fix and repeat until it converges.
- [ ] **Step 7:** One PR into `main`. The body names every case that parked before and now passes. The merge waits for the owner's ok.
