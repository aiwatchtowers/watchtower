# Composer autoformat Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** List continuation, link chips and long-paste chips in the input field of every chat (Mac and iPhone), with
the model still receiving plain expanded text.

**Architecture:** Pure chip/list logic lives in `WatchtowerChatText`. A platform-neutral value type
`ComposerFieldState` in ChatUI mirrors the text view's display text, owns the chips and writes the expanded text into
the surface's binding; an in-memory `ComposerChipsCache` brings chips back after a field rebuild. The Mac
`PastingTextView` and a new iPhone `PhoneComposerTextView` draw chips as pills over plain text and route paste and
drop through the state.

**Tech Stack:** Swift 5.10 mode, SwiftUI, AppKit (`NSTextView`), UIKit (`UITextView`), XCTest.

**Spec:** `docs/superpowers/specs/2026-12-12-composer-autoformat-design.md` (approved, ask #2394). Mockups:
`docs/design/mockups/composer-autoformat/`.

## Global Constraints

- Long paste: `lineCount >= 15 || count >= 2_000` (`PasteClassifier.longTextLines = 15`, `longTextCharacters = 2_000`), every surface, the Workchat included.
- Link chip: a trimmed paste that is exactly one `http`/`https` URL with a host, longer than 40 characters.
- Text chip label: `PasteTokens.textLabel(n, lines:)` → `[Pasted text #N +L lines]`. Link chip label: `[Link #N: <LinkLabel>]`.
- `LinkLabel`: host without `www.`, ` › `, last non-empty path segment (two when the last is all digits), query and fragment ignored, whole label ≤ 40 characters ending in `…` when cut.
- Over the limit = `!ChatLimits.textFits(expanded)` (32 000 scalars), measured on the expanded text.
- Chip numbers per field are never reused; payloads are never pruned by the field (only on an outside empty write or cache eviction).
- Cache: 32 keys, least recently used evicted, in memory only.
- Mac: Enter sends, ⇧Enter = list newline, Tab/⇧Tab = indent/outdent on a list line; an open picker takes keys first. iPhone: Return = list newline (picker open or not), Send stays on the button.
- No surface model (`ChatComposerModel`, `WorkchatModel` send path, phone `ChatDraftStore`) changes. CHAT-01 untouched. CHAT-05 scan only grows.
- No network in the composer; Open on a link chip goes through the chat's injected URL opener.
- Public repo: samples use `example.com` / `acme`.
- Swift lint: run `cd WatchtowerChatText && swiftlint lint --strict`, `cd WatchtowerChat && swiftlint lint --strict` (and `make lint-swift` for Desktop/phone files) in every task that touches Swift; `make lint-diff` never checks Swift.

## Review Focus

1. A paste that is a URL inside a sentence ("see https://… please") — plain text, no chip. → T2 `testUrlInsideTextIsPlain`.
2. Long paste in a field with IME marked text active (Japanese input mid-composition) — the paste behaves as AppKit's native paste does today: the composition is committed exactly as shown (its characters kept, nothing cut), then the label is inserted after it; no label split. → T3 `testPasteDuringMarkedTextKeepsLabelWhole` asserts the marked characters are still in the text before the label.
3. A text payload that ends in `\n\n` pasted at the very end of the draft, then sent — what the model gets equals the pasted text without trailing newlines, the remainder is empty. → T2 `testChipAtEndSurvivesRemainderTrim` (already named) asserts both.
4. Two different surfaces sharing no key (key nil) never share chips: a second field without a key starts clean. → T2 `testNilKeyNeverReadsCache`.
5. Renumbering must not touch a numbered list that is separated by a blank line or a non-list paragraph. → T1 `testRenumberStopsAtBlankLine`.

---

### Task 1: Pure types (WatchtowerChatText)

**Files:**
- Create: `WatchtowerChatText/Sources/WatchtowerChatText/ComposerChips.swift` (`ComposerChips`, `ComposerChip`, `LinkLabel`)
- Create: `WatchtowerChatText/Sources/WatchtowerChatText/ComposerLists.swift`
- Modify: `WatchtowerChatText/Sources/WatchtowerChatText/PasteClassifier.swift` (threshold → `isLong`, `insertText(offerAsFile:)` → `insertText`, drop `offersFile`, `longTextThreshold`)
- Test: `WatchtowerChatText/Tests/WatchtowerChatTextTests/ComposerChipsTests.swift`, `ComposerListsTests.swift`, `LinkLabelTests.swift`, modify `PasteClassifierTests.swift`

`PasteClassifier` moves here (not T2) because it lives in this package; its two callers in ChatUI
(`PastingTextView.swift:103`, `ComposerFileInput.swift:114`) are changed in this task to the new `.insertText` case
with no behaviour change (T2/T3 then reroute them) so every package still builds.

**Interfaces:**
- Produces:
  - `public enum ComposerChip: Equatable, Sendable { case text(String), link(String) }` with `public var payload: String`.
  - `public struct ComposerChips: Equatable, Sendable`:
    `public private(set) var payloads: [Int: ComposerChip]`, `public private(set) var labels: [Int: String]`,
    `public private(set) var lastNumber: Int`,
    `public mutating func add(_ chip: ComposerChip) -> String` (returns the label; text payload stored with trailing `\n`/`\r` removed),
    `public func liveNumbers(in display: String) -> Set<Int>`,
    `public func liveRanges(in display: String) -> [NSRange]` (UTF-16),
    `public func deletionRange(backwardFrom utf16Offset: Int, in display: String) -> NSRange?`,
    `public func expand(_ display: String) -> String`,
    `public func retokenize(_ bound: String) -> String` (the new display; payload set unchanged),
    `public mutating func reset()`.
  - `public enum LinkLabel { public static func make(_ url: String) -> String? }`.
  - `public struct ComposerTextEdit: Equatable, Sendable { public let text: String; public let selection: NSRange }` (a new name: ChatUI's picker already has `ComposerEdit`).
  - `public enum ComposerLists { static func newline(text: String, selection: NSRange) -> ComposerTextEdit?; static func indent(text: String, selection: NSRange) -> ComposerTextEdit?; static func outdent(text: String, selection: NSRange) -> ComposerTextEdit? }` (all `public`, selection in UTF-16; each result already renumbered).
  - `PasteClassifier.longTextLines = 15`, `longTextCharacters = 2_000`, `public static func isLong(_ text: String) -> Bool` (uses `PasteTokens.lineCount`).

- [ ] **Step 1: Write the failing tests**

```swift
// ComposerChipsTests
func testAddNumbersNeverReused() {
    var c = ComposerChips()
    XCTAssertEqual(c.add(.text(log(20))), "[Pasted text #1 +20 lines]")
    _ = c.add(.link("https://example.com/acme/watchtower/pull/1169/files"))
    XCTAssertEqual(c.labels[2], "[Link #2: example.com › pull/1169]")
    XCTAssertEqual(c.add(.text("x\n")).hasPrefix("[Pasted text #3"), true)
}
func testTrailingNewlinesStripped() { var c = ComposerChips(); _ = c.add(.text("a\nb\n\n")); XCTAssertEqual(c.payloads[1], .text("a\nb")) }
func testExpandReplacesOnlyLiveLabels() { /* "hi [L1] there" → "hi <payload> there" */ }
func testDoubledLabelIsNoChip() { // label twice → liveNumbers empty, expand returns display unchanged, payload kept
}
func testRemovingTheCopyRestoresTheChip() { // display with label twice → delete one → liveNumbers == [1]
}
func testRetokenizeAbsentPayloadStaysStored() { /* retokenize("plain") == "plain"; payloads.count unchanged */ }
func testRetokenizeDuplicatePayloadsInOrder() { // two equal payloads, bound has text twice → both labels, in number order
}
func testRetokenizePrefixRemoved() { // bound = payload2 + " tail" after payload1 was sent → display "[L2] tail"
}
func testDeletionRangeAtLabelEnd() { /* offset at end of label → its NSRange; inside text → nil */ }

// LinkLabelTests
func testCases() {
    XCTAssertEqual(LinkLabel.make("https://www.example.com/acme/watchtower/pull/1169"), "example.com › pull/1169")
    XCTAssertEqual(LinkLabel.make("https://example.com/docs/guide/?q=1#top"), "example.com › guide")
    XCTAssertEqual(LinkLabel.make("https://example.com"), "example.com")
    XCTAssertNil(LinkLabel.make("ftp://example.com/a"))
    XCTAssertNil(LinkLabel.make("example.com/a"))
    XCTAssertEqual(LinkLabel.make("https://example.com/" + String(repeating: "a", count: 60))?.count, 40)
    XCTAssertTrue(LinkLabel.make("https://example.com/" + String(repeating: "a", count: 60))!.hasSuffix("…"))
}

// ComposerListsTests (selection = caret; "|" marks it in the comments)
func testDashContinues()      { XCTAssertEqual(ComposerLists.newline(text: "- a", selection: NSRange(location: 3, length: 0)), .init(text: "- a\n- ", selection: NSRange(location: 6, length: 0))) }
func testEveryMarker()        { /* "* ", "• ", "1. "→"2. ", "3) "→"4) ", "- [x] a"→"- [ ] " */ }
func testIndentKept()         { /* "  - a" → "  - a\n  - " */ }
func testEmptyItemRemovesMarker() { /* "- a\n- " caret end → "- a\n", caret 4 */ }
func testNoMarkerReturnsNil() { XCTAssertNil(ComposerLists.newline(text: "a", selection: NSRange(location: 1, length: 0))) }
func testSelectionReplacedFirst() { /* "- abc" select "bc" → "- a\n- " */ }
func testIndentOutdent()      { /* "- a" indent → "  - a"; outdent at level 0 → nil */ }
func testRenumberAfterInsert() { /* "1. a\n2. b" caret end of line 1 → "1. a\n2. \n3. b" */ }
func testRenumberAfterIndentAndOutdent() { }
func testRenumberAfterEmptiedItem() { }
func testRenumberSkipsDeeperLines() { /* "1. a\n  - x\n2. b" insert after 1 → "...3. b" */ }
func testRenumberStopsAtBlankLine() { /* "1. a\n2. b\n\n5. c" insert after 1 → "5. c" untouched */ }

// PasteClassifierTests (rewritten threshold cases)
func testIsLongByLines()      { XCTAssertTrue(PasteClassifier.isLong(log(15))); XCTAssertFalse(PasteClassifier.isLong(log(14))) }
func testIsLongByCharacters() { XCTAssertTrue(PasteClassifier.isLong(String(repeating: "a", count: 2_000))); XCTAssertFalse(PasteClassifier.isLong(String(repeating: "a", count: 1_999))) }
func testTextClassifiesAsInsertText() { XCTAssertEqual(PasteClassifier.classify(types: [], fileURLs: [], text: log(400)), .insertText) }
```

`log(n)` is a test helper returning `n` lines `"line k"` joined by `\n`.

- [ ] **Step 2: Run, expect FAIL** — `make chattext-test FILTER='ComposerChipsTests|ComposerListsTests|LinkLabelTests|PasteClassifierTests'` → compile errors (types missing).

- [ ] **Step 3: Implement** `ComposerChips`, `LinkLabel`, `ComposerLists`, `PasteClassifier.isLong` in the files above. Live rule = exact label occurs exactly once (count with `String.ranges(of:)` over UTF-16, as `PasteTokens.singles` does). `retokenize`: iterate payloads by number; for equal payload texts, the k-th payload takes the k-th still-unreplaced occurrence; a payload is replaced only if its occurrence is unambiguous for its group (occurrences of that exact text == group size, or this is the k-th of the first k). Renumber per spec §4.1. Update the two ChatUI call sites to `.insertText` (the long-paste offer then never fires — acceptable until T2 removes it in the same umbrella).

- [ ] **Step 4: Run, expect PASS** — same command; also `make chat-test FILTER=ComposerPasteRouteTests` builds (ChatUI compiles).

- [ ] **Step 5: Lint and commit**

```bash
(cd WatchtowerChatText && swiftlint lint --strict) && (cd WatchtowerChat && swiftlint lint --strict)
git add WatchtowerChatText WatchtowerChat/Sources/ChatUI/Platform/macOS
git commit -m "feat(chattext): composer chips, link labels and list editing (#2833)"
```

---

### Task 2: Field state, route and cache (ChatUI, platform-neutral)

Depends on: Task 1.

**Files:**
- Create: `WatchtowerChat/Sources/ChatUI/Composer/ComposerFieldState.swift`
- Create: `WatchtowerChat/Sources/ChatUI/Composer/ComposerChipsCache.swift`
- Modify: `WatchtowerChat/Sources/ChatUI/Composer/ComposerPasteRoute.swift`
- Modify: `WatchtowerChat/Sources/ChatUI/Composer/ChatComposerField.swift` (config `chipsKey`, `livePasteTexts`; drop `longPaste` state, `LongPasteOffer` use, `onLongTextPaste`; add `@State var fieldState`, the over-limit attach line)
- Delete: `WatchtowerChat/Sources/ChatUI/Composer/LongPaste.swift`, `WatchtowerChat/Sources/ChatUI/Platform/macOS/LongPasteOffer.swift`
- Modify: `WatchtowerChat/Sources/ChatUI/Platform/iOS/PhoneComposerFileInput.swift` (delete the `LongPasteOffer` stub), `Platform/iOS/ComposerTextField.swift` and `Platform/macOS/{ChatComposerTextInput,PastingTextView}.swift` only as far as removing `onLongTextPaste`/`LongPaste` so both platforms build
- Test: `WatchtowerChat/Tests/ChatUITests/ComposerFieldStateTests.swift`, `ComposerChipsCacheTests.swift`; rewrite `ComposerPasteRouteTests.swift`; edit `ChatUISourceScanTests.swift` (CHAT-05 list: remove `Platform/macOS/LongPasteOffer.swift`; leave `Platform/iOS/ComposerTextField.swift` until T4 deletes it)

**Interfaces:**
- Consumes: `ComposerChips`, `ComposerChip`, `LinkLabel`, `PasteClassifier.isLong` (T1).
- Produces:
  - `public enum ComposerPasteRoute: Equatable { case plain, token, chip, linkChip, fieldChip; static func route(isImage: Bool, text: String?, inlinePastes: Bool) -> Self }`.
  - `public struct ComposerFieldState: Equatable`:
    `var display: String`, `var chips: ComposerChips`, `var lastWritten: String`,
    `init(bound: String, chips: ComposerChips = .init())` (runs retokenize when chips non-empty),
    `mutating func edited(display: String) -> String` (returns expanded, sets `lastWritten`),
    `enum PasteResult: Equatable { case plain, chip(String) }`,
    `mutating func paste(text: String, inlinePastes: Bool) -> PasteResult` (adds the chip; caller inserts the label),
    `enum ExternalResult: Equatable { case none, append(String), replace(String) }`,
    `mutating func external(bound: String) -> ExternalResult` (`.none` when `bound == lastWritten`; `.append(tail)` when `bound.hasPrefix(lastWritten)` and the tail retokenizes to itself; else `.replace(newDisplay)`; empty bound resets chips; never returns a binding write),
    `func expandedText() -> String`,
    `func boundOffset(forDisplay: Int) -> Int`, `func displayOffset(forBound: Int) -> Int` (UTF-16),
    `func chipText(_ n: Int) -> String?`, `func liveRange(of n: Int) -> NSRange?`,
    `var overLimitChip: Int?`,
    `@MainActor static func initial(bound: String, key: String?, cache: ComposerChipsCache) -> ComposerFieldState` (no key → no cache read).
  - `@MainActor public final class ComposerChipsCache { static let shared; init(capacity: Int = 32); func chips(for key: String) -> ComposerChips?; func store(_ chips: ComposerChips, for key: String); func remove(_ key: String) }`.
  - `ChatComposerFieldConfig.chipsKey: String?` (init param, default nil; effective key = `chipsKey ?? dictationTargetID`), `livePasteTexts: [Int: String]` (default `[:]`).
  - Keys by surface (set in T3/T4; no two live fields share one): the Mac main chat already has `dictationTargetID: "chat.workspace"` (`MainChatComposer`, no change); target assistant `chat.target-assistant.<id>` (existing); ⌘/ help `chat.help`; spec-review `spec-review.<threadID>`; Workchat `workchat.<sessionID>`; every `EmbeddedChatComposer` (and so `EmbeddedChatView`: Inbox Tune on the Mac, ask explain, ideas, decisions, targets, tracks, automations, recordings…) defaults to `chipsKey ?? dictationTargetID ?? "embedded.\(ObjectIdentifier(engine))"` — the engine owns the draft, so the key lives exactly as long as the draft; a reused address after deallocation cannot change text, since `retokenize` only chips payloads found verbatim in the new draft; phone Chats `phone.chats` (`ChatUI.ChatConversationView`, used only by the phone); phone Tune `phone.tune`. Exception found in review: `DecisionDetailView` and `IdeaDetailPane` share `dictationTargetID: "chat.idea.<id>"`, so `DecisionDetailView` passes its own `chipsKey: "chat.decision.<id>"` (dictation target unchanged).
  - The text input views (T3, T4) receive `fieldState: Binding<ComposerFieldState>` and call `edited`, `paste`, `external`; the field maps `onCursorChange`/`onPickerKey` through `boundOffset` before calling the surface and applies a returned `ComposerEdit` to the binding, then `external` + `displayOffset`.

- [ ] **Step 1: Write the failing tests** (`ComposerFieldStateTests`, `ComposerChipsCacheTests`, `ComposerPasteRouteTests`)

```swift
func testEditedWritesExpandedText()            // paste(log(20)) → chip label; edited(display: "see " + label) == "see " + log(20)
func testExternalClearResetsChips()             // external(bound: "") → display "", chips.payloads empty
func testRemainderKeepsChipsOfTextTypedMeanwhile() // display "A [L1] B [L2]"; external(bound: " B " + payload2) → .replace(" B [L2]")
func testChipAtEndSurvivesRemainderTrim()       // payload "x\n\n" at end; expandedText() has no trailing "\n"; model remainder after send is ""
func testAppendKeepsUndo()                      // external(bound: lastWritten + " dictated") == .append(" dictated"); chips unchanged
func testRefusedSendKeepsChips()                // drive ChatComposerModel with FakeChatClient refusing; draft unchanged → external == .none, display still holds the label
func testFreshFieldWithoutKeyShowsRawBoundText() // ComposerFieldState(bound: log(20)).display == log(20)
func testDuplicatePastesKeepBothChips()         // paste same log twice → two labels; external(bound: expanded) keeps both
func testUndoBringsChipBack()                   // edited(display without label) then edited(display with label) → expandedText contains payload
func testPickerGetsBoundTextAndOffset()         // display "[L1] @ab|" → boundOffset == payload.utf16.count + 4
func testOverLimitAttachRemovesChipOnlyWhenTaken() // field-level helper attachOverLimit(using:) with onPasteData returning false → chip stays; true → label removed via edited
func testNoPingPong()                           // external never changes lastWritten
func testTextDropRoutesLikePaste()              // route(isImage:false, text: log(20), inlinePastes:false) == .fieldChip (drop calls the same paste(text:))
func testUrlInsideTextIsPlain()                 // route(text: "see https://example.com/" + 40×"a" + " please") == .plain
func testNilKeyNeverReadsCache()                // initial(bound:key:nil) ignores a populated cache
func testInitialReadsCacheSynchronously()       // initial(bound: expanded, key: "k") already holds the label (no later onAppear step)
func testRebuiltFieldRestoresChipsFromCache()   // store chips under "k"; ComposerFieldState(bound: expanded, chips: cache.chips(for:"k")!) shows the label
func testConversationSwitchKeepsOtherDraftsChips() // bound switches to other text and back → label returns
func testCacheEvictsLeastRecentlyUsed()         // capacity 2: store a, b, read a, store c → b is nil
// ComposerPasteRouteTests: image → .token/.chip; long → .token (inline) / .fieldChip; URL of 41+ chars → .linkChip; 40-char URL → .plain; short → .plain
```

- [ ] **Step 2: Run, expect FAIL** — `make chat-test FILTER='ComposerFieldStateTests|ComposerChipsCacheTests|ComposerPasteRouteTests|ChatUISourceScanTests'`.

- [ ] **Step 3: Implement** the types above; wire `ChatComposerField`: `@State fieldState` initialised in the view's `init` through `_fieldState = State(initialValue: .initial(bound: text.wrappedValue, key: effectiveKey, cache: .shared))` — `View` is main-actor isolated, so the first frame already shows the chip (no raw-text flash); stored back to the cache on every chip change and removed on an outside empty write; `.onChange(of: text)` → `fieldState.external(bound:)` and hand the result to the input view (T3/T4 apply it; in this task the existing inputs just set the whole string). The over-limit line: when `fieldState.overLimitChip != nil && pastableData != nil`, show "Attach Pasted text #N as a file" above the field; tap → `attachOverLimit(using:)` writes the `chipText` through `onPasteData` with `PasteClassifier.pastedTextName`, and removes the label only when it returned true and the label is still live.

- [ ] **Step 4: Run, expect PASS** — same command, plus `make test-swift FILTER='ChatComposerFieldAttachmentTests|PastingTextViewTests|PastedContentTests|WorkchatComposerTests'` to see which offer cases now fail; delete or convert those offer cases here (they test removed API) — chip cases come in T3.

- [ ] **Step 5: Lint and commit** — both swiftlint runs from T1 plus `make lint-swift`; `git commit -m "feat(chat): composer field state, chip cache and paste routing (#2833)"`.

---

### Task 3: Mac view

Depends on: Task 2. Parallel with Task 4 (separate worktree).

**Files:**
- Modify: `WatchtowerChat/Sources/ChatUI/Platform/macOS/PastingTextView.swift` (pills union, Backspace both, paste + text drop → `paste(text:)`, `writeSelection(to:types:)` expands, chip click/hover)
- Modify: `WatchtowerChat/Sources/ChatUI/Platform/macOS/ChatComposerTextInput.swift` (apply `ExternalResult`: `.append` via `insertText(_:replacementRange:)` at end inside an undo group, `.replace` sets string; ⇧Enter → `ComposerLists.newline`, Tab/⇧Tab → indent/outdent after the picker had its chance)
- Modify: `WatchtowerChat/Sources/ChatUI/Platform/macOS/ComposerFileInput.swift` (paperclip Paste goes through the same paste path)
- Create: `WatchtowerChat/Sources/ChatUI/Platform/macOS/ComposerChipPopover.swift` (SwiftUI view + `NSPopover` host)
- Modify: `WatchtowerChat/Sources/ChatUI/Style/ChatUIStyle.swift` (hooks `chipPopoverSurface`, `primaryButton`) and `WatchtowerDesktop/Sources/Views/Chat/DesignKitChatStyle.swift` (map to `.popoverSurface()`, `.buttonStyle(.kitPrimary)`)
- Modify: `WatchtowerDesktop/Sources/Views/Workbench/WorkchatComposer.swift` (pass `livePasteTexts`, `chipsKey: "workchat.<sessionID>"`), `WatchtowerDesktop/Sources/Views/Chat/HelpChatPanel.swift` (`chipsKey: "chat.help"`), `WatchtowerDesktop/Sources/Views/Workbench/Asks/SpecReview/SpecReviewThreadView.swift` (`chipsKey: "spec-review.<threadID>"`), `WatchtowerDesktop/Sources/Views/Chat/Embedded/EmbeddedChatView.swift` (`EmbeddedChatComposer` gains `chipsKey: String? = nil` and passes the default key above), `WatchtowerDesktop/Sources/Views/Digests/DecisionDetailView.swift` (`chipsKey: "chat.decision.\(idea.id)"`). `MainChatComposer` needs no change (its `dictationTargetID` is the key); `ChatComposerView` takes `chipsKey` through its existing `field:` config
- Modify: `WatchtowerChat/Tests/ChatUITests/ChatUISourceScanTests.swift` (add `Platform/macOS/ComposerChipPopover.swift`)
- Test: `WatchtowerDesktop/Tests/PastingTextViewTests.swift`, `ChatComposerFieldAttachmentTests.swift`, `WorkchatComposerTests.swift`; design shots `WatchtowerDesktop/Tests/DesignShots/DesignShotFixtures+Composer.swift`

**Interfaces:**
- Consumes: `ComposerFieldState`, `ComposerPasteRoute`, `ComposerChipsCache`, config `chipsKey`/`livePasteTexts` (T2); `ComposerLists` (T1).
- Produces: `ChatUIStyle.chipPopoverSurface: (AnyView) -> AnyView` and `ChatUIStyle.primaryButton: (AnyView) -> AnyView` (defaults identity / `.borderedProminent`).

- [ ] **Step 1: Write the failing tests** in `PastingTextViewTests` / `ChatComposerFieldAttachmentTests` / `WorkchatComposerTests`:

```swift
func testLongPasteBecomesChipPill()        // paste log(20) → string contains "[Pasted text #1 +20 lines]", tokenPillRects().count == 1, binding == log(20)
func testLinkPasteBecomesChip()            // paste "https://example.com/acme/watchtower/pull/1169/files" → "[Link #1: example.com › pull/1169]"
func testBackspaceRemovesChipWhole()
func testCopyExpandsChips()                // select all, copy → pasteboard string == expanded
func testTextDropRoutesThroughChip()       // performDragOperation with a plain string of 20 lines → chip
func testShiftEnterContinuesList()         // "- a" + ⇧Enter → "- a\n- "; Enter still calls onSubmit
func testTabIndentsListLineButNotWithPicker()
func testDictationAppendKeepsChipUndo()    // chip, Backspace removes it, external append " ok" → undo brings the label back
func testPasteDuringMarkedTextKeepsLabelWhole() // setMarkedText then paste long → unmarkText committed, label intact
func testPopoverExpandReplacesLabelUndoably()
func testWorkchatTextTokenGetsPopoverText() // livePasteTexts[1] shown; Expand edits binding directly
func testWorkchatLongPasteStaysModelToken() // inlinePastes → onInlinePaste called, no field chip
func testLinkChipHoverShowsAddress()      // mouse over a link chip's rect → hover popover text == the full URL
func testLinkChipOpenUsesInjectedOpener() // popover hosted with .environment(\.openURL, recorder); Open → recorder got the URL; NSWorkspace untouched
func testEmbeddedComposerKeepsChipsAcrossRebuild() // EmbeddedChatComposer without dictationTargetID (Inbox Tune shape): paste chip, rebuild the view with the same engine → label shown
```

- [ ] **Step 2: Run, expect FAIL** — `make test-swift FILTER='PastingTextViewTests|ChatComposerFieldAttachmentTests|ComposerOptionArrowDownTests|WorkchatComposerTests'`.

- [ ] **Step 3: Implement** per spec §4.5/§4.6. Open on a link chip calls `@Environment(\.openURL)` (the same handler messages' links use), never `NSWorkspace`. Popover header text: `"\(lines) lines · \(characters) characters"` (grouped thousands with a thin space as in the mockup); buttons in this order: Expand to text (primary), Copy, Remove, Attach as file (over limit and `onPasteData` set); link: URL, Open, Expand to text, Remove; preview max height 240 pt, monospace, scrolling.

- [ ] **Step 4: Run, expect PASS** — same command; then `make chat-test FILTER=ChatUISourceScanTests`; design shots: add fixtures `composerListItems`, `composerLinkChip`, `composerPasteChipPopover`, `composerOverLimit` to `DesignShotFixtures+Composer.swift` and render with `cd WatchtowerDesktop && swift test --filter DesignShotsTests/testComposerShotsRender`; look at the PNGs against `docs/design/mockups/composer-autoformat/Main.dc.html`.

- [ ] **Step 5: Lint and commit** — `make lint-swift` and `(cd WatchtowerChat && swiftlint lint --strict)`; `git commit -m "feat(chat): Mac composer chips, popover and list keys (#2833)"`.

---

### Task 4: iPhone

Depends on: Task 2. Parallel with Task 3 (separate worktree).

**Files:**
- Create: `WatchtowerChat/Sources/ChatUI/Platform/iOS/PhoneComposerTextView.swift` (`ChatComposerTextInput` for iOS as a `UIViewRepresentable` over a `UITextView` subclass: 1–6 lines then scroll, placeholder, focus requests, dictation, `paste(_:)` override for text only, real caret to `onCursorChange`, Return → `ComposerLists.newline`, Backspace at a chip end removes it, pills as attributes, tap on a chip → sheet)
- Create: `WatchtowerChat/Sources/ChatUI/Platform/iOS/ComposerChipSheet.swift` (`.sheet`, `.presentationDetents([.medium])`; text, Expand to text, Copy, Remove — the spec's set; the mockup `Phone.dc.html` now shows Copy too; link adds Open via `@Environment(\.openURL)`; Attach as file over the limit when `onPasteData` set)
- Delete: `WatchtowerChat/Sources/ChatUI/Platform/iOS/ComposerTextField.swift`
- Modify: `WatchtowerChat/Tests/ChatUITests/ChatUISourceScanTests.swift` (remove `Platform/iOS/ComposerTextField.swift`, add the two new files)
- Modify: `WatchtowerChat/Sources/ChatUI/Feed/ChatConversationView.swift` (`chipsKey: "phone.chats"` in its `ChatComposerFieldConfig`; only the phone uses this view — the Mac main chat goes through `MainChatComposer`), `WatchtowerMobile/Sources/Features/Inbox/InboxTuneSheet.swift` (`chipsKey: "phone.tune"`)
- Test: `WatchtowerMobile/Tests/ChatComposerPhoneTests.swift` (new; add to `project.yml` if tests are listed by file, then `make mobile-gen`), `WatchtowerMobile/Tests/ChatSendTests.swift` (`testOutgoingDraftHoldsExpandedText`)

**Interfaces:**
- Consumes: as Task 3 (T1, T2 types). Does not touch `ChatUIStyle` hooks added in T3 (the sheet uses system styles).
- Produces: nothing later tasks use.

- [ ] **Step 1: Write the failing tests**

```swift
func testPhoneLongPasteBecomesChip()            // textView.paste with UIPasteboard string log(20) → label, binding == log(20)
func testPhoneLinkPasteBecomesChip()
func testPhoneImagePasteUnchanged()             // image pasteboard → super.paste behaviour, no chip, no onPasteData call
func testPhoneReportsRealCaret()                // caret moved to 2 in "ab cd" → onCursorChange("ab cd", 2)
func testPhoneReturnContinuesList()             // "1. a" + Return → "1. a\n2. "
func testPhoneReturnContinuesListWithPickerOpen()
func testPhoneBackspaceRemovesChipWhole()
func testPhoneOverLimitShowsAttachOnlyWithPasteData()
func testOutgoingDraftHoldsExpandedText()       // send a draft that had a chip; persisted ChatTurnDraft.text == expanded
```

- [ ] **Step 2: Run, expect FAIL** — `make mobile-test MOBILE_FILTER=WatchtowerMobileTests/ChatComposerPhoneTests` (use `OS=26.4` in `MOBILE_DEST` if the default simulator is iOS 27, per the StoreKit hang note).

- [ ] **Step 3: Implement** per spec §4.7.

- [ ] **Step 4: Run, expect PASS** — the same, plus `MOBILE_FILTER=WatchtowerMobileTests/ChatSendTests` and `InboxTuneSheetTests`; `make chat-test FILTER=ChatUISourceScanTests`; `make mobile-shots` for the composer and compare with `docs/design/mockups/composer-autoformat/Phone.dc.html`.

- [ ] **Step 5: Lint and commit** — `(cd WatchtowerChat && swiftlint lint --strict)`, `make lint-swift`; `git commit -m "feat(phone): composer chips, chip sheet and Return lists (#2833)"`.

---

### Task 5: Docs

Depends on: Task 3, Task 4.

**Files:**
- Modify: `docs/guide/features/ai-chat.md`, `docs/guide/workbench/workchat.md`, plus every guide page `grep -rln "Attach as file\|attach it as a file" docs/guide` finds about the long-paste plaque
- Modify: `docs/features/unified-chat.md` (§ The composer: chips, lists, cache, threshold), `docs/features/README.md` (its summary line), `docs/inventory/chat.md` (dated note-only line: "2026-12 composer autoformat — field-owned chips, models unchanged; CHAT-05 list updated")

- [ ] **Step 1:** Write the guide text per `docs/guide/WRITING.md` (what the owner sees: lists with ⇧Enter on the Mac and Return on the phone, link chips, paste chips with the popover/sheet, over-limit attach).
- [ ] **Step 2:** `go test ./docs/guide` → PASS (page size cap).
- [ ] **Step 3:** Commit `docs: composer autoformat (#2833)`.

---

## Gate (controller, once before the umbrella PR)

`make test`, `make test-swift`, `make chat-test`, `make chattext-test`, `make lint-all`, `make mobile-test`, `scripts/leak-check.sh`, and every other job in `.github/workflows/*.yml` run locally.
