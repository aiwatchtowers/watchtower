# AI chat: select to ask, and how an answer is drawn

The owner selects a passage of a finished answer and clicks the floating **Ask about this** chip. The passage joins the quotes of the next message. This note covers the chip and the native text views it needs; the rest of the chat is in [chat-redesign.md](chat-redesign.md).

Code: `WatchtowerChat/Sources/ChatUI/Platform/macOS/` (`ChatSelectionQuote.swift`, `FeedSelectionQuote.swift`, `MarkdownTextRun.swift`, `MarkdownTableText.swift`, `MarkdownView.swift`); pure parts `MarkdownRunBuilder` and `MarkdownTableColumns` in `WatchtowerChatText/`.

## Finished and streaming text use different views

- **A finished answer** is drawn by `NativeMarkdownView`. `MarkdownRunBuilder` joins paragraphs, headings, lists and quotes into runs, and each run is one read-only `MarkdownRunTextView` (TextKit 2), so a selection can cross paragraphs.
- **A streaming answer** keeps SwiftUI's `MarkdownView`: a delta must stay cheap. `TextRenderingBenchmarkTests.testMarkdownViewsInstallNoOpenURLAction` pins one part of that; timings run with `WT_BENCH=1`.
- Code blocks, rules, a list or quote that holds a code block, table or rule, and the owner's messages are SwiftUI `Text` with text selection in both cases.
- The container width of a run belongs to the view, so a size probe never leaves the text at the probe's width.

## Tables

- A finished table is one `MarkdownTableTextView` with an `NSTextTable`. It uses TextKit 1 on purpose: TextKit 2 does not lay out text tables.
- **No table scrolls.** `MarkdownTableColumns.widths` keeps natural widths when the table fits. Otherwise narrow columns keep theirs, wide ones share the rest and their cells wrap. A column is never narrower than its longest word, capped at 120 pt; minimums that do not fit shrink together. A streaming table uses the same rule (`MarkdownTableGrid`).
- Copy, the quote and VoiceOver read cells divided by tabs, one line for each row.
- The text of a table depends on its width. `fittingSize` lays it out at the proposed width, then puts the table of the real frame back and keeps the selection.

## Links

Links in runs and tables pass the same gate as everywhere: `MarkdownView.inlineText` strips the rest, and a click or **Open Link** reaches the surface's `openURL` only when `AllowedURLSchemes.keepsLink` allows it. It never goes straight to AppKit.

## Where the chip appears

- **Eligibility is by region.** The feed marks each finished answer with an invisible `ChatAnswerRegionMarker`. A selection counts only when its box is inside one region of the feed's window. Owner messages, steps, cards, sources and a streaming answer never offer a quote.
- `ChatSelectionQuoteTracker` reads only a field editor or run view that is not editable, and ignores other windows before it touches its state.
- Scrolling the feed, or a change of the region's or feed's frame, measures again. The chip hides when the selection leaves its region or the visible area.
- A local monitor takes the click on the chip before the window does, because a click that the window handles ends the selection and removes the chip under the pointer. It measures first, so an old box never takes a click. Right clicks and clicks elsewhere pass.
- **macOS 27:** SwiftUI text has no text view and sends no selection event. The monitor reads the first responder's `accessibilitySelectedText()` after a mouse-up or key-up, and the chip sits at the point where the mouse went up. A mouse-up or key-up that leaves the same text selected keeps the chip in place, and a passage that was just quoted gets no chip again until the selection changes. A wide code block scrolled sideways drops the chip once the selection's box is out of its viewport. Up to macOS 26 the selection is in the window's field editor.

## Menus and keys

- A `Text` keeps the system menu. A run's menu is AppKit's text menu without the editing items and submenus (Speech stays) and with the gated **Open Link**. Neither has an Ask item.
- ⌘C copies plain text only. The chip has no keyboard path. VoiceOver reads a table as a text area, row by row.

## Limits

- A selection stays inside one run, one table or one `Text`.
- Embedded chats have selection and ⌘C but no chip, because they have no quotes.
- If SwiftUI changes how it draws selectable text, the chip silently does not appear and copy still works. `ChatSelectionQuoteTrackerTests.testASelectableSwiftUITextQuotes` fails first; it accepts both forms, and `InteractionStub` runs the macOS 27 path on every macOS.

## Guards

`ChatSelectionQuoteScanTests` keeps text views out of the row, thread and feed files (`testThreadRowsNeverHostATextView`) and checks that the chip and the quotes never send a message (`testTheSelectionOverlayAndTheBatchViewNeverSend`).
