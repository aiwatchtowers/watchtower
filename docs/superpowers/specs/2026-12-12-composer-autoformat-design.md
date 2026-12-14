# Composer autoformat: lists, link chips, long-paste chips

Board: #2833. Owner decisions: ask #2362 (click on a paste chip = popover with its text and "Expand to text"), ask #2363
(approach A: tokens in the draft text, as the Workchat does), ask #2373 (Enter in a list on the Mac works as in Slack:
Enter always sends, ⇧Enter adds the next item; on the iPhone Return continues the list), ask #2379 (mockup approved,
link label `github.com › pull/1169`), ask #2387 (a paste is long from 15 lines or 2 000 characters, on every surface,
the Workchat included). Mockup: `docs/design/mockups/composer-autoformat/` (Main.dc.html, Phone.dc.html; approved in ask #2379)

## 1. Intent

The chat input field is where the owner thinks out loud. Today a pasted 200-line log or a 180-character URL turns the
field into a wall of text the owner has to scroll past to keep writing. Lists have to be typed marker by marker.

This change is for the person typing only. **The model sees exactly what it sees today**: plain text, with every chip
expanded back to what was pasted, before the text leaves the field.

Scope: the input field of every chat that uses the shared `ChatComposerField` (`WatchtowerChat/Sources/ChatUI`), on
the Mac and the iPhone. That is the main chat, the ⌘/ help panel, embedded chats (`EmbeddedChatView`: Inbox, target,
automations), Inbox Tune (Mac and phone), the spec-review thread, the target assistant prompt, the Workchat, and the
phone's Chats tab.

## Decisions

| # | Decision | By |
|---|---|---|
| D1 | Scope: the input field of every chat on `ChatComposerField`, Mac and iPhone; lists, link chips, long-paste chips | owner (conversation) |
| D2 | Click on a paste chip opens a popover with its text and "Expand to text" (iPhone: a sheet) | owner, ask #2362 |
| D3 | Chips are tokens in the draft text, as in the Workchat (approach A) | owner, ask #2363 |
| D4 | Mac: Enter always sends, ⇧Enter adds the next list item; iPhone: Return continues the list | owner, ask #2373 |
| D5 | Mockup approved; link label `host › path tail` (`github.com › pull/1169`) | owner, ask #2379 |
| D6 | A paste is long from 15 lines or 2 000 characters, every surface, the Workchat included; the 10 000-character "Attach as file" plaque goes | owner, ask #2387 |
| D7 | The field owns its chips and writes the expanded text into the surface's binding; the models never see a chip | builder call (§3), implements D3 |
| D8 | Chips survive the field being rebuilt (pane, tab or conversation switch) through an in-memory per-surface cache; not across relaunch | builder call (§4.2) |
| D9 | Numbered lists renumber the following items of the same level after ⇧Enter/Return, Tab, ⇧Tab and an emptied item | builder call (§4.1), restores what the first proposal promised |
| D10 | Paste and text drop make chips; Services, Writing Tools and dictation insert plain text | builder call (§4.2) |
| D11 | Payloads live as long as the field's cache entry; the field never drops pasted text by itself | builder call (§4.1) |
| D12 | An outside write that only appends (dictation) keeps the undo stack; any other outside write clears it, as today | builder call (§4.2) |
| D13 | Over the limit: Send off and the attach link on both devices where the surface takes files | builder call (§4.2, §4.7) |
| D14 | The popover holds a scrolling preview, an explicit owner choice (D2) over the style guide's "a popover is only a small picker" | owner D2; styling builder call (§4.5) |

## 2. Goals, non-goals, anti-goals

Goals
- G1 Lists: in a line that starts with a list marker, ⇧Enter (Mac) or Return (iPhone) starts the next item. On an
  empty item it removes the marker. Tab and ⇧Tab change the nesting.
- G2 Link chips: a paste that is one `http(s)` URL longer than 40 characters becomes a chip
  `[Link #N: github.com › pull/1169]`. Hover (Mac) shows the full address with Open / Expand to text / Remove.
- G3 Long-paste chips: a pasted text that `PasteClassifier.isLong` accepts (15 lines or more, or 2 000 characters or
  more, ask #2387) becomes a chip
  `[Pasted text #N +L lines]` on every surface. A click opens a popover (Mac) or a sheet (iPhone) with the text,
  "Expand to text", Copy and Remove.
- G4 Over the limit: when the expanded message is past `ChatLimits` (32 000 scalars), a line above the field offers
  "Attach Pasted text #N as a file", on surfaces that take files.

Non-goals
- Turning text back into chips when an old message is edited (`beginEditing` puts the raw text in the field).
- Fetching page titles for links (no network from the composer; CHAT-05 forbids `URLSession` there anyway).
- Rich text (bold, headings) in the field; issue keys and PR numbers as chips; rich-text paste to markdown.
- Keeping chips across relaunch: after a restart a kept draft comes back as its raw text (D8 covers rebuilds within one
  run only).

Anti-goals (a failure even if it works)
- Any change to what is sent, stored, counted against the limit, or keyed for resend.
- The field dropping pasted text by itself on any path (crash, refusal, view rebuilt, conversation switched). Text the
  owner deletes is the owner's edit, and undo brings it back.
- A surface's model, send path or tests having to know about chips (the Workchat's own tokens excepted, see §4.6).

## 3. Approaches

- **A. The field owns its chips; its binding carries the expanded text (chosen).** The field keeps its own display
  text (with chip labels) and the chips' payloads in view state. Every edit writes the *expanded* text into the
  surface's binding. The surface's model never sees a chip, so sending, `fits`, the resend key (`client_key`),
  `remainder(of:after:)`, `ChatTurnDraft`, the phone's `ChatDraftStore` and `chat_outgoing` work unchanged. This is
  ask #2363's "tokens in the text as in the Workchat" for the owner's eyes, without moving payloads into each model.
- B. Each surface's model keeps payloads and expands at send, as `WorkchatModel` does. Eight models and their send,
  limit, resend-key and restore paths would each change; the phone would need payloads inside `ChatDraft` and
  `ChatTurnDraft`. Rejected: wide, and every path that forgets to expand leaks a label to the model.
- C. A shared token store object passed to the field and to each model. Same send-path changes as B with one type
  instead of eight. Rejected for the same reason.

## 4. Design

### 4.1 Pure types (WatchtowerChatText)

`ComposerChips` (new, `WatchtowerChatText/Sources/WatchtowerChatText/ComposerChips.swift`), a value type:
- `payloads: [Int: Chip]`, where `Chip` is `.text(String)` or `.link(String)` and carries its exact `label`.
- `lastNumber`: numbers count up per field and are never reused while the field lives (a removed `#2` does not come
  back as a new `#2`).
- Payloads are kept as long as the field's cache entry (§4.2), not pruned when their label leaves the text: an undo
  that brings a label back brings the chip back. They are dropped only when the binding is set empty from outside
  (§4.2 `external`: a send applied, a cleared draft) or the cache entry is evicted. *(D11.)*
- A text payload is stored with its trailing line breaks removed, so the label at the end of a draft survives the
  model's whitespace trim in `remainder(of:after:)`.
- `add(_:) -> String`: stores a payload and returns its label. Text: `PasteTokens.textLabel(n, lines:)` (the same
  label the Workchat uses). Link: `[Link #N: <LinkLabel>]`.
- A chip is **live** only while its exact label occurs exactly once in the display text. A typed lookalike, or a
  label copied a second time, is plain text (the rule `PasteTokens` already uses). `liveRanges(in:)`,
  `deletionRange(backwardFrom:in:)` (one Backspace at a chip's end removes it whole).
- `expand(_ display: String) -> String`: each live label replaced by its payload. Everything else is untouched.
- `retokenize(_ bound: String) -> (display: String, chips: ComposerChips)`: rebuilds the display from an expanded text
  the field did not write (§4.3). Each live payload, in number order, whose exact text occurs exactly once in `bound`
  is replaced by its label. Payloads with identical text are matched to occurrences in order: k equal payloads chip
  the first k occurrences (pasting one log twice keeps both chips). A payload with no occurrence left stays stored
  but not shown (undo rule above).

`LinkLabel.make(_ url: String) -> String?` (same file): host without a leading `www.`, then ` › ` and the last
non-empty path segment (`pull/1169` keeps the last two when the last one is all digits). Query and fragment are
ignored. The whole label is capped at 40 characters with a `…`. Only `http`/`https` with a host qualify; anything else
returns nil and the paste stays plain text.

`ComposerLists` (new, same package): pure editing over `(text, selection) -> ComposerEdit?`.
- Markers: `- `, `* `, `• `, `N. ` and `N) ` (next number is N+1), and the checkbox forms `- [ ] ` and `- [x] `
  (the next item is always `- [ ] `). Leading spaces are the nesting level, kept on the next item.
- `newline(text:selection:)`: the caret's line has a marker and content → insert `\n` + same indent + next marker. The
  line is a bare marker → remove the marker (the line becomes empty, no new line). No marker → nil (the caller inserts a
  plain newline). A non-empty selection is replaced first, as a plain newline would.
- `indent` / `outdent`: on a marker line, add or remove two leading spaces (outdent at level 0 → nil).
- Renumbering (D9): after `newline`, `indent`, `outdent` or an emptied numbered item, the consecutive numbered items
  of the same level that follow the caret's line are renumbered from the caret line's number + 1 (`1.` `2.` `3.`; the
  `.` or `)` style is kept per item). The run stops at the first line that is not a numbered item of that level, a
  deeper line not counting as a stop. Hand edits elsewhere are never renumbered.

### 4.2 The field (ChatUI, platform-neutral)

`ComposerFieldState` (new, `WatchtowerChat/Sources/ChatUI/Composer/ComposerFieldState.swift`), a value type the field
keeps in `@State`, with no view code, so it is unit-tested directly:
- `display: String`, `chips: ComposerChips`, `lastWritten: String` (the expanded text this field last wrote into the
  binding).
- **Who owns the text storage:** the platform text view (`NSTextView` / `UITextView`) holds `display` and is the
  source of the user's edits, undo stack and marked (IME) text, as today. `ComposerFieldState` mirrors it. The
  representable pushes `display` into the view only after `external(bound:)` rebuilt it. When the new bound text is
  `lastWritten` plus an appended tail (dictation), only the tail is inserted at the end through the view's undoable
  replace, so the undo stack (and a removed chip's ⌘Z) survives (D12). Any other rebuild replaces the whole string,
  which clears the undo stack as setting the string does today, and puts the caret at the end when the length changed,
  else keeps it. Undo inside the view (a chip paste, an Expand, a Remove, typing) works natively over
  `display`. *(Builder call.)*
- `edited(display:) -> String`: the platform view reports a user edit (`textDidChange`). Stores `display`, returns
  `expand(display)` for the binding, and records it in `lastWritten`. Marked text mid-composition is reported as the
  view reports it today.
- `paste(text:) -> PasteResult`: `.chip(label)` when `ComposerPasteRoute` says so (below), else `.plain`.
- `external(bound:)`: the binding changed and it is not `lastWritten` (the model cleared the field after an applied
  send, kept a remainder, `beginEditing`, dictation, a phone restore). Empty → display empty and chips reset. Otherwise
  `retokenize`. The binding always wins; chips are re-derived from it where they still match.
- `expandChip(n)`, `removeChip(n)`: the popover's actions. They edit `display` through the text view (undoable) and
  so reach the binding through `edited`, never through `external`.
- Offsets: `boundOffset(forDisplay:)` and `displayOffset(forBound:)` map a caret between the two texts (the sum of
  the length differences of the live chips before it; a caret inside a label maps to the chip's end).
- `overLimitChip`: the largest live text chip when `!ChatLimits.textFits(expand(display))`, else nil.
- **Surviving a rebuild (D8):** `ComposerChipsCache` (in-memory, process-wide, `@MainActor`) keeps a field's
  `ComposerChips` under its key. The key is `ChatComposerFieldConfig.chipsKey` (new, optional), defaulting to
  `dictationTargetID` where a surface sets one (embedded chats, the target assistant prompt). Surfaces without one get
  an explicit `chipsKey`: `ChatComposerView` (the main chat on the Mac and the phone's Chats tab and Tune, keyed by
  surface, e.g. `chat.main`, `phone.chats`, `phone.tune`), the ⌘/ help panel, the spec-review thread (per thread),
  and the Workchat (per session) — set in T3 (Mac) and T4 (phone). A field that appears with a non-empty binding loads the entry and runs `retokenize`
  over the binding, so a pasted log comes back as its chip after a pane, tab or conversation switch. A conversation
  switch shows the other draft; payloads not found in it stay stored and come back when the first draft does. The
  cache keeps 32 keys, least recently used evicted; an entry is removed when its draft is set empty from outside.
  Nothing is written to disk.

`ComposerPasteRoute` gains link routing and loses the file offer for text:
- an image: `.token` with `inlinePastes` (the Workchat), else `.chip` (unchanged);
- a text whose trimmed content is one URL longer than 40 characters and `LinkLabel.make` accepts: `.linkChip`;
- a text `PasteClassifier.isLong` accepts: `.token` with `inlinePastes` (the Workchat's model-owned token, unchanged),
  else `.fieldChip`;
- otherwise `.plain`.
- `.offerAsFile` is gone, and with it `Composer/LongPaste.swift`, `Platform/macOS/LongPasteOffer.swift`, the iOS
  stub `LongPasteOffer` in `Platform/iOS/PhoneComposerFileInput.swift`, the field's `longPaste` state, the
  `onLongTextPaste` closure, `PasteClassifier.PasteAction.insertText(offerAsFile:)` (becomes `.insertText`, with the
  call in `Platform/macOS/ComposerFileInput.swift`), and `PastingTextView.pasteText(_:offerAsFile:)` (becomes the
  chip routing): the chip replaces the plaque (mockup §3). The file path survives as G4's over-limit link.
- `PasteClassifier.longTextThreshold = 10_000` is replaced by `isLong(_ text:)` (`lineCount >= 15 || count >= 2_000`,
  constants `longTextLines`, `longTextCharacters`), and the classifier's `offerAsFile` result and `offersFile` go
  with the plaque. `ComposerPasteRoute.route` takes the text instead of a character count. `PasteClassifierTests`'
  threshold cases are rewritten for both limits (not an inventory guard).

`ChatComposerField` keeps its public signature. New optional config, defaulted so no surface must change:
- `livePasteTexts: [Int: String]` (the Workchat only): the text behind each of its own live `[Pasted text #N …]`
  tokens, so its chips get the same popover (§4.6).

Picker and cursor: every closure that takes text and an offset (`onCursorChange`, `onPickerKey`) receives the
**expanded** text and a **bound** offset, mapped from the display caret, so no surface sees a chip label or a
display offset (the Workchat's model-token logic included). A returned `ComposerEdit` is in bound coordinates: the
field writes it into the binding, rebuilds the display with `retokenize` and maps the caret back with
`displayOffset(forBound:)`. The picker only rewrites the `@` / `/` trigger before the caret, never chip text.
*(Builder call.)*

Which insertions are routed (D10): a paste (`paste(_:)`, ⌘V, the paperclip's "Paste …" item, which calls the same
paste path) and a drop of text (`performDragOperation` with a plain-string payload) go through `paste(text:)`. Both
read the plain-string type, so a browser copy that carries HTML and the URL as its string still routes as a link.
Services, Writing Tools and dictation insert plain text and never make a chip; they reach the binding through
`edited` (in-view insertions) or `external` (dictation writing the binding).

### 4.3 Who writes the draft, and who wins

Writers of one surface's draft text:
1. The field: typing, pasting, list edits, chip actions, picker edits (applied by the field).
2. The surface's model: clear or `remainder(of:after:)` after an `applied` echo (CHAT-01), `beginEditing`,
   `cancelEditing`, a refused send that leaves the text (no write), the phone's `ChatDraftStore` restore after a
   refusal or a conversation switch, `TargetDetailView` setting a prompt.
3. Dictation (`ChatComposerServices`), which writes into the binding.

The binding is the source of truth. The field's `display` is derived from it:
- A field edit writes `expand(display)`. The model sees plain text; nothing else races with it in that turn.
- Any other write lands as a binding value that is not `lastWritten`, and `external(bound:)` re-derives the display.
  The model's write wins; chips survive only where their exact text is still in the new value. That is the case for
  the remainder after a send (the sent prefix is gone with its chips; text typed meanwhile keeps its chips), and for
  dictation appending to the text.
- The field writes the binding only from a user action, never from `external`, so the two cannot ping-pong.

### 4.4 Failure paths

| Path | What happens | Text lost? | Test |
|---|---|---|---|
| Send refused or unreachable | The model keeps the draft (CHAT-01); the binding does not change; chips stay | No | T2 `testRefusedSendKeepsChips` |
| Lost echo, resend | The draft is unchanged expanded text, so the resend reuses `client_key` | No | existing `testLostEchoResendReusesKeyWhileDraftUnchanged` stays green |
| Applied while the owner typed more | Remainder written; chips in the typed tail are re-derived | No | T2 `testRemainderKeepsChipsOfTextTypedMeanwhile` |
| Field view rebuilt with no cache key, or after its entry was evicted | The display is the raw expanded text | No, chips only | T2 `testFreshFieldWithoutKeyShowsRawBoundText` |
| App quit / crash with a draft | Mac drafts are in memory as today; the phone's `chat_outgoing` keeps `ChatTurnDraft(text:)`, which is the expanded text, so a restart restores raw text | No | T4 `testOutgoingDraftHoldsExpandedText` |
| A chip's label typed again by hand | Neither copy is live; both show as literal text and the expanded text holds the labels as typed. The payload stays stored (D11): deleting either copy, or ⌘Z, makes the other a chip again. Copying a chip and pasting it inside the field never doubles a label (copy expands, the paste makes a new chip) | No: the payload is kept; the owner sees the chip turn into text before sending | T1 `testDoubledLabelIsNoChip`, `testRemovingTheCopyRestoresTheChip` |
| Field rebuilt with chips in the draft | The cache entry restores them (D8) | No | T2 `testRebuiltFieldRestoresChipsFromCache`, `testConversationSwitchKeepsOtherDraftsChips`, `testCacheEvictsLeastRecentlyUsed` |
| Dictation appends while chips are in the draft | Tail inserted undoably; chips and undo kept | No | T2 `testAppendKeepsUndo` (state), T3 `testDictationAppendKeepsChipUndo` (view) |
| Over the limit | Send is off (model's `fits` on the expanded text, unchanged); the attach link turns the largest chip into a file through `onPasteData`; a refused attach leaves the chip in place | No | T2 `testOverLimitAttachRemovesChipOnlyWhenTaken` |
| Copy or cut from the field (Mac) | The pasteboard gets the expanded text of the selection | No | T3 `testCopyExpandsChips` |

### 4.5 Mac view

`PastingTextView` / `ChatComposerTextInput`:
- Draws field chips with the pill it already draws for Workchat tokens. The pill ranges are the union of
  `ComposerChips.liveRanges` and `PasteTokens.liveRanges` (the two label shapes never overlap: `[Link #N: …]` and
  `[Pasted text #N …]` from field chips never collide with a Workchat token because in the Workchat long text routes
  to the model, so the field makes only link chips there). Backspace-removes-whole checks both. Hover over a
  link chip shows the address tooltip-popover; a click on any chip opens `ComposerChipPopover` (new SwiftUI view
  hosted in an `NSPopover`): text chips show the text in a monospace preview that scrolls (at most 240 pt tall), a
  "240 lines · 18 430 characters" header, Expand to text (the one prominent action), Copy, Remove; over the limit,
  "Attach as file" joins them; link chips show the URL, Open, Expand to text, Remove. Open goes
  through the URL opener the chat already injects for links in messages; the composer never opens a URL itself.
- Styling: ChatUI cannot import the DesignKit, so the popover takes its surface and its prominent button style from
  `ChatUIStyle` (new `chipPopoverSurface` and `primaryButton` hooks), which `DesignKitChatStyle` maps to
  `.popoverSurface()` and `.buttonStyle(.kitPrimary)`. The popover is wider than a picker on purpose (D14).
- ⇧Enter: `ComposerLists.newline`, else a plain newline (today's behaviour). Enter still sends. Tab / ⇧Tab:
  `indent` / `outdent` on a list line; elsewhere Tab does what it does today. An open picker takes these keys first.
- `writeSelection(to:types:)` puts the expanded text on the pasteboard.

### 4.6 The Workchat

Its `[Image #N]` and `[Pasted text #N +L lines]` tokens stay model-owned, as they are (queued lines restore their
tokenized drafts with payloads; that path is untouched). It gains link chips (field-owned: its binding then holds the
URL, which `WorkchatModel` sends as typed text) and list editing. Its text tokens get the popover through
`livePasteTexts`; Expand and Remove there edit the binding text directly (replace or delete the label), and
`WorkchatModel`'s existing prune on `draft` drops the payload.

### 4.7 iPhone

`ComposerTextField` (a SwiftUI `TextField(axis: .vertical)`) cannot draw chips. It is replaced by
`PhoneComposerTextView` (new, `Platform/iOS/`), a `UITextView` representable: grows from 1 to 6 lines then scrolls,
the placeholder, focus requests and dictation as today. Chips are drawn by display-only attributes over plain text,
like the Mac's. A `UITextView` subclass overrides `paste(_:)` for text only: long text and link routing as on the
Mac; an image paste does what the phone field does today (nothing new). The field now reports the real caret to
`onCursorChange` (today it reports the end of the text), so the phone's picker sees the trigger at the caret; T4 tests
it. Return runs `ComposerLists.newline`, else a plain newline, also while the picker is open (the phone's picker is
tap-only) (sending stays on the button, as today). A
tap on a chip opens `ComposerChipSheet` (a `.sheet` with `.medium` detent): the text, Expand to text, Copy, Remove; a
link adds Open. Over the limit (D13) the phone shows the model's existing over-limit line with Send off, as today,
and, when the surface passes `onPasteData`, "Attach as file" on the sheet of the largest chip and as the link above the
field; without `onPasteData` only the line shows. Backspace at a chip's end removes it whole.

## 5. Guard tests (grep of the touched files and functions)

| Guard | Reads | Fails? | What changes |
|---|---|---|---|
| CHAT-05 `testChat05ComposerOnlyEditsItsBindingAndCallsClosures` | every file under `Composer/` + listed platform files | Yes, as a missing file, until its list is edited: `Platform/macOS/LongPasteOffer.swift` and `Platform/iOS/ComposerTextField.swift` are deleted (`Composer/LongPaste.swift` too, scanned automatically; `Platform/iOS/PhoneComposerFileInput.swift` stays, minus its stub) | the two deleted paths leave the hard-coded list; `Platform/iOS/PhoneComposerTextView.swift`, the Mac popover and the phone sheet files are added. The cache (`Composer/ComposerChipsCache.swift`) is scanned automatically. The scan grows, it is never relaxed |
| CHAT-01 `testChat01DraftStaysUntilApplied`, `testRefusedSendRestoresDraft`, `testBusyEchoReturnsTextToComposer`, `testLostEchoResendReusesKeyWhileDraftUnchanged`, `ChatKeptDraftTests`, `InboxTuneSheetTests` | `ChatComposerModel`, phone draft store | No. Models are untouched and still receive plain text | none |
| `ComposerPasteRouteTests` | `ComposerPasteRoute` | Yes: `.offerAsFile` is gone | rewritten for `.fieldChip` / `.linkChip` (not an inventory guard) |
| `ChatComposerFieldAttachmentTests`, `PastingTextViewTests`, `PastedContentTests`, `WorkchatComposerTests` (long-paste offer cases) | `LongPaste`, the field | Yes, the offer cases | offer cases replaced by chip cases; Workchat cases unchanged |
| `PasteTokensTests`, `PasteTokenPillTests`, `WorkchatModelTests`, `WorkchatOwnerImagesTests` | Workchat tokens | No | none |
| `ComposerOptionArrowDownTests` | `ChatComposerTextInput` key handling | No | none |
| Design shots `DesignShotFixtures+Composer`, `+WorkchatAgents` | the field | Pixels change | fixtures gain chip and list states; shots regenerated |

No inventory contract changes; `docs/inventory/chat.md` gets a dated note-only line.

## 6. Tasks (each promise above is tied to a task and its tests)

- **T1 Pure types** (WatchtowerChatText; `make chattext-test`). `ComposerChips`, `LinkLabel`, `ComposerLists`.
  Tests: add/label/numbering never reused; live-once rule and `testDoubledLabelIsNoChip`; expand; retokenize (absent,
  doubled, prefix removed, appended text); deletion range; `LinkLabel` cases (www, numeric tail, query, cap, non-http);
  list newline for each marker, checkbox, numbered N→N+1, empty item removes marker, selection replaced, indent and
  outdent, renumbering (insert, indent, outdent, emptied item, stop at a non-item, deeper lines skipped),
  `testRemovingTheCopyRestoresTheChip`. Covers G1, G2, G3 logic, D9, D11, §4.4 doubled label.
- **T2 Field state and route** (ChatUI; `make test-swift FILTER='ComposerFieldStateTests|ComposerPasteRouteTests|ChatUISourceScanTests'`).
  `ComposerFieldState`, the new `ComposerPasteRoute`, removal of `Composer/LongPaste.swift` and
  `Platform/macOS/LongPasteOffer.swift`, the over-limit attach line, offset mapping for the closures. Extra tests:
  `testDuplicatePastesKeepBothChips`, `testChipAtEndSurvivesRemainderTrim`, `testPickerGetsBoundTextAndOffset`,
  `testUndoBringsChipBack` (payload kept), the cache tests of §4.4, `testAppendKeepsUndo`, `testTextDropRoutesLikePaste`.
  Covers D8, D10, D12. Tests: edited→expanded binding; external clear, remainder
  (`testRemainderKeepsChipsOfTextTypedMeanwhile`), dictation append; `testRefusedSendKeepsChips` (driving a
  `ChatComposerModel` with a refusing fake client); `testFreshFieldWithoutKeyShowsRawBoundText`;
  `testOverLimitAttachRemovesChipOnlyWhenTaken`; no ping-pong (external never writes). Covers G3, G4, §4.3, §4.4.
  Depends on: T1.
- **T3 Mac view** (Desktop/ChatUI macOS; `make test-swift FILTER='PastingTextViewTests|ChatComposerFieldAttachmentTests|ComposerOptionArrowDownTests|WorkchatComposerTests'`).
  Pills for field chips, popover (styled through the new `ChatUIStyle` hooks), hover, ⇧Enter/Tab/⇧Tab, text drop,
  `testCopyExpandsChips`, `testDictationAppendKeepsChipUndo`, Workchat `livePasteTexts`, `chipsKey` on the
  spec-review thread. Design
  shot fixtures for lists, link chip, paste chip + popover, over limit. Covers G1–G4 on the Mac, §4.6. Depends on: T2.
- **T4 iPhone** (`make mobile-test MOBILE_FILTER=…`, ChatUI iOS). `PhoneComposerTextView`, chip sheet, Return lists,
  G4 on the phone (`testPhoneOverLimitShowsAttachOnlyWithPasteData`), `chipsKey` on the Chats tab and Tune, removal of
  the iOS `LongPasteOffer` stub,
  `testOutgoingDraftHoldsExpandedText`, `testPhoneReportsRealCaret`, `testPhoneImagePasteUnchanged`. Covers G1–G4 on the phone, D13, §4.7. Depends on: T2. Can run in parallel with T3.
- **T5 Docs** — `docs/guide/features/ai-chat.md` and `workbench/workchat.md` (lists, chips, popover; the long-paste
  "Attach as file" plaque is gone), any other guide page T5's grep finds naming the plaque; `docs/features/unified-chat.md`
  § The composer; `docs/features/README.md` summary line; the inventory note. Depends on: T3, T4.

## 7. Left to the builder

- Popover sizing and the number of preview lines past 40 (keep it light; the full text is one Expand away).
- Whether hover on a text chip shows a short preview too (link hover is required; text hover optional).
- Exact pill colours: reuse the Workchat pill styling through `ChatUIStyle`.
