# Inbox core: the list on the clients

How the Mac, the iPhone and Home draw the Inbox feed ([inbox-core.md](inbox-core.md)). Both clients use the Foundation-only `InboxListModel` (`WatchtowerInterface/Sources/WatchtowerInterface/Inbox`), so their groups and counts cannot drift from Go's.

Specs: `docs/superpowers/specs/2026-11-28-inbox-redesign-design.md`, `docs/superpowers/specs/2026-12-06-home-switches-design.md`.

## The shared model

- **Filters** (`InboxListFilter`): `all` is the root's cards plus every waiting card of every shown folder, so its waiting group matches the folders' sums. `needsApproval`, `waitingForMe` (its cards and the Messages stand-in) and `folder(id)` are the others. A hidden folder's cards are never listed.
- **Falling back.** A feed never changes the picked filter, except that a folder that disappeared or was hidden falls back to All (`keepListFilterShown` on the Mac, `InboxFilterMenu.shown` on the phone). The Mac saves the owner's pick (`inbox.folder`; a route's folder is not saved). The phone starts at All each launch.
- **Groups** are Go's `Card.group`; a card from an older tower is grouped from its stamp. Under `all` the waiting group ranks approvals, then reminders, then cards with a raised message that waits, then the rest, as Go does. Every other filter keeps the feed's order.
- **Thread rows.** A card with waiting ref rows becomes one entry per waiting row, five at most before "▸ N more threads" (`inbox.expandedThreadFolds`). The group's count is the rows that wait. Earlier starts folded (`inbox.earlierFolded`).
- **Older fold.** Under `all` only, waiting entries marked `older` fold under one line at the end of the group (`InboxListGroup.olderFold`, "▸ Older than 7 days · M"), collapsed by default.
  - Never under `needsApproval` (APPROVAL-01: every open approval is drawn), `waitingForMe` or a folder.
  - The group header still counts every waiting row. M is the rows the fold lists plus, on the phone, `FolderMore.waitingOlder` of the shown folders. Home's M and the fold's M differ only by rows hidden on this device (`InboxHiddenRows`).
  - The open state is never saved. It survives a reload, closes on relaunch and resets when M reaches 0. An older tower sends no flags, so there is no fold.
- **Folded by your rules** and the line about the clearing stand outside the groups: [inbox-rules.md](inbox-rules.md), [inbox-clearing.md](inbox-clearing.md).
- **Rows.** A waiting entry carries its symbol, title, meta, next step and detail. An entry offers an inline decision only when its content can be seen on the row (STRIP-03): a Confluence edit, a connector call (`contentMustBeSeen`) and a pending `save_automation` are decided in the card. That last card's **Open Draft** opens the recipe editor, whose save settles the proposal (`actions settle-draft`, [automations.md](automations.md)).

## Badge

- `InboxRootModel.newBadge` sums the shown folders' `waiting − waiting_older`. The Mac sidebar, the phone's tab and its All row read it. `InboxRootModel.badge` (every waiting row) is for counts that mean everything waiting; `count` is only the menu's quieter number.
- The Mac badge comes only from the tower. Before the first answer there is none; after a failed read the last count stays; no Swift code counts the Inbox. `SidebarCountsViewModel` re-reads it every 5 minutes (`towerBadgeTick`), because a row ageing past 7 days leaves the badge without a write.
- The phone shows no badge before the hub's first feed.

## Mac

Code: `Views/Inbox/List`, `Views/Inbox/Card`, `ActionStripViewModel` and its extensions.

- One `PanelSplit` of the list panel (`inbox.listPanelWidth`, 280 to 480; hidden with the card header's toggle or ⌥⌘S, `inbox.listPanelHidden`) and the card pane. **Inbox ⌄** (`InboxListSwitcher`) opens the filters and folders. A card is not dragged onto a folder: **Move Automation to Folder** is in the row's menu and the card's ⋯.
- An approval's decision stays in the card body (`MacAgentActionCard`), which alone knows an edited draft.
- **Keys** (`InboxListKeys`): ↑/↓ select, ⌘↩ presses the primary as drawn (STRIP-03) and never a row of a closed fold, Space marks read. Go has no unread verb, so a read card stays read.
- **Read only by the owner's pick.** The automatic selection on entering, or after a card leaves, never marks a card read (`testAutoSelectionDoesNotMarkRead`). A card that left shows "This card is no longer in the Inbox".
- Under **All** the list ends with the modules that are not set up (`InboxNotSetUpLine`, [quiet-start.md](quiet-start.md)): the Mac's own view, not a part of the feed.
- The Tune icon puts `InboxTuningPanelHost` in the card pane's place ([tuning-chat.md](tuning-chat.md)).

**Which facts the Mac does not decide.** It draws them from the feed's `Card`:

- a Reply's label, closed state and caption: `Card.actions` (`InboxFeedButtons`);
- a target button's state: the action's `detail`, `note`, `until`, or an approval's `target…` fields (`InboxTargetButton`). `TargetButtonStateResolver` only lays the Mac's own processes and the passed `until` over it;
- an approval's `superseded`, and a row's `reply`, `reply_waiting` and `waits`.

`InboxReplyPolicy` is read only on `ActionStripViewModel`'s no-tower test path; Go builds the reply's tool and args. `InboxCardTexts` keeps the handoff texts and the clock words.

## iPhone

`WatchtowerMobile/Sources/Features/Inbox`: `InboxPhoneList` draws the same groups.

- Swipes are `InboxSwipeActions`: an approval only opens; a thread row has Reply and Snooze; a due reminder Done and Snooze; any other card Mark as Read and, where it has one, Done.
- The brief's History reads the seven `inbox_brief_day-<date>` records ([mobile-companion.md](mobile-companion.md)). **Tune** opens the Tune sheet ([iphone-chat.md](iphone-chat.md)).

## Home

`Views/Home`, `Services/HomeInboxCenter.swift`. Layout and the other blocks: [first-run.md](first-run.md).

- **Waiting for you** (`HomeWaitingZoneView`, `HomeWaitingModel`) splits the `all` filter's waiting group by `older`: **New · N** (newest first, raised messages in the first places messages hold) and **Older · M** (oldest first, Review only). N and M are Go's sums over the shown folders, never a count of the drawn rows. **Review** and **N more in Inbox** open All with the fold open (`HomeInboxDestination.allOlder`).
- **Dismiss all older than 30 days** plans from a fresh unfiltered read (`HomeDismissPlan`: pending approvals stamped more than 30 × 24 h before `built_at`) and rejects them one by one through `inbox.act`.
- A failed read says "Couldn't read the Inbox.", never "All clear". **Day** (`HomeDayZoneView`) takes today's urgent lines from the same feed.
