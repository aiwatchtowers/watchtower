# Workbench session strip: compact header (variant E)

**Status:** in review (ask #2275); the design (variant E) was chosen in ask #2274; built alongside the review on `feature/workbench-header-compact`, as the owner asked
**Mockups:** [`docs/design/mockups/workbench-header-compact/E.html`](../../design/mockups/workbench-header-compact/E.html) (strip, folder popover), [`E2.html`](../../design/mockups/workbench-header-compact/E2.html) (status chip and its popover)

## Problem

The strip on top of a session pane (`WorkbenchSessionStrip`) carries the
sessions menu with the state words ("2 background tasks running"), three git
crumbs (folder › worktree › branch), a wide **Hand to Watchman** button and
the Terminal / Report / Review toggles. On a 16" screen one pane fills it; on
a 14" screen, and in any split (~750 pt per pane), it overflows and the
session's name is the first thing truncated.

## Decisions

- The session's name is the most important item and is shown as whole as possible — conversation.
- The subproject folder (e.g. `watchtower`) stays visible on every strip — conversation.
- The branch and the worktree need not be visible; switching branches must stay one click away — conversation.
- The branch popover (`WorkbenchBranchPopover`) is kept exactly as it is — conversation.
- The state becomes a short chip with a dropdown, since the state can be many things — conversation.
- Variant E with the status chip is the design — ask #2274.
- The title row (tabs, icons, Go to… ⌘K) stays unchanged — ask #2274.
- Short spec and plan; carry the whole procedure through to a merged PR — conversation.

## Design

### §1 Title first

`WorkbenchSessionsMenu` (the session's name and live dot) has the highest
`layoutPriority` on the strip and loses the state words; the strip's other
items are fixed-size. The name truncates last.

### §2 Folder chip (`WorkbenchFolderChip`)

Every strip shows `📁 <folder> ▾`: the session's folder on a multi-folder
bench, else the bench's home folder's last path component
(`SessionNestingPresentation.homeFolderName`, the bench name when the path is
empty or `/`). The tooltip is the whole trail (`stripTrail`).

On the strip that owns the page's code root (`crumbsPane`, unchanged), the
chip is a button that opens the existing branch popover with a header block
on top (`WorkbenchFolderPopoverHeader`): the branch (or the detached hash),
the dirty dot, `↑n ↓m`, and the session's worktree with **Show in Finder**.
That chip names the folder its menu acts on (`folderChipName`): when a file
from another bench folder was opened in FILES (`activeCodeRoot` is that
folder's root, PROJ-10's 2026-11-18 amendment), the chip names that folder and
leaves the worktree out of its header; so does a session whose worktree lookup fell back to the main checkout (`headerPlace`, `testFolderPopoverHeaderNamesOnlyTheMenusWorktree`), so it never reads "A" while its menu
switches "B" (`testFolderChipNamesTheRootItsMenuActsOn`).
The git signals move onto the chip: an orange dot for uncommitted changes,
`?` for a switch waiting for confirmation, a warning for a status that could
not be read, an info mark for a scope note, a spinner while a switch runs.
Without a git repository (or git), the chip is the label alone, its tooltip
carrying the error or note. Strips that do not own the root show the label
alone. The title row's branch and place crumbs are unchanged.

### §3 Status chip (`SessionStatusChip`)

The state words become a chip: glyph and colour from
`SessionStatePresentation` (unchanged), the open-ask count, a ⚠ when the
session is not watched, and a short caption
(`SessionStatePresentation.shortCaption`, at most 16 characters: `Working`,
`2 agents`, `Ask #12`, `Spec · round 2`, `Error`, `Idle`, …). The tooltip and
the accessibility label are the full caption (`chipHelp`).

A click opens a popover (`SessionStatusPopover`) when there is something in
it (`SessionStatusPopoverPresentation.Content.isEmpty` otherwise; the chip is
then not a button), as mockup E2 draws it:

- **Error** — the chip of a failed session always opens. Its block reads, word for word, **"The agent stopped on: rate limit."** (the state's error type, underscores as spaces) or **"The agent stopped on an error."** when the type is empty, then **"Stopped at 14:02"** (the time of `agent_failed_at` on the session's state row, short time format; the line is left out when that column is empty).
- **Not watched** — the ⚠'s reason in the popover, not only in the tooltip (the same `watchIssueHelp` text), so a Working session with ⚠ and nothing else behind it opens too.
- **In the background** — each running agent by its task (else its type), what it is doing now and for how long, from the session's live feed (`SessionFeedLive.agents`, `WorkbenchesViewModel.backgroundAgents`); then the count line `2 agents · 1 background task` with **Show in Workchat**, which opens the Workchat in the strip's own pane (`showSession(_:workchat:inPane:)`), never the other split slot, and is disabled while that Workchat is already a pane (a click would only swap the panes, as the strip's mode button already knows; `testShowInWorkchatIsOffWhileItsWorkchatIsOnScreen`). A read a newer one replaced is dropped (`Task.isCancelled`). Only agents whose status is `running` are listed; finished and unknown ones are left out.
- **Waiting for you** — the session's open asks, oldest first, **Open** each (`showAsk`).
- **Sub-sessions** — each child with its state, in the panel's order (`orderedSessions`), **Go to** (`showSession`, like a panel click: a stopped child resumes).

The agents are read when the popover opens, always by one fresh read through a
store of its own that is never registered (no pane's store, poll or order is
touched; its own open trace is closed at once, as this read is no Workchat
open). A pane store's snapshot is not reused: it survives a failed read and a
pane gone back to the terminal, so it may be stale. Until that read returns, or
when it fails (`liveError`), the count line alone shows.

The popover reads and navigates; it starts nothing of its own. Go to is a panel click, so a stopped child resumes as it would from the panel.

**Stale rows.** The popover's rows are recomputed from the view model
(`asks.openAsks`, `terminalSessions`, `pendingDeletes`) on every change, so an
ask answered or a sub-session deleted while it is open leaves the list at the
next read; with nothing left the chip stops being a button and the popover
closes. A click that races the change before that read lands:

- **Open** on an ask answered meanwhile: `showAsk` re-reads the asks first; a closed ask opens read-only in the drawer (`lookUp` keeps closed asks), a deleted one reports "That ask no longer exists." — the existing paths, unchanged.
- **Go to** on a sub-session deleted meanwhile: `goToChildSession` re-reads the session list before `showSession`, so it reports "That session no longer exists." and opens nothing; a child in the Undo batch is already filtered out. When that re-read fails, Go to opens nothing and the read's error ("Could not load terminal sessions: …") shows on the sessions' error line, as for any failed load (`testGoToChildWhoseListReadFailsOpensNothing`). Its switch ticket is taken before that read, so a session picked meanwhile, or a move to another workbench, wins and the Go to drops.

### §4 Watchman in a split

`WatchmanArmControl.Style.stripCompact` (used when the bench is split): the
hand and instruction buttons are their icons, the armed chip is a filled
shield (`checkmark.shield.fill`) in Watchman's colour; the words move to the
tooltips and accessibility labels. One pane keeps `.strip`.

## Writers and races

No new data and no new writer: the chips read state the view model already
holds (`SessionAgentStateCenter`, `asks.openAsks`, `terminalSessions`,
`gitStatus*`). Branch switching still runs only through the popover's
existing path (PROJ-10: confirm, named stash, never forced), so its writers
and race rules are unchanged.

## Failure modes

| Case | Behaviour | Test |
|---|---|---|
| The pane's session is deleted while the strip is shown | `vm.session(...)` is nil → no status chip; folder chip keeps the bench folder | `WorkbenchSessionStripTests` (existing deletion cases) |
| A child sub-session is pending deletion | not listed in the popover | `testStatusPopoverListsOwnAsksAndChildren` |
| Nothing behind the state (Working, Idle) | chip is a label, no empty popover | `testAnEmptyPopoverDoesNotOpen` |
| Failed session, or Working with ⚠ | the popover opens on the error and its time, or the reason | `testErrorAndWatchIssueOpenThePopover` |
| The feed read fails or the CLI is missing | no agent rows; the count line and Show in Workchat stay | `testAgentsComeFromTheLiveFeed` (nil feed → none) |
| An ask answered or a child deleted while the popover is open | the rows leave at the next read; a Go to that raced the delete reports "That session no longer exists." and opens nothing | `testStatusPopoverDropsRowsThatWentAwayMeanwhile` |
| Go to's re-read of the session list fails | opens nothing; the load error shows on the sessions' error line | `testGoToChildWhoseListReadFailsOpensNothing` |
| Folder path empty or `/` | bench name shown | `testHomeFolderNameIsTheLastComponent` |
| No git / not a repository | label only, reason in the tooltip | `WorkbenchFolderChip.noButtonHelp`, strip crumb tests |
| Two panes of one bench | only the root owner's chip opens the popover | `WorkbenchSessionStripTests` crumb cases (`hasCrumbs`), `testEveryStripOfASplitNamesItsFolder` |

## Guard tests

- `WorkbenchSessionStripTests` — the crumb helper looked for `WorkbenchBranchCrumb`/`WorkbenchPlaceCrumb` and fails; it now asserts they are gone and reads the folder chip's `ownsCodeRoot` (same owner rule). `testSessionsMenuLabelCarriesTheLiveDot` asserted the state label inside the menu and fails; it now asserts the status chip on the strip.
- `WorkbenchHeaderControlsTests`, `WorkbenchBranchViewsTests` — the title row's crumbs and the branch views are unchanged; pass as they are.
- `WatchmanArmingTests` — `.strip` unchanged; pass.
- `WorkbenchHeaderSwitcherTests`, `SessionAgentStateCenterTests`, `WorkbenchGoToPaletteTests`, `WorkbenchSessionReportLineTests` — read `SessionStateLabel`/the strip elsewhere; pass.
- PROJ-10 (`docs/inventory/workbench.md`) and its guard `testProj10_HeaderCrumbFollowsTheActiveSessionsFolder` — the popover and `crumbsPane` are unchanged; the contract only gains a note that the strip opens it from the folder chip.
- DesignShots fixtures render the strip; they compile against the new views unchanged.

## Design shots

`WorkbenchStripChipShotFixtures`, registered in `DesignShotCatalog`, rendered in light and dark by `DesignShotsTests` and looked at with `make desktop-shots` before review:

- `workbench-strip-status-chips` — every chip face: Working, background agents and tasks, background with an ask, Ask #N, Sub-sessions, Approval, Spec · round 2, Ready to check, Error, Working with ⚠, Idle.
- `workbench-strip-status-popover` — background agents, asks and a sub-session together.
- `workbench-strip-status-popover-asks`, `-background`, `-sub-sessions`, `-error`, `-not-watched` — each popover block alone.
- `workbench-strip-folder-chips` — the folder chip's signals, one real chip each: clean, uncommitted changes (dot), a switch waiting for confirmation (?), git status unreadable (⚠), a switch running (spinner), no git (label only), a scope note (ℹ︎, the branch menu unavailable).
- `workbench-strip-folder-popover-header` — the folder popover's header (branch, ↑↓, worktree, Show in Finder) above the unchanged branch list.

## v1 limits

- Background shells are counted, not named (E2 drew `make test-swift …`): the hook's `BackgroundTask{ID, Type}` (`internal/sessionagent/event.go`) drops the command and the database keeps only `agent_background_shells`, a count. Naming them needs the Go hook parser, a migration for the list and the hub/phone contract — a feature of its own, filed on the board as target #2754. E2 itself marked this row "needs checking".
- An agent row has no button of its own: **Show in Workchat** below the list opens the feed where every agent is.

## Plan

One task, one branch:

1. Core presentation (`shortCaption`, `chipHelp`, `SessionStatusPopoverPresentation`, `homeFolderName`) with `SessionStatusChipPresentationTests`.
2. Views (`WorkbenchFolderChip`, `SessionStatusChip`, `WatchmanArmControl.stripCompact`), the strip wiring, `statusPopoverContent`; drop the unused `SessionFolderCrumb`.
3. Update the strip tests; the design shots; guide pages (`branches.md`, `watchman.md`); PROJ-10 note.
4. Gate, review (Claude + codex), PR into main, green CI, merge.
