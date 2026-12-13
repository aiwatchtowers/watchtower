import AppKit
import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI
@testable import WatchtowerDesktop
import WatchtowerChatText

/// The Mac composer's chips (#2833 §4.5): the text view alone (paste, drop, Backspace, copy, the popover's actions,
/// list keys) on private pasteboards with no window, then `ChatComposerField` hosted in a window that is never put
/// on screen (outside edits and their undo, the cache, the picker mapping).
@MainActor
final class ComposerChipMacTests: XCTestCase {
    private final class UndoDelegate: NSObject, NSTextViewDelegate {
        let undo: UndoManager = {
            let manager = UndoManager()
            manager.groupsByEvent = false
            return manager
        }()

        func undoManager(for view: NSView) -> UndoManager? { undo }
        func undoManager(for view: NSTextView) -> UndoManager? { undo }
    }

    private final class StateBox {
        var state = ComposerFieldState(bound: "")
    }

    private var pasteboard: NSPasteboard!
    private var delegate: UndoDelegate!
    private var box: StateBox!
    private var popovers: [ComposerChipPopoverContent] = []
    private var window: NSWindow?

    static let longText = (1...20).map { "line \($0)" }.joined(separator: "\n")
    static let longLabel = "[Pasted text #1 +20 lines]"
    static let link = "https://example.com/acme/watchtower/pull/1169/files"
    static let linkLabel = "[Link #1: example.com › pull/1169]"

    override func setUp() {
        super.setUp()
        pasteboard = NSPasteboard(name: NSPasteboard.Name("wt-test-\(UUID().uuidString)"))
        pasteboard.clearContents()
        delegate = UndoDelegate()
        box = StateBox()
        popovers = []
    }

    override func tearDown() {
        window?.close()
        window = nil
        pasteboard.releaseGlobally()
        super.tearDown()
    }

    private func makeView() -> PastingTextView {
        let view = PastingTextView(frame: NSRect(x: 0, y: 0, width: 400, height: 200))
        view.isRichText = false
        view.allowsUndo = true
        view.delegate = delegate
        view.pasteboard = pasteboard
        view.fieldState = Binding(get: { self.box.state }, set: { self.box.state = $0 })
        view.presentChipPopover = { content, _ in self.popovers.append(content); return true }
        // In a window that is never put on screen, so points convert the way a real click's do.
        let window = NSWindow(contentRect: view.frame, styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = view
        self.window = window
        return view
    }

    /// A view showing `before`, the label of a chip holding `payload`, then `after`; returns the label's range.
    private func viewWithChip(_ payload: String, before: String, after: String) -> (PastingTextView, NSRange) {
        let view = makeView()
        var chips = ComposerChips()
        let label = chips.add(.text(payload))
        box.state.chips = chips
        view.string = before + label + after
        return (view, NSRange(location: (before as NSString).length, length: (label as NSString).length))
    }

    private func grouped(_ edit: () -> Void) {
        delegate.undo.beginUndoGrouping()
        edit()
        delegate.undo.endUndoGrouping()
    }

    private func paste(_ text: String, into view: PastingTextView) {
        pasteboard.clearContents()
        pasteboard.setString(text, forType: .string)
        grouped { view.paste(nil) }
    }

    /// A mouse event at `point` in `view`'s coordinates.
    private func mouse(_ type: NSEvent.EventType, at point: NSPoint, in view: NSView) throws -> NSEvent {
        try XCTUnwrap(NSEvent.mouseEvent(with: type, location: view.convert(point, to: nil), modifierFlags: [],
                                         timestamp: 0, windowNumber: view.window?.windowNumber ?? 0,
                                         context: nil, eventNumber: 0, clickCount: 1, pressure: 1))
    }

    private func center(of range: NSRange, in view: PastingTextView) throws -> NSPoint {
        let rect = try XCTUnwrap(view.pillRects(for: range).first)
        return NSPoint(x: rect.midX, y: rect.midY)
    }

    // MARK: - Paste and drop

    func testLongPasteBecomesChipPill() {
        let view = makeView()
        paste(Self.longText, into: view)
        XCTAssertEqual(view.string, Self.longLabel)
        XCTAssertEqual(box.state.chips.payloads[1], .text(Self.longText))
        XCTAssertEqual(view.tokenRanges, [NSRange(location: 0, length: (Self.longLabel as NSString).length)])
        XCTAssertFalse(view.tokenPillRects().isEmpty)
    }

    func testShortPasteStaysText() {
        let view = makeView()
        paste("two\nlines", into: view)
        XCTAssertEqual(view.string, "two\nlines")
        XCTAssertTrue(box.state.chips.payloads.isEmpty)
    }

    func testLinkPasteBecomesChip() {
        let view = makeView()
        paste(Self.link, into: view)
        XCTAssertEqual(view.string, Self.linkLabel)
        XCTAssertEqual(box.state.chips.payloads[1], .link(Self.link))
    }

    func testBackspaceRemovesChipWhole() {
        let view = makeView()
        view.string = "see "
        view.setSelectedRange(NSRange(location: 4, length: 0))
        paste(Self.longText, into: view)
        grouped { view.deleteBackward(nil) }
        XCTAssertEqual(view.string, "see ")
        XCTAssertNotNil(box.state.chips.payloads[1], "the payload stays for ⌘Z")
        delegate.undo.undo()
        XCTAssertEqual(view.string, "see " + Self.longLabel)
    }

    func testCopyExpandsChips() {
        let view = makeView()
        view.string = "a "
        view.setSelectedRange(NSRange(location: 2, length: 0))
        paste(Self.longText, into: view)
        view.selectAll(nil)
        let board = NSPasteboard(name: NSPasteboard.Name("wt-test-copy-\(UUID().uuidString)"))
        defer { board.releaseGlobally() }
        XCTAssertTrue(view.writeSelection(to: board, types: [.string]))
        XCTAssertEqual(board.string(forType: .string), "a " + Self.longText)
    }

    /// Codex P2: a disjoint selection whose first range holds a whole chip puts every range on the pasteboard, each
    /// chip as its text, in AppKit's multi-range form (the ranges joined the way this macOS joins them, their line
    /// counts alongside), so a ⌘X that takes every range keeps every range's text.
    func testMultiRangeCopyKeepsEveryRange() throws {
        let view = makeView()
        view.string = "ab "
        view.setSelectedRange(NSRange(location: 3, length: 0))
        paste(Self.longText, into: view)
        let label = try XCTUnwrap(view.tokenRanges.first)
        grouped { view.insertText(" cd", replacementRange: NSRange(location: NSMaxRange(label), length: 0)) }
        view.selectedRanges = [NSValue(range: label), NSValue(range: NSRange(location: NSMaxRange(label) + 1, length: 2))]
        let board = NSPasteboard(name: NSPasteboard.Name("wt-test-copy-\(UUID().uuidString)"))
        defer { board.releaseGlobally() }
        XCTAssertTrue(view.writeSelection(to: board, types: view.writablePasteboardTypes))
        let copied = try XCTUnwrap(board.string(forType: .string))
        XCTAssertTrue(copied.hasPrefix(Self.longText), "the chip as its text, first")
        XCTAssertTrue(copied.hasSuffix("cd"), "the second range after it")
        XCTAssertTrue([Self.longText + "cd", Self.longText + "\ncd"].contains(copied), "nothing else: \(copied)")
        let lines = NSPasteboard.PasteboardType("com.apple.cocoa.pasteboard.multiple-text-selection")
        let plain = NSTextView(frame: view.frame)
        plain.string = "ab " + Self.longText + " cd"
        let payloadEnd = 3 + (Self.longText as NSString).length
        plain.selectedRanges = [NSValue(range: NSRange(location: 3, length: payloadEnd - 3)),
                                NSValue(range: NSRange(location: payloadEnd + 1, length: 2))]
        let appKits = NSPasteboard(name: NSPasteboard.Name("wt-test-copy-\(UUID().uuidString)"))
        defer { appKits.releaseGlobally() }
        XCTAssertTrue(plain.writeSelection(to: appKits, types: plain.writablePasteboardTypes))
        XCTAssertEqual(board.propertyList(forType: lines) as? [Int], appKits.propertyList(forType: lines) as? [Int],
                       "the line counts AppKit writes for the same ranges")
    }

    /// Codex P2 (round 5): a chip whose text is empty (a paste of only line breaks) adds nothing to a multi-range
    /// copy: the other range is still copied, not lost to an empty range AppKit refuses to write.
    func testMultiRangeCopySkipsAnEmptyChip() throws {
        let (view, label) = viewWithChip("\n\n", before: "ab ", after: " cd")
        XCTAssertEqual(box.state.chips.payloads[1], .text(""))
        view.selectedRanges = [NSValue(range: label), NSValue(range: NSRange(location: NSMaxRange(label) + 1, length: 2))]
        let board = NSPasteboard(name: NSPasteboard.Name("wt-test-copy-\(UUID().uuidString)"))
        defer { board.releaseGlobally() }
        XCTAssertTrue(view.writeSelection(to: board, types: view.writablePasteboardTypes))
        XCTAssertEqual(board.string(forType: .string), "cd")
    }

    /// Codex P2 (round 5): a chip whose text starts with a combining mark, after an unselected gap ending in a base
    /// character, does not pull that gap character into the copy (AppKit would widen the range to the grapheme); the
    /// ranges then go joined by a line break, each one's line count alongside.
    func testMultiRangeCopyKeepsAnUnselectedGapOut() throws {
        let payload = "\u{0301}" + Self.longText
        let (view, label) = viewWithChip(payload, before: "ab", after: "")
        view.selectedRanges = [NSValue(range: NSRange(location: 0, length: 1)), NSValue(range: label)]
        let board = NSPasteboard(name: NSPasteboard.Name("wt-test-copy-\(UUID().uuidString)"))
        defer { board.releaseGlobally() }
        XCTAssertTrue(view.writeSelection(to: board, types: view.writablePasteboardTypes))
        XCTAssertEqual(board.string(forType: .string), "a\n" + payload)
        let lines = NSPasteboard.PasteboardType("com.apple.cocoa.pasteboard.multiple-text-selection")
        XCTAssertEqual(board.propertyList(forType: lines) as? [Int], [1, 20])
    }

    /// Re-review P2: the ranges join the way a plain NSTextView joins them for the same text (no separator, line
    /// counts alongside), and a paste of the copy gives what a paste of AppKit's own copy gives, with a chip payload
    /// that ends without a line break.
    func testMultiRangeCopyMatchesAppKitsOwnCopy() throws {
        let view = makeView()
        view.string = "ab "
        view.setSelectedRange(NSRange(location: 3, length: 0))
        paste(Self.longText, into: view)
        let label = try XCTUnwrap(view.tokenRanges.first)
        grouped { view.insertText(" cd", replacementRange: NSRange(location: NSMaxRange(label), length: 0)) }
        view.selectedRanges = [NSValue(range: NSRange(location: 1, length: NSMaxRange(label) - 1)),
                               NSValue(range: NSRange(location: NSMaxRange(label) + 1, length: 2))]
        let ours = NSPasteboard(name: NSPasteboard.Name("wt-test-copy-\(UUID().uuidString)"))
        let appKits = NSPasteboard(name: NSPasteboard.Name("wt-test-copy-\(UUID().uuidString)"))
        defer { ours.releaseGlobally(); appKits.releaseGlobally() }
        XCTAssertTrue(view.writeSelection(to: ours, types: view.writablePasteboardTypes))

        let plain = NSTextView(frame: view.frame)
        plain.string = "ab " + Self.longText + " cd"
        let payloadEnd = 3 + (Self.longText as NSString).length
        plain.selectedRanges = [NSValue(range: NSRange(location: 1, length: payloadEnd - 1)),
                                NSValue(range: NSRange(location: payloadEnd + 1, length: 2))]
        XCTAssertTrue(plain.writeSelection(to: appKits, types: plain.writablePasteboardTypes))

        XCTAssertEqual(ours.string(forType: .string), appKits.string(forType: .string))
        XCTAssertTrue(ours.string(forType: .string)?.hasPrefix("b " + Self.longText) == true)
        XCTAssertTrue(ours.string(forType: .string)?.hasSuffix("cd") == true)
        let lines = NSPasteboard.PasteboardType("com.apple.cocoa.pasteboard.multiple-text-selection")
        XCTAssertEqual(ours.propertyList(forType: lines) as? [Int], appKits.propertyList(forType: lines) as? [Int])
        func pasted(from board: NSPasteboard) -> String {
            let target = NSTextView(frame: view.frame)
            target.string = "> "
            target.setSelectedRange(NSRange(location: 2, length: 0))
            XCTAssertTrue(target.readSelection(from: board, type: .string), "the paste is read")
            return target.string
        }
        XCTAssertEqual(pasted(from: ours), pasted(from: appKits), "the round trip is AppKit's")
    }

    func testCopyOfPartOfALabelStaysText() {
        let view = makeView()
        paste(Self.longText, into: view)
        view.setSelectedRange(NSRange(location: 1, length: 6))
        XCTAssertNil(view.expandedSelection())
    }

    func testTextDropRoutesThroughChip() {
        let view = makeView()
        view.string = "ab"
        let drop = NSPasteboard(name: NSPasteboard.Name("wt-test-drop-\(UUID().uuidString)"))
        defer { drop.releaseGlobally() }
        drop.clearContents()
        drop.setString(Self.longText, forType: .string)
        let info = FakeDrop(pasteboard: drop, location: view.convert(NSPoint(x: 1, y: 1), to: nil))
        var accepted = false
        grouped { accepted = view.performDragOperation(info) }
        XCTAssertTrue(accepted)
        XCTAssertEqual(view.string, Self.longLabel + "ab", "dropped at the drop point, as a chip")
        XCTAssertEqual(box.state.chips.payloads[1], .text(Self.longText))
    }

    /// A drop pasteboard holding `text`, released after the test.
    private func dropBoard(_ text: String) -> NSPasteboard {
        let drop = NSPasteboard(name: NSPasteboard.Name("wt-test-drop-\(UUID().uuidString)"))
        addTeardownBlock { drop.releaseGlobally() }
        drop.clearContents()
        drop.setString(text, forType: .string)
        return drop
    }

    /// A point inside the first pill, a few characters into its label.
    private func insidePill(_ view: PastingTextView) throws -> NSPoint {
        let pill = view.tokenRanges[0]
        let rect = try XCTUnwrap(view.pillRects(for: NSRange(location: pill.location + 4, length: 1)).first)
        return view.convert(NSPoint(x: rect.midX, y: rect.midY), to: nil)
    }

    /// Fix round 1 item 5: a drop inside a chip lands after it, short or long; the chip stays whole and live.
    func testDropInsideAChipLandsAfterIt() throws {
        let view = makeView()
        paste(Self.longText, into: view)
        let point = try insidePill(view)
        var accepted = false
        grouped { accepted = view.performDragOperation(FakeDrop(pasteboard: dropBoard("zz"), location: point)) }
        XCTAssertTrue(accepted)
        XCTAssertEqual(view.string, Self.longLabel + "zz")
        grouped { accepted = view.performDragOperation(FakeDrop(pasteboard: dropBoard(Self.longText), location: point)) }
        XCTAssertTrue(accepted)
        XCTAssertEqual(view.string, Self.longLabel + "[Pasted text #2 +20 lines]zz")
        XCTAssertEqual(box.state.chips.liveNumbers(in: view.string), [1, 2])
    }

    /// Fix round 1 item 11: dragging a selection holding a chip within the field moves its label (not its text),
    /// and the chip stays live; ⌘Z puts it back.
    func testMovingAChipWithinTheFieldKeepsItsLabel() throws {
        let view = makeView()
        view.string = "ab "
        view.setSelectedRange(NSRange(location: 3, length: 0))
        paste(Self.longText, into: view)
        let chip = view.tokenRanges[0]
        view.setSelectedRange(chip)
        let start = view.convert(NSPoint(x: 1, y: 1), to: nil)
        let move = FakeDrop(pasteboard: dropBoard(Self.longText), location: start, source: view, mask: [.copy, .move])
        var accepted = false
        grouped { accepted = view.performDragOperation(move) }
        XCTAssertTrue(accepted)
        XCTAssertEqual(view.string, Self.longLabel + "ab ")
        XCTAssertEqual(box.state.chips.liveNumbers(in: view.string), [1])
        XCTAssertEqual(box.state.chips.expand(view.string), Self.longText + "ab ", "the label still carries its text")
        delegate.undo.undo()
        XCTAssertEqual(view.string, "ab " + Self.longLabel)
    }

    /// Fix round 1 item 6: the field's diff never cuts a surrogate pair, at either end.
    func testChangeKeepsSurrogatePairsWhole() {
        let prefix = PastingTextView.change(from: "a\u{1F600}]", to: "a\u{1F601}]")
        XCTAssertEqual(prefix.range, NSRange(location: 1, length: 2))
        XCTAssertEqual(prefix.replacement, "\u{1F601}")
        // U+1F600 and U+10600 share the low surrogate DE00: the common suffix must not take it.
        let suffix = PastingTextView.change(from: "a\u{1F600}", to: "a\u{10600}")
        XCTAssertEqual(suffix.range, NSRange(location: 1, length: 2))
        XCTAssertEqual(suffix.replacement, "\u{10600}")
        let family = "\u{1F468}\u{200D}\u{1F469}"
        let joined = PastingTextView.change(from: family + "x", to: family + "\u{200D}\u{1F467}x")
        XCTAssertEqual((("\(family)x" as NSString).replacingCharacters(in: joined.range, with: joined.replacement)),
                       family + "\u{200D}\u{1F467}x")
    }

    /// Fix round 2 item 1: the snap jumps a composed character at a time: a run of combining marks costs a fixed
    /// number of lookups however long it is, and the cut still lands on a boundary.
    func testChangeSnapsPastLongCombiningRunsInFewLookups() {
        func lookups(marks: Int) -> (count: Int, change: (range: NSRange, replacement: String)) {
            let tail = String(repeating: "\u{0301}", count: marks)
            PastingTextView.composedLookups = 0
            let change = PastingTextView.change(from: "x" + "e" + tail + "!", to: "x" + "a" + tail + "!")
            return (PastingTextView.composedLookups, change)
        }
        let short = lookups(marks: 10)
        let long = lookups(marks: 10_000)
        XCTAssertEqual(short.count, long.count, "lookups do not grow with the run")
        XCTAssertLessThanOrEqual(long.count, 8)
        XCTAssertEqual(long.change.range, NSRange(location: 1, length: 10_001), "the whole accented letter goes")
        XCTAssertEqual(long.change.replacement, "a" + String(repeating: "\u{0301}", count: 10_000))
        let family = "\u{1F468}\u{200D}\u{1F469}\u{200D}\u{1F467}"
        let swap = PastingTextView.change(from: "a" + family + "\u{0301}b", to: "a" + family + "\u{0302}b")
        XCTAssertEqual(swap.range.location, 1, "back to the start of the family cluster the marks attach to")
        XCTAssertEqual(("a\(family)\u{0301}b" as NSString).replacingCharacters(in: swap.range, with: swap.replacement),
                       "a" + family + "\u{0302}b")
    }

    /// Fix round 2 item 3: a selection of several ranges is not moved by hand (AppKit's own move takes it).
    func testMultiRangeSelectionIsNotMovedByHand() {
        let view = makeView()
        view.string = "ab cd ef"
        view.selectedRanges = [NSValue(range: NSRange(location: 0, length: 2)),
                               NSValue(range: NSRange(location: 6, length: 2))]
        XCTAssertFalse(view.moveSelection(to: 3))
        XCTAssertEqual(view.string, "ab cd ef")
        view.setSelectedRange(NSRange(location: 0, length: 2))
        var moved = false
        grouped { moved = view.moveSelection(to: 8) }
        XCTAssertTrue(moved, "one range still moves by hand")
        XCTAssertEqual(view.string, " cd efab")
    }

    func testPasteDuringMarkedTextKeepsLabelWhole() {
        let view = makeView()
        grouped {
            view.setMarkedText("か", selectedRange: NSRange(location: 1, length: 0),
                               replacementRange: NSRange(location: NSNotFound, length: 0))
        }
        XCTAssertTrue(view.hasMarkedText())
        paste(Self.longText, into: view)
        XCTAssertFalse(view.hasMarkedText())
        XCTAssertEqual(view.string, "か" + Self.longLabel)
        XCTAssertEqual(box.state.chips.liveNumbers(in: view.string), [1])
    }

    func testWorkchatLongPasteStaysModelToken() async {
        let view = makeView()
        view.delegate = nil // the token goes in on a later turn, outside any undo group this test could open
        var inline: [InlinePaste] = []
        view.onPasteData = { _, _ in true }
        view.onInlinePaste = { item in
            inline.append(item)
            return Self.longLabel
        }
        pasteboard.clearContents()
        pasteboard.setString(Self.longText, forType: .string)
        view.paste(nil)
        let done = await eventually { view.string == Self.longLabel }
        XCTAssertTrue(done)
        XCTAssertEqual(inline.count, 1)
        XCTAssertTrue(box.state.chips.payloads.isEmpty, "the Workchat's token, not a field chip")
    }

    // MARK: - Popover

    func testClickOpensTextChipPopover() throws {
        let view = makeView()
        paste(Self.longText, into: view)
        view.mouseDown(with: try mouse(.leftMouseDown, at: try center(of: view.tokenRanges[0], in: view), in: view))
        let content = try XCTUnwrap(popovers.first)
        XCTAssertEqual(content.kind, .text)
        XCTAssertEqual(content.title, "Pasted text #1")
        XCTAssertEqual(content.payload, Self.longText)
        XCTAssertEqual(content.sizeLine, "20 lines · 150 characters")
        XCTAssertNotNil(content.copy)
        XCTAssertNil(content.attach, "within the limit")
        XCTAssertNil(content.open)
    }

    func testPopoverSizeGroupsThousands() {
        XCTAssertEqual(ComposerChipPopoverContent.grouped(18_430), "18\u{202F}430")
        XCTAssertEqual(ComposerChipPopoverContent.grouped(999), "999")
        XCTAssertEqual(ComposerChipPopoverContent.grouped(1_000_000), "1\u{202F}000\u{202F}000")
    }

    func testPopoverCopyPutsTheTextOnThePasteboard() throws {
        let view = makeView()
        paste(Self.longText, into: view)
        view.showPopover(for: try XCTUnwrap(view.chipHits().first))
        pasteboard.clearContents()
        try XCTUnwrap(popovers.first?.copy)()
        XCTAssertEqual(pasteboard.string(forType: .string), Self.longText)
    }

    func testPopoverRemoveIsUndoable() throws {
        let view = makeView()
        paste(Self.longText, into: view)
        view.showPopover(for: try XCTUnwrap(view.chipHits().first))
        grouped { popovers[0].remove() }
        XCTAssertEqual(view.string, "")
        delegate.undo.undo()
        XCTAssertEqual(view.string, Self.longLabel)
        XCTAssertEqual(box.state.chips.liveNumbers(in: view.string), [1])
    }

    func testPopoverExpandReplacesLabelUndoably() throws {
        let view = makeView()
        paste(Self.longText, into: view)
        view.showPopover(for: try XCTUnwrap(view.chipHits().first))
        grouped { popovers[0].expand() }
        XCTAssertEqual(view.string, Self.longText)
        XCTAssertEqual(box.state.display, Self.longText)
        delegate.undo.undo()
        XCTAssertEqual(view.string, Self.longLabel)
        XCTAssertEqual(box.state.display, Self.longLabel)
        XCTAssertEqual(box.state.chips.liveNumbers(in: view.string), [1])
        delegate.undo.redo()
        XCTAssertEqual(view.string, Self.longText, "redo expands again")
    }

    /// Carry 2: an expand that takes another chip with it forgets that chip; its ⌘Z restores it in the same step.
    func testExpandUndoRestoresForgottenChips() throws {
        let view = makeView()
        paste(Self.longText, into: view)
        let second = (1...19).map { "item \($0)" }.joined(separator: "\n") + "\n" + Self.longLabel
        view.setSelectedRange(NSRange(location: (view.string as NSString).length, length: 0))
        paste(second, into: view)
        let secondLabel = "[Pasted text #2 +20 lines]"
        XCTAssertEqual(view.string, Self.longLabel + secondLabel)
        let hit = try XCTUnwrap(view.chipHits().first { $0.number == 2 })
        view.showPopover(for: hit)
        grouped { popovers[0].expand() }
        XCTAssertNil(box.state.chips.payloads[1], "chip 1 was taken along and forgotten")
        delegate.undo.undo()
        XCTAssertEqual(view.string, Self.longLabel + secondLabel)
        XCTAssertEqual(box.state.chips.liveNumbers(in: view.string), [1, 2])
        XCTAssertEqual(box.state.expandedText(), Self.longText + second)
    }

    func testWorkchatTextTokenGetsPopoverText() throws {
        let view = makeView()
        view.onInlinePaste = { _ in nil }
        view.livePastes = [1: .text]
        view.livePasteTexts = [1: Self.longText]
        view.string = Self.longLabel
        view.mouseDown(with: try mouse(.leftMouseDown, at: try center(of: view.tokenRanges[0], in: view), in: view))
        let content = try XCTUnwrap(popovers.first)
        XCTAssertEqual(content.payload, Self.longText)
        grouped { content.expand() }
        XCTAssertEqual(view.string, Self.longText)
    }

    /// Codex P2: a Workchat text whose own text holds another live token's label (`[Image #1]`) is not expanded:
    /// the label would then be in the draft twice, neither copy a token, and the model would drop the image the
    /// message carries. No Expand is offered, and an expand asked anyway changes nothing.
    func testWorkchatExpandNeverDoublesAnotherTokensLabel() throws {
        let view = makeView()
        view.onInlinePaste = { _ in nil }
        view.livePastes = [1: .image, 2: .text]
        let text = "look at [Image #1]\n" + Self.longText
        view.livePasteTexts = [2: text]
        let draft = "[Image #1] [Pasted text #2 +21 lines]"
        view.string = draft
        let hit = try XCTUnwrap(view.chipHits().first { $0.number == 2 })
        let content = view.popoverContent(for: hit)
        XCTAssertFalse(content.canExpand, "no Expand that would change what is sent")
        grouped { view.expandChip(2, inField: false) }
        XCTAssertEqual(view.string, draft)
        XCTAssertEqual(PasteTokens.liveNumbers(in: view.string, kinds: view.livePastes), [1, 2])
    }

    func testLinkChipHoverShowsAddress() throws {
        let view = makeView()
        paste(Self.link, into: view)
        let point = try center(of: view.tokenRanges[0], in: view)
        view.mouseMoved(with: try mouse(.mouseMoved, at: point, in: view))
        view.mouseMoved(with: try mouse(.mouseMoved, at: NSPoint(x: point.x + 1, y: point.y), in: view))
        XCTAssertEqual(popovers.count, 1, "moving within the chip keeps its popover")
        XCTAssertEqual(popovers.first?.kind, .link)
        XCTAssertEqual(popovers.first?.payload, Self.link)
        XCTAssertEqual(popovers.first?.title, "Link #1")
        XCTAssertNil(popovers.first?.copy)
    }

    /// Fix round 1 item 9: the pointer leaving a link chip closes its hover popover, and coming back opens it again.
    func testLinkChipHoverClosesOnLeaveAndReopens() throws {
        let view = makeView()
        var dismissed = 0
        view.dismissChipPopover = { dismissed += 1 }
        view.string = "ab "
        view.setSelectedRange(NSRange(location: 3, length: 0))
        paste(Self.link, into: view)
        let point = try center(of: view.tokenRanges[0], in: view)
        let off = try XCTUnwrap(view.pillRects(for: NSRange(location: 0, length: 1)).first)
        view.mouseMoved(with: try mouse(.mouseMoved, at: point, in: view))
        XCTAssertEqual(popovers.count, 1)
        XCTAssertNotNil(popovers[0].pointerLeft, "a hover-opened popover closes when the pointer leaves it")
        view.mouseMoved(with: try mouse(.mouseMoved, at: NSPoint(x: off.minX, y: off.midY), in: view))
        XCTAssertEqual(dismissed, 1, "off the chip: closed")
        XCTAssertNil(view.hoveredLink)
        view.mouseMoved(with: try mouse(.mouseMoved, at: point, in: view))
        XCTAssertEqual(popovers.count, 2, "back on the chip: open again")
        view.showPopover(for: try XCTUnwrap(view.chipHits().first))
        XCTAssertNil(popovers[2].pointerLeft, "a clicked one stays until closed")
    }

    /// Codex P3: the pointer leaving the field straight off a hovered link closes its popover, unless it went into
    /// the popover (whose own hover then closes it on the way out); a clicked one stays.
    func testLinkChipHoverClosesWhenThePointerLeavesTheField() throws {
        let view = makeView()
        var dismissed = 0
        view.dismissChipPopover = { dismissed += 1 }
        var intoPopover = false
        view.pointerInChipPopover = { _ in intoPopover }
        view.string = "ab "
        view.setSelectedRange(NSRange(location: 3, length: 0))
        paste(Self.link, into: view)
        let point = try center(of: view.tokenRanges[0], in: view)
        let outside = NSPoint(x: point.x, y: view.bounds.maxY + 40)
        func exit() throws -> NSEvent {
            try XCTUnwrap(NSEvent.enterExitEvent(with: .mouseExited, location: view.convert(outside, to: nil),
                                                 modifierFlags: [], timestamp: 0,
                                                 windowNumber: view.window?.windowNumber ?? 0, context: nil,
                                                 eventNumber: 0, trackingNumber: 0, userData: nil))
        }
        view.mouseMoved(with: try mouse(.mouseMoved, at: point, in: view))
        XCTAssertEqual(popovers.count, 1)
        intoPopover = true
        view.mouseExited(with: try exit())
        XCTAssertEqual(dismissed, 0, "into the popover: it stays")
        intoPopover = false
        view.mouseExited(with: try exit())
        XCTAssertEqual(dismissed, 1, "out of the field: closed")
        XCTAssertNil(view.hoveredLink)
        view.mouseDown(with: try mouse(.leftMouseDown, at: point, in: view))
        view.mouseExited(with: try exit())
        XCTAssertEqual(dismissed, 1, "a clicked popover stays")
    }

    /// Fix round 2 item 2: a clicked link chip's popover stays while the pointer moves, on the chip or off it.
    func testClickedLinkPopoverIgnoresHover() throws {
        let view = makeView()
        var dismissed = 0
        view.dismissChipPopover = { dismissed += 1 }
        view.string = "ab "
        view.setSelectedRange(NSRange(location: 3, length: 0))
        paste(Self.link, into: view)
        let point = try center(of: view.tokenRanges[0], in: view)
        view.mouseDown(with: try mouse(.leftMouseDown, at: point, in: view))
        XCTAssertEqual(popovers.count, 1)
        XCTAssertNil(popovers[0].pointerLeft)
        view.mouseMoved(with: try mouse(.mouseMoved, at: NSPoint(x: point.x + 1, y: point.y), in: view))
        let off = try XCTUnwrap(view.pillRects(for: NSRange(location: 0, length: 1)).first)
        view.mouseMoved(with: try mouse(.mouseMoved, at: NSPoint(x: off.minX, y: off.midY), in: view))
        XCTAssertEqual(popovers.count, 1, "no hover popover replaces it")
        XCTAssertEqual(dismissed, 0, "and leaving the chip does not close it")
        view.closeChipPopover()
        view.mouseMoved(with: try mouse(.mouseMoved, at: point, in: view))
        XCTAssertEqual(popovers.count, 2, "once it is closed, hover works again")
    }

    /// Fix round 3 item 1: a drag of a multi-range selection within the field is refused, so no drop point (a
    /// chip's middle included) splits a label or loses a chip's text.
    func testMultiRangeSelfDropIsRefused() throws {
        let view = makeView()
        view.string = "ab cd "
        view.setSelectedRange(NSRange(location: 6, length: 0))
        paste(Self.longText, into: view)
        let before = view.string
        view.selectedRanges = [NSValue(range: NSRange(location: 0, length: 1)),
                               NSValue(range: NSRange(location: 3, length: 1))]
        let into = try center(of: view.tokenRanges[0], in: view)
        let move = FakeDrop(pasteboard: dropBoard("a\nc"), location: view.convert(into, to: nil), source: view,
                            mask: [.copy, .move])
        var accepted = true
        grouped { accepted = view.performDragOperation(move) }
        XCTAssertFalse(accepted)
        XCTAssertEqual(view.string, before)
        XCTAssertEqual(box.state.chips.expand(view.string), "ab cd " + Self.longText)
    }

    /// #2833 M1: with no pill in the draft a multi-range move stays AppKit's drop (only pills make it unsafe).
    func testMultiRangeSelfDropWithoutChipsIsAppKits() throws {
        let view = makeView()
        view.string = "ab cd ef"
        view.selectedRanges = [NSValue(range: NSRange(location: 0, length: 1)),
                               NSValue(range: NSRange(location: 3, length: 1))]
        let end = try center(of: NSRange(location: 7, length: 1), in: view)
        let move = FakeDrop(pasteboard: dropBoard("a\nc"), location: view.convert(end, to: nil), source: view,
                            mask: [.copy, .move])
        XCTAssertNotEqual(view.draggingUpdated(move), [], "the drop is offered")
        var accepted = false
        grouped { accepted = view.performDragOperation(move) }
        XCTAssertTrue(accepted, "AppKit's drop, not a refusal")
        XCTAssertNotEqual(view.string, "ab cd ef")
    }

    /// #2833 M1: the multi-range move a draft with pills refuses shows no drop cursor either.
    func testMultiRangeSelfDropOverChipsShowsNoDropCursor() throws {
        let view = makeView()
        view.string = "ab cd "
        view.setSelectedRange(NSRange(location: 6, length: 0))
        paste(Self.longText, into: view)
        view.selectedRanges = [NSValue(range: NSRange(location: 0, length: 1)),
                               NSValue(range: NSRange(location: 3, length: 1))]
        let into = try center(of: view.tokenRanges[0], in: view)
        let move = FakeDrop(pasteboard: dropBoard("a\nc"), location: view.convert(into, to: nil), source: view,
                            mask: [.copy, .move])
        XCTAssertEqual(view.draggingUpdated(move), [])
    }

    /// Fix round 3 item 2: a click whose popover does not show (it was refused) leaves hover working.
    func testClickWhosePopoverDoesNotShowKeepsHover() throws {
        let view = makeView()
        view.string = "ab "
        view.setSelectedRange(NSRange(location: 3, length: 0))
        paste(Self.link, into: view)
        view.presentChipPopover = { content, _ in self.popovers.append(content); return false }
        let point = try center(of: view.tokenRanges[0], in: view)
        view.mouseDown(with: try mouse(.leftMouseDown, at: point, in: view))
        XCTAssertFalse(view.popoverFromClick, "nothing shown: nothing to protect from hover")
        view.presentChipPopover = { content, _ in self.popovers.append(content); return true }
        view.mouseMoved(with: try mouse(.mouseMoved, at: point, in: view))
        XCTAssertEqual(popovers.count, 2, "hover still opens the link's popover")
        XCTAssertNotNil(popovers.last?.pointerLeft)
    }

    /// Fix round 3 item 2: the popover anchors to the chip's visible part; a chip scrolled out of view opens none
    /// and leaves hover working.
    func testChipOutOfViewOpensNoPopover() throws {
        let view = makeView()
        var rects: [NSRect] = []
        view.presentChipPopover = { content, rect in self.popovers.append(content); rects.append(rect); return true }
        view.string = "ab "
        view.setSelectedRange(NSRange(location: 3, length: 0))
        paste(Self.link, into: view)
        let pill = try XCTUnwrap(view.pillRects(for: view.tokenRanges[0]).first)
        // The field sits in a clip that shows only the part left of the chip's middle.
        let clip = NSView(frame: NSRect(x: 0, y: 0, width: pill.midX, height: 200))
        clip.clipsToBounds = true
        let window = try XCTUnwrap(view.window)
        view.removeFromSuperview()
        clip.addSubview(view)
        window.contentView = clip
        clip.setFrameSize(NSSize(width: pill.midX, height: 200))  // the window sized it to its content
        view.showPopover(for: try XCTUnwrap(view.chipHits().first))
        XCTAssertEqual(popovers.count, 1)
        let anchor = try XCTUnwrap(rects.first)
        XCTAssertEqual(anchor.maxX, pill.midX, accuracy: 0.5, "anchored to the visible part")
        view.closeChipPopover()
        clip.setFrameSize(NSSize(width: pill.minX - 1, height: 200))
        view.showPopover(for: try XCTUnwrap(view.chipHits().first))
        XCTAssertEqual(popovers.count, 1, "no visible part: no popover")
        XCTAssertFalse(view.popoverFromClick, "and nothing for hover to wait on")
    }

    /// Fix round 1 item 9: any close of the real popover clears the hovered chip, so it opens again.
    func testPopoverHostCloseResetsHover() {
        let host = ComposerChipPopoverHost()
        var closed = 0
        host.onClose = { closed += 1 }
        host.close()
        XCTAssertEqual(closed, 0, "nothing open: nothing to report")
        let view = makeView()
        view.hoveredLink = 1
        view.presentChipPopover = nil
        view.chipPopover.onClose = { view.hoveredLink = nil }
        view.chipPopover.popoverDidClose(Notification(name: NSPopover.didCloseNotification, object: NSPopover()))
        XCTAssertEqual(view.hoveredLink, 1, "another popover's close is not ours")
        view.closeChipPopover()
        XCTAssertNil(view.hoveredLink)
    }

    /// Fix round 1 item 10: a long address is shown whole (scrolling past the preview height), not cut to 4 lines.
    func testLinkPopoverShowsTheWholeAddress() {
        func height(_ url: String) -> CGFloat {
            let content = ComposerChipPopoverContent(kind: .link, number: 1, payload: url, expand: {}, remove: {})
            return NSHostingView(rootView: ComposerChipPopover(content: content)).fittingSize.height
        }
        let short = height(Self.link)
        let long = height("https://example.com/" + String(repeating: "acme/", count: 60))
        XCTAssertGreaterThan(long, short + 40, "the address takes more than four lines")
        XCTAssertLessThanOrEqual(long, short + ComposerChipPopover.previewMaxHeight)
    }

    /// Fix round 1 item 3: ⌘Z of Remove on a Workchat token hands its text back to the model, and so does the ⌘Z
    /// after a redo.
    func testWorkchatTokenRemoveUndoRestoresItsText() throws {
        let view = makeView()
        var restored: [Int: String] = [:]
        var order: [String] = []
        view.onInlinePaste = { _ in nil }
        view.onRestorePaste = { number, text in
            order.append("restore with \(view.string.isEmpty ? "no label" : "label")")
            restored[number] = text
        }
        view.livePastes = [1: .text]
        view.livePasteTexts = [1: Self.longText]
        view.string = Self.longLabel
        view.showPopover(for: try XCTUnwrap(view.chipHits().first))
        grouped { popovers[0].remove() }
        XCTAssertEqual(view.string, "")
        XCTAssertTrue(restored.isEmpty)
        delegate.undo.undo()
        XCTAssertEqual(view.string, Self.longLabel)
        XCTAssertEqual(restored, [1: Self.longText])
        XCTAssertEqual(order, ["restore with label"], "the label is back before the model takes the text")
        restored = [:]
        delegate.undo.redo()
        XCTAssertEqual(view.string, "")
        delegate.undo.undo()
        XCTAssertEqual(restored, [1: Self.longText])
    }

    /// Fix round 1 item 3: the same for Expand to text on a Workchat token.
    func testWorkchatTokenExpandUndoRestoresItsText() throws {
        let view = makeView()
        var restored: [Int: String] = [:]
        view.onInlinePaste = { _ in nil }
        view.onRestorePaste = { restored[$0] = $1 }
        view.livePastes = [1: .text]
        view.livePasteTexts = [1: Self.longText]
        view.string = Self.longLabel
        view.showPopover(for: try XCTUnwrap(view.chipHits().first))
        grouped { popovers[0].expand() }
        XCTAssertEqual(view.string, Self.longText)
        delegate.undo.undo()
        XCTAssertEqual(view.string, Self.longLabel)
        XCTAssertEqual(restored, [1: Self.longText])
    }

    func testLinkChipOpenUsesInjectedOpener() throws {
        let view = makeView()
        var opened: [URL] = []
        view.openURL = OpenURLAction { url in
            opened.append(url)
            return .handled
        }
        paste(Self.link, into: view)
        view.showPopover(for: try XCTUnwrap(view.chipHits().first))
        try XCTUnwrap(popovers.first?.open)()
        XCTAssertEqual(opened, [try XCTUnwrap(URL(string: Self.link))])
    }

    func testOverLimitTextChipOffersAttach() throws {
        let view = makeView()
        var attached: [Int] = []
        view.onAttachChip = { attached.append($0) }
        paste(String(repeating: "x", count: ChatLimits.maxTextScalars + 10), into: view)
        view.showPopover(for: try XCTUnwrap(view.chipHits().first))
        try XCTUnwrap(popovers.first?.attach)()
        XCTAssertEqual(attached, [1])
    }

    /// The host says the message Send carries (a quote with it) is over: a chip that fits alone offers Attach.
    func testHostOverLimitOffersAttachOnAChipThatFitsAlone() throws {
        let view = makeView()
        var attached: [Int] = []
        view.onAttachChip = { attached.append($0) }
        paste(String(repeating: "x", count: ChatLimits.maxTextScalars - 10), into: view)
        view.showPopover(for: try XCTUnwrap(view.chipHits().first))
        XCTAssertNil(popovers.last?.attach, "no host verdict: the field text fits")
        view.hostOverLimit = true
        view.showPopover(for: try XCTUnwrap(view.chipHits().first))
        try XCTUnwrap(popovers.last?.attach)()
        XCTAssertEqual(attached, [1])
    }

    // MARK: - List keys

    private func coordinator(picker: ((ComposerPickerKey, String, Int) -> ComposerKeyResult)? = nil,
                             onSubmit: @escaping () -> Void = {}) -> ExpandingTextInput.Coordinator {
        let input = ExpandingTextInput(text: .constant(""), height: .constant(20), onPickerKey: picker, onSubmit: onSubmit)
        return input.makeCoordinator()
    }

    func testShiftEnterContinuesList() {
        let view = makeView()
        var sent = 0
        let coordinator = coordinator { sent += 1 }
        view.string = "- a"
        view.setSelectedRange(NSRange(location: 3, length: 0))
        coordinator.shiftDown = { true }
        grouped { XCTAssertTrue(coordinator.textView(view, doCommandBy: #selector(NSResponder.insertNewline(_:)))) }
        XCTAssertEqual(view.string, "- a\n- ")
        XCTAssertEqual(view.selectedRange(), NSRange(location: 6, length: 0))
        delegate.undo.undo()
        XCTAssertEqual(view.string, "- a")
        coordinator.shiftDown = { false }
        XCTAssertTrue(coordinator.textView(view, doCommandBy: #selector(NSResponder.insertNewline(_:))))
        XCTAssertEqual(sent, 1, "Enter still sends")
        XCTAssertEqual(view.string, "- a")
    }

    func testTabIndentsListLineButNotWithPicker() {
        let view = makeView()
        view.string = "- a"
        view.setSelectedRange(NSRange(location: 3, length: 0))
        var pickerOpen = true
        let picker: (ComposerPickerKey, String, Int) -> ComposerKeyResult = { key, _, _ in
            ComposerKeyResult(consumed: pickerOpen && key == .accept, edit: nil)
        }
        let coordinator = coordinator(picker: picker)
        XCTAssertTrue(coordinator.textView(view, doCommandBy: #selector(NSResponder.insertTab(_:))))
        XCTAssertEqual(view.string, "- a", "the open picker took Tab")
        pickerOpen = false
        grouped { XCTAssertTrue(coordinator.textView(view, doCommandBy: #selector(NSResponder.insertTab(_:)))) }
        XCTAssertEqual(view.string, "  - a")
        grouped { XCTAssertTrue(coordinator.textView(view, doCommandBy: #selector(NSResponder.insertBacktab(_:)))) }
        XCTAssertEqual(view.string, "- a")
        view.string = "plain"
        XCTAssertFalse(coordinator.textView(view, doCommandBy: #selector(NSResponder.insertTab(_:))),
                       "off a list line Tab is the stock key")
    }
}

/// A text drag from outside the field, at `location` (window coordinates).
private final class FakeDrop: NSObject, NSDraggingInfo {
    let draggingPasteboard: NSPasteboard
    let draggingLocation: NSPoint
    let draggingSource: Any?
    let draggingSourceOperationMask: NSDragOperation

    init(pasteboard: NSPasteboard, location: NSPoint, source: Any? = nil, mask: NSDragOperation = .copy) {
        draggingPasteboard = pasteboard
        draggingLocation = location
        draggingSource = source
        draggingSourceOperationMask = mask
    }

    var draggingDestinationWindow: NSWindow? { nil }
    var draggedImageLocation: NSPoint { .zero }
    var draggedImage: NSImage? { nil }
    var draggingSequenceNumber: Int { 1 }
    var draggingFormation: NSDraggingFormation {
        get { .default }
        set { _ = newValue }
    }
    var animatesToDestination: Bool {
        get { false }
        set { _ = newValue }
    }
    var numberOfValidItemsForDrop: Int {
        get { 1 }
        set { _ = newValue }
    }
    var springLoadingHighlight: NSSpringLoadingHighlight { .none }

    func slideDraggedImage(to screenPoint: NSPoint) {}
    func enumerateDraggingItems(
        options enumOpts: NSDraggingItemEnumerationOptions = [],
        for view: NSView?,
        classes classArray: [AnyClass],
        searchOptions: [NSPasteboard.ReadingOptionKey: Any] = [:],
        using block: (NSDraggingItem, Int, UnsafeMutablePointer<ObjCBool>) -> Void
    ) {}
    func resetSpringLoading() {}
}
