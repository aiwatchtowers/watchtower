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
- **C4** Coming back to the iPhone app from the background counts as opening the chat. On the Mac, switching between apps does not.
- **C5** 200 chats are remembered per Mac workspace and per phone hub; the one saved longest ago goes first.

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

`ChatReadingPlaceRecord`: `item` (row name, e.g. the message id; the entry id in a phone session chat), `hidden` (points of that row above the view's top, ≥ 0), `newest` (the newest row's name at that time), `atEnd` (the feed was at its end and no turn was running), `savedAt`. No message text, title or chat name.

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

1. The feed is on screen and not covered (§5.7), and on the iPhone the app is active. A covered iPhone feed goes on laying out; what came there was not seen.
2. The topmost named row belongs to the messages shown now. macOS 26 keeps hidden rows of the previous conversation that still report frames.
3. No restore is under way (§5.4).

Memory is written to `UserDefaults` 2 s after the last change and at once when the feed leaves the screen, the conversation changes, the app goes to the background or quits. Leaving writes what was captured; it never measures again, because by then the frames may already be another chat's.

### 5.4 Restore

It runs when a feed is mounted, when its conversation changes, when it is uncovered (§5.7), and when the iPhone app returns from the background. In order:

1. `focusMessageID` is set (a search hit, a Watchman link) → the focus wins; the record is left alone until the next capture.
2. No record → open at the end.
3. `atEnd`, and `newest` is still the newest row → open at the end, through exactly today's code.
4. `item` is loaded → put it at `hidden` points above the view's top (clamped to the row's height), before the first frame the reader sees. If that is the end, the feed follows; otherwise it does not, and "Jump to latest" shows.
5. `item` is not loaded and there are earlier messages → show the end, load earlier pages through the existing `loadEarlier`, and go to the place once it is loaded. Stop when 300 messages are loaded, there are no earlier ones, or, in a chat whose ids are ordered, the first loaded id is already older than `item` (the message was deleted or is on another branch).
6. Otherwise → stay at the end.

A restore under way ends without moving anything when the reader scrolls, sends, presses "Jump to latest", or 10 s have passed. Only the reader's own send goes to the end during it: a turn someone else started does not.

**The iPhone's two steps.** The phone first shows its kept copy of a chat and then the tower's fresh one. With rule 3 alone, the kept copy would open at the end and the fresh messages would then scroll the place away. So on the iPhone the restore stays open for the same 10 s: the first update that brings rows newer than `newest` is answered by rule 4 instead of following. A live message that arrives in those 10 s is treated the same way: it appears below the place. After 10 s an update is followed as today; a tower slower than that loses the place for a reader who left at the end.

**Workchat's pager** sets `focusMessageID` itself to hold the place while a page loads (`earlierAnchor`). That is not a search hit: `ChatFeedFollow` marks it, and rule 1 ignores it.

**The phone session chat** holds the newest 300 entries and cannot load more, so rule 5 goes straight to rule 6. Its open-time measurement ends today when the newest bubble is drawn; a chat opened at a place ends it when the place is reached.

### 5.5 One scroll path

The four surfaces of the plain path set `follow`, and `plainScroll` is deleted. `ChatFollowingScroll` takes over what only the plain path had: going to the bubble of the reader's own send (`provisional`), and `jumpToEnd`, which the chat-finish branch adds to the plain path. Short chats stay at the bottom of the view (`anchorsBottom`), as now.

### 5.6 A covered iPhone feed

Known gap of #3251: when a feed is covered, its rows report that they left and `BottomUpPlace` drops their frames, so the first growth after each cover moves the text. The frames are kept while the whole feed is off screen.

### 5.7 A feed under a helper

On the chat-finish branch the main chat's feed stays mounted under an open helper, transparent and disabled. SwiftUI does not report it as gone, so the host says so: `ChatFeedContext.isCovered`. While it is set the feed captures nothing, and neither a new row nor a started turn (a queued message sent, a message from another device) scrolls it. When it is cleared, the feed goes through §5.4 as if it had just opened. `jumpToEnd` still works on a covered feed and drops the place: the helper's Show button closes the helper and leads to the card.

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
| Loading an earlier page fails, the phone is offline, the hub is closed | Stays at the end. The record is kept until the reader scrolls, so the next open tries again. |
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
- Not measured: the iPhone. Each page there is one round trip through the relay, up to 4 for 300 messages, and the end is on screen meanwhile. Task 8 measures the jump in the simulator.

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
| P7a | A covered feed keeps its place through a new row and a started turn; `jumpToEnd` on it goes to the end | 4, 6 | `ChatFeedReadingPlaceTests`, `ChatReadingPlaceMacTests` |
| P8 | A place further back is loaded, at most 300 messages; deleted, too far or a failed page → end; a failed page keeps the record | 5 | `ChatReadingPlaceLoadTests` |
| P9 | A restore ends when the reader scrolls or sends, or after 10 s | 5 | `ChatReadingPlaceLoadTests` |
| P10 | Every Mac surface of §5.2 passes its key, those in the non-goals none; "Remove everything" closes the store | 6 | `ChatReadingPlaceMacTests` |
| P11 | iPhone: kept copy then fresh copy keeps the place; return from the background; the session chat opens at its place and ends its open-time measurement; removing a hub removes its places | 7 | `ChatReadingPlacePhoneTests`, `SessionChatTimingTests`, `SettingsWiringTests` |
| P12 | A covered iPhone feed holds its text from the first growth | 7 | `BottomAnchoredScrollPhoneTests` |
| P13 | Opening at the end and scrolling cost no more than before; the cost of a place has a ceiling | 8 | `ChatFeedScrollCostTests` (a case with a store), simulator measurement in the PR |
| P14 | Notes and guide say the new behaviour | 8 | review |

Every test is seen failing first. Dependencies: 1 → 2 → 4 → 5 → 6, 7 → 8; 3 comes before 4. Tasks 6 and 7 may run side by side.

By hand before the release, because no test drives a real finger: a drag during a restore, and a return from the background, on a real iPhone.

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
| `ChatUIPhoneParityTests`, `ChatViewModelShellTests` | Possibly, where they build the main chat's context; the new field is added, nothing removed |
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
