# Automations Commit Themselves Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** In a bench folder set to In Git, every recipe the owner approves is committed and pushed to the default branch by the app, with no work for the owner in the project.

**Architecture:** The owner's approval writes a row into a new table, `automation_pushes`, in its own transaction. The Desktop polls that table and starts `watchtower automations push`, which builds a one-file commit on the newest main without touching the folder, pushes it through the owner's own git setup, then brings the folder into step. Go decides every state and every text the card shows; Swift only draws them and passes presses back.

**Tech Stack:** Go 1.26, goose SQL migration, git plumbing through `internal/gitbin`; Swift / SwiftUI, GRDB, `NWPathMonitor`.

**Spec:** [docs/superpowers/specs/2026-12-27-automations-autocommit-design.md](../specs/2026-12-27-automations-autocommit-design.md) (approved, ask #3248). § and D numbers below are the spec's. The mockup is [index.html](../../design/mockups/automations-autocommit/index.html).

## Global Constraints

- What is pushed is the text stored in the queue row, never the file as it is at push time. One file per commit, never forced, never past a pre-push hook that main has, never over somebody else's change on main.
- Until a push succeeds, nothing in the folder changes: index, work tree, branch, `HEAD`.
- The daemon never pushes. Only the Desktop starts the verb. The Desktop never runs git and never writes the database.
- `automations push` and `automations push-resolve` call `refuseUnderAgent`, then `confirmWithOwner` (AGENT-07). The Desktop answers for the commands it started, without a window.
- Table `automation_pushes`: the columns of §2. Migration number: 00275 (00272 to 00274 are taken on main), or the next free one at start. Journal class `HostLocal`.
- States: `pending`, `waiting_network`, `refused_hook`, `conflict`, `refused_remote`, `refused_setup`, `pushed`, `idle`. Rows are never deleted by the pusher.
- Commit message: `automations: add|update|delete <slug>`. Retries: 30 s, 2 min, 10 min, then every 30 min. Push limit: 5 minutes. `detail`: at most 2000 characters.
- No git, network or file call inside a write transaction.
- Texts on screen are the spec's §6, word for word. "main" in them is the real name of the default branch.
- Notification kind `automation.not_pushed`, title "Automation not pushed". Its body never holds the hook's output.
- No guard test is weakened. A guard that breaks and is not in the spec's §10 table: stop and ask the owner.
- Tests use real git in temporary repositories with a bare `origin`, a fake clock and no waiting on real time. `TestMain` calls `gittest.DisableBackgroundGit()`. Every subprocess is reaped in `t.Cleanup`. Public repository: samples are `acme` and `example.com`.
- Go passes `make lint-diff`, Swift `make lint-swift`. In a workbench shell run `cmd` tests with `env -u WATCHTOWER_AI_ORIGIN -u WATCHTOWER_AI_ADMITTED`. A repo-built CLI never opens the live database.
- `AppState.swift` is 2077 lines and its limit is 2100: new code goes to `AppState+Automations.swift`.

## Decisions this plan adds to the spec

1. **`--retry-now` also takes `refused_remote` and `refused_setup` rows.** The spec retries them at launch, and launch passes `--retry-now`. The return of the network retries them too, which costs one silent attempt. The Desktop makes the launch run **always**, whatever the queue holds, so refusals and unsynced folders get their retry.
2. **What counts as "a third time".** `attempts` counts failures in a row while the row is `pending`; a row that comes from `waiting_network` starts at 1 again. So hours without a network never turn one failed sign-in into a refusal. The third failure decides by its own kind.
3. **`--notified <path>` also takes `--generation <n>`**, so a notice about an older save does not silence the new one.
4. **`push-resolve` raises `generation`** and does not wait for the push lock, so a press never hangs behind a 5-minute hook. The pusher reads the generation again right before `git push` and drops the push if it changed. Only a push already sent can still land the older state on main (a deletion being retried when **Restore** is pressed). Then `pushed_blob` records it and the card says what main really has; nothing is lost, because the owner's choice stays in the folder and the queue.
5. **The card's texts come from Go.** `git-status` returns the line, the banner's title and text, and button codes. Swift has no copy of the table in §6.
6. **The names for the In Git question come from the read verb.** `workbench folder automations` without `--set` returns `push_candidates`, so the Desktop can ask before anything changes.
7. **`origin` that fetches from one repository and pushes to another is `refused_setup`.** Otherwise the app would push to a fork, never see the text on main and push it again for ever. The banner says how to fix it: "git reads origin from one repository and pushes to another. Give origin one address, then press Try Again." Two addresses of one repository (https to read, ssh to push) are fine.
8. **The local name of main** (for `git-status`, which has no network) is the name the server gave at the last fetch, else `refs/remotes/origin/HEAD`, else `origin/main`, else `origin/master`; a name counts only when `refs/remotes/origin/<name>` exists. The app keeps the server's name in its own file, `<workspace>/automation-push/main-branches.json` (the repository's common dir → the name). It never writes `refs/remotes/origin/HEAD`: Watchman, session cleanup and the diff review read that ref, and it may hold the owner's own choice. The only writer is `automations push`, under its lock, by an atomic replace; a missing or broken file is an empty one. `--retry-now`, so every launch, also runs `FetchMain` for an In Git folder that has recipes and no known main. The card shows no git line only until that fetch succeeds.
9. **Bringing the folder into step is tried again after 30 s, then every 2 min.** It is local and cheap, and a recipe that is not staged can block the owner's pull, so it does not wait up to 30 min as a push does. A `pushed` or `idle` row with `synced 0` uses `attempts` and `next_attempt_at` for it; a finished push starts them at zero. A run with only such rows uses the local `origin/<main>` and makes no network call. A row set aside as `idle` has nothing to step, so the pusher writes `synced 1`.
10. **The Desktop has its own brake.** After an automatic run that failed, was busy, or left a due row due, the next automatic run waits 30 s, 2 min, 10 min, then 30 min. A new save, a press, launch and the network's return do not wait.

## Review Focus

- The bench folder is a subfolder of a bigger repository: the recipe goes to its real path from the repository's top, not to the top (Task 3 `TestBuildRecipeCommit_FolderBelowTopLevel`).
- The repository converts line ends (`core.autocrlf`, `.gitattributes`) or the recipe has CRLF or an emoji: main gets the approved bytes exactly, and the card does not call the file changed (Task 3 `TestBuildRecipeCommit_KeepsBytesUnderAutocrlf`).
- `HEAD` is detached or has no commit yet: the push works, the folder keeps its state, nothing crashes (Task 3 `TestReadVersions_UnbornAndDetachedHead`, Task 5 `TestStep_DetachedHeadOnlyStages`).
- `origin` is an empty repository, or it pushes to a fork: the owner sees "Could not push to main" with the reason, and nothing is pushed (Task 4 `TestPush_EmptyOriginIsRefusedSetup`, `TestPush_ForkPushURLIsRefusedSetup`).
- The owner saves five recipes one after another: all five reach main, and the later ones are not taken for conflicts with the first (Task 4 `TestPush_ManyRecipesInOneRun`).

## Order and lanes

| Task | Depends on | Lane | Weight |
|---|---|---|---|
| 1. The queue | none | Go, database | hard |
| 2. The In Git question, CLI side | Task 1 | Go, `cmd` | mechanical |
| 3. Git: read, build, push | none | Go, git | hard |
| 4. The push verb | Tasks 1, 3 | Go, pusher | hard |
| 5. The folder comes into step | Task 4 | Go, pusher | hard |
| 6. Status and the owner's choices | Task 5 | Go, pusher | hard |
| 7. The notification kind | none | Go and Swift lists | mechanical |
| 8. Desktop: commands, center, notices | Tasks 2, 6, 7 | Swift | hard |
| 9. Desktop: card, banners, list | Task 8 | Swift | hard |
| 10. Desktop: Compare | Task 9 | Swift | mechanical |
| 11. Desktop: Project Setup | Task 8 | Swift | mechanical |
| 12. Contract, documents, whole path | Tasks 10, 11 | last | mechanical |

Tasks 1, 3 and 7 run in parallel, then 2 beside 4, then 5 → 6 → 8, then 9 → 10 beside 11, then 12. Each parallel task has its own locked worktree and branch, merged into `feature/automations-autocommit` locally. The full gate runs after Task 6 (Go), and after Task 12 (everything). Then one PR into `main`. While a release freezes `main`, the PR waits for the word in the `bench` channel.

---

### Task 1: The queue

**Weight:** hard. **Depends on:** none.

**Files:**
- Create: `internal/db/migrations/00275_automation_pushes.sql`, `internal/db/automation_pushes.go`, `internal/db/automation_pushes_test.go`
- Modify: `internal/db/schema.sql`, `internal/db/automations.go` (`ConfirmAutomation`), `internal/db/automation_stats.go` (`DeleteIdleAutomation`), `internal/aoh/journal/tables.go`
- Modify callers: `cmd/automations_edit.go`, `cmd/tracks.go`, `cmd/builtin_upgrade.go`, `internal/automations/authoring/save.go`, `internal/automations/watch/watch.go`, `internal/automations/automationstest/seed.go`, and the tests that call `ConfirmAutomation`
- Regenerate: the schema snapshot and `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift`

**Interfaces — produces:**

```go
// AutomationSeen is what the owner saw when they confirmed.
type AutomationSeen struct {
	ApprovalHash, ContentHash string
	SavedHere                 bool // the text was saved in the app, not only confirmed
}
func (db *DB) ConfirmAutomation(id int64, seen AutomationSeen, now time.Time) error
func (db *DB) DeleteIdleAutomation(id int64, now time.Time) error

type AutomationPush struct {
	Path                      string
	WorkbenchID               int64
	Op, RecipeText, State     string // PushOpWrite/PushOpDelete; PushPending … PushIdle
	SavedHere, Synced         bool
	Generation                int64
	PushedBlob, PushedCommit  string
	Detail                    string
	Attempts                  int
	NextAttemptAt, NotifiedAt *time.Time
	QueuedAt, UpdatedAt       time.Time
}
type AutomationPushResult struct { // every field is written
	State, Detail            string
	Attempts                 int
	NextAttemptAt            *time.Time
	PushedBlob, PushedCommit string
	Synced, KeepNotified     bool // Synced false in pushed or idle: NextAttemptAt is the next try of the step
}
func (db *DB) EnqueueAutomationPushes(ids []int64, now time.Time) error // op write, saved_here 1; the In Git question
func (db *DB) GetAutomationPush(path string) (*AutomationPush, error)   // ErrAutomationPushNotFound
func (db *DB) ListAutomationPushes() ([]AutomationPush, error)          // by queued_at, path
func (db *DB) FinishAutomationPush(read AutomationPush, r AutomationPushResult, now time.Time) (bool, error) // read = the row as read; false: a newer generation or another workbench won
func (db *DB) RecordPushedBlob(read AutomationPush, blob, commit string) error // any generation; gone or another workbench: ErrAutomationPushNotFound
func (db *DB) MarkAutomationPushNotified(read AutomationPush, now time.Time) error
func (db *DB) ResolveAutomationPush(read, p AutomationPush, now time.Time) error // the owner's choice: writes p, generation + 1; the row changed since read: ErrAutomationPushChanged
```

- [ ] **Step 1: Write the failing tests** in `automation_pushes_test.go`:
  - `TestConfirm_EnqueuesPushInOneTransaction`: after a confirm the row has `op write`, `state pending`, `generation 1` and exactly the automation's `recipe_text` (a text with CRLF and an emoji). With a trigger that makes the insert into `automation_pushes` fail, `confirmed_hash` stays as it was.
  - `TestConfirm_RefusesAnotherContentHash`: only the description changed, so `approval_hash` is the same; the old `ContentHash` gives `ErrHashMismatch`, no row, `confirmed_hash` unchanged. An empty `ContentHash` gives the same error.
  - `TestConfirm_PersonalEnqueuesNothing`, also for a built-in copy.
  - `TestConfirm_SameTextKeepsSavedHere`: `SavedHere: true`, then a bare confirm of the same text → 1; a bare confirm of another text → 0; a bare confirm after a `delete` row with the same text → 0.
  - `TestDeleteIdle_EnqueuesDelete`: `op delete`, `recipe_text` is the deleted text, `saved_here 1`; an automation with a running run enqueues nothing; a personal one enqueues nothing.
  - `TestEnqueue_WinsOverARunningPush`: read the row, enqueue again, `FinishAutomationPush` with the old generation returns `false` and leaves `pending`; `RecordPushedBlob` still writes. An enqueue sets `synced 0`, clears `detail`, `attempts`, `next_attempt_at`, `notified_at` and keeps `pushed_blob`, `pushed_commit`.
  - `TestAutomationPush_WorkbenchDeleteCascades`.
- [ ] **Step 2:** `go test ./internal/db -run 'TestConfirm_|TestDeleteIdle_|TestEnqueue_|TestAutomationPush_'` → FAIL to compile.
- [ ] **Step 3: Implement.** Follow the `add-migration` skill. `op` and `state` have a CHECK with the values above. `ConfirmAutomation` becomes one `WithTx`: today's update with `AND content_hash = ?` added, then the upsert for `scope = 'workbench'`, read from the row inside the transaction. Its rule about `last_scheduled_for` does not change.
- [ ] **Step 4: Update the callers.** `SavedHere: true` in `automations save` and `authoring/save.go`; `false` everywhere else. `save` passes the hash of the bytes it wrote. `automations confirm` gets `--content-hash`; without it the command reads the row first and passes that row's hash. Add `TestAutomationsConfirm_ContentHashFlag` in `cmd`: a wrong hash is refused with the text "the recipe changed since you reviewed it".
- [ ] **Step 5:** Regenerate: `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`. Add the table to `TestAllTablesExist`.
- [ ] **Step 6: Run** `go test ./internal/db ./internal/aoh/... ./internal/tools ./internal/automations/... ./internal/daemon` and `env -u WATCHTOWER_AI_ORIGIN -u WATCHTOWER_AI_ADMITTED go test ./cmd -run 'Automation|Track|Builtin|Tuning'` → PASS. `guardTableCounts` in `internal/tools/registry_automation_test.go` counts every table: if a queue row changes a count there, stop and tell the controller. `make lint-diff` → clean.
- [ ] **Step 7: Commit** `feat(automations): an approval queues the recipe for main`.

---

### Task 2: The In Git question, CLI side

**Weight:** mechanical. **Depends on:** Task 1.

**Files:** Modify `cmd/workbench_folder_automations.go`; test `cmd/workbench_folder_automations_push_test.go` (create).

**Interfaces:**
- Consumes: `EnqueueAutomationPushes`.
- Produces: flag `--push <path>` (repeatable, only with `--set git`); new JSON fields `"push_candidates": [{"path": "<absolute>", "name": "…"}]` and `"queued": ["<absolute path>"]`, never null.

A candidate is a confirmed automation of this folder (`approval_hash` = `confirmed_hash`, no parse error, file present) whose path is not in `Tracked`.

- [ ] **Step 1: Write the failing tests:** `TestSetGit_QueuesOnlyNamedRecipes` (two candidates, one named: one row, `saved_here 1`); `TestSetGit_WithoutPushQueuesNothing` (the state changes, both names are in `push_candidates`, no row); `TestSetGit_PushOfANonCandidateIsRefused` (a tracked one, an unconfirmed one, a path in another folder: code `bad_args`, the setting unchanged, no row); `TestFolderAutomations_ReadListsCandidatesWhileLocal`; `TestSetGit_DiesBeforeTheQueue` (the exclude line is already gone, the enqueue fails: the error names it, a second run with the same arguments queues).
- [ ] **Step 2:** `go test ./cmd -run 'TestSetGit_|TestFolderAutomations_Read'` → FAIL.
- [ ] **Step 3: Implement.** Check every `--push` path before the first write; then the exclude line, then the queue.
- [ ] **Step 4: Run** `go test ./cmd -run 'TestSetGit_|TestFolderAutomations_|TestProj25_'` → PASS, `make lint-diff` clean.
- [ ] **Step 5: Commit** `feat(workbench): choosing In Git names the recipes it will push`.

---

### Task 3: Git: read, build, push

**Weight:** hard. **Depends on:** none.

**Files:**
- Modify: `internal/gitbin/run.go` (`ExecOwnerPush`), `internal/gitbin/run_test.go`
- Create: `internal/workbenchgit/recipepush.go`, `internal/workbenchgit/recipepush_test.go`

**Interfaces — produces:**

```go
// gitbin: OwnerArgs (hooks run) with ownerNetworkEnv, the owner's credential helpers kept, own process group.
func ExecOwnerPush(ctx context.Context, dir, name string, args ...string) (stdout, stderr []byte, err error)

// workbenchgit
type MainRef struct{ Branch, Commit string }
func FetchMain(ctx context.Context, o Options) (MainRef, error)         // §3 step 1
func LocalMain(ctx context.Context, o Options, remembered string) (MainRef, bool, error) // decision 8; no network
type RecipeVersions struct { // blob ids; "" = no file
	Main, Head, MergeBase, Index, File string
	MergeBaseCommit, HeadCommit        string // "" = unborn, or no common history
	OnMain                             bool   // HEAD is the branch main.Branch
}
func ReadRecipeVersions(ctx context.Context, o Options, rel string, main MainRef) (RecipeVersions, error)
func RecipeBlobID(ctx context.Context, o Options, text []byte) (string, error)
func RecipeOnMain(ctx context.Context, o Options, rel string, main MainRef) (blob string, text []byte, err error)
func IsAncestor(ctx context.Context, o Options, commit, of string) (bool, error) // an unknown commit is false
type RecipeCommit struct { Rel, Slug string; Delete bool; Text []byte; Main MainRef }
func BuildRecipeCommit(ctx context.Context, o Options, c RecipeCommit) (commit, blob string, err error)
type PushVerdict string // PushOK, PushRaced, PushRemoteRefused, PushHookRefused, PushTimedOut, PushFailed
type PushOutcome struct { Verdict PushVerdict; Detail string }
func PushRecipeCommit(ctx context.Context, o Options, commit string, main MainRef) (PushOutcome, error)
func IsNetworkError(err error) bool // name resolution, connection, timeout, budget
var ErrNoDefaultBranch, ErrForkPushURL, ErrNotRegularFile error
```

`rel` is relative to the bench folder. `Options` gets `PushContext func(context.Context) (context.Context, context.CancelFunc)`; nil means a 5-minute timeout.

- [ ] **Step 1: Write the failing tests** (a bare `origin` and a clone per test; a helper `newRecipeRepo(t)`):
  - Reading: `TestFetchMain_ReadsDefaultBranchName` (a branch called `trunk`), `TestFetchMain_EmptyOrigin` (`ErrNoDefaultBranch`), `TestFetchMain_HoldsTheWorktreeLock`, `TestLocalMain_Order`, `TestFetchMain_LeavesOriginHeadAlone` (absent stays absent; one that points at another branch keeps its target), `TestReadVersions_UnbornAndDetachedHead`, `TestReadVersions_SymlinkOnMain` (`ErrNotRegularFile`).
  - Building: `TestPush_LeavesFolderUntouched` (compare the bytes of `.git/index`, `HEAD`, `git status --porcelain`, the branch and an unpushed commit before and after build and push), `TestBuildRecipeCommit_FolderBelowTopLevel`, `TestBuildRecipeCommit_KeepsBytesUnderAutocrlf`, `TestBuildRecipeCommit_KeepsMode` (100755), `TestBuildRecipeCommit_Delete`, `TestBuildRecipeCommit_Message` (`add`, `update`, `delete`, and nothing else of the recipe), `TestBuildRecipeCommit_NoIdentity`, `TestBuildRecipeCommit_ReusesALeftoverIndexFile`.
  - Pushing: `TestPush_HookRunsInFolder` (the hook writes its `pwd` and stdin), `TestPush_NeverForces` (main moved: `PushRaced`, the other commit is still there), `TestPush_RemoteRefusal` (`pre-receive` exits 1: `PushRemoteRefused`), `TestPush_RefLockIsARace`, `TestPush_HookDetailWithoutGitLines` (detail is the hook's stderr, without the last `error:` and `hint:` lines, cut to 2000), `TestPush_HookPrintsAFakeRefLine` (the hook echoes a line like `!\t…\t[rejected]` and exits 1: `PushHookRefused`, not a race), `TestPush_KillsHangingHook` (the hook opens a fifo and blocks; the test ends `PushContext`'s context once the fifo is open; the whole process group is gone: `PushTimedOut`), `TestPush_MissingHookRunsFromMainCheckout`, `TestPush_MissingHookNeverSkipsCheck` (the scratch checkout cannot be made: an error, origin unchanged), `TestPush_ScratchLeftoverIsRemovedByTheNextRun`, `TestPush_RemoteWithoutHook`.
  - Runner: `TestExecOwnerPush_KeepsHelpersNeverPrompts` (argv has `OwnerArgs` and no `credential.helper=`; the environment has `ownerNetworkEnv`).
- [ ] **Step 2:** `go test ./internal/gitbin ./internal/workbenchgit -run 'ExecOwnerPush|FetchMain|LocalMain|ReadVersions|BuildRecipe|TestPush_'` → FAIL to compile.
- [ ] **Step 3: Implement** §3 steps 1, 3 and 4 and D14. Points the tests do not fix:
  - The private index is `<o.Scratch>/recipe-index-<hash of the common dir>`, deleted before and after use. The D14 worktree is `<o.Scratch>/recipe-main-<same hash>`, made and removed as `removeScratch` does.
  - A ref line counts only when it has the shape `<flag>\t<commit>:refs/heads/<main>\t…` with this push's own commit id, so a hook cannot fake it.
  - `FetchMain` compares the fetch and push URLs of `origin` with `sameRepository`; different ones are `ErrForkPushURL`.
  - Blob ids are always taken with `hash-object --no-filters`, the file on disk included.
- [ ] **Step 4: Run** the packages in full: `go test ./internal/gitbin ./internal/workbenchgit` → PASS (`TestExecOwnerNetwork_*` and `publish_test.go` unchanged), `make lint-diff` clean.
- [ ] **Step 5: Commit** `feat(workbenchgit): one recipe commit on top of main, pushed as the owner would`.

---

### Task 4: The push verb

**Weight:** hard. **Depends on:** Tasks 1, 3.

**Files:**
- Create: `internal/automations/gitpush/{runner,decide}.go` with `runner_test.go`, `decide_test.go`, `main_test.go`
- Create: `cmd/automations_push.go`, `cmd/automations_push_test.go`

**Interfaces:**
- Consumes: everything Tasks 1 and 3 produce, `workbenchgit.ReadFolderAutomations`.
- Produces:

```go
type Runner struct {
	DB           *db.DB
	WorkspaceDir string
	Clock        automations.Clock
	GitOptions   func(folder string) workbenchgit.Options
	Step         func(ctx context.Context, folder db.WorkbenchFolder, p db.AutomationPush, main workbenchgit.MainRef) (bool, error) // nil = synced; Task 5 sets it
	after        func(point string) error // tests only: "built", "pushed", "written"; an error ends the run there, as a crash would
}
type Request struct { RetryNow bool; Path string }
type RowResult struct {
	Path        string `json:"path"`
	WorkbenchID int64  `json:"workbench_id"`
	Op          string `json:"op"`
	State       string `json:"state"`
	Detail      string `json:"detail"`
	Generation  int64  `json:"generation"`
}
type Report struct { Busy bool `json:"busy"`; Results []RowResult `json:"results"` }
func (r *Runner) Run(ctx context.Context, req Request) (Report, error)
```

CLI: `automations push [--retry-now | --path <recipe>] --json`, `automations push --notified <recipe> --generation <n>`.

- [ ] **Step 1: Write the failing tests for the decision** (`decide.go`: `func decide(p db.AutomationPush, v workbenchgit.RecipeVersions, approved string, pushedIsBehindBase bool) verdict` with `verdictPush`, `verdictAlreadyThere`, `verdictIdle`, `verdictConflict`; pure). One table test per §1 rule and per line of §3 step 2, with these names: `TestDecide_BackToHeadTextAfterOwnPush`, `TestDecide_BackToAbsentAfterOwnPush`, `TestDecide_SomebodyRevertedOursIsConflict`, `TestDecide_ConfirmedBranchTextIsIdle`, `TestDecide_SavedBranchTextIsPushed`, `TestDecide_AbsentEqualsEmptyBlobOnlyWithAPushedCommit`.
- [ ] **Step 2: Write the failing runner tests** on real repositories:
  - The §8 T2 list that Task 3 does not cover: `TestPush_SendsApprovedTextNotLaterEdit`, `TestPush_BackToHeadTextAfterOwnPush`, `TestPush_BackToAbsentAfterOwnPush`, `TestPush_BackToTextCommittedOnBranch`, `TestPush_ConfirmedBranchTextIsNotSent` (three cases), `TestPush_SavedBranchTextIsSent`, `TestPush_SaveBringsBackPushedDeletion`, `TestPush_IdleKeepsPushedBlob`, `TestPush_SomebodyRevertedOursIsConflict`, `TestPush_DeleteConflict`.
  - Rows set aside as `idle`: `TestPush_FolderLeftTheBench`, `TestPush_FolderIsLocalOnly`, `TestPush_NoOriginRemote`; `TestPush_DeletedFileStillPresent` (still `pending` before 1 minute, `idle` after it).
  - Results: `TestPush_ResultTable`, one case per row of §3's table with its state, `attempts` and `next_attempt_at`; `TestPush_RacedThreeTimesWaits`; `TestPush_NetworkWaitDoesNotCountAsFailures` (decision 2); `TestPush_RefusedAgainKeepsNotifiedAt`; `TestPush_EmptyOriginIsRefusedSetup`; `TestPush_ForkPushURLIsRefusedSetup` (the text of decision 7; https and ssh addresses of one repository pass; after the address is fixed, `--path` pushes).
  - Which rows are due: `TestPush_DueRows`: the retry steps by the fake clock; `--retry-now`; `--path` also takes an `idle` deletion, and refuses `conflict` and `refused_hook` writes; a fresh `pending` row also takes the folder's `refused_remote` and `refused_setup` rows; a `pushed` or `idle` row with `synced 0` is due only when its `next_attempt_at` is empty or past; `--retry-now` ignores that time. `TestPush_IdleRowIsSynced`: a row set aside for each reason ends with `synced 1` and is never due again. `TestPush_RetryNowLearnsMain` (`trunk` without `origin/HEAD`: `LocalMain` finds it after the run, also after a restart; a renamed main is corrected; offline it changes nothing and is not an error), `TestMainBranches_BrokenFileIsEmpty`.
  - Races and crashes: `TestPush_ManyRecipesInOneRun`, `TestPush_SaveDuringPushStaysPending` (enqueue at "pushed": the row stays `pending` with the new text and `pushed_blob` is the old push's), `TestPush_ResumesAfterCrash` (a crash at "built": main and folder unchanged, the next run pushes; at "pushed": the next run ends `pushed` with no second commit), `TestPush_ChecksTheGenerationRightBeforePushing` (enqueue at "built": main does not get the old text), `TestPush_TwoClonesPushTheSameRepository`, `TestPush_SecondProcessIsBusy`.
- [ ] **Step 3:** `go test ./internal/automations/gitpush` → FAIL.
- [ ] **Step 4: Implement.** Lock file `<workspace>/automation-push.lock` with `fsutil.TryLockFile`. Main is fetched once per repository in a run and again after a race or a push. No transaction is open during a git call. Results go through `FinishAutomationPush`; when it returns `false` and main took the text, `RecordPushedBlob`. The scratch folder is `<workspace>/automation-push`.
- [ ] **Step 5: Write the command and its tests:** `TestAgent07_AutomationsPushRefusedUnderAgent` (also for `--notified`), `TestAutomationsPush_BusyJSON`, `TestAutomationsPush_NotifiedNeedsGeneration`, `TestAutomationsPush_RetryNowAndPathExclude`. The daemon must not reach the package: `TestDaemonNeverImportsGitpush` checks `go list -deps ./internal/daemon`.
- [ ] **Step 6: Run** `go test ./internal/automations/gitpush ./internal/workbenchgit` and `env -u WATCHTOWER_AI_ORIGIN -u WATCHTOWER_AI_ADMITTED go test ./cmd -run 'AutomationsPush|TestAgent07_|TestDaemonNever'` → PASS, `make lint-diff` clean.
- [ ] **Step 7: Commit** `feat(automations): automations push sends the queued recipes to main`.

---

### Task 5: The folder comes into step

**Weight:** hard. **Depends on:** Task 4.

**Files:** Create `internal/workbenchgit/recipestep.go`, `recipestep_test.go`; modify `internal/automations/gitpush/runner.go`, `runner_test.go`, `cmd/automations_push.go`.

**Interfaces — produces:**

```go
type RecipeStep struct {
	Rel   string
	Blob  string   // "" = main has no such file
	Known []string // blobs this app pushed here before; an index entry equal to one may be replaced
	Main  MainRef
}
func StepFolder(ctx context.Context, o Options, s RecipeStep) (done bool, err error) // §4; false = busy, try later
```

- [ ] **Step 1: Write the failing tests** for §4, each on a real folder: `TestStep_OnMainFastForwards`, `TestStep_OnBranchOnlyStages`, `TestStep_DetachedHeadOnlyStages`, `TestStep_OwnersCommitsNoFastForward`, `TestStep_DirtyConflictingFileKeepsStagedRecipe`, `TestStep_ForeignStagedContentIsLeft`, `TestStep_BusyRepository` (rebase, merge, cherry-pick, revert, `index.lock`: `done` false, nothing changed), `TestStep_EditedAfterApprovalKeepsTheEdit` (a new and an existing recipe: the approved blob is staged, the file on disk keeps the edit), `TestStep_DeletionForceRemoves`, `TestStep_ThenPullPasses`, `TestStep_OtherWorktreesUntouched`.
- [ ] **Step 2: Write the failing runner tests:** `TestPush_CrashBeforeStepResumes` (a crash at "written": `synced 0`; the next run stages and does not push), `TestPush_CrashBetweenStagingAndFastForward`, `TestPush_BusyFolderStaysPushedAndUnsynced`, `TestPush_LongRebaseBacksOff` (by the fake clock: 30 s, then every 2 min; the state stays `pushed`; the remote is unreachable and that does not matter; after the rebase ends the next due run stages the recipe), `TestPush_StepErrorBacksOff` (an error, not only a busy folder), `TestPush_AlreadyOnMainStillSteps`.
- [ ] **Step 3:** `go test ./internal/workbenchgit ./internal/automations/gitpush -run 'TestStep_|TestPush_Crash|TestPush_Busy|TestPush_Already'` → FAIL.
- [ ] **Step 4: Implement** §4 as written; the fast-forward goes through `OwnerArgs`, and its refusal is not an error. Wire `Runner.Step` in the command.
- [ ] **Step 5: Run** both packages in full → PASS, `make lint-diff` clean.
- [ ] **Step 6: Commit** `feat(automations): the folder follows its pushed recipe`.

---

### Task 6: Status and the owner's choices

**Weight:** hard. **Depends on:** Task 5.

**Files:** Create `internal/automations/gitpush/{status,resolve}.go` with tests, `cmd/automations_git_status.go`, `cmd/automations_push_resolve.go` with tests.

**Interfaces — produces** (Task 8 decodes this JSON; keep a sample in `internal/automations/gitpush/testdata/git-status.json`, written by `TestGitStatus_Sample -update`):

```go
type Banner struct {
	Title   string   `json:"title"`
	Text    string   `json:"text"`
	Tooltip string   `json:"tooltip"`
	Buttons []string `json:"buttons"` // edit, compare, project_setup, try_again, review, restore
}
type RecipeStatus struct {
	Path            string  `json:"path"`
	WorkbenchID     int64   `json:"workbench_id"`
	FolderID        int64   `json:"folder_id"`
	FolderName      string  `json:"folder_name"`
	AutomationID    int64   `json:"automation_id"` // 0 = deleted here
	Name            string  `json:"name"`
	Op              string  `json:"op"`
	State           string  `json:"state"` // "" = no row
	Generation      int64   `json:"generation"`
	MainBranch      string  `json:"main_branch"`
	Line            string  `json:"line"`
	Banner          *Banner `json:"banner"`
	RowLine         string  `json:"row_line"`
	ConfirmPushes   bool    `json:"confirm_pushes"` // the table's last row: "Then it goes to main."
	Deleted         bool    `json:"deleted"`
	NeedsNotice     bool    `json:"needs_notice"` // a refused state with notified_at empty
}
type Comparison struct { MainText, MineText *string; MainBlob string } // JSON main_text, mine_text (null = no file), main_blob
func Status(ctx context.Context, r *Runner) ([]RecipeStatus, error)
func Compare(ctx context.Context, r *Runner, path string) (Comparison, error)
func (r *Runner) KeepMine(ctx context.Context, path, mainBlob string) error
func (r *Runner) TakeMain(ctx context.Context, path string) error
func (r *Runner) Restore(ctx context.Context, path string) error
```

CLI: `automations git-status --json` → `{"recipes": […]}`; `automations git-status --compare <path> --json` → the comparison; `automations push-resolve <path> --keep mine --main-blob <id> | --keep main | --restore`. `git-status` only reads and is open to agents.

- [ ] **Step 1: Write the failing status tests:** `TestGitStatus_Table` (one case per row of §6's table: line, banner, buttons, row line, word for word), `TestGitStatus_EditedOutsideAsksForConfirmation` (no row, `pushed`, `idle`), `TestGitStatus_StoppedAutomationKeepsItsBanner` (`confirm_pushes` true only in the last row), `TestGitStatus_IdleDeletionStaysInList`, `TestGitStatus_DeletedRecipeStaysUntilSettled`, `TestGitStatus_MainMovedIsNotAnEdit`, `TestGitStatus_CommittedOnBranch`, `TestGitStatus_HookFindingsNameTheFile` (three lines at most, 200 characters each; without a match the last three; without output the fixed text), `TestGitStatus_NoLineOutsideInGit` (personal, built-in, local folder, no `origin`), `TestGitStatus_OneBrokenFolderDoesNotHideTheOthers`, `TestGitStatus_NoNetworkCall` (the remote URL points nowhere).
- [ ] **Step 2: Write the failing resolve tests:** `TestResolve_KeepMineAfterMainMovedConflictsAgain`, `TestResolve_TakeMainNeedsConfirmation`, `TestResolve_DeletedRecipe` (Keep Mine, Take Main's, Restore), `TestResolve_RestoreRefusesExistingFile`, `TestResolve_TakeMainThenPullPasses`, `TestResolve_RestoreThenPullPasses`, `TestResolve_RestoreAfterColleaguesEditIsConflict` (from `idle` and from `refused_hook`; on main and on a branch; `HEAD` and the index do not move; a save afterwards is still a conflict), `TestResolve_RestoreOfflineChangesNothing`, `TestResolve_CrashAfterTheFileIsWritten` (Take Main's: the card still shows the conflict, a second press finishes; Restore: the recipe is listed unconfirmed and the `delete` row ends `idle`), `TestResolve_BeatsARunningPush` (decision 4: before the push is sent main stays as it was; after it, `pushed_blob` is what main has and the card says so), `TestResolve_BusyFolderIsSteppedLater` (the row keeps `synced 0` with a next time), `TestAgent07_PushResolveRefusedUnderAgent`.
- [ ] **Step 3:** `go test ./internal/automations/gitpush -run 'TestGitStatus_|TestResolve_'` → FAIL.
- [ ] **Step 4: Implement** §6. Files are written through `Indexer.WriteRecipe`; the order is file first, then the row, then `StepFolder`. Restore fetches first and follows the two branches of §6 exactly: a conflict sets `notified_at` and does not run `StepFolder`.
- [ ] **Step 5: Run** `go test ./internal/automations/... ./internal/workbenchgit` and the new `cmd` tests → PASS, `make lint-diff` clean.
- [ ] **Step 6: Commit** `feat(automations): git-status and push-resolve`. The controller then runs the Go gate: `make test`, `make lint-all`, `go test ./cmd/... -timeout 20m`.

---

### Task 7: The notification kind

**Weight:** mechanical. **Depends on:** none.

**Files:** Modify `internal/notify/catalog.go`, `catalog_test.go`, `commands_test.go`, `testdata/catalog.json`; `WatchtowerDesktop/Sources/WatchtowerCore/Services/Notifications/NotificationKind.swift`, `WatchtowerDesktop/Sources/Services/NoticeEmitting.swift` (its switch over all kinds has no default: `tab:automations`), `Tests/NotificationServiceGateTests.swift` (the deeplink), `Tests/Core/NotificationRuleTests.swift`, `Tests/Core/LegacyNotificationImportTests.swift`, `Tests/DesignShots/DesignShotFixtures+Notifications.swift`; `WatchtowerKit/Tests/WatchtowerKitTests/NotificationSettingsModelTests.swift`; `WatchtowerMobile/Sources/App/DemoSeed+Notifications.swift`; `docs/features/notifications.md`.

**Interfaces — produces:** `both("automation.not_pushed", "automations", "Automation not pushed", "")` after `automation.disabled`; Swift `case automationNotPushed = "automation.not_pushed"`.

- [ ] **Step 1:** Change the counts from 23 to 24 and add the kind to every expected list. A legacy import leaves the new kind at its default. Run `go test ./internal/notify` → FAIL.
- [ ] **Step 2:** Add the kind on both sides.
- [ ] **Step 3: Run** `go test ./internal/notify ./internal/tower/...`, `make gen-interface-check`, `make test-swift FILTER='NotificationRuleTests|LegacyNotificationImportTests|NotificationServiceGateTests'` (builds the whole app, so every switch over the kinds is checked), `make kit-test FILTER=NotificationSettingsModelTests`, `make mobile-build`, `make lint-swift` → PASS.
- [ ] **Step 4: Commit** `feat(notify): the kind "Automation not pushed"`.

---

### Task 8: Desktop: commands, center, notices

**Weight:** hard. **Depends on:** Tasks 2, 6, 7.

**Files:**
- Modify: `WatchtowerCore/Services/Automations/AutomationsCLI.swift`, `AutomationEditorCenter.swift`, `AutomationTemplatePanelModel.swift` (the confirm calls), `Sources/Services/WorkbenchCLI+Folders.swift`, `Sources/App/AppState.swift` (one property, one start line), `Sources/App/AppState+Automations.swift`, `Sources/App/TrayAppDelegate.swift`, `Sources/Services/NoticeEmitting.swift` (a notice's own place to open), `Views/Automations/AutomationsView.swift` (`setPageVisible`)
- Create: `WatchtowerCore/Services/Automations/RecipeGitStatus.swift`, `Sources/Services/AutomationPushCenter.swift`, `Sources/Services/AutomationPushNotifier.swift`
- Test: `Tests/Core/AutomationsCLITests.swift`, `Tests/Core/RecipeGitStatusTests.swift`, `Tests/AutomationPushCenterTests.swift`, `Tests/AutomationPushNotifierTests.swift`

**Interfaces — produces:**

```swift
package struct RecipeGitStatus: Decodable, Equatable, Sendable, Identifiable { /* Task 6's fields; id = path */
    package enum Button: String, Decodable, Sendable { case edit, compare, projectSetup = "project_setup", tryAgain = "try_again", review, restore }
}
package struct RecipeComparison: Decodable, Equatable, Sendable { let mainText: String?; let mineText: String?; let mainBlob: String }
// AutomationsCLI
func confirm(_ id: Int64, hash: String, contentHash: String) async throws
func push(retryNow: Bool) async throws -> PushReport
func push(path: String) async throws -> PushReport
func markNotified(path: String, generation: Int64) async throws
func gitStatus() async throws -> [RecipeGitStatus]
func comparison(path: String) async throws -> RecipeComparison
func resolve(path: String, _ choice: PushChoice) async throws   // .keepMine(mainBlob:), .takeMain, .restore

@MainActor @Observable final class AutomationPushCenter {
    private(set) var statuses: [String: RecipeGitStatus]   // by path
    private(set) var lastError: String?
    private(set) var acting: Set<String>                    // paths with a press under way
    func start(); func stop()
    func setPageVisible(_ visible: Bool)
    func refresh() async                                    // reads git-status
    func tryAgain(_ path: String) async
    func resolve(_ path: String, _ choice: PushChoice) async -> Bool
}
```

- [ ] **Step 1: Write the failing CLI tests:** the exact argv of each call; `confirm` always has `--content-hash`; `RecipeGitStatusTests` decodes Task 6's `git-status.json` and keeps an unknown button or state without failing.
- [ ] **Step 2: Write the failing center tests** with a fake CLI, a fake `sleep` and a fake network signal: `testStartsWhenARowIsDue`, `testDoesNothingWithoutDueRows`, `testOneRunAtATime`, `testLaunchRunsOnceWithRetryNowEvenWithoutDueRows` (only refusals; an empty queue), `testNetworkReturnPassesRetryNow` (only on the change from no network to network), `testNetworkReturnDuringARunIsNotLost`, `testBusyIsNotAnError`, `testFailedRunsBackOff`, `testBusyRunsBackOff`, `testRowsLeftDueBackOff` (each: no second start in the next poll; 30 s, 2 min, 10 min, 30 min), `testANewSaveAPressAndTheNetworkSkipTheBackOff`, `testStopEndsTheChild` (the runner sees the cancellation), `testStatusesAreReadAgainWhenTheQueueOrAContentHashChanges`, `testVisiblePageReadsStatusesEvery15Seconds` (a pull in a terminal changes the line on an open card; a hidden page reads nothing; a slow read is not started twice), `testAFailedStatusReadKeepsTheLastOne`.
- [ ] **Step 3: Write the failing notifier tests:** `testOneNoticePerGeneration`, `testOneNoticePerFolderForRemoteAndSetup` (three recipes, one notice, all three marked), `testTheBodyHasNoHookOutput`, `testANewFailureInTheSameFolderGetsANewKey` (sign-in fixed, broken again two days later), `testARowJoiningANotifiedFolderIsOnlyMarked`, `testMarksAfterTheNoticeIsEmitted` (the app dies between them: the same key again, so no second notice), `testAClickOpensItsPlace` (`refused_hook`, `refused_setup` → the card; `conflict` → the compare panel; `refused_remote` → Project Setup). Keys: `automation.not_pushed:<first 12 hex digits of the path's SHA-256>:<state>:<generation>` and `automation.not_pushed:folder:<folder id>:<state>:<path hash>:<generation>`, with the path and generation of the folder's oldest queued row that has no notice yet. While another row of the folder in the same state already has its notice, no new one is sent and the row is only marked.
- [ ] **Step 4:** `make test-swift FILTER='AutomationsCLITests|RecipeGitStatusTests|AutomationPushCenterTests|AutomationPushNotifierTests'` → FAIL.
- [ ] **Step 5: Implement.** The center follows `AutomationSessionCenter`: a loop with a 3 s poll that reads `automation_pushes` through the read pool. A row is due when its `next_attempt_at` is empty or past and it is `pending`, `waiting_network`, or `pushed` or `idle` with `synced 0`. The brake of decision 10 is on top of that. `git-status` runs only at start, after a run, after a press, when the queue or an automation's `content_hash` changes, when the Automations page appears, and every 15 s while it is visible, because a pull, a commit or a branch switch in a terminal changes neither the queue nor a hash. Never on every poll. `stop()` is called beside the two calls in `TrayAppDelegate`. The editor and the template panel pass the hash of the text on screen (`baseContentHash`, `automation.contentHash`).
- [ ] **Step 6: Run** the same filter plus `AutomationEditorCenterTests|AutomationTemplatePanelModelTests|AutomationSessionCenterTests|NotificationServiceGateTests` → PASS, `make lint-swift` clean.
- [ ] **Step 7: Commit** `feat(desktop): the app pushes queued recipes by itself`.

---

### Task 9: Desktop: card, banners, list

**Weight:** hard. **Depends on:** Task 8.

**Files:**
- Modify: `Views/Automations/AutomationCardView.swift` (`confirmationBanner`, the git line), `AutomationListRow.swift`, `AutomationsView.swift`, `AutomationEditorPanel.swift`; `WatchtowerCore/Services/Automations/AutomationDraftFooter.swift`, `AutomationListSections.swift`, `AutomationEditorCenter.swift` (`canSave`, the **Changed** box)
- Create: `WatchtowerCore/Services/Automations/RecipeGitPresentation.swift`, `Views/Automations/RecipeGitBanner.swift`, `Views/Automations/DeletedRecipeCard.swift`
- Test: `Tests/Core/RecipeGitPresentationTests.swift`, `Tests/Core/AutomationListSectionsTests.swift`, `Tests/Core/AutomationEditorCenterTests.swift`, design shots

**Interfaces — produces:**

```swift
package enum RecipeGitPresentation {
    /// At most two, in screen order: "Needs your confirmation" first, then a queue banner.
    package static func banners(_ automation: Automation, _ status: RecipeGitStatus?) -> [CardBanner]
    package static func rowLine(failedRun: Bool, _ status: RecipeGitStatus?) -> String?
    package static func deletedRows(_ statuses: [RecipeGitStatus]) -> [RecipeGitStatus]
}
package struct CardBanner: Equatable, Sendable { let title: String; let text: String; let tooltip: String; let buttons: [RecipeGitStatus.Button] }
```

- [ ] **Step 1: Write the failing presentation tests:** `testStoppedAutomationKeepsItsTitle` ("Needs your confirmation" / "It won't run until you confirm it. Then it goes to main."), `testStoppedAutomationWithoutPushKeepsTodaysText`, `testQueueBannerIsBelowTheConfirmation`, `testNotOnMainYetIsOneBanner`, `testNoStatusShowsTodaysCard`, `testFailedRunKeepsTheRowLine`, `testDeletedRecipeStaysInItsWorkbenchSection` (also when it was the only recipe there), `testDeletedRecipeIsFoundBySearch`, `testDeletedCardButtonsPerState`.
- [ ] **Step 2: Write the failing editor tests:** `testReviewOfAnUnhashedEditListsItsFields` (name, description, button label, `pause_timeout_hours`), `testReviewButtonIsOnForAConfirmedHashNotOnMain`, `testEditorWithoutGitKeepsItsButtonRule`.
- [ ] **Step 3:** `make test-swift FILTER='RecipeGitPresentationTests|AutomationListSectionsTests|AutomationEditorCenterTests'` → FAIL.
- [ ] **Step 4: Implement** from the mockup and `docs/design/desktop-style-guide.md`. Buttons: `edit` and `review` → `onEdit()`; `compare` → the panel (Task 10; until then the button is hidden); `project_setup` → Project Setup; `try_again` → `tryAgain`; `restore` → `resolve(.restore)`. A press disables its banner's buttons while the path is in `acting`; an error is shown under the banner.
- [ ] **Step 5:** Add one design shot per card and list state of the mockup: on main; pushing; waiting for the network; hook refusal; main refuses direct pushes; git could not sign in; not on main yet; stopped and not on main; committed here; main has a newer version; the deleted recipe's card with a refused deletion; the list with a normal and a warning row. `make desktop-shots DESKTOP_SHOTS=<scratchpad dir>`, look at each one beside the mockup. The two cards with **Compare…** are shot in Task 10, when the button exists.
- [ ] **Step 6: Run** the same filter plus `AutomationsViewModelTests` → PASS, `make lint-swift` clean.
- [ ] **Step 7: Commit** `feat(desktop): the automation card says where its recipe is`.

---

### Task 10: Desktop: Compare

**Weight:** mechanical. **Depends on:** Task 9.

**Files:** Create `WatchtowerCore/Services/Automations/RecipeCompareModel.swift`, `Views/Automations/RecipeComparePanel.swift`, `Tests/Core/RecipeCompareModelTests.swift`; modify `AutomationsView.swift` (the side panel's content), `RecipeGitBanner.swift`.

**Interfaces:** consumes `comparison(path:)`, `resolve`; produces `@MainActor @Observable package final class RecipeCompareModel` with `state: .loading | .failed(String) | .ready(RecipeComparison)`, `load()`, `keepMine() async -> Bool`, `takeMain() async -> Bool`.

- [ ] **Step 1: Write the failing tests:** `testKeepMinePassesTheBlobOnScreen`, `testTakeMain`, `testDeletedHereShowsDeleted`, `testDeletedOnMainShowsDeleted`, `testAFailedChoiceKeepsThePanelOpenWithTheError`, `testSecondPressIsIgnoredWhileTheFirstRuns`, `testClosingChangesNothing`, `testSettledElsewhereCloses` (the status is no longer `conflict`).
- [ ] **Step 2:** `make test-swift FILTER=RecipeCompareModelTests` → FAIL.
- [ ] **Step 3: Implement** in the page's own `PanelSplit` panel, not a sheet, with `AutomationDiffLines`. Columns "On main" and "On this Mac"; buttons **Keep Mine** and **Take Main's**. Show the `compare` button. Four design shots, each compared with the mockup: the panel with both texts, the panel with "Deleted" on one side, the conflict card and the deleted recipe's conflict card with their **Compare…** button.
- [ ] **Step 4: Run** the filter plus `RecipeGitPresentationTests` → PASS, `make lint-swift` clean.
- [ ] **Step 5: Commit** `feat(desktop): Compare… settles a recipe changed on both sides`.

---

### Task 11: Desktop: Project Setup

**Weight:** mechanical. **Depends on:** Task 8.

**Files:** Modify `Sources/ViewModels/FolderAutomationsViewModel.swift`, `Sources/Services/WorkbenchCLI+Folders.swift`, `Sources/Views/Workbench/AgentSettingsAutomationsSection.swift`, `Tests/FolderAutomationsViewModelTests.swift`.

**Interfaces:** consumes `push_candidates`, `queued`, `AutomationPushCenter.statuses`; produces `pendingPushQuestion: PushQuestion?` (`folderID`, `names`, `paths`), `confirmPush() async`, `cancelPush()`.

- [ ] **Step 1: Write the failing tests:** `testChoosingInGitAsksWithNames` ("Push 2 recipes to main?", nothing written yet), `testCancelLeavesTheSetting`, `testConfirmPassesExactlyTheNamedPaths` (a third candidate that appears meanwhile is not passed), `testWithoutCandidatesSwitchesAtOnce`, `testOneRecipeWaitsForTheNetwork`, `testSeveralRecipesWait` ("2 recipes are waiting for the network. Watchtower will push them by itself."). Update `testCaptionsPerState` ("Recipes are committed and pushed to main automatically.") and split `testInGitWithUntrackedRecipesWarns` into queued (no warning) and not queued (today's warning).
- [ ] **Step 2:** `make test-swift FILTER=FolderAutomationsViewModelTests` → FAIL.
- [ ] **Step 3: Implement.** The question is a short confirmation dialog with the names and the mockup's buttons **Cancel** and **Push and Switch**, and its text: "acme-app already has recipes that are not in git: Triage, Weekly report. Watchtower will commit them and push them to main." One design shot of the question, compared with the mockup.
- [ ] **Step 4: Run** the filter → PASS, `make lint-swift` clean.
- [ ] **Step 5: Commit** `feat(desktop): In Git asks before it pushes recipes that were only on this Mac`.

---

### Task 12: Contract, documents, whole path

**Weight:** mechanical. **Depends on:** Tasks 10, 11.

**Files:** Modify `docs/inventory/automations.md` (AUTO-14), `docs/features/automations.md`, `docs/features/files-outside-db.md` (`main-branches.json`), `docs/features/README.md`, `docs/guide/features/workbench/folders.md`, `docs/guide/reference/cli.md`, the 2026-12-03 spec (one line at its D4: replaced by D2 of this one). Create `cmd/automations_push_e2e_test.go`.

- [ ] **Step 1: Write the test** `TestAuto14_SaveReachesMainAndNothingElseMoves`: through the real commands, on a feature branch with a dirty file and an unpushed commit: `save --confirm-hash`, an edit of the file on disk, `push`. Main has the approved bytes in one commit with one file; the branch, the dirty file and the commit are unchanged; `git-status` says "In Git · not on main" with "Not on main yet". Then `delete` and `push`: main has no file.
- [ ] **Step 2: Run** it → PASS. If it fails, the fault is in the task that owns the code: report it, do not patch the test.
- [ ] **Step 3: Write AUTO-14** in the inventory's format with the wording of §10. Its guard tests: `TestAuto14_SaveReachesMainAndNothingElseMoves`, `TestPush_SendsApprovedTextNotLaterEdit`, `TestPush_MissingHookNeverSkipsCheck`, `TestPush_NeverForces`, `TestPush_SomebodyRevertedOursIsConflict`, `TestConfirm_RefusesAnotherContentHash`.
- [ ] **Step 4: Update the documents** by `docs/guide/WRITING.md`; the feature note names the writers of the queue, who wins, and that a push waits while the app is closed. Correct its old "Agent Settings → Automations" to **Project Setup…**.
- [ ] **Step 5: Run** `go test ./docs/guide` and `scripts/leak-check.sh origin/main..HEAD` → PASS.
- [ ] **Step 6: Commit** `docs(automations): AUTO-14 and the guide`. The controller then runs the full gate once and opens the PR.

## Where each promise is kept

| Spec | Task |
|---|---|
| §1 rules 1–4 | 4 |
| §2 table, writers, races | 1 (all writers), 2 (`--set git`), 4 (results), 6 (resolve) |
| §3 git calls, runner, hook, trust | 3; retries, states and the lock: 4 |
| §4 | 5 |
| §5 | 8 |
| §6 states and texts | 6; drawn by 9, 10, 11; notices 7, 8 |
| §7 failures | rows 1, 2 and 6: tasks 1 and 4; push crashes and races: 3, 4; staging: 5; Take Main's and Restore: 6 |
| §10 guards | 1 (schema, journal, AUTO-06), 7 (catalogue), 11 (captions), 12 (AUTO-14, documents) |
