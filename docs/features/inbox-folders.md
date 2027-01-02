# Inbox folders

The Inbox is a menu of folders: a root ("Inbox"), a fixed Needs approval folder, and the owner's own folders. An automation's cards go to the folder its route names. Two built-in recipes fill the fixed places: `needs-approval` and `waiting-for-me`.

How the feed is built and drawn: [inbox-core.md](inbox-core.md). Cards and their look: [inbox-card-blocks.md](inbox-card-blocks.md). Guide: [inbox.md](../guide/features/inbox.md). Spec: `docs/superpowers/specs/2026-11-03-inbox-builder-b-folders-menu-design.md`. Contracts: FOLDER-01, FOLDER-02 and APPROVAL-01 (`docs/inventory/inbox-folders.md`); STRIP-01, STRIP-02, STRIP-03 (`docs/inventory/reaction-commands.md`); INBOX-05 (`docs/inventory/inbox-pulse.md`).

## Data

- `inbox_folders`: `kind` (`root`, `approvals`, `owner`), `parent_id`, unique `slug`, `title`, `icon`, `position`, `hidden`. A partial unique index keeps one root and one Needs approval.
- `inbox_folder_state`: one row with the tree's `revision`.
- `inbox_folder_routes`: one folder an automation; gone with the automation.
- `automation_outputs.folder_id`: a folder the recipe itself named for one card. A folder delete moves it to the parent; the foreign key sets NULL only when the row is removed some other way.
- The view `inbox_artifact_folders` gives each card its folder: its own, else the route, else the root.

Folders hold no source data, so an account purge and source deletions do not touch them.

## Tree rules (`internal/inboxfolders`)

- The root is first; it is never renamed, moved, hidden or deleted. Needs approval is pinned under it at position 0 with no child folders.
- An owner folder's title is 1–60 characters on one line, unique among its siblings ignoring case. Depth is at most 3 below the root, with at most 100 owner folders.
- The icon is one of `icons.json` (24 SF Symbols; empty means `folder`). The Swift twin is `InboxFolderIcons`, pinned by `InboxFolderIconsTests`.
- The slug is made once from the title and never changes, so a rename never breaks a recipe.
- **Delete** moves everything one level up and deletes nothing else (FOLDER-01).

## Who writes, and who wins

Writers of the tree and routes: the `inbox folders` CLI (the Mac runs it for every menu action), an approved Tune route, the built-in indexer's seed of a missing route, and a folder delete. Each is one `BEGIN IMMEDIATE` transaction that bumps the revision.

- A CLI write or a Tune route compares the revision first (`db.WithInboxFolderRevision`), so the first commit wins. A stale one writes nothing and says `the Inbox menu changed — reload it and try again (revision N, you had M)`.
- On that phrase the Mac reads again and shows "The menu changed — reloaded. Drag again if needed." It never retries by itself.
- The Desktop writes none of these tables, nor `automation_outputs.folder_id`.
- The writes are owner verbs, refused under every agent marker (`refuseUnderAgent`).

## CLI (`cmd/inbox_folders.go`)

`watchtower inbox folders` has `list`, `create --title`, `update <id>`, `move <id> --parent --position`, `delete <id>` and `route <automation-id> (--folder ID | --new-title T)`. Every write needs `--expect-revision`. With `--json` the last stdout line is one object; its keys are pinned:

- folder: `id`, `kind`, `slug`, `title`, `icon`, `parent_id`, `position`, `hidden`, `automation_ids`;
- `list`: `revision`, `folders` in pre-order; `create`, `update`, `move`: `revision`, `folder`;
- `delete`: `revision`, `moved{folders, automations, artifacts, renamed[{id, from, to}]}`;
- `route`: `revision`, `automation_id`, `folder`, `created`.

The `needs-approval` built-in cannot be routed elsewhere.

## Routes and `folder` on `output.inbox`

- A route is configuration outside the recipe. **Move to Folder** rewrites it, never touches `approval_hash` and asks for no confirmation. Every card that follows the route moves with it.
- `output.inbox({…, folder: "<slug>"})` (`internal/automations/inbox_folder_field.go`): the call checks only the shape (at most 80 bytes, no control characters). The slug is resolved inside the run's commit (`resolveOutputFolderTx`), so a folder deleted meanwhile cannot fail the run. A missing folder leaves the card on its route, with the journal line `folder "<slug>" not found — shown in <route title>`. A script never creates a folder. A card the always-on host placed in a folder the Mac has deleted since follows its route too, with no journal line ([always-on-hub-journal.md](always-on-hub-journal.md)).
- A built-in has `builtin.Entry.DefaultFolder`. `builtin.Sync` seeds a route only when there is none (`SeedInboxFolderRoute`), so the owner's move is kept.

### From the automation editor chat

- `list_inbox_folders` (on `automation_editor` and `inbox_tuning`) gives title, slug, `parent_slug`, `hidden` and the `automation_ids` routed there; Needs approval is left out.
- `draft_automation` takes `folder: {title, parent_slug}`. It is cached with the draft (`authoring.FolderSuggestion`), never part of the evaluation or the hash. The Changed row's last line names it ("Folder: …" or "New folder: …, in …"), only when the press saves. An unknown `parent_slug` means the root.
- After a successful save the Desktop runs one `route`. A route failure keeps the recipe and shows "Saved. The folder was not created: <reason>" with **Try Again**, which reads the revision again first.
- A saved suggestion is spent (`automations.spentFolderSuggestions` in the app's defaults), so a later save never undoes the owner's own move.

## Needs approval

Built-in `needs-approval`: trigger event `approval` (built-ins only), living cards `action:<id>` and `reminder:<id>`, one run at a time, no `llm()`. Its feature is `approval-cards`.

- **The hook.** `db.SetApprovalHook` is set once a process. Every writer of an approval's state calls it after its own commit (`TestApprovalHook_EveryWriterNotifies`). `builtin.Fire` skips rows that can never be approvals, then only queues a run, or merges into the queued one, and wakes the executor. A failure is logged with ids only and never fails the state change.
- **The sweep.** `phaseApprovalSweep` (`internal/daemon/approval_sweep.go`) first closes proposals that no longer wait on the owner (`db.CloseStaleAgentActions`: no answer for 7 days, or a Slack send to a disabled or removed workspace). Then it compares open approvals with the cards (`db.ApprovalDriftOf`) and fires one run if they differ. It is what notices a reminder that came due and a hook that could not queue.
- **The slot rule.** `Automation.RunsAtSlot` covers sync-triggered automations only, so this built-in runs on the executor right after its wake.
- **Drawing** is decided in Go (APPROVAL-01, [inbox-core-cards.md](inbox-core-cards.md#needs-approval-approval-01)): the recipe's card only while it is surely current, else the native card. Off, stopped and last-run-failed each show a note with **Turn On** or **Run History**.
- Rows already approved but not finished (`approved`, `executing`) are drawn below the open ones and never counted, so a stuck one still offers **Try again**.

## Waiting for me

Built-in `waiting-for-me`: trigger `sync: waiting_for_me`, run by `phaseWaitingForMe` right after `phaseInbox`; no `llm()`. It writes one living card `waiting` with a row for each open Inbox item (`builtin:attention.waiting` over `db.OpenInboxItems`, newest first, 200 at most; amber past 24 hours).

- A native row action queues no run: the feed checks each row's record when it is read, so a closed row goes at once.
- Until its first successful run, after a failed one, or when the daemon stopped it, the **Messages** entry stands in and the card is left out (`WaitingForMeState`). When the owner turned it off, neither is drawn and nothing counts.

## The root and the menu on the Mac

- The root also lists entries that are not automation cards (Morning brief, Track my threads, Idea finder, Messages, Watchman, thread briefs): [inbox-core-cards.md](inbox-core-cards.md#legacy-cards).
- There is no folder column. **Inbox ⌄** in the list header (`InboxListSwitcher`) has the filters **All**, **Needs approval** and **Waiting for me**, the owner folders (`InboxFolderMenu` with `ownerFoldersOnly`), then **New Folder…**, **Learned Rules**, **Assistant Profile** (INBOX-05) and **Show Hidden Folders**. The pick is an `InboxListFilter`, saved in `inbox.folder`.
- The tree, revision and routes that the menu edits come from a local read (`InboxFolderQueries`, `InboxFolderMenuModel`). Which folders show, their order and counts come from the tower's feed (`InboxTowerEntries`).
- `InboxRoute` is `{folderID, entry}`. Old deep links still work: `briefings`, `dayPlan` and `day-plan` open the Morning brief, `tracks` and `ideas` their entry; a deleted folder opens the root.
- The card's ⋯ (`InboxArtifactMenuModel`) runs the Automations tab's own verbs under one busy guard. A built-in has no **Delete…**, Needs approval no **Move to Folder**, and **Run Now** is missing where `Entry.RunNow` is false.

## Row buttons and Reply

- `InboxRefHooks` draws native buttons for a row's `ref` and hides the recipe's buttons of the same kind. A failed press stays on its row with **Retry** (`rowErrors`); `lastError` is for read failures only.
- **Reply…** proposes `send_slack_message`, `add_jira_comment` or `add_linear_comment` through `inbox.act` (Go's `replyTool` picks). There is none for mail, a Slack item without a permalink or an issue without a key. The reply always waits for approval: `tools.InboxReplyTools` refuses `--approve`.
- An item has at most one open reply (`db.ErrReplyAlreadyWaiting`).
- The strip and the badge leave out only `surface='inbox' AND tool='apply_track_action'` (STRIP-01), so a reply shows in Needs approval.

## A route proposed by Tune (FOLDER-02)

In the Inbox Tune chat ([tuning-chat.md](tuning-chat.md)) `propose_inbox_route` (`internal/inboxtune/tools_route.go`) writes only a pending `agent_actions` row.

- `Normalize` pins the tree's revision, the names, the path and the number of past cards that move. That number is shown as it was when proposed.
- It is `AlwaysAsk` (no trust level runs it) and `NoRetry`. Approve calls `inboxfolders.Store.Route` with the pinned revision; a stale one fails and writes nothing. A failed card offers **Dismiss** and "Ask Tune to propose it again."
- The panel's **Accept** is the Inbox's Approve of the same row, so there is one apply path. The first decision wins (AGENT-05).
- Cards that a recipe placed by name stay where they are.

## Limits

- The folder chosen for a new automation lives in memory only. If the app restarts before the save, the automation lands in the root.
- A failed reply does not block a new one: **Retry** on the failed proposal plus a new reply can post twice.
- The editor chat must pass its folder suggestion on every `draft_automation` call; the newest draft's counts.
- Cards cannot be dragged onto a folder; **Move to Folder** moves the automation.

## Tests

Go guards: `internal/inboxfolders/folders_test.go`, `internal/inboxfeed/approval01_test.go`, `internal/inboxtune/tools_route_test.go`, `cmd/inbox_folders_test.go`.

The Desktop's Inbox tests list what Go lists. A test seeds a `"desktop": true` case of `internal/inboxfeed/testdata/inbox_feed_cases.json` and reads it through `FeedCaseTransport` (`Tests/Support`), a fake tower. A case's `steps` are the writes the test makes, each with the feed Go builds after it and a `when` query that is true once the write landed. `TestInboxFeedCases -update` regenerates every feed and checks each `when`. No test filters cards in Swift.
