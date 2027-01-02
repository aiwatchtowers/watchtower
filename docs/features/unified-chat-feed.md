# Unified chat: feeds laid out from the newest end

How every lazy chat feed on the Mac and the iPhone keeps its place, follows new messages and repairs a blank view. Code: `WatchtowerChat/Sources/ChatUI/Feed/`. Overview: [unified-chat.md](unified-chat.md). Where a chat opens: [unified-chat-reading-place.md](unified-chat-reading-place.md).

## The layout

- **Why.** A lazy stack in reading order knows its bottom only as a sum of guessed row heights, so a jump there can land where no row is laid out, and the chat looks empty until the reader scrolls.
- **What.** `BottomUpScroll` flips the scroll view and each item flips itself back (`bottomUpItem()`). Items are listed newest first, so the newest end is offset 0 and needs no guess.
- **Who uses it.** `ChatFeedView` (one scroll path, `ChatFollowingScroll`, for every chat on both apps) and the phone's `BubbleFeed` (Workchat, subagent chat). `ChatFeedRows` in a pane's own scroll keeps reading order. The eager chats (an ask's explain chat, a decision's Discuss) use `bottomAnchoredScroll`.
- **Headers and footers** may be several views: `BottomUpItems` makes each an item, in reverse, so they read in order.
- **The newest rows stand outside the lazy stack** (`NewestRows`), because the stack guesses unseen rows from shown ones, so a long growing reply would change every guess at each step.
  - In `ChatFeedView` the newest row, and the rows before it still near the reader, are drawn before the stack. A row goes into it only with a new newest row, and only once it is off screen on the Mac or two screens away on the iPhone; going in builds the row anew.
  - 24 or more new rows at once leave only the newest outside. With the reader more than two screens from the newest row and no outside row near, all rows are in the stack; the newest comes out as soon as it is back in view (`BottomUpPlace.returns`).
  - `BubbleFeed` keeps all rows in one stack: its entries arrive whole.

## The reader's place

- `BottomUpPlace` keeps the topmost item on screen where it is while anything below it arrives, grows, shrinks, goes or is replaced. At the newest end the feed stays at the end. When less is left below the reader than went, the feed rests at its end. Earlier messages land past the far end and move nothing.
- **What holds the place:** the topmost message on screen, by name, since a row may be built anew in mid-pass. A button or card holds it only when no message is there ("Load earlier" would take the reader up with it).
- Each item reports its frame in the content's space. The first change opens a layout pass, which ends when the run loop comes round. When rows go into the stack or come out, no item's frame changes, so the feed opens a pass first (`rowsWillChangePlaces`).
- **Who moves the offset:** the reader, `BottomUpPlace`, the lazy stack (late in a pass, from a passing state) and the feed's jumps. Inside a pass `BottomUpPlace` undoes any move but its own. A jump is announced with `willJump()` first and wins. SwiftUI does not see a move made inside its own layout, so a pass that moved the reader ends with one more layout (`showOffset`).

### On the iPhone

- iOS 26 moves the offset, with no item moved, when a pop without animation brings the feed back from a pushed screen. A pass opened in that turn only (`cameBack`, `contentSizeChanged`) puts it back; the reader's finger ends it. Only the phone suite guards this (`ChatReadingPlacePhoneTests` on iOS 26: `testASearchHitIsUsedOnce`, `testTheTextStaysOverAnAnimatedReturn`).
- **Frames told again.** The layouts of a landing may move a row to a guess and back inside one update, and SwiftUI then leaves out the last `onChange`. After a landing's first turn `BottomUpPlace` asks the items for their frames once more (`BottomUpFrameAsks`). Guard: `testTypingInTuneAndWatchmanStopsALateMove`.
- **Rows never drawn** are guessed too short, and a reader coming back over taller ones runs out of room: the stack puts them before the content's start, where no scroll reaches. `BottomUpPlace` then lays the feed out from its newest end, walks back to the text being read and holds it (`layOutAgain`), in one turn of the run loop and 200 screens at most; past them the feed opens at its newest end.
  - When only rows without a name are on screen and they are built anew, the nearest named item is held, so give a row with an id of its own a name.
  - During an announced jump the walk waits for the jump's end. `willJump(toEnd:)` names the destination, so a feed that jumped to the newest end stays there. It also waits while the reader drags, the feed coasts, or the feed is outside a window.
- SwiftUI may leave a jump to the newest end short of it. For 0.3 s after such a jump `landAtEnd` takes the feed to the end, unless the reader's finger moved it. The Mac's stack does not do this.
- A tap on the status bar does nothing in a chat (`scrollsToTop` is off): it would go to the newest end.

## Following the newest end

- `ChatFollowTracker` reads a distance from the newest end, made upright by `TrackerBox.metrics`: what `BottomUpPlace` moved and what the viewport grew count as growth, only the rest as the reader's scroll. It measures after a pass, never inside one.
- While the newest row is in the lazy stack and has not come into view (`BottomUpPlace.endIsGuessed`), a small distance is a guess and does not start following (`endIsKnown: false`); otherwise the next measured row would throw the reader to the end.
- **Nobody is pulled down.** A reader above the end stays there when a message arrives and gets **Jump to latest**. The reader's own send goes to the end. A turn the reader did not start never moves a reader above the end, in any chat.

## A gesture on the Mac

- **The feed's own jump waits.** A jump to the newest end that the feed makes by itself (a new row, a turn started elsewhere, growth under a following feed) waits while a trackpad gesture or its momentum is under way (`ChatFollowingScroll.followWhenReleased`, `BottomUpPlace.whenReleased`); thrown back at every row, the reader would lose the gesture. `layOutAgain` waits too.
  - Once let go, it moves only a reader who still follows or still stands at their sent bubble, and only when the feed is not at its end.
  - Only the last held move runs. It is dropped when the feed goes out of sight or leaves its window, on a switch of conversation, a restored place and a search hit (`BottomUpPlace.dropRelease`).
  - The reader's own acts (Send, the host's jump, **Jump to latest**) and the blank repair jump at once.
- **What counts as a gesture.** `NSScrollView`'s live scroll notifications, a mouse wheel's steps included. One silent for 5 s (`liveLasts`) is over, leaving the window ends it, and a replaced scroll view starts with none. A step told without a start is no gesture. `BottomUpPlace.isScrolledByReader` is the one answer to "is the reader scrolling": the gesture on the Mac, the finger or its momentum on the iPhone.
- **A jump to a place or a row gives way** to the gesture, as to the iPhone's finger (`readerHoldsFeed`, landing `.yielded`): at its start, at every later pass and while the caller's scroll to the row is checked. `show` returns true, so the caller brings no row, and the landing yields even if the gesture ends first (`yieldsAtLanding`).
- **The caller's scroll is not the reader's.** Until the row's check is done (`isCallersScroll`) a step is SwiftUI's scroll to the row, unless AppKit's live scroll notice comes right after it, which makes it the reader's and ends the jump.
- **A new opening ends an older gesture** (`BottomUpPlace.newOpening`, from `ChatFollowingScroll.update` and `ChatFeedPlace.change`), so momentum from the last chat does not move the new one. Each leftover step is put back (`leftoverSince`) until the momentum ends, a new gesture starts, or 5 s have passed since the opening, so an input that tells no start is not held off longer.
  - An opening is a changed conversation, a search hit in another chat, a new chat's restore, or the same chat mounted again. A feed only covered and shown again is not one, nor is a jump to the end in the same chat.
  - A step put back reports nothing. A leftover step with no live scroll notice (a key's scroll) stays and is reported as a change in the next turn, not as the reader's step.
- **After a yield** the restore ends (`ChatPlaceRestore.yielded`) with the old record kept (`unfinished`): where the feed stands is the opening's, not the reader's. Captures go on with the reader's first step (`reader(.scrolled)`). A gesture whose end is never told counts for up to 5 s, and a restore inside them yields too.

## Guards against a feed that moves itself

- After 5 `layOutAgain` in a row the feed makes at most one a second, until it was left alone for two (`BottomUpRelayoutLimit`).
- `BottomUpSelfMoves` counts the feed's own moves and the offset's turns back and forth. Too many in 2 s, or one relayout held back by the limit, log one `notice` in 10 s with counts and sizes and no text. It is there because a Mac feed was seen going back and forth, taking no scrolling, and that could not be reproduced: `log show --predicate 'subsystem == "WatchtowerChat" AND category == "FeedMoves"' --info`.

## Bars and directions

- The safe area insets are part of the content, so the keyboard or a taller composer keeps the newest item above it.
- From iOS 26 the system blurs a scroll view's edge under the navigation bar; on a flipped one it blurs the whole feed once the chat is taller than the screen. `BottomUpScroll` switches that off on the phone and backs both ends with the page's colour, each band held to its own end of the screen so it never moves over the messages. On the Mac the system's blur keeps to the bar.
- The wheel, Page Up/Down and the VoiceOver reading order stay the reader's (checked on macOS 27 only).

## Blank feed probe and repair

Every chat sometimes showed an empty feed that filled only once the reader scrolled up. The logged cases came from Workchat, on `appear` and `active`, with the lazy stack laying out nothing. A window never shown does not reproduce it.

- **Probe.** `ChatFeedBlankProbe` wraps `ChatFeedView`'s scroll. Every drawn item publishes its frame with its conversation (`chatFeedItemFrame(of:)`, `ChatFeedItemFramesKey`), only under a `ChatFeedView` (`chatFeedMeasuresItems`). Items of another conversation are ignored: macOS 26 keeps some rows of the last one, hidden and still publishing.
- It checks 1.5 s after the feed appears (`appear`), its first messages arrive (`loaded`), the conversation changes (`switched`) or the app becomes active (`active`): does any item reach 4 pt or more into the scroll's frame? A pane under 60 pt tall or with no width is not checked.
- **The log line** has numbers only: `event= blank= follows= anchors= compact= messages= items= viewport= laidOut=`. Blank is `notice`, ok is `info`. `items=0`: the stack laid nothing out; items outside the viewport: the offset is wrong. Read it with `log show --last 1d --info --predicate 'subsystem == "WatchtowerChat" AND category == "FeedBlank"'`, or Console.app for a phone. The `os` import stays in `Platform/macOS/ChatFeedBlankLog+Mac.swift` and `Platform/iOS/ChatFeedBlankLog+Phone.swift` (the import guard).
- **Repair.** `ChatFollowingScroll` watches the same frames. A following feed with messages, a viewport of 60 pt or more and nothing on screen (`isBlankWhileFollowing`) jumps to the newest end after 250 ms (`blankRepairDelay`), at most 3 times in one blank spell (`maxBlankRepairs`), each logged as `event=repaired`. The count starts over once a row shows, on a switch, when the pane appears and when the app becomes active. A reader who scrolled up is never pulled down.
- **Writers of the offset** here all aim at the newest end while following, on the main actor; the last one wins.
- **Limits.** Not checked: a Workchat pane kept at zero opacity when uncovered (`WorkbenchCoveredWorkspace`), a feed with no messages, a viewport resize. Activation is app-wide. So no line from those paths does not mean no blank, and the measuring itself may mask the fault. The probe can go once the log shows no `blank=true` after `repaired`; the measuring of following feeds stays with the repair.
- **Short eager chats.** `bottomAnchoredScroll` must not set the `.alignment` scroll anchor role: over a lazy stack on macOS 26 it can lay a short chat out again and again with the main thread blocked. Its content carries `bottomAlignedInScroll`, a box at least as tall as the view. `BottomHold` can still re-arm about 60 times (0.1-0.3 s) there when growth takes a lazy feed a few points past its view.

## Tests

- **Time.** The waits of `BottomUpPlace` and the blank repair run on `FeedClock`. In a debug build tests move it on (`FeedClock.skip`) instead of waiting; a skip does nothing and returns false while a jump is animated in any feed of the process (`overAnimations` skips those too). New time-based work in the feed goes through `FeedClock.after` or `sleep`.
- **Always real time:** the blank check of `ChatFeedBlankProbe`, the hold and fit watch of `BottomAnchoredScroll`, the reading place's own timer (`ChatPlaceTimer.main`; tests replace it through `ChatPlaceClock`), the margins for SwiftUI's own updates, and the phone's `FeedRest`, since SwiftUI may land a jump again up to 0.3 s later.
- `ChatFeedNewestRowTests`, `ChatFeedReaderPlaceTests`, `NewestRowsTests`, `BottomUpPlaceTests`, `ChatFeedScrollCostTests`, `BottomUpScrollInputTests`, `ChatFeedGestureTests`, `BottomUpSelfMovesTests`.
- `BottomUpGestureTests` skip themselves while the Mac's display sleeps or its screen is locked (never in CI).
- `ShortChatLayoutTests` count layout passes; the loop cases fail without the fix on macOS 26 only.
- Phone: `BottomAnchoredScrollPhoneTests`, `BottomUpScrollBarEdgeTests` (sharp from bar to bar, also over a tall keyboard), `ChatReadingPlacePhoneTests`.
- `ChatFeedBlankProbeTests` and `ChatFeedBlankProbeWiringTests` count the repair's jumps; they cannot show a jump bringing rows back.
