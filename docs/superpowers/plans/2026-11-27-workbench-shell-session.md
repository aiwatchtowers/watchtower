# Workbench terminal session — plan

**Spec:** [docs/superpowers/specs/2026-11-27-workbench-shell-session-design.md](../specs/2026-11-27-workbench-shell-session-design.md) (approved, ask #1024)
**Board:** #1183
**Branch:** `feature/workbench-shell-session` (from `origin/main`)

Desktop only. No migration, no Go change, no Kit change. Every task runs the
inner loop only (`make test-swift FILTER=…`, `make lint-diff`). The controller
runs the full gate once before the PR.

House rules for every implementer: `docs/review/review-rules.md` "Swift /
Desktop conventions", `docs/design/desktop-style-guide.md`, and CLAUDE.md
(UI strings in English, no live-install data in tests or docs).

---

## Task 1 — Core: where a new terminal starts

**Depends on:** none

A pure function in `WatchtowerCore`, beside `NewSessionFolder`
(`Sources/WatchtowerCore/Services/`). It answers spec rules 3 and 4 and the
first failure row.

Interface (names are a suggestion; keep the shape):

- `NewShellPlace.resolve(context:, bench:, fileExists:) -> NewShellPlace`
  - `context`: either `.session(folderPath: String, workbenchFolderID: Int64?)`
    (the page's context session) or `.folder(NewSessionFolder.Context)`
    (no session in context, or an `in <folder>` entry).
  - `bench`: the workbench's `BenchFolders` (nil on a one-folder workbench).
  - `fileExists`: injected (`(String) -> Bool`), so the test needs no disk.
  - Result: `folderPath: String` and `workbenchFolderID: Int64?`
    (nil = home; `TerminalSessionQueries.create` fills the home id).

Rules:
- `.session` whose path exists → that path, that session's folder id.
- `.session` whose path is gone → the root of that session's bench folder
  (home when its id is nil or the folder is removed), no notice.
- `.folder` → that folder's root, resolved through the existing
  `NewSessionFolder.resolve` (removed folder → home, as for agents).

Tests (`Tests/Core/NewShellPlaceTests.swift`):
1. Session in a worktree path that exists → the worktree path and the session's folder id.
2. Session with folder id of "site", path gone → site's root and site's id.
3. Session with nil folder id, path gone → the home root and nil.
4. `.folder(.menu(folderID: site))` → site's root and site's id.
5. `.folder` with a removed folder → home root and nil.
6. One-folder workbench (`bench == nil`) → the workbench folder path and nil.

Done: `make test-swift FILTER=NewShellPlaceTests` is green, `make lint-diff` clean.

---

## Task 2 — VM: start a terminal in a workbench

**Depends on:** Task 1

In `WorkbenchesViewModel+Sessions.swift`, beside `newSession`:

- `newShell(projectID: Int64, placement: Placement = .show, folder: NewSessionFolder.Context? = nil) async`
  - `folder == nil` (top entry, ⇧⌘T): the context comes from the same
    session pick `shortcutFolder` makes (focused visible session, else the
    first visible). That logic is refactored into one helper both use,
    rather than copied. No session → `.folder(shortcutFolder(projectID:))`.
  - `folder != nil` (an `in <folder>` entry) → `.folder(folder)`.
  - Builds `NewSession(projectID:, kind: .shell, title: TerminalSessionNaming.shell(shellPath: terminalCenter?.shell(), folder: path), folderPath: path, claudeSessionID: nil, workbenchFolderID: place.workbenchFolderID)`
    and calls `createAndStart` (no `placing`, no prompt) with
    `beginSwitch(projectID:)`'s ticket.
- `newShell(inPane slot: WorkspacePane, projectID:, folder:)` → `placement: .replacing(slot)`, as `newSession(inPane:)`.
- `newShellOnPage() async` → `selectedWorkbenchID` guard, then `newShell(projectID:)`, as `newSessionOnPage`.

Tests (`Tests/WorkbenchesViewModelShellTests.swift`, the fixtures of `WorkbenchesViewModelSessionsTests` / `NewSessionFolderStartTests`):
1. `newShell` on a one-folder workbench → one new row: `kind == .shell`, `projectID` set, `claudeSessionID == nil`, title "zsh — <folder>", shown on the page.
2. Context session in its own worktree → the shell's `folderPath` is that worktree.
3. Two-folder bench, `folder: .menu(site)` → `workbenchFolderID` is site's id; then `newSession` with that shell focused starts in site (spec test for rule 4).
4. From home → the stored `workbenchFolderID` is the home folder's id (filled by `create`).
5. `newShell(inPane:)` replaces that slot.
6. A policy forbidding Claude still starts the shell.
7. A failing insert sets the start error "Could not create a terminal session: …" and leaves no row.
8. Context session deleted before the call → bench root (the session pick reads the current list).

Done: `make test-swift FILTER='WorkbenchesViewModelShellTests|NewShellPlaceTests|NewSessionFolderStartTests|WorkbenchesViewModelSessionsTests'` green, lint clean.

---

## Task 3 — Menus and ⇧⌘T

**Depends on:** Task 2

- `NewSessionMenuItems`: a second closure `startShell: (NewSessionFolder.Context?) -> Void`. After the top agent buttons: a `Divider()` and **New Terminal** (`startShell(nil)`). In each `in <folder>` submenu, after its agents: a divider and **New Terminal** (`startShell(.menu(folderID:))`). The placement submenus do not change.
- Its three call sites (`WorkbenchSessionsPanel`, `WorkbenchSessionStrip`'s `WorkbenchSessionsMenu`, `WorkspacePaneView`) pass `vm.newShell(projectID:folder:)` or `vm.newShell(inPane:…)` for the pane menus, mirroring their agent closures.
- `WorkbenchCommands`: **New Terminal** under New Session, `.keyboardShortcut("t", modifiers: [.command, .shift])`, `.disabled(context?.canUseSessionKeys != true)`, action `onPage { context in Task { await context.vm.newShellOnPage() } }`.
- If the menu's entries are computed in a Core presentation (`SessionNestingPresentation.NewSessionMenu`), the terminal entries go there, so the test is a Core test. Otherwise test through the view's inputs as the existing `WorkbenchHeaderControlsTests` do.

Tests:
1. One folder: the entries are the agents, then New Terminal, then the two placement submenus with agents only.
2. Two folders: each `in <folder>` submenu ends with New Terminal; the placement submenus have no New Terminal.
3. ⇧⌘T: the command's enabled state equals New Session's for the same context (no page → both off; a workbench page → both on).

Done: filtered tests green, lint clean. The controller then takes light and dark shots of the menu (`make desktop-shots`) and compares them with the mockup.

---

## Task 4 — Strip and header for a shell

**Depends on:** none (rows of kind `.shell` with a `projectID` can be inserted in the test fixture directly)

- `WorkbenchSessionStrip`: for a shell session, no `modeButton()`, no Report, no Review. Name, dot and crumbs stay. Watchman is already gated.
- `workchatToggleSession` (⌃` and View → Show Workchat): returns nil for a shell, so the toggle does nothing and the menu item is disabled over a shell pane.
- `sessionViewTarget`: skips shells at every step — the first shown *agent* session, else the active one if it is an agent, else the first agent in `orderedSessions`; nil if none.

Tests (the existing tests of these files, e.g. `WorkbenchHeaderControlsTests`, plus a strip presentation test if the strip's buttons are decided by a function; if they are inline in the view, extract one small `showsSessionModes(_:)`-style predicate and test it):
1. Shown shell + shown agent → `sessionViewTarget` is the agent.
2. Only a shell shown, an agent elsewhere in the panel → that agent.
3. Only shells → nil.
4. `toggleWorkchat` with a shell focused → the layout does not change.
5. The strip predicate is false for a shell and true for an agent.

Done: filtered tests green, lint clean.

---

## Task 5 — Panel guard, docs

**Depends on:** Task 2

- Test (panel sections, `WorkbenchesViewModel+PanelSections`): a workbench shell row whose process exited is in the main list as "Not running" and never in the Finished group; its state presentation is never an agent state (no "Waiting", no "Working").
- If the test finds the shell in the wrong place or with an agent state, fix it in the panel code and say so in the hand-back.
- `docs/guide/`: the page about workbench sessions gets a short "Open a terminal" part (New Terminal, ⇧⌘T, where it opens, that it is not an agent), following `docs/guide/WRITING.md`.
- `docs/features/workbench.md`: one line on workbench shell rows (kind `shell` with `project_id`, `workbench_folder_id` set at insert, strip without modes, `sessionViewTarget` skips them). `docs/features/README.md` summary: update only if it describes session kinds.

Done: filtered test green, lint clean, docs written.

---

## Order and lanes

- Lane A: Task 1 → Task 2 → Task 3 and Task 5 (3 and 5 are independent of each other after 2).
- Lane B: Task 4, in parallel with lane A in its own worktree.
- The controller merges B into the feature branch, then runs the gate (`make test-swift`, `make lint-all`, `make test`, `scripts/leak-check.sh`), then the final review, then the PR into main.
