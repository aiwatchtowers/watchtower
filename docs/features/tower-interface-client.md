# Tower interface: the Swift client and the Inbox on it

The Swift half of the [tower interface](tower-interface.md): the client state machine every screen uses, the Mac's socket transport, the Inbox screen models that both apps share, and how the Mac's Inbox reads and writes through the tower.

Spec: `docs/superpowers/specs/2026-11-15-mobile-inbox-design.md` §5, §7. The phone's transport (`HubTransport`) and screens are in [mobile-companion-inbox.md](mobile-companion-inbox.md).

## TowerClient

`TowerClient` (`WatchtowerInterface/Sources/WatchtowerInterface/Client/`, an actor) works over a `TowerTransport`: `call`, which throws `TowerTransportError.down` when the tower is unreachable, and `watch`, a stream of `ChangedEvent` that ends `.down` or `.refused`. It takes an injected clock (tests use a manual one) and two closures: `restartDaemon` (nil on the phone) and `startDaemon`.

- **States.** `idle` → `loading` → `ready(stale:)`; `reconnecting`; `failed(TowerFailure)` with the kind `down`, `version` or `refused` and a sentence. `stale` is the time of the last read that answered while the shown data is not confirmed current. A refused read with nothing read before is `failed(.refused)` with Go's sentence. The failure's button is Restart for `version` and Retry otherwise; both call `retry()`.
- **Handshake.** The first call, and every reconnect attempt, says `tower.hello`. Another `interface_version`, or a refused hello, restarts the daemon once through `restartDaemon` and reconnects, else `failed(.version)`. Nothing else is sent to a daemon of another version.
- **Return.** After a reconnect every open watch is opened again and the screen's last `read` is issued once more; its result goes out on `refreshes()`.

### Reconnecting

All numbers are in `TowerTiming`.

- A call that throws `.down`, or a watch that ends `.down`, puts the client in `reconnecting`. Attempts come 0.2 s after the drop, doubling to 2 s, plus one probe at 1 s.
- `showsReconnectingLine()` turns true only when a hello fails once the cycle is 1 s old, so a daemon back within a second shows nothing.
- 15 s after the cycle started it is `failed(.down)`. Calls wait meanwhile and are sent again unchanged. A call started while `failed` starts a new cycle at once.
- `retry()` after `failed(.down)` awaits `startDaemon` (after `failed(.version)`, `restartDaemon`), then reconnects.

### Answer limits

A hello has 2.5 s (unanswered counts as down), a read 10 s and a write 130 s, above the 120 s an approve may wait for its tool. Past its limit the call is cancelled, which makes `SocketTransport` drop that connection; its other waiting calls fail `.down` and are sent again. The timed-out call fails `.down` and the client reconnects; a press keeps its `request_id`.

### Presses

`act(command, key:, params:)`, where `key` is a row's id plus its verb:

- A new press makes a lowercase UUID `request_id` and keeps it until a final answer (`ok`, refused, unknown). A press that failed keeps it, so Retry sends the same id.
- A second press of the same key while one is on its way waits for that one.
- `actionState(key:)` is `busy` on the way, then `refused(sentence)` or `unknown`. `unknown` is never sent again: the client issues its last read instead.
- That last read is the client's, whichever screen made it, because one client serves the Inbox, every screen and chat. So the pressing screen confirms its own rows itself: the GRDB screens through `TowerPresses.reread`, the Inbox through its feed read.

`TowerText` holds every user-facing string of the client and of the Inbox screens; `TowerTextTests` and `TowerTextInboxTests` pin them.

## The Mac

- `SocketTransport` (`WatchtowerDesktop/Sources/WatchtowerCore/Services/Tower/SocketTransport.swift`): each new connection reads `<workspace>/tower.sock.path` when it exists (empty or unreadable: down, logged), else uses `<workspace>/tower.sock`. Calls share one connection and are matched by `id`; a closed connection fails every waiting call with `.down`, and the next call opens a new one. Each watch has its own connection. A frame past 64 MiB closes the connection. The POSIX parts live in `UnixSocket`, shared with `HubControlClient`.
- `AppState.towerClient` is the one client that the Desktop's tower screens share. The Mac load and the Inbox setup have their own; the setup's is bound to the folder of its database ([inbox-setup.md](inbox-setup.md)). `SocketTransport(resolveWorkspace:)` asks `Constants.activeWorkspaceDir()` for every new connection; nil (a fresh install before onboarding creates a workspace) is down.
- `startDaemon` is `startDaemonForTower` (one start on the app's daemon start queue; a second Retry waits for it) and `restartDaemon` is `restartDaemonForTower`. Both pass `--no-sync` before onboarding first finishes (`daemonRunsWithoutSync`).
- On a fresh install the launch starts no daemon, because there is no workspace to serve. Onboarding's first database open starts it with `--no-sync`.
- The tray reads `sync_paused` through `TowerClient.helloAnswer()` (one hello beside the connect cycle, no state change; nil when down or another version) and pauses through `act(.syncPause)` and `act(.syncResume)`.

## Inbox screen models

`WatchtowerInterface/Sources/WatchtowerInterface/Inbox/`. Both apps bind them. The platform (`Platform.mac` or `.phone`) and the phone's hub grants (`permissions`, `typing`) are inputs, never forks in a view. Times come from UTC stamps in the zone the caller passes.

- `InboxListModel`, with `InboxListFilter` and `InboxListEntry`: the list itself (Waiting for you, Today, Earlier). See [inbox-core.md](inbox-core.md). Groups are Go's `Card.group`; only a card from an older tower is grouped from its stamp.
- `InboxRootModel`: the folder menu, three levels deep. A deeper folder's counts roll up into its level-3 ancestor; a hidden folder and all under it are left out; the phone lists Needs approval only while it holds something. `newBadge` (the shown folders' `waiting − waitingOlder`) is the badge of both apps. `badge` counts all that wait. `countBadge` is only for the folder menu's secondary numbers. Swift never recomputes the 7-day cutoff.
- `InboxFolderModel`: one folder's cards in the feed's order, never sorted again. The Mac draws them flat; the phone groups them. Cards hidden on `ok` are left out; "N older cards are on your Mac." comes from `more`.
- `InboxCardModel`: a card's lines, its open ref rows and its buttons. On the phone a `mac_only` state or a chat, agent or save_automation button is disabled with "On your Mac"; a Reply needs `typing` and every other press but a link needs `permissions`. A creating target past `until` reads `stuck` and can be pressed. `press` always carries `action_kind`; read, done, dismiss and run_now carry the drawn `content_hash`.
- `InboxRefRowModel`: a row's buttons in the Mac's order, from `ref_facts`. A press the tower does not write (Discuss in Chat, Hand to Agent…, Go to Target, Delete…, Drop, an idea's Make a Task) is disabled on the phone. Activate sends `approve`, the same write. The phone's swipes are filtered to the row's enabled verbs.
- `InboxApprovalModel`: Approve, Retry and Dismiss need `permissions` on the phone; Edit… is Mac only; a `superseded` row has no Retry. Every approval verb pins `args_sha256`.
- `InboxTabState.resolve` (the phone's tab as a whole): no capability → `tooOld`, `policy_off` → `policyOff`, not fetched → `loading`, Mac away → `macAway`, no cards → `empty`, else `ready`.
- `InboxHiddenRows`: the optimistic hide. Only an `ok` hides. A hidden key is forgotten when a feed leaves it out (a closed ref counts as left out) and shows again after two feeds still hold it.
- `InboxMacFolderRows` and `InboxMacFeedStatus`: the Mac folder list's row texts and the line above a list that is not current.

`api.CardAutomation.Inputs` is an automation's start form and `api.ActParams.Input` its values: `inbox.act` `run_now` passes them to `queueRun`, which validates them like `automations run --input`. Without them a form with a required field and no default is refused with a sentence that tells the owner to update the iPhone app. The Mac's Run Now goes through `AutomationRunLauncher`. See [automations-desktop.md](automations-desktop.md), "Start form".

## The Mac's Inbox

**Reads.** `AppState.attachTowerInbox` (never under XCTest) gives `ActionStripViewModel` an `InboxFeedLoader`:

- It reads `inbox.feed` with no limit and no clip, on open, on every `changed` event and on folder navigation. One read runs at a time, and a dirty flag adds exactly one more. A failed read keeps the last feed under its reason.
- The watch is open only while the Inbox is shown in a window on screen (`setOnScreen`, `setWindowOnScreen`), so the daemon's `data_version` poll runs only then.
- Go decides every folder's list and order, the counts, the row texts and which refs are shown or waiting (`InboxTowerEntries`). The GRDB read only supplies the records the panes draw, matched by id; a card whose record is not read yet waits for the next read.
- The sidebar badge is `InboxRootModel.newBadge` (`ActionStripViewModel.sidebarBadge`), from the open Inbox's feed (`openFeedBadge`, read again once its answer is half the 5-minute tick old), else from `TowerClient.readAside(inbox.feed, limit: 1)`, a read that never becomes the screen's.

**Writes.** Every Inbox write is one `inbox.act` call (`InboxTowerWrites`):

- Opening a card is `read`. Done and Dismiss go at the drawn `content_hash`.
- Row verbs are `ref` on `r<id>`, `tracks` or `messages`; a message's Snooze sends the CLI's local `yyyy-MM-dd`.
- Reply and target buttons are `press` with `action_kind`; Reply… is `reply_propose`.
- Approvals go through `AgentActionFeed.towerDecide`: `approval` on `a<id>` with `args_sha256`, and Edit… as `patch`. Who may send them: "Who may call" in the [overview](tower-interface.md).
- A failure stays on its row with Go's sentence and **Retry**. A record gone meanwhile leaves quietly.
- Idea verdicts, a track's Make a Task (`createTask`) and Retry on a built-in move have paths of their own.

Tests: `InboxFeedLoaderTests`, `InboxTowerEntriesTreeTests`, `SocketTransportTests` and `TowerPressesTests` in `WatchtowerDesktop/Tests/Core/`, and the package's tests (`make interface-test`).
