# Workbench automations in git or only on this Mac — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A per-folder setting "Automations: In Git / Only on This Mac" that adds or removes `.watchtower/automations/` in Watchtower's managed block of `.git/info/exclude`, lists the recipes still tracked and stages their removal on the owner's confirmation — never committing.

**Architecture:** No database state: the folder's state is read from git each time (our block's line + `git check-ignore -v`). One Go verb `watchtower workbench folder automations` is the only writer of the line besides the owner's editor; every writer of `<common>/info/exclude` takes one new flock. The Desktop shows one row per bench folder in a new "Automations" section of the Agent Settings screen and calls the verb.

**Tech Stack:** Go 1.26 (cobra, `internal/devpack`, `internal/gitdir`, `internal/fsutil`, `internal/workbenchgit`, `internal/sessioncleanup`), SwiftUI (Desktop, design kit), Markdown guide.

**Spec:** `docs/superpowers/specs/2026-12-03-workbench-automations-local-design.md` (approved, ask #2091). Mockup: `docs/design/mockups/2596-automations-local/README.md`. Board: #2596.

## Global Constraints

- Exclude line (dir-relative, passed to `EnsureGitExclude`/`RemoveGitExclude`): `.watchtower/automations/`; anchored by the existing `excludeLoc.anchor` (`/.watchtower/automations/` at a work tree's top, `/<rel>/.watchtower/automations/` for a subfolder).
- States (JSON strings, exact): `git`, `local`, `overridden`, `ignored_elsewhere`, `not_git`. Decision table: spec §1 (our line present + any ignoring pattern → `local`; present + negation or none → `overridden`; absent + ignoring → `ignored_elsewhere`; absent + negation or none → `git`; no work tree → `not_git`).
- Git reads: `check-ignore -v --non-matching --no-index -- .watchtower/automations/`, `ls-files -- .watchtower/automations/`, `diff --cached --name-only --diff-filter=D -- .watchtower/automations/`; write: `rm --cached -r --quiet -- .watchtower/automations/`. Never `git commit`.
- Lock file: `<common>/info/watchtower-exclude.lock` (via `fsutil.LockFile`), held around every read-modify-write of `<common>/info/exclude`; left in place. Every writer takes it with its caller's context (spec §2): `EnsureGitExclude`/`RemoveGitExclude` gain a `ctx` first parameter, threaded from the callers; a cancelled or expired ctx returns "waiting for the exclude lock: <ctx err>" and writes nothing. No `context.Background()` anywhere on this path.
- `--set` refused for `ignored_elsewhere`, `not_git`; allowed both ways from `overridden`. `--untrack` refused unless `local` or `ignored_elsewhere`. Writes refused under an agent marker (`checkFolderWriter`); the read is allowed.
- The exclude line stays on `workbench folder remove`, `integrate remove` and workbench delete (D9).
- Copy (exact): row captions — `git`: "Recipes are committed with the repository."; `local`: "Recipes stay on this Mac: git ignores .watchtower/automations/."; `overridden`: "Not ignored: <ignored_by> wins over Watchtower's line. Recipes still go to git."; `ignored_elsewhere`: "Git already ignores it: <ignored_by>"; `not_git`: "Not a git repository"; shared: "Applies to every checkout of this repository on this Mac, session worktrees included."; main folder: "New automations are saved here."; tracked header "These recipes are still in git:"; button **Remove from Git…**; dialog "Watchtower stages their removal with `git rm --cached`. The files stay on this Mac. Commit the change yourself."; staged "Removal staged. Commit it yourself to finish."; In Git warning after untrack "Recipes will show up in git status" (state `git` with `untracked` non-empty); unknown state "Unknown state — update Watchtower"; section footer "Only on This Mac writes one line into .git/info/exclude; nothing is written into the repository."; a `warning` is shown under the row's caption in `Tone.warning`. `ignored_by` (`source:line:pattern`) is rendered as "source:line pattern" (e.g. ".gitignore:12 .watchtower/"), as in the mockup.
- Workbench procedure: umbrella `feature/2596-automations-local` off main; each task in its own worktree on a branch off the umbrella, merged into it locally (`git merge`) after its review; the full gate (every `.github/workflows/*.yml` job locally) once on the umbrella before its single PR into main. Inner loop per task only: `go test ./internal/<pkg>` / `go test ./cmd -run …`, `make lint-diff`; Swift `make test-swift FILTER=…` + `make lint-swift` (lint-diff never checks Swift). No `sleep`/polling; long commands in the background.
- Tests that create git repositories: the package's `TestMain` already calls `gittest.DisableBackgroundGit()` (`internal/workbenchgit`, `internal/sessioncleanup`, `cmd`); keep it.
- Public repo: fixtures use `acme`, `example.com`; no live paths.

## Review Focus

1. **A `.gitignore` negation (`!.watchtower/automations/`) beats our `info/exclude` line** — the owner must see `overridden`, not a false `local`, and `--untrack` must refuse (Task 2: `TestAutomationsState_NegationOverridesOurLine`).
2. **The owner flips the picker while a session start appends its worktree exclude line** — no line may be lost (Task 1: `TestGitExclude_ConcurrentWritersKeepAllLines`).
3. **Folder path with glob characters (`acme [beta]`) as a subfolder of a repository** — anchored line escaped, `HasOwnGitExclude` finds it, state reads `local` (Task 1: `TestHasOwnGitExclude_EscapedSubfolder`).
4. **`index.lock` held by the owner's git during Remove from Git…** — error shown, nothing half-staged, state unchanged (Task 2: `TestUntrackAutomations_IndexLocked`).
5. **Two bench folders that are checkouts of the same repository** — flipping one shows the same state in the other (Task 3: `TestFolderAutomations_LinkedWorktreeSharesState`).

---

### Task 1: Exclude lock and devpack helpers

**Depends on:** none.

**Files:**
- Create: `internal/gitdir/exclude_lock.go`, `internal/gitdir/exclude_lock_test.go`
- Modify: `internal/devpack/workbench_settings.go` (`EnsureGitExclude` ~1183, `RemoveGitExclude` ~1209, `locateGitExclude` ~1261 — return the common dir too), `internal/devpack/codex_install.go`, `internal/devpack/workbench.go`, `internal/devpack/methodology.go`, `cmd/workbench_methodology.go` (ctx threading)
- Modify: `internal/workbenchgit/worktree.go` (`ensureExcludeLine` ~231 — take the lock; callers at :139, :142), `internal/workbenchgit/spare.go` (:475, :478), `internal/workbenchgit/worktree_branch.go` (:66, :69), `internal/workbenchgit/worktree_include.go` (:122) — 7 callers, each passes its own ctx
- Test: `internal/devpack/workbench_settings_test.go`, `internal/workbenchgit/worktree_test.go` (or a new `exclude_lock_test.go` there)

**Interfaces:**
- Produces: `gitdir.LockExclude(ctx context.Context, commonDir string) (unlock func(), err error)` — `MkdirAll(<common>/info, 0o755)` then `fsutil.LockFile(ctx, <common>/info/watchtower-exclude.lock)`; error wrapped "waiting for the exclude lock: …".
- Produces: `devpack.AutomationsExcludeLine = ".watchtower/automations/"`; `devpack.HasOwnGitExclude(dir, line string) (bool, error)` — true when our block (not the owner's lines) holds `loc.anchor(line)`; `false, nil` outside a work tree.
- Produces: `ensureExcludeLine(ctx context.Context, commonDir, comment, line string) error` (ctx added).
- `devpack.EnsureGitExclude(ctx context.Context, dir string, lines []string) ([]string, error)` and `devpack.RemoveGitExclude(ctx context.Context, dir string, lines []string) error` (ctx added). Their 6 callers, all in `internal/devpack`: `codex_install.go:146` (`InstallCodex`, has ctx), `:203` (`RemoveCodex` — rename its `_` ctx to `ctx`), `workbench.go:300` (`InstallWorkbench`, has ctx), `:328` (`installWorkbenchFiles` — add a `ctx` parameter, passed from `InstallWorkbench`), `:372` (`RemoveWorkbench`, has ctx), `methodology.go:224` (`SyncMethodology` — add `ctx context.Context` first; its one production caller `cmd/workbench_methodology.go:259` passes the command's ctx; update its 7 test calls). `HasOwnGitExclude` only reads and takes no lock.

- [ ] **Step 1: Write the failing tests**
  - `TestLockExclude_CreatesInfoDirAndSerializes` (gitdir): a common dir without `info/`; first `LockExclude` succeeds and creates `info/watchtower-exclude.lock`; a second call with an already-cancelled ctx returns an error wrapping `context.Canceled` while the first holds; after unlock a third succeeds.
  - `TestGitExclude_ConcurrentWritersKeepAllLines` (workbenchgit, it sees both packages): `git init` a repo; 20 goroutines — half `devpack.EnsureGitExclude(ctx, repo, []string{fmt.Sprintf("a%d/", i)})`, half `ensureExcludeLine(ctx, common, "t", fmt.Sprintf("/b%d/", i))`; after `wg.Wait()` every `/a<i>/` and `/b<i>/` is in `info/exclude` exactly once, our block markers appear once each.
  - `TestHasOwnGitExclude_EscapedSubfolder` (devpack): repo with subfolder `acme [beta]`; `EnsureGitExclude(ctx, sub, {AutomationsExcludeLine})`; `HasOwnGitExclude(sub, AutomationsExcludeLine)` = true; the file holds `/acme \[beta]/.watchtower/automations/` (the existing escaping escapes only `[`; guard `TestEnsureGitExcludeInASubfolderAnchorsFromTheTop`) in the block.
  - `TestHasOwnGitExclude_OwnerLineIsNotOurs` (devpack): the same anchored line written by hand outside the block → `false`; `EnsureGitExclude` adds nothing (existing skip rule) → still `false`.
  - `TestHasOwnGitExclude_NotAWorkTree` → `false, nil`.
  - `TestEnsureGitExclude_LockHeldHonoursCallerCtx` (devpack): hold `gitdir.LockExclude` in the test; call `EnsureGitExclude` with an already-cancelled ctx → error wrapping `context.Canceled`, file unchanged; same for `RemoveGitExclude`. No wall-clock wait.

- [ ] **Step 2: Run them to see them fail**
  Run: `go test ./internal/gitdir ./internal/devpack ./internal/workbenchgit -run 'LockExclude|ConcurrentWriters|HasOwnGitExclude'`
  Expected: FAIL (undefined `LockExclude`, `HasOwnGitExclude`, `AutomationsExcludeLine`; `ensureExcludeLine` arity).

- [ ] **Step 3: Implement** `LockExclude`; `locateGitExclude` also returns the common dir (field `common` on `excludeLoc`); `EnsureGitExclude`/`RemoveGitExclude` take ctx, lock before `readExclude` and unlock after `writeExclude`; thread ctx through the 6 callers listed above; `HasOwnGitExclude` = locate + `readExclude` + `slices.ContainsFunc(doc.block, trimCR(l)==p)`; `ensureExcludeLine` locks around its read + append; update its 7 callers to pass their ctx.

- [ ] **Step 4: Run the package tests**
  Run: `go test ./internal/gitdir ./internal/devpack ./internal/workbenchgit` then `go test -race ./internal/workbenchgit -run ConcurrentWriters`
  Expected: PASS after the call-site update (existing `TestEnsureGitExclude*`, `TestRemoveGitExcludeRemovesOnlyTheGivenLines`, `TestEnsureGitExcludeInALinkedWorktreeUsesTheCommonDir`, worktree/spare/include tests unchanged — spec §8).

- [ ] **Step 5: Guard suites** — `go test ./cmd -run 'Proj|SPARE06|InstallProject|Codex'` (exclude-content assertions, spec §8) and `make lint-diff`. Existing test calls of `EnsureGitExclude`/`RemoveGitExclude`/`SyncMethodology`/`installWorkbenchFiles` (in `internal/devpack/*_test.go` — workbench_settings, overlay, legacy, methodology — about 15 + 7) gain `context.Background()` / `t.Context()` as their first argument; only the call changes, never an assertion. Expected: PASS, no new issues.

- [ ] **Step 6: Commit** `feat(devpack): one lock for every info/exclude writer + automations exclude helpers (#2596)`

---

### Task 2: Folder automations state and untrack (`internal/workbenchgit`)

**Depends on:** Task 1.

**Files:**
- Create: `internal/workbenchgit/automations.go`, `internal/workbenchgit/automations_test.go`
- Test (session worktree row): `internal/sessioncleanup/ignored_test.go` (or the package's worktree-cleanup test file)

**Interfaces:**
- Consumes: `devpack.AutomationsExcludeLine`, `devpack.HasOwnGitExclude`.
- Produces:
  ```go
  type AutomationsState string
  const (
      AutomationsGit              AutomationsState = "git"
      AutomationsLocal            AutomationsState = "local"
      AutomationsOverridden       AutomationsState = "overridden"
      AutomationsIgnoredElsewhere AutomationsState = "ignored_elsewhere"
      AutomationsNotGit           AutomationsState = "not_git"
  )
  type FolderAutomations struct {
      State         AutomationsState
      IgnoredBy     string   // "source:line:pattern" of the deciding pattern; "" unless overridden/ignored_elsewhere
      Tracked       []string // folder-relative, never nil
      StagedRemoval []string // folder-relative, never nil
      Untracked     []string // `ls-files --others --exclude-standard` — recipes git status would show as new; never nil
  }
  func ReadFolderAutomations(ctx context.Context, o Options) (FolderAutomations, error)   // o.Folder = the bench folder
  func UntrackAutomations(ctx context.Context, o Options) error
  ```
  `not_git` when `gitdir.FindWorkTree` finds none (no git process run). Git missing (`o.Locate` false): `State` from our line alone (`local` if present, else `git`) and an error wrapping `ErrGitMissing` (existing sentinel if there is one, else a new `ErrGitMissing`), so the verb still lets `--set` run.

- [ ] **Step 1: Write the failing tests** (real `git init` repos in `t.TempDir()`):
  - `TestAutomationsState_Git` — fresh repo → `git`, `Tracked` = `[]`.
  - `TestAutomationsState_Local` — `EnsureGitExclude(dir, {AutomationsExcludeLine})` → `local`.
  - `TestAutomationsState_NegationOverridesOurLine` — our line + `.gitignore` `!.watchtower/automations/` → `overridden`, `IgnoredBy` has `.gitignore:1:!.watchtower/automations/`; `UntrackAutomations` returns an error, index unchanged.
  - `TestAutomationsState_OurLineAndGitignoreBoth` — our line + `.gitignore` `.watchtower/` → `local`; after `RemoveGitExclude` → `ignored_elsewhere`, `IgnoredBy` starts with `.gitignore:1:`.
  - `TestAutomationsState_NotGit` — plain dir → `not_git`, no git process run (fake `o.Run` that fails the test if called).
  - `TestAutomationsState_TrackedAndStaged` — commit `.watchtower/automations/release.md`, set local → `Tracked` = `[".watchtower/automations/release.md"]`; `UntrackAutomations` → `StagedRemoval` = same path, file still on disk, `git log` count unchanged (no commit).
  - `TestAutomationsState_UntrackedAfterCommitAndBackToGit` — commit a recipe, set local, untrack, commit the removal, `RemoveGitExclude` → state `git`, `Tracked` empty, `Untracked` = `[".watchtower/automations/release.md"]`.
  - `TestAutomationsState_Subfolder` — bench folder `repo/app`; paths relative to `app`.
  - `TestUntrackAutomations_IndexLocked` — create `.git/index.lock` → error mentioning `index.lock`; `Tracked` unchanged, `StagedRemoval` empty.
  - `TestAutomationsState_NoGitBinary` — `o.Locate` returns false, our line set → `State` `local` + error `errors.Is(err, ErrGitMissing)`.
  - `TestFolderAutomations_SessionWorktreeSeesNoRecipesAndKeepsAnIgnoredOne` (sessioncleanup): repo with no tracked recipes, our line set; `git worktree add`; the worktree has no `.watchtower/automations/`; write `.watchtower/automations/new.md` there; the cleanup's ignored-work judge (`ignoredJudge`) lists it as would-lose, so the worktree is kept.

- [ ] **Step 2: Run them to see them fail**
  Run: `go test ./internal/workbenchgit ./internal/sessioncleanup -run 'AutomationsState|UntrackAutomations|SessionWorktreeSeesNoRecipes'`
  Expected: FAIL (undefined symbols); the sessioncleanup row may already pass — then it stays as a guard.

- [ ] **Step 3: Implement** via `open(o)` + `r.in(folder).git(ctx, …)` for reads and the write (`git rm` runs as an owner write — check `ownerWrite`'s allowlist in `run.go` and add `rm --cached` there if writes are filtered). Parse `check-ignore -v --non-matching` output: `<source>:<line>:<pattern>\t<path>`; an empty source (`::\t…`) = no match; a pattern starting `!` = negation. Apply the spec §1 table with `HasOwnGitExclude`. `ls-files -z` (tracked and `--others --exclude-standard`) / `diff -z` parsing.

- [ ] **Step 4: Run** `go test ./internal/workbenchgit ./internal/sessioncleanup` and `make lint-diff`. Expected: PASS.

- [ ] **Step 5: Commit** `feat(workbenchgit): read a folder's automations ignore state, stage the recipes' removal (#2596)`

---

### Task 3: The `workbench folder automations` verb, inventory guard, feature notes

**Depends on:** Task 2.

**Files:**
- Create: `cmd/workbench_folder_automations.go`, `cmd/workbench_folder_automations_test.go`
- Modify: `cmd/workbench_folder.go` (register under `workbenchFolderCmd`; flags), `cmd/workbench_folder_test.go` (PROJ-25 guard)
- Modify: `docs/inventory/workbench.md` (PROJ-25), `docs/features/automations.md` ("Workbench automations": one paragraph), `docs/features/workbench.md` (the verb under folders), `docs/features/README.md` (summary lines of both notes)

**Interfaces:**
- Consumes: `workbenchgit.ReadFolderAutomations`, `UntrackAutomations`, `devpack.EnsureGitExclude(ctx, …)`/`RemoveGitExclude(ctx, …)` with the command's ctx, `devpack.AutomationsExcludeLine`, `openFolderCmd(ctx, write)`, `workbenchfolders.Resolve`.
- Produces (CLI): `watchtower workbench folder automations --workbench <id> --folder <id|name|path> [--set git|local] [--untrack] --json`. JSON `folderAutomationsJSON` (exact keys): `{"folder_id": int64, "state": string, "ignored_by": string (omitempty), "tracked": [string], "staged_removal": [string], "untracked": [string], "warning": string (omitempty — a git read that failed while the state is still known, e.g. git missing)}` — `tracked`/`staged_removal`/`untracked` never null. `untracked` and `warning`, and the refusal code `not_ignored`, are additions to the spec's §2 contract (recorded there). A refusal is `folderResultJSON`-style `{ok:false, error_code, error}` like the other folder verbs (codes: `not_found`, `not_git`, `ignored_elsewhere`, `not_ignored` for `--untrack` from `git`/`overridden`). After a write, the JSON is a fresh read.
- `--set` and `--untrack` together → usage error. A write takes `lockFolders` (via `openFolderCmd(ctx, true)`).

- [ ] **Step 1: Write the failing tests** (`cmd`, real repos, the existing folder-test harness):
  - `TestFolderAutomations_ReadOnly` — prints `state:"git"`, `tracked:[]`.
  - `TestFolderAutomations_SetLocalThenGit` — exclude holds the anchored line after `--set local`, gone after `--set git`.
  - `TestFolderAutomations_RefusedUnderAgent` — `CLAUDECODE=1` + `--set local` → usage error, file unchanged; without `--set` → OK.
  - `TestFolderAutomations_SetRefusedWhenIgnoredElsewhere` — `.gitignore` `.watchtower/` → `--set local` refused `ignored_elsewhere`, file unchanged.
  - `TestFolderAutomations_NotGit` — `not_git`; `--set`/`--untrack` refused `not_git`.
  - `TestFolderAutomations_MissingFolder` — unknown `--folder` → `not_found`.
  - `TestFolderAutomations_UntrackOnlyWhenIgnored` — `--untrack` in `git` → `not_ignored`; after `--set local` → `staged_removal` lists the recipe.
  - `TestFolderAutomations_ReportsStagedRemoval` — a second plain read (a "relaunch") still lists `staged_removal`.
  - `TestFolderAutomations_JSONStates` — table over all five states: decoded `state` equals the constant, `ignored_by` present only for `overridden`/`ignored_elsewhere`.
  - `TestFolderAutomations_PerFolderOnAMultiFolderBench` — three repos on one bench; `--set local` on one; the other two read `git`.
  - `TestFolderAutomations_LinkedWorktreeSharesState` — two bench folders, the second a `git worktree add` of the first; `--set local` on one → both `local`.
  - `TestFolderAutomations_NoGitBinaryStillToggles` — fake locator (no git): `--set local` writes the line; exit 0, `state:"local"`, `warning` names the missing git; `tracked`/`staged_removal` empty.
  - `TestProj25_FolderRemoveKeepsAutomationsExclude` (`cmd/workbench_folder_test.go`) — `--set local`, then `workbench folder remove` and a workbench delete → the anchored line is still in the block.

- [ ] **Step 2: Run them to see them fail**
  Run: `go test ./cmd -run 'FolderAutomations|Proj25'`
  Expected: FAIL (unknown command).

- [ ] **Step 3: Implement** the verb (`runWorkbenchFolderAutomations`); write `docs/inventory/workbench.md` PROJ-25 ("A bench folder's `.watchtower/automations/` exclude line survives `workbench folder remove`, `integrate remove` and workbench delete; guard `TestProj25_FolderRemoveKeepsAutomationsExclude`"), the feature-note paragraphs and README summary lines.

- [ ] **Step 4: Run** `go test ./cmd -run 'FolderAutomations|Proj|WorkbenchFolder'`, `go test ./internal/devpack ./internal/workbenchgit`, `make lint-diff`. Expected: PASS.

- [ ] **Step 5: Commit** `feat(cli): workbench folder automations — in git or only on this Mac (#2596)`

---

### Task 4: Desktop Automations section, shots and the guide

**Depends on:** the JSON contract of Task 3 only (runs in parallel with Tasks 1–3; tests use pinned JSON).

**Files:**
- Modify: `WatchtowerDesktop/Sources/Services/WorkbenchCLI+Folders.swift` (model + call)
- Create: `WatchtowerDesktop/Sources/ViewModels/FolderAutomationsViewModel.swift`
- Create: `WatchtowerDesktop/Sources/Views/Workbench/AgentSettingsAutomationsSection.swift`
- Modify: `WatchtowerDesktop/Sources/Views/Workbench/AgentSettingsScreen.swift` (section below "Folder rules"; subtitle)
- Modify: `WatchtowerDesktop/Tests/DesignShots/DesignShotFixtures+AgentSettings.swift`
- Test: `WatchtowerDesktop/Tests/WorkbenchCLIFolderTests.swift` (decoding), `WatchtowerDesktop/Tests/FolderAutomationsViewModelTests.swift`
- Modify: `docs/guide/features/workbench/folders.md` (new `### Keep automations out of git` + Learn card), `docs/guide/features/automations-recipes.md:81`

**Interfaces:**
- Consumes: the Task 3 JSON (Global Constraints).
- Produces:
  ```swift
  enum FolderAutomationsState: String, Decodable { case git, local, overridden, ignoredElsewhere = "ignored_elsewhere", notGit = "not_git", unknown
      // init(from:) maps any other string to .unknown
  }
  struct FolderAutomations: Decodable, Equatable { let folderID: Int64; let state: FolderAutomationsState; let ignoredBy: String?; let tracked: [String]; let stagedRemoval: [String]; let untracked: [String]; let warning: String? }
  extension WorkbenchCLI { func folderAutomations(workbenchID: Int64, folderID: Int64, set: FolderAutomationsMode? = nil, untrack: Bool = false) async throws -> FolderAutomations }
  enum FolderAutomationsMode: String { case git, local }
  @MainActor @Observable final class FolderAutomationsViewModel { var rows: [Int64: Result<FolderAutomations, Error>]; func load(workbenchID:folders:) async; func set(_:folderID:) async; func untrack(folderID:) async }
  ```
  A refusal (`ok:false`) surfaces as the row's inline error (reuse `FolderResult`'s sentence helper).

- [ ] **Step 1: Write the failing tests**
  - `FolderAutomationsDecodingTests` (in `WorkbenchCLIFolderTests.swift`): each of the five states decodes; `"something_new"` decodes to `.unknown` without throwing; `tracked: []` → empty array.
  - `FolderAutomationsViewModelTests`: load fills one row per folder (fake runner with pinned JSON); `set(.local)` calls `workbench folder automations … --set local --json` then re-reads; an error on one folder leaves the others; caption mapping — `.git` with `untracked` non-empty (also on a fresh load, i.e. after a relaunch) → "Recipes will show up in git status", with `untracked` empty → no warning; a `warning` in the JSON is shown on that row and the picker stays enabled; `.ignoredElsewhere` → picker disabled; `.unknown` → "Unknown state — update Watchtower", picker disabled; the main folder's row has "New automations are saved here."; `untrack` failing (fake runner exits non-zero with "index.lock exists") → that row's inline error carries the message, `tracked` still listed, **Remove from Git…** still shown; an `ok:false` refusal (`ignored_elsewhere`) on `set` → that row's inline error, the other rows unchanged; `ignored_by` ".gitignore:12:.watchtower/" renders "Git already ignores it: .gitignore:12 .watchtower/".

- [ ] **Step 2: Run them to see them fail**
  Run: `make test-swift FILTER='FolderAutomationsDecodingTests|FolderAutomationsViewModelTests'`
  Expected: FAIL (undefined types).

- [ ] **Step 3: Implement** the model, call, view model and section with `SettingsSection(title: "Automations")`, one `SettingRow` per `vm.benchFolders[project.id]?.live` folder (main first), `KitSegmentedPicker`, the section footer, kit secondary button **Remove from Git…** + `confirmationDialog`; exact copy from Global Constraints; subtitle → "How this workbench's agents work: their methodology, the ask guard, the finish check, your instructions and where its automations live." Read `docs/design/desktop-style-guide.md` first; mockup `docs/design/mockups/2596-automations-local/README.md`.

- [ ] **Step 4: Shots** — extend `AgentSettingsShotFixtures` with a fake runner answering the section's calls for `acme-app` (main, `local`, two tracked), `acme-docs` (`git`), `notes` (`not_git`); `make desktop-shots DESKTOP_SHOTS=<scratch dir>`; open the agent-settings light/dark PNGs and check: soft fills, no hard borders, nothing clipped. Copy the two PNGs to `docs/design/mockups/2596-automations-local/` (agent-settings-automations-light.png / -dark.png).

- [ ] **Step 5: Guide** — `folders.md`: `### Keep automations out of git` (where the switch is; one row per folder, new recipes saved in the main folder; Only on This Mac writes one line into `.git/info/exclude`, nothing into the repository; shared by every checkout of the repository; session worktrees have no recipes, edit the bench folder's file; Remove from Git… stages, you commit; the line stays when the folder leaves the bench, drop it with In Git or by hand) + Learn card `id: folders-automations-local`, `area: automations`, `level: power`, `kind: feature`, `since: next`, `action: nav:workbench` if the nav target exists, else none. `automations-recipes.md:81` → "…so it travels with the repository, unless the folder keeps automations on this Mac ([Folders](workbench/folders.md#keep-automations-out-of-git))." Follow `docs/guide/WRITING.md`.

- [ ] **Step 6: Run** `make test-swift FILTER='FolderAutomations|WorkbenchCLIFolder|AgentSettings'`, `make lint-swift`, `go test ./docs/guide ./internal/learn`. Expected: PASS (`TestFeaturePagesUnder8KB` green; trim `automations-recipes.md` elsewhere if needed).

- [ ] **Step 7: Commit** `feat(desktop): Automations section on Agent Settings — in git or only on this Mac (#2596)`

---

### Controller steps (not tasks)

- After Task 4 merges into the umbrella: file a `kind: review` ask with the two PNGs and the mockup (D11), before the umbrella PR merges.
- Gate on the umbrella (every `.github/workflows/*.yml` job locally), debate-review on the umbrella diff (+ codex), PR into main, merge after green CI.

### Task 5: Follow-up — watchtower out of git, nightwatch ask (after the umbrella merges)

**Depends on:** the umbrella merged into main.

- [ ] **Step 1:** `ask_owner` (question) on nightwatch: option A (recommended: owner commits the `release.md` edit; the app switches nightwatch to Only on This Mac; nightwatch commits its own `git rm --cached` of the four recipes) or B (keep tracked; merge upstream with `--no-commit`, `git checkout HEAD -- .watchtower/automations`) — spec §7. Nothing in nightwatch is touched by the session.
- [ ] **Step 2:** In a worktree off main (never the main checkout's working tree): `watchtower workbench folder automations --workbench 1 --folder <watchtower> --set local` with the installed binary is an owner/Desktop write — the owner flips it in the app; the session only does `git rm --cached -r -- .watchtower/automations/` in its worktree and commits `chore: keep workbench recipes out of git (#2596)` (the four files: `github-triage`, `linear-triage`, `todo-refill`, `release`).
- [ ] **Step 3:** PR into main; merge only after the nightwatch answer is applied (the PR description says so).
- [ ] **Step 4: the main checkout's next pull.** A commit that untracks a file deletes it from every checkout that pulls it, ignored or not. So the main watchtower checkout (where `release.md` is the old git version, restored by session #345, ask #2085) would lose its four recipes on the next `git pull` of main. The Step 1 ask also asks the owner: (a) keep the four files — the session copies them aside before the owner's pull and puts them back after (they are then ignored), or (b) let them go — the live Release button is nightwatch's copy, and two Release buttons (watchtower's and nightwatch/release) after a rescan go away with it. Nothing in the main checkout is touched without that answer.
