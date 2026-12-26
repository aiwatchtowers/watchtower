# Workbench: a plain terminal as a session

**Target:** board #1183 (under #533)
**Changed 2026-12-26 (board #3653, owner):** rule 3's "where the context session works" (ask #1021) is replaced. **New Terminal** and ⇧⌘T open in the root of the bench folder ⌘T would use, never in an agent's worktree: a shell left there kept the finished session's worktree from being cleaned up. The missing-worktree fallback below no longer applies, and neither does its "no notice" decision (ask #1024) when the session's folder left the bench: the terminal opens in home with ⌘T's notice.
**Mockup:** [docs/design/mockups/workbench-shell-session/states.html](../../design/mockups/workbench-shell-session/states.html).
It shows the current menus, which are shot in `docs/design/mockups/multi-folder/new-session-menu-{light,dark}.png`, with the new lines highlighted.

## Goal

The owner can open a plain shell from a workbench, the same way they start
an agent session. It shows up in the sessions panel and in panes as a
session, but it is not an agent: no target, no AI title, no agent states.

## What already exists

- `terminal_sessions.kind` allows `shell`, and `project_id` may be set on a
  shell row. No migration is needed.
- Go already leaves shell rows out of everything agent-only: the Watchman
  arming queries (`internal/db/watchman_arming.go`), merge
  (`internal/workbenchfolders/merge.go`, `cmd/workbench_merge.go`), the
  folder's session rows (`workbenchfolders.SessionRowsSQL`), and the target
  session lookup (`internal/sessionstart/start.go`).
- Desktop: `newStandalone(kind: .shell, …)` opens a shell outside any
  workbench (Terminals → `+`) and names it with `TerminalSessionNaming.shell`
  ("zsh — acme"). Host restart reopens a shell as is
  (`hasConversationToResume` → `.shell`). The row's agent-only actions
  (set target, open in) are gated on `kind.isAgent` (`TerminalSessionRow`),
  and so are the Watchman strip and the folder-remove check. A pane whose
  process exited shows the exit bar with **Restart** (`WorkbenchSessionView`).

The missing piece is an entry point that creates a shell row with the
workbench's `projectID`.

## Behaviour

Each numbered rule below changes an existing screen or command. Rules 1–3
are approved by ask #1021, which described the entry in its summary and
asked for the folder and the shortcut. The rest (the row's folder, the
strip, Finished, the fallback, the phone) are listed under Decisions as
open for the owner, and this spec's review ask (#1022 and its follow-ups)
approves them. If the owner refuses one, that rule changes and the
spec goes back for another round; nothing is built before approval.

1. **Menu entry.** Every New session menu (`NewSessionMenuItems`: the
   sessions panel `+`, the session strip menu, the empty pane) gets a
   **New Terminal** entry after the agents, behind a divider. On a bench of
   several folders, each `in <folder>` submenu gets one as well, after its
   agents. The **In This Folder** and **In Its Own Worktree** placement
   submenus do not change, because a worktree belongs to an agent session.
2. **Shortcut.** The menu bar's Workbench menu gets **New Terminal ⇧⌘T**
   under New Session ⌘T, enabled exactly when New Session is
   (`canUseSessionKeys`). ⌃` is not used, because it already toggles
   Terminal/Workchat (`WorkchatCommands`).
3. **Folder.** The top entry and ⇧⌘T open where the context session works.
   The context session is the one `shortcutFolder` already picks: the
   focused visible session, else the first visible one. The shell opens in
   that session's `folder_path`, its own worktree included. With no session
   in context, it opens in the root of the context bench folder. An
   `in <folder>` entry opens in that folder's root.
4. **Row.** `kind = shell`, `project_id` = the workbench, `folder_path` as
   above, `claude_session_id` NULL, `title_source = auto`, and the title
   from `TerminalSessionNaming.shell`. It is never AI-titled, never bound
   to a target, and never armed for Watchman. Its `workbench_folder_id`
   (`NewSession.workbenchFolderID`, migration 00209) is the bench folder
   the shell starts in. When it follows the context session, it copies
   that session's `workbench_folder_id`. From an `in <folder>` entry it is
   that folder's id. For the home folder the shell passes nil, and `TerminalSessionQueries.create` stores the home folder's id, as it does for every workbench row.
   The row is inserted directly by `createAndStart`. It does not go
   through `place()` or Go's `workbench session start`, so this field has
   to be set at insert time. The session strip's folder crumb and the next
   ⌘T's context folder read it. Without it, a shell in "site" would read as
   home, and ⌘T with it focused would start an agent in the wrong folder.
5. **In the panel.** The row is listed with the workbench's sessions in the
   panel's usual order. Its dot and label show only running or
   "Not running". Agent-only row actions stay hidden. Rename and Delete…
   work as on any session. A shell never moves to Finished, because nothing
   calls `finish_session` for it. A shell that exited therefore stays in
   the main list as "Not running" until the owner deletes it, the same as
   an agent session that stopped without finishing. No automatic cleanup
   in v1 *(owner decision, approved — ask #1024)*.
6. **Session strip and header for a shell.** The strip over a shell's pane
   shows its name, live dot and place/branch crumbs. It shows no Watchman
   control (already gated), no Terminal/Workchat mode button, no Report and
   no Review: a shell has no workchat, no report and no branch of its own.
   ⌃` does nothing while a shell pane is focused *(owner decision, approved — ask #1024)*. The header's Session and
   Changes buttons (`sessionViewTarget`) skip shell rows at every step: the
   first shown *agent* session, else the active one if it is an agent,
   else the first agent in the panel. With no agent session the buttons
   are disabled as today with no session.
7. **Lifetime.** Same as other sessions. The PTY lives in the session host,
   survives an app update or a Keep Sessions quit, and reopens as a fresh
   shell after a host restart. After `exit`, the pane shows the existing
   exit bar with Restart, and the row reads "Not running".
8. **Placement.** Same as `newSession`: `.show`, or `.replacing(slot)` from
   a pane's menu.

## Failure paths

| What fails | What the owner sees | Test |
|---|---|---|
| The context session's folder (a removed worktree) no longer exists when the shell starts | The shell opens in the bench folder root instead, with no extra notice *(owner decision, approved — ask #1024)*. The shell's prompt shows where it is, and a terminal in the main folder is the expected fallback. If the bench folder itself is gone, the launch is refused as for any session: the pane's existing `.unavailable` "folder is gone" state. No new UI. | Core: resolution with a missing session path → bench root; VM: bench root missing → the row is not running and the pane shows `.unavailable` |
| The context session is deleted between the click and the start | Resolution reads the session list at start time, so this is the same as "no session in context": bench root | VM: delete the context row, then `newShell` → bench root |
| The row insert fails (a database error) | The workbench's start error line "Could not create a terminal session: …" (`insertSession` → `reportStartError`, shared with agents); no row | VM: failing insert → error set, no row |
| The shell process fails to launch | The pane's existing launch-error state (`TerminalSessionPane` error), and the row stays "Not running" | Covered by the shared launch path; one VM test that a launch failure leaves the row not running |
| ⇧⌘T pressed twice quickly | Two shells, one per press, the same as ⌘T today. No dedupe. | none needed (no new behaviour) |
| The organization's policy forbids an agent | Does not apply: the policy check runs only for `kind.agent`, and a shell is not an agent | VM: policy forbidding Claude still lets `newShell` start |

## If the owner had answered differently

Ask #1021 is answered, so this section is only for the record. "Always the
workbench folder" would have dropped the context-session lookup in rule 3.
"No shortcut" would have dropped rule 2.

## Out of scope

- A shell inside a new worktree.
- Phone (Kit) creation or listing of shells. The phone lists only agent
  sessions (the `AgentKind.sqlKinds` filters), and that stays as it is
  *(owner decision, approved — ask #1024)*: a phone has no terminal to show a
  shell in.
- Session reports and progress for shells.

## Implementation sketch

- `WorkbenchesViewModel+Sessions.swift`: `newShell(projectID:placement:folder:)`
  resolves the path (rule 3) and calls `createAndStart` with
  `.init(projectID:, kind: .shell, title: TerminalSessionNaming.shell(…), folderPath:, claudeSessionID: nil)`.
  `newShell(inPane:…)` mirrors `newSession(inPane:…)`. `newShellOnPage()`
  backs ⇧⌘T.
- The path resolution is a pure function in `WatchtowerCore` beside
  `NewSessionFolder`, tested in `Tests/Core`.
- `NewSessionMenuItems` gets a `startShell` closure, and its three call
  sites pass one.
- `WorkbenchCommands`: the New Terminal item.
- Check the panel query and the session-state pipeline with a workbench
  shell row: no agent state, no stale "Waiting", no Watchman strip.
- Docs: the workbench sessions page in `docs/guide/` (per
  `docs/guide/WRITING.md`) and one line in `docs/features/workbench.md`.

## Tests

- Path resolution: context session in a worktree → that worktree; no
  context session → bench root; `in <folder>` → that folder's root;
  missing paths → the fallbacks in the table.
- VM: `newShell` creates a row with `kind == .shell`, `projectID` set and
  `claudeSessionID == nil`, and shows it (or replaces the pane's slot).
- The panel lists the shell row, and its state is running or not running,
  never an agent state.
- The menu presentation lists New Terminal after the agents and in each
  `in <folder>` submenu, and leaves the placement submenus without it.
- `workbench_folder_id`: a shell started from the context session copies
  its folder id; from `in site` it stores site's id; from home it stores
  the home folder's id (filled in by `create`). Then ⌘T with that shell focused starts in the same folder.
- ⇧⌘T: the New Terminal command's enabled state equals New Session's for
  the same page context (both off with no workbench page, both on with
  one), and it calls `newShellOnPage`.
- Finished: a shell row whose process exited stays in the main panel
  list as "Not running" and is never in the Finished group.
- Strip and header: a shell's strip presentation has no mode button,
  Report or Review; `sessionViewTarget` with only a shell shown returns
  the first agent session, and nil when there is none.

## Decisions

- A **New Terminal** entry in the existing New session menus, with no
  separate button — ask #1021 (in its summary).
- The placement submenus get no terminal entry — ask #1021 (in its summary:
  "after the agents"; worktrees stay agent-only).
- Folder: where the context session works (its worktree included), else the
  bench folder — ask #1021.
- Shortcut: ⇧⌘T — ask #1021. ⌃` is taken by the Terminal/Workchat toggle —
  conversation (ask #1020, superseded).
- The row stores its bench folder (`workbench_folder_id`) — technical,
  required by the multi-folder contract; no owner choice.
- Missing worktree → bench root with no notice — approved — ask #1024. Refused → add a one-line notice.
- An exited shell stays as "Not running" until deleted, no Finished, no
  auto cleanup — approved — ask #1024. Refused → an exited
  shell row is deleted on exit, or moves to Finished.
- No shells on the phone — approved — ask #1024. Refused →
  a separate target for the phone.
- A shell's strip has no mode button, Report or Review; the header's
  Session/Changes skip shells — approved — ask #1024.
  Refused → Changes on a shell shows its folder's diff.
