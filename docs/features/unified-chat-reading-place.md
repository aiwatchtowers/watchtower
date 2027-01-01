# Unified chat: a chat opens where it was left

Each device keeps its own reading place per chat; nothing is synced. A chat opens at the text last seen, with the same part of it hidden above the view, unless it was left at its end with nothing new since: then it opens at the end. A chat with no record, a forgotten one and one whose place is not found open at the end.

Spec: `docs/superpowers/specs/2026-12-20-chat-reading-place-design.md`. Guide: [where a chat opens](../guide/features/where-a-chat-opens.md). The feed below it: [unified-chat-feed.md](unified-chat-feed.md). Overview: [unified-chat.md](unified-chat.md).

## Where it is kept

- `ChatReadingPlaceStore` holds the records of one scope in memory and writes them as one JSON value under one `UserDefaults` key, `chat.readingPlaces.<scope>`. The Mac's scope is its database's `savedStateScope` (path and creation time, [unified-chat.md](unified-chat.md)), the phone's the hub id.
- A record is `ChatReadingPlaceRecord(item, hidden, newest, atEnd, savedAt)`: no message text, title or chat name. 200 records per scope; the one saved longest ago goes first. A value that does not decode counts as empty and is replaced at the next write.
- The feed gets `ChatFeedContext.readingPlace` (`ChatReadingPlace`: key and store); nil is a feed with no memory. Keys: `chat:<conversation id>`, `context:<type>:<id>` (an embedded chat kept by its context), `session:<session id>`.
- The Mac's "Remove everything" closes the store first, then removes the preference domains. The phone removes its hub's value with the hub (`DeviceSettings.removeChoices`, `AppRoot`).

## Capture

- `ChatReadingPlaceKeeper` reads the place from `BottomUpPlace` 0.3 s after the last scroll or layout change, at most 3 s after the first change not yet captured, never on a scroll step.
- It captures only while the chat is in sight, for the messages shown now, and with no restore under way.
- After a restore that ended unfinished the old record stays until the reader scrolls, sends or jumps, or until the chat has been in sight and at its end for 15 s in a row (`updateStay`).
- The value is written 2 s after the last change (each change restarts the 2 s), when the chat goes out of sight, when the conversation changes and at quit.
- **In sight** (`ChatFeedContext.isInSight`): text that arrives while the chat cannot be seen is not counted as seen. Mac: the window closed, minimised, hidden or wholly covered, or a locked screen. Phone: the app in the background, or a full-height sheet, a system picker, the camera or another screen over the chat (`ChatScreenSight`); a medium-height sheet does not cover it.
- **A view that presents a new covering sheet or picker on the phone must add `.coversChat(while:)`** (`ChatScreenSight.swift`), because UIKit reports no cover for a sheet. Nothing enforces it: a forgotten mark makes the text under that sheet count as seen.
- **No end kept over a turn nobody knows of.** Workchat's entries can come before its turn state, so the newest entry may still be written. Until the state is known the feed keeps no `atEnd` and the place is that entry. The Mac sets `ChatFeedContext.isTurnKnown` (`SessionAgentStateCenter.hasRead`, `SessionChatView.isTurnKnown`); the phone passes `WorkchatView.newestMayGrow`. `isTurnKnown` changes nothing else.

## Restore

`ChatPlaceRestore` decides in this order:

1. A focused message (search hit, Watchman link) wins.
2. No record, or `atEnd` with nothing missed after its newest row: the end.
3. The record's row is loaded: put there before the first frame.
4. Not loaded: show the end, load earlier pages and go there when it arrives.

- Pages are asked for only while fewer than 300 messages are loaded, and a place they bring is taken only from the newest 300. The view may jump to it only in the first 3 s after opening.
- **Bringing the row on the phone.** The main chat's feed looks for it itself (`BottomUpPlace.seekWanted`): to where the row's place among the loaded rows puts it, then a view height at a time. It uses SwiftUI's `scrollTo`, which on iOS 26 lays out every row on its way, only when that and the walk from the newest end both miss. The session chat (`BottomUpRowsScroll`) uses `scrollTo`.
- **The tower's record and the kept copy.** The phone first shows its kept copy, then the tower's feed. A record the tower puts again is the tower's even when its rows equal the copy (`RelayChatClient` compares the record's `seq` too). A message written before the opening but delivered after it counts as missed and goes below the place.
- The phone's Tune and Watchman chats load nothing older; the session chat holds its newest 300 entries.
- A queued message that goes by itself moves nobody; a send from an embedded chat leads to the end at once.

### After the 3 s

- A restore already loading pages moves nothing any more but keeps asking, one page at a time, for the next opening (`loadingForNextOpening`), until the place is loaded, a page fails or brings nothing, no page can bring the place, the record is given up, or the reader acts or leaves.
- First rows that come after the 3 s: a place among them still opens (`open` looks at `place(in:)` before `isInTime`), otherwise no page is asked for. Rows that replace the opening ones and no longer hold the place are answered the same way (`answerNewRows`). The tower's feed that replaces the kept copy late follows the same rule and keeps the record as an unfinished restore does.
- `ChatFeedPlace` arms a deadline at the opening's 3 s and tells the host through `onRestoringChanged`, since no change of the feed would. The 3 s end exclusive (`isInTime`), so a deadline that fires at exactly 3 s finds them over.
- The record looked for is the keeper's latest when loading starts (`ChatPlaceRestore.aim(at:)`), not the one at the opening.

### What ends a restore

- **The reader.** A scroll, a send or **Jump to latest** ends it. A typed letter ends only one that is loading pages or waiting for a search hit; typed before the first rows, it stops the asking for pages, but a place among those rows still opens.
- **A search hit** is let go once its landing ends: applied (`onFocusApplied`) when it landed or a send or jump cut it short, given up (`onFocusAbandoned`) when it was not found or the reader's hold took it. Only a feed covered on the way keeps the hit. A send, a jump or the reader's hold off a hit makes where it leads the reader's place (`isFreshAtHit`); a hit that landed and was covered before the feed rested there leaves the old record.
- **Ends that keep the old record** (`hold == .unfinished`): a page that failed, was refused offline, brought nothing or was replaced; late first rows without the place; a letter typed too early; a hit given up; a hit's row that went (`rowWent`); a jump that could not land or yielded (`yielded`); a place found only after the 3 s.
- **Ends that release it at once** (`hold == .none`): the feed is at the place or the hit; the reader scrolled, sent or jumped; or no page can bring the place (`isFarEnough`): no earlier page, 300 messages loaded, or the loaded ones reach back past the saved id (the main chat only: `hasOrderedIDs`). The next capture writes what is shown.

### Pages loaded late, and failures

- The Mac's Chats view makes a new `ChatConversationModel` at each switch (`ChatViewModel.show`), so a late page is read again. The Mac Workchat keeps its store per session (`WorkbenchesViewModel.feedStore`, `keptFeedStores` = 8) and shows them through its window (`SessionChatView.loadEarlierPage`). The phone answers the same ask from the page it kept (`RelayChatClient.localAnswer`).
- A page the restore asks for fails without a notice (`loadEarlier(quietly: true)`). The reader's own page, or one the reader joins, puts its failure in `ChatConversationModel.notice`: on the Mac a row in the feed and the status line, on the phone the line under the field. Workchat has its own bar ([session-chat-feed.md](session-chat-feed.md)).
- A page Workchat asks for because its feed is shorter than the view is no reader's either (`ChatRowActions.loadEarlierForLayout`). After a quiet failure the loading row becomes the reader's "Load earlier" button (`ChatFeedContext.earlierPageFailed`), which the layout never asks again, and only once the window shows every entry held (`SessionChatView.earlierPageFailed`).
- **A search hit on the phone** may wait 30 s from the moment it is chosen (`focusPatience`, `RelayChatClient.recordPatience`). The kept copy can find a hit but never declares it missing (`ChatFeedStore.isKeptCopy`). The tower's feed does so at once, unless the hit is newer than its newest message. On the Mac the first snapshot judges.

## Read only at the end

- A main chat that opens above its end keeps its newest reply unread until the reader reaches the end. `ChatFeedPlace.holdsRead` is set by that opening and cleared once the feed stands at its end in sight with no landing, page or hit on its way (`isRestoring`).
- It goes through `ChatFeedContext.onReadHold` into `readKey`, so `markRead` (the Mac's `ChatThreadView`, the shared `ChatConversationView`) waits and runs again when it clears.
- The hold is per screen: a chat left above its end stays unread, and its next opening decides again. Only `markRead` writes the read state, after the engine applied it; the feed only delays it.

## Tests

`ChatReadingPlaceStoreTests`, `ChatReadingPlaceKeeperTests`, `ChatPlaceRestoreTests`, `ChatReadingPlaceLoadTests`, `ChatFeedReadingPlaceTests`, `ChatFeedPlaceTests`; phone `BottomAnchoredScrollPhoneTests`, `ChatReadingPlacePhoneTests`.
