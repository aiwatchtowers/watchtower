# Mobile companion: Inbox on the phone

The first tab of the iPhone app. It shows what waits for the owner now (asks, approvals, failed sessions), then the tower's Inbox. Overview: [mobile-companion.md](mobile-companion.md). The Inbox itself, its rows and contracts: [inbox-core.md](inbox-core.md). Spec: `docs/superpowers/specs/2026-11-15-mobile-inbox-design.md`.

Code: `WatchtowerMobile/Sources/Features/Inbox/` and `Features/Now/`. The screen models are shared with the Mac and live in `WatchtowerInterface` (`InboxRootModel`, `InboxListModel`, `InboxCardModel`, `InboxRefRowModel`, `InboxApprovalModel`, `InboxHiddenRows`). Shared copy is in its `TowerText`, phone-only strings in `InboxPhoneText`.

## The Now cards

`NowModel` leads the tab (`InboxRootLayout`). Order:

1. **Waiting for you**: only what waits on a decision, newest first, 20 shown. Open asks with their quick answers as chips (more than three, or long ones, become one **Answer…** chip), pending permission requests, and failed sessions this phone can continue.
2. **Working**: live sessions, with a timer from `state_at`. The next meeting is here too; its Record button shows only within 10 min of the start.
3. **Ended**: sessions that ended in the last 24 h (`NowModel.endedSessionWindow`) and do not wait above. **Clear**, or **Seen** on a row, hides them for this hub on this phone only (`NowEndedSeenStore`).

An answer's own line replaces the chips (`NowAnswer`): sending, waiting, not delivered with Retry, or the tower's refusal. A refusal offers **Retry** for the reasons in `retryableReasons`, else **Dismiss**.

There are two **Waiting for you** sections on purpose: this one counts asks, approvals and sessions, and the Inbox list below has its own.

## How the phone talks to the tower's Inbox

`HubTransport` implements the shared `TowerTransport` over the replica and the outbox.

- `inbox.feed` is assembled from the `inbox_folder` and `inbox_card` records: folders by position, cards in the order of each folder's `card_ids`. `more_waiting` and `more_waiting_older` become `FolderMore.waiting` and `FolderMore.waitingOlder`; an older hub sends no `more_waiting_older`, read as 0. Cards an older hub's folders do not list use the order of `inboxfeed.Limit`.
- `inbox.act` enqueues `inbox_act` and answers when it settles: applied → `ok`; refused → `refused` with the hub's sentence; not delivered → `refused`; `outcome_unknown` → `unknown`. While queued, the call waits. A call the client gives up on (130 s) leaves the action queued, and a re-send of the same `request_id` waits for that action: **never a second one**.
- `inbox.watch` yields `changed` on every publish of the two kinds. `tower.hello` answers this build's `InterfaceVersion`.

`InboxCenter` (one per `HubSession`, `env.inbox`) keeps the feed, the state of each press and the optimistic hide.

- One press at a time on a row. A press while one runs, or after `unknown`, sends nothing. **Refresh** re-reads and forgets only that row's unconfirmed press, never another row's, which could then be pressed again unchecked.
- **Who wins.** A pressed row is hidden at once. Only a publish of `inbox_card` counts toward `InboxHiddenRows`: after two of them the hub's state wins.
- A mark-read the hub applied stays pressed until its own card reads as read, is gone or is redrawn, or after two publishes that still draw it unread (`InboxCenter.awaitingFeed`).

## The list

- Groups **Waiting for you**, **Today** and **Earlier**. Earlier is folded under another group. A card's sixth thread row and on is behind "▸ N more threads". What the hub's limit cut is a line, "N more waiting — open on the Mac".
- The filter menu: All, Needs approval, Waiting for me, or a folder. All's number is the tab badge. `InboxRoute.folder` draws the same list with the folder fixed.
- **Older fold.** Under All only, waiting rows Go marks `older` (more than 7 × 24 h old) fold under "▸ Older than 7 days · M", closed on each launch. They are never folded under Needs approval (APPROVAL-01), Waiting for me or a folder. The group header still counts every waiting row. Rules: [inbox-core-clients.md](inbox-core-clients.md).
- **Badge**: `InboxRootModel.newBadge` = the shown folders' `waiting − waitingOlder`, added to Now's count. No badge before the hub's first feed. An older tower's badge counts everything waiting.
- A thread row draws `RefFacts.title` whole: no client parses Go's display strings.

**Swipes** (`InboxSwipeActions`; each is also in the row's context menu, and each is a press the row or its screen offers anyway):

| Row | Right | Left |
|---|---|---|
| approval | Open | none |
| thread | Reply | Later (a day) |
| due reminder | Done | Later (an hour) |
| other card | Mark as Read, while unread and where the tower marks it | Done, where its screen has Done |

- An approval has no Approve or Reject swipe: its content must be seen first. There is no Mark as Unread, because the tower has no such verb.
- A row whose press is on its way, unconfirmed or not delivered has none of these. It shows the way out instead (`InboxSwipeActions.recovery`): Refresh, or the named Retry of the same action. A press queued in the outbox shows nothing there; the outbox line explains it.

## Cards, approvals and History

- Opening an unread artifact or brief day sends `read` once. Mac-only buttons are drawn disabled and say so.
- **Approvals** are the shared chat card, `AgentActionCard` (`InboxApprovalCard`, `InboxApprovalState`). Without the phone's permission grant Approve, Retry and Dismiss are on the Mac only, and Reject is live. Retry shows on a failed row that nothing replaced; Dismiss only on a session call whose outcome is unknown.
- An artifact that carries a proposal decides `a<Approval.action_id>`, the proposal Go picked (`InboxApprovalModel.target`). An older tower sends none: then there are no buttons.
- The brief starts with the short brief ([inbox-short-brief.md](inbox-short-brief.md)). It ends with **History**: 30 days, of which the 7 newest open from their `inbox_brief_day` records (`HubTransport.briefDays`, read apart from the feed). A failed read keeps the days and is retried on the next feed read; an empty one deletes them.
- **Tune** opens `InboxTuneSheet`. It shows only with the heartbeat's `capabilities.inbox_tune` and a grant that allows chat: [iphone-chat.md](iphone-chat.md).
- States the tab can show: loading (no folder record yet), empty, older hub (no `inbox` capability), organization policy, and tower away with the queued and not-delivered lines.

## Limits and tests

- The row screen draws only what the card's document carries.
- `DemoSeed+Inbox.swift` publishes a sample Inbox. `make mobile-shots SHOTS_ONLY=inbox` renders one shot per mockup frame and short brief state (`InboxTourFrames`, pinned by `DemoTourTests.testEveryInboxMockupFrameHasAShot`).
- Tests: `HubTransportTests`, `InboxTabWiringTests`, `InboxListScreenTests`, `InboxOutboxWiringTests`, `InboxPhoneTextTests`, `InboxRootLayoutTests`, `RootTabTests`, `NowWiringTests`.
