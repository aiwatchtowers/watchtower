# A chat opens where the reader left it

Target #3252. Builds on #3251 (PR #1270: the feed is laid out from its newest end and holds the reader's place while it is open). Size: a project.

## 1. Why

Every chat opens at its newest message. A reader who was half-way up a long answer, or who left before ten new messages came, has to find their place again by hand. The owner asked that a chat start "at the place where I last saw it", on the Mac and on the iPhone, and that speed not get worse.

### Goals

- **G1** A chat opens at the text the reader last saw, also after a restart of the app.
- **G2** New messages never take that place away: they sit below it, one tap ("Jump to latest") from the end.
- **G3** A chat left at its end, with nothing new since, opens at its end, at today's cost.
- **G4** A place that cannot be found gives today's behaviour: the chat opens at its end. Never an empty screen, never a wait.

### Non-goals

- Syncing the place between the Mac and the iPhone.
- Chats drawn inside another pane's scroll view (`ChatFeedRows`/`EmbeddedChatRows`: "Not clear?", a decision's and an idea's Discuss): they have no scroll of their own.
- Chats kept in memory only (setup, connect).
- A subagent run's report: it opens at its end, as today.
- A list of unread messages or an unread divider.
- Making the iPhone's feed faster (ask #2789 accepted it as it is).

## 2. Decisions

| Decision | Source |
|---|---|
| Each device keeps its own place; nothing is synced | ask #2779 |
| A place older than the loaded messages: load earlier pages until it is found, up to 300 messages; further away → open at the end | ask #2795 |
| No more work on the iPhone's feed speed in this target | ask #2789 |
| The chat opens where the reader last saw it, on both apps; speed must not get worse | conversation |

The calls below are the author's, not the owner's; the review is where to correct them.

- **C1** The place is the topmost message on screen plus how many points of it were hidden above the view. A message id alone would be wrong by several screens inside a long answer.
- **C2** Left at the end and something new came → the chat opens at the text last seen, not at the end. This includes an answer that was still being written when the reader left.
- **C3** The main chat, on both apps, and the iPhone's Tune and Watchman chats stop pulling a reader down when a message arrives while they read above the end. They get the "Jump to latest" button the other chats have. The reader's own send still goes to the end. Without this, the first message to arrive would take the restored place away.
- **C4** "Seen" means the chat could be seen. Coming back to a chat that was out of sight counts as opening it, by one rule on both devices: the iPhone app was in the background, or the Mac window was closed, minimised, hidden, wholly covered by other windows or behind a locked screen. Switching to another Mac app while the chat's window stays in sight does not count. The app cannot know whether anyone was looking at a visible window.
- **C5** 200 chats are remembered per Mac workspace and per phone hub; the one saved longest ago goes first. A forgotten chat opens at its end.
- **C6** When earlier pages have to be loaded, the view may jump to the place only in the first 3 s after opening, and not once the reader has begun to type. Later than that the reader is already reading the end; the chat stays there. The place is kept for the next open, unless the reader stays (C8). On the Mac a page takes about a millisecond, so the 3 s matter only on the iPhone: up to 4 round trips through the relay. The pages go on loading after the 3 s, and the phone keeps them, so the next open needs fewer trips, unless new messages have moved the page borders. On a link where 4 trips always take longer, a place that far back does not open. Without the limit, the text would jump away under a reader of the end.
- **C7** On the iPhone, a message written before the chat was opened but delivered after it counts as missed: it goes below the place, however late the Mac answers. A message written after the opening is followed as usual by a reader at the end.
- **C8** If the place was not reached and the reader stays at the end for 15 s with the chat in sight, what they see there becomes the place.
- **C9** In every chat, a turn the reader did not start (another process, the other device) no longer takes a reader who is above the end down to it. Today the embedded chats do that for any turn.

## 3. Today

- `ChatFeedView` has two scroll paths. With `ChatFeedContext.follow` it is `ChatFollowingScroll` (follows only a reader at the end, has "Jump to latest"); without it, `plainScroll` (every new last row scrolls to the end). The plain path serves the Mac's main chat and its ⌘/ panel, the iPhone's main chat, and the iPhone's Tune and Watchman sheet.
- The iPhone's session chat draws its own rows in `BubbleFeed`, over the same `BottomUpScroll`.
- `BottomUpPlace`, under all of them, knows the offset and the frames of the rows laid out, by name.
- `focusMessageID` scrolls to a search hit. It is not a fit for the place: it centres the message, stays set, and in the plain path keeps a send from going to the end.
- Message ids are never reused (`AUTOINCREMENT`). Workbench feed entry ids are stable across reads.

## 4. Approaches

1. **A keeper beside `BottomUpPlace`, used by both `ChatFollowingScroll` and `BubbleFeed`, with a small store in `UserDefaults` (chosen).** One piece of logic for every chat; the capture and the restore use frames `BottomUpPlace` already has. Cost: the plain path has to go first.
2. **Keep every opened feed mounted and hidden.** The place would survive for free, but not a restart. Each hidden feed keeps memory and goes on laying out, which breaks the demand on speed.
3. **Store the place on the server with `last_read`.** It would survive a reinstall, but makes every scroll a database write and, on the phone, a relay message; the owner chose a place per device, so nothing needs it.

## 5. Design

### 5.1 What is stored

`ChatReadingPlaceRecord`: `item` (row name, e.g. the message id; the entry id in a phone session chat), `hidden` (points of that row above the view's top; below 0 when the top is in the gap above the row, −100 at most), `newest` (the newest row's name at that time), `atEnd` (the feed was at its end and no turn was running), `savedAt`. No message text, title or chat name.

`ChatReadingPlaceStore` (ChatUI, Foundation only) holds the records of one scope in memory and writes them as one JSON value under one `UserDefaults` key:

- Mac: `chat.readingPlaces.<workspace>`, where `<workspace>` is the workspace key `chat.lastWorkspace` uses.
- iPhone: `chat.readingPlaces.<hubID>`, removed with the hub in `DeviceSettings.removeChoices`.

A value that does not decode is treated as empty and replaced at the next write.

### 5.2 Which chat is which

| Surface | Key |
|---|---|
| Main chat, ⌘/ panel, and any embedded chat with a conversation id (Tune, Watchman, target, meeting…) | `chat:<conversation id>` |
| Embedded chat with no conversation id, kept in the database | `context:<type>:<id>` |
| Session chat | `session:<session id>` |
| Everything in the non-goals | none: the feed behaves as if there were no store |

The key reaches the feed as `ChatFeedContext.readingPlace: ChatReadingPlace?` (key + store); `BubbleFeed` takes the same value. nil is today's behaviour. The place lives in the store, outside the view, so a feed removed and built anew finds it.

### 5.3 Capture

`ChatReadingPlaceKeeper` (one per feed) reads the place from `BottomUpPlace` 0.3 s after the last scroll or layout change, never on a scroll step. It stores into memory only when all of these hold:

1. The feed is in sight (§5.7). A feed out of sight goes on receiving messages and laying out; what came there was not seen.
2. The topmost named row belongs to the messages shown now. macOS 26 keeps hidden rows of the previous conversation that still report frames.
3. No restore is under way (§5.4).
4. The last restore did not end unfinished (a failed page, offline, or the 3 s ran out). After such an end the old record stays until the reader scrolls, sends, presses "Jump to latest", or has had the chat in sight for 15 s in a row. Before that, a new message or a layout change does not replace it; after it, capture works as usual, so a reader who watches an agent write without touching anything comes back to that text.

**Items after the last row.** An embedded chat draws the answer being written in the feed's footer, and Workchat draws permission cards, asks and queued lines there. The answer gets the name of its own message, the one it keeps when it becomes a row. The other items have no lasting identity: when one of them fills the view, the place is the end of the newest row, so the chat opens with the first of those items at the top, or at its end if they are gone.

Memory is written to `UserDefaults` 2 s after the last change and at once when the feed leaves the screen, the conversation changes, the app goes to the background or quits. Leaving writes what was captured; it never measures again, because by then the frames may already be another chat's.

### 5.4 Restore

It runs when a feed is mounted, when its conversation changes, and when it comes back into sight (§5.7). In order:

1. `focusMessageID` is set (a search hit, a Watchman link) → the focus wins; the record is left alone until the next capture. A focus is used once: when its message is loaded and the feed has gone to it, the host clears it (`onFocusApplied`, as the Watchman pane does now). `ChatFollowingScroll` reports that today even when the message is not loaded yet, which would stop the paging of a search hit (`followFocus`); it must wait for the row, as `plainScroll` does, and go to it when its page arrives. This holds on the Mac and on the iPhone, where the route must not set it again. So a chat opened from search keeps its place like any other from then on.
   A focus whose message does not come is given up, and the host clears it too (`onFocusAbandoned`): when the message is judged missing (below), when a page fails or gets no answer while the phone is connected, and when the reader scrolls, sends, types or presses "Jump to latest" while it loads. The feed stays where it is, at the end if the reader did not move; a page that arrives later moves nothing. The record is treated as after an unfinished restore (§5.3, condition 4). There is no 3 s limit here, because the reader asked for this very message and waits for it; a page with no answer already ends by itself on the phone. Choosing the search hit again starts anew.
   A message is missing when the loaded messages reach back past it, or there are no earlier pages, and it is not among them (deleted or on another branch). On the Mac the engine's first snapshot is enough to judge. The iPhone first shows its saved copy, which may be older than the hit, so that copy alone never judges, nor does a feed with nothing loaded. The phone judges by the first feed that arrives after the opening and whose newest message is not older than the hit. Until then the focus waits, and the feed goes to the hit as soon as a feed brings it. A record of the tower that equals the kept copy answers a waiting hit too (commit `671c15671f`) when the hit is not newer than that record's newest message, so the wait does not run on to the deadline; a newer hit waits for a feed; it still ends by itself after `RelayChatClient.recordPatience`, the time the phone already gives the Mac to answer, from the moment the hit is chosen.
   Earlier pages are asked for only when the hit is older than the first loaded message. `followFocus` today pages back until it finds the message; for a hit newer than the copy that would fetch old pages for nothing, so it must not page then, nor with nothing loaded. A page refused because the phone is offline does not end the wait: it is asked for again when the client reports `.connected`. A phone that stays offline gives the focus up after `recordPatience` from the opening, whether it waits for a feed or a page. Pages the phone holds are read offline as now.
2. No record → open at the end.
3. `atEnd`, and `newest` is still the newest row → open at the end, through exactly today's code.
4. `item` is loaded → put it at `hidden` points above the view's top (clamped to the row's height), before the first frame the reader sees. If that is the end, the feed follows; otherwise it does not, and "Jump to latest" shows.
5. `item` is not loaded and there are earlier messages → show the end, load earlier pages through the existing `loadEarlier`, and go to the place once it is loaded. Stop when 300 messages are loaded, there are no earlier ones, or, in a chat whose ids are ordered, the first loaded id is already older than `item` (the message was deleted or is on another branch).
6. Otherwise → stay at the end.

A restore that is loading pages ends without moving anything when the reader scrolls, sends, types in the composer or presses "Jump to latest". A page already asked for may still arrive; it does not move the view. When 3 s have passed since the opening, the view does not move any more either, but the pages go on loading, one at a time, for the next opening (C6), up to the stops of rule 5. This loading also ends at once when the chat is left or goes out of sight, when a page fails or brings nothing, and when the record is given up (C8, or another capture that replaces it).

A turn that starts moves a reader above the end only when the reader sent it (C9).

**The iPhone's two steps.** The phone first shows its kept copy of a chat and then the tower's fresh one, and nothing tells it that a fresh copy brought no change. With rule 3 alone, the kept copy would open at the end and the missed messages would then scroll the place away. So the feed tells missed messages from live ones by their time: an update that brings a row newer than `newest` and written before the opening is answered by rule 4; one with only rows written after the opening is followed as today. There is no time limit, so a Mac that answers after a minute keeps the place too. It ends with the reader's first scroll, send or jump. The times come from the Mac's clock: if the phone's clock is behind by a few seconds, a message from just those seconds is followed instead of held. A row without a time counts as missed in the first update only.

**Workchat's pager** sets `focusMessageID` itself to hold the place while a page loads (`earlierAnchor`). That is not a search hit: `ChatFeedFollow` marks it, and rule 1 ignores it.

**The phone session chat** holds the newest 300 entries and cannot load more, so rule 5 goes straight to rule 6. Its open-time measurement ends today when the newest bubble is drawn; a chat opened at a place ends it when the place is reached.

### 5.5 One scroll path

The four surfaces of the plain path set `follow`, and `plainScroll` is deleted. `ChatFollowingScroll` takes over what only the plain path had: going to the bubble of the reader's own send (`provisional`), and `jumpToEnd`, which the chat-finish branch adds to the plain path. Short chats stay at the bottom of the view (`anchorsBottom`), as now. It also takes over the wait for a focus that is not loaded yet (§5.4, rule 1).

### 5.6 A covered iPhone feed

Known gap of #3251: when a feed is covered, its rows report that they left and `BottomUpPlace` drops their frames, so the first growth after each cover moves the text. The frames are kept while the whole feed is off screen.

### 5.7 In sight and out of sight

The host tells the feed whether it can be seen, in `ChatFeedContext.isInSight`:

- **iPhone:** the scene is active and the screen is not covered by another.
- **Mac:** the feed's own window is visible, not minimised, not wholly covered (`occlusionState`, the test `UIVisibilityCenter` uses for the whole app), and the app is not hidden. A closed window is not visible, whether or not AppKit tells of its occlusion. It is the feed's window, not any window: the chat may be covered while another window of the app shows.
- **Under a helper:** on the chat-finish branch the main chat's feed stays mounted under an open helper, transparent and disabled. SwiftUI does not report it as gone, so `ChatThreadView` says it: it reads `chatVM.openedHelper`.

A place that still waits to be captured when the same chat goes out of sight is read at once, unless a restore holds it, nothing was captured since the feed went to a search hit, or the same update brings other rows; then the last captured place stays. While it is out of sight the feed captures nothing, and neither a new row nor a started turn scrolls it. When it comes back, it goes through §5.4 as if it had just opened. So an agent that writes while the window is covered does not mark its text as seen; if nothing came, nothing moves. `jumpToEnd` still works out of sight and drops the place: the helper's Show button closes the helper and leads to the card.

### 5.8 Writers and races

All writers are in one process per device, on the main actor.

| Writers of the same record | Who wins |
|---|---|
| Main window and ⌘/ panel showing one chat | The last one whose place changed. Leaving writes the last capture, so closing the panel does not bring back an older place. |
| A feed leaving and the next feed of the same chat being mounted | The leaving feed's capture is already in memory, so the new one reads it whatever order SwiftUI calls them in. |
| A hub being removed and a feed of that hub still on screen | Removal. The store of a removed hub refuses later writes. |
| "Remove everything" on the Mac and a feed still on screen | Removal: the store is closed before the files go, since the app still runs until it quits. |
| Two copies of the Mac app on one preferences domain | The last write of the whole value; the other copy's places of that moment are lost. Accepted. |

### 5.9 Failures

| Failure | Result |
|---|---|
| The app crashes or is killed | The last write stands: at most about 2 s of reading is lost. `UserDefaults` replaces the value whole, so it is never half-written. |
| The app quits or the Mac restarts | Written on leaving and on quit; the chat opens at the place. |
| The message was deleted or is on another branch | Opens at the end. The next capture replaces the record. |
| Loading an earlier page fails, the phone is offline, the hub is closed | Stays at the end. The record is kept as §5.3, condition 4, says, so the next open tries again, also if a new message came meanwhile. After 15 s at the end in sight the end is the place. |
| Earlier pages take longer than 3 s | Stays at the end, with no late jump. The record is kept as above. |
| The tower's fresh feed reaches the iPhone more than 3 s after the opening, without the place among its rows | Stays at the end and asks for no pages, not even for the next opening (decision 456): the rule for late first rows. The record is kept as above. |
| The tower answers the iPhone late | The missed messages go below the place, whenever they come (§5.4). |
| A search hit's message is deleted or on another branch | The focus is given up (§5.4, rule 1); the chat stays at its end. |
| A search hit is newer than the iPhone's saved copy | The focus waits for the Mac's feed and the chat goes to the hit when it comes. No such feed within `recordPatience`: the focus is given up. |
| A search hit's page fails or gets no answer while connected, or the phone stays offline for `recordPatience` from the opening | The same as for a deleted message. Coming back into sight restores the reading place, not the hit; choosing the hit again tries again. |
| The reader scrolls, sends or types while a search hit loads | The focus is given up; a late page does not move the text. |
| The app restarts while a search hit loads | The focus is not stored; the chat opens at its reading place. |
| The place is more than 300 messages back | Opens at the end. |
| The window or text size changed | The same message, up to one message's height off. |
| The chat is shorter than the view | Opens as today; there is nothing to restore. |
| The value in `UserDefaults` is damaged | Empty store; every chat opens at its end once. |

### 5.10 Speed

Measured on the development Mac (M3 Max), a debug build of the feed in a test window, median of 3 runs; a range is the two scroll paths:

| Case | Instructions | Time |
|---|---|---|
| Open 60 messages at the end (today) | 310–312 M | 122–149 ms |
| Open 60 messages at a place among them | 525–534 M | 125–132 ms |
| After opening 60 at the end: 4 pages arrive, 300 messages, no jump | +189–192 M | +22–27 ms |
| After opening 60 at the end: 4 pages arrive, then the jump to a place among the oldest | +461–467 M | +68–97 ms |
| Read one page from the engine | | 1.1–1.2 ms |

The times are noisy (70–530 ms for one case); the instruction counts are steady apart from each path's first run. So:

- Opening at the end costs what it costs now.
- Opening at a place does about 70 % more work. On this Mac the time is within the noise.
- The limit of 300 stays: the longest single step of loading and jumping is about 50–60 ms, one hitch.
- Not measured: the iPhone. Each page there is one round trip through the relay, up to 4 for 300 messages, and the end is on screen meanwhile.

**Limits that stop the release.** Counted in instructions, because the times are too noisy, as the median of 3 runs after a warm-up run, each against the other case in the same run:

| Case | Limit | Measured now |
|---|---|---|
| **The move to one path.** The main chat on `ChatFollowingScroll` against `plainScroll`: open, scroll, and an answer that grows | 1.1 × each | open: 1.0 ×; scroll and growth: Task 3 |
| **The whole change.** The main chat and an embedded chat on the finished branch against the commit it started from: open at the end, scroll, growth | 1.1 × each | Task 8 |
| Open at a place among the 60 loaded, against at the end | 2 × | 1.7 × |
| Load to 300 and jump, against opening at the end | 2 × | 1.5 × |

The first row is measured in Task 3 while both paths still exist, and `plainScroll` is deleted only after it passes. The second cannot be a test, because the old code is not in the new build: one measuring file is run in two checkouts, and the numbers go into the PR. What stays as a test for later changes is a feed with a store against the same feed without one, for the same three actions, at 1.1 ×.

All of them hold on the Mac and in the iPhone simulator. A case over its limit blocks the merge; raising a limit is the owner's decision. The simulator runs on the Mac's processor, so it catches extra work, not a slow phone: the check on a real iPhone before the release (§6) includes opening a long chat at a place next to the same chat at its end, and a visible delay stops the release.

A scroll step gains one timestamp and no measuring (§5.3).

## 6. Promises, tasks and tests

| # | Promise | Task | Test |
|---|---|---|---|
| P1 | Records survive a restart; 200-chat limit; damaged value → empty; a closed store refuses writes | 1 | `ChatReadingPlaceStoreTests` |
| P2 | Capture only on screen, only rows of the shown chat, never during a restore, never on a scroll step | 2 | `ChatReadingPlaceKeeperTests` |
| P3 | Leaving writes the last capture; a crash loses at most the last 2 s | 2 | `ChatReadingPlaceKeeperTests` (a second store over the same defaults) |
| P4 | Reading above the end is not interrupted by a new message; an own send goes to the end; "Jump to latest" in all four surfaces | 3 | `ChatFeedOnePathTests`, `ChatUIPhoneParityTests` |
| P5 | Opens at the same text, inside a long answer too; unchanged chat at the end → end; an answer that grew → the text last seen | 4 | `ChatFeedReadingPlaceTests` |
| P6 | Feed removed and built anew, and a switch A → B → A, return to the place | 4 | `ChatFeedReadingPlaceTests` |
| P7 | A search hit wins over the place; the pager's own focus does not | 4 | `ChatFeedReadingPlaceTests` |
| P7a | Out of sight (helper, covered or minimised Mac window, background): a new row and a started turn neither move the feed nor change the record; back in sight it is at the place; `jumpToEnd` still goes to the end | 4, 6, 7 | `ChatFeedReadingPlaceTests`, `ChatReadingPlaceMacTests`, `ChatReadingPlacePhoneTests` |
| P7b | An answer in the footer is a place and stays one when it becomes a row; a card that fills the view gives the end of the last row | 4 | `ChatFeedReadingPlaceTests` |
| P7c | A search hit older than the 60 loaded messages is paged to and shown, on the following path too; a focus is cleared only then, and once: after a search hit, coming back into sight restores the place | 4, 6, 7 | `ChatFeedReadingPlaceTests`, `ChatViewModelShellTests`, `ChatReadingPlacePhoneTests` |
| P7d | A focus that cannot be reached (deleted, another branch, failed page, offline for all of `recordPatience`) or that the reader left is cleared; a late page moves nothing; the next return restores the place | 4, 5 | `ChatFeedReadingPlaceTests`, `ChatReadingPlaceLoadTests` |
| P7e | On the iPhone a hit newer than the saved copy, or opened with nothing loaded, is not given up before the Mac's feed or the end of `recordPatience`; the feed that brings it shows it; a feed still older than the hit does not end the wait; no page is asked for meanwhile; a page refused offline does not end it either and is asked for again on reconnect | 5 | `ChatReadingPlaceLoadTests`, `RelayChatClientTests` |
| P8 | A place further back is loaded, at most 300 messages; deleted, too far or a failed page → end; a failed page keeps the record, also when a new message comes after it; 15 s in sight at the end replace it | 5 | `ChatReadingPlaceLoadTests` |
| P9 | Loading never moves a reader who scrolled, sent or typed, nor after 3 s; another's turn never moves a reader above the end | 5 | `ChatReadingPlaceLoadTests` |
| P10 | Every Mac surface of §5.2 passes its key, those in the non-goals none; "Remove everything" closes the store | 6 | `ChatReadingPlaceMacTests` |
| P11 | iPhone: kept copy then fresh copy keeps the place, also a minute later; a live message is followed; return from the background; the session chat opens at its place and ends its open-time measurement; removing a hub removes its places | 7 | `ChatReadingPlacePhoneTests`, `SessionChatTimingTests`, `SettingsWiringTests` |
| P12 | A covered iPhone feed holds its text from the first growth | 7 | `BottomAnchoredScrollPhoneTests` |
| P13 | The limits of §5.10 | 3, 4, 5, 8 | `ChatFeedScrollCostTests` (new cases), the same cases in `BottomAnchoredScrollPhoneTests`; the run in two checkouts, in the PR |
| P14 | Notes and guide say the new behaviour | 8 | review |

Every test is seen failing first. Dependencies: 1 → 2 → 4 → 5 → 6, 7 → 8; 3 comes before 4. Tasks 6 and 7 may run side by side.

By hand before the release, because no test drives a real finger or a real lock screen: on a real iPhone a drag during a restore, a return from the background and the speed of a long chat; on a Mac, an agent that writes while the screen is locked.

## 7. Guard tests that read the code touched

| Test | Will it fail? |
|---|---|
| `ChatUISourceScanTests` (imports, forbidden calls) | No: the store uses Foundation only and calls no client; paging goes through the existing closure |
| `ChatSelectionQuoteScanTests` (reads `ChatFeedView.swift`) | No: the quote support stays where it is |
| `internal/policy/collision_test.go` | No: a policy key is not added |
| `ChatFeedReaderPlaceTests`, `ChatFeedNewestRowTests`, `ChatFeedBlankProbeTests` | Yes, in Task 3: they run each case with and without `follow`. The "without" half is removed with the plain path; its assertions on the main chat's feed move to a `follow` with `anchorsBottom`. None is loosened |
| `ChatFeedScrollCostTests` (opens at 0 from the end) | No: no store means no place |
| `BottomUpPlaceTests`, `BottomUpScrollInputTests`, `NewestRowsTests`, `ShortChatLayoutTests` | No: existing behaviour is not changed |
| `BottomAnchoredScrollPhoneTests` | Its plain-path case moves to `follow`; the rest stays |
| `ChatViewModelShellTests` (the focus after a search hit, three places) | No: they read the focus before a feed has gone to it. A case for clearing it is added |
| `ChatUIPhoneParityTests` | Possibly, where it builds the main chat's context with a focus; the new fields are added, no assertion is loosened |
| `ChatAutoScrollPolicy` tests | No: the policy still reports a started turn; the feed asks whose it is |
| `SessionChatTimingTests` | No; one case is added |
| `SessionFeedWindowTests`, `SessionChatViewTests`, `WorkbenchesFeedStoreTests` | No |
| `RunAutomationShortcutTests` (reads `ChatView.swift`) | No: shortcuts are not touched |
| `ChatScrollBenchmarkTests`, `WorkchatOpenBenchmarkTests` | No: measuring only |
| `ViewDatabaseWriteCallSiteTests`, `MovedTablesWriteGuardTests` | No: nothing goes into the database |

No inventory contract speaks of the scroll place. FEED-01 is kept: ids only, no text.

## 8. Other work in the same files

The chat-finish branch changes `ChatFeedView.swift`, `ChatMessageRow.swift`, `ChatThreadView.swift` and `ChatView.swift`, and adds `jumpToEnd` to the plain path. Whichever lands second merges the other: if chat-finish lands first, Task 3 moves `jumpToEnd` into `ChatFollowingScroll`; if this lands first, chat-finish puts it there. Its helpers line under the feed must leave a feed at the end at the end; Task 4 has a case for it.

## 9. Documents

`docs/features/session-chat-feed.md` (the pane opens at the newest message), `docs/features/unified-chat.md` (the feed), `docs/features/files-outside-db.md` (the new preference), their summaries in `docs/features/README.md`, and the guide pages on chats and the iPhone's workbench.

## 10. Left to the builder

How `BottomUpPlace` sets the offset for rule 4, the shape of the keeper's calls, and names inside files, as long as §5 and the tests of §6 hold.
