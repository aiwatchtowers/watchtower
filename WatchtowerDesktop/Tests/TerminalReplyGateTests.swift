import AppKit
@testable import SwiftTerm
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// SwiftTerm 1.99 delivers a terminal's own replies on a later main-queue
/// turn, and resizes the grid after `setFrameSize` in a live window resize.
@MainActor
final class TerminalReplyGateTests: XCTestCase {
    private var sent: [(text: String, owner: Bool)] = []

    private func makeView() -> PalettedTerminalView {
        let view = PalettedTerminalView(frame: NSRect(x: 0, y: 0, width: 400, height: 300))
        view.hostInput = { [weak self] bytes, owner in
            self?.sent.append((String(bytes: bytes, encoding: .utf8) ?? "", owner))
        }
        return view
    }

    private func ask(_ view: PalettedTerminalView) {
        view.feed(byteArray: Array("\u{1B}[c".utf8)[...])
    }

    func testAReplyIsSentAndIsNotTheOwners() async {
        let view = makeView()
        ask(view)
        await drainMainQueueTurn()
        XCTAssertEqual(sent.map(\.owner), [false])
        XCTAssertTrue(sent.first?.text.hasPrefix("\u{1B}[?") == true, "\(sent)")
    }

    /// The replay's end turns dropping off in the same turn as its last
    /// bytes: the replies those bytes caused stay dropped.
    func testAReplayReplyStaysDroppedOnceDroppingEnds() async {
        let view = makeView()
        view.dropsTerminalReplies = true
        ask(view)
        view.dropsTerminalReplies = false
        await drainMainQueueTurn()
        XCTAssertTrue(sent.isEmpty, "\(sent)")

        ask(view)
        await drainMainQueueTurn()
        XCTAssertEqual(sent.count, 1, "a live query is answered again")
    }

    /// The connection drops and a reattach begins while a reply is on its
    /// way: it belongs to the earlier attachment, even if the replay is over
    /// by the time it arrives.
    func testAReplyFromBeforeAReattachIsDropped() async {
        let view = makeView()
        ask(view)
        view.dropsTerminalReplies = true
        view.dropsTerminalReplies = false
        await drainMainQueueTurn()
        XCTAssertTrue(sent.isEmpty, "\(sent)")
    }

    /// The owner's keys typed while a reply is on its way stay the owner's.
    func testAKeystrokeBesideAPendingReplyIsTheOwners() async {
        let view = makeView()
        ask(view)
        view.send(txt: "x")
        await drainMainQueueTurn()
        XCTAssertEqual(sent.map(\.owner), [true, false])
        XCTAssertEqual(sent.first?.text, "x")
    }

    /// A view whose Paste reads a pasteboard of the test's own.
    private func makeView(pasting text: String) -> PalettedTerminalView {
        let view = makeView()
        let pasteboard = NSPasteboard.withUniqueName()
        addTeardownBlock { pasteboard.releaseGlobally() }
        pasteboard.clearContents()
        XCTAssertTrue(pasteboard.setString(text, forType: .string))
        view.selectionPasteboard = pasteboard
        return view
    }

    /// PROJ-12: a paste is the owner's draft. SwiftTerm 1.99 sends it down the
    /// path of the terminal's replies. It keeps its place before the next key.
    func testAPasteIsTheOwnersAndKeepsItsOrder() async {
        let view = makeView(pasting: "half a line")
        var reported: [[UInt8]] = []
        view.onOwnerInput = { reported.append($0) }
        view.paste(self)
        view.send(txt: "x")
        await drainMainQueueTurn()
        XCTAssertEqual(sent.map(\.text), ["half a line", "x"])
        XCTAssertEqual(sent.map(\.owner), [true, true])
        XCTAssertEqual(reported.count, 2)
    }

    /// A replay drops the terminal's replies, never what the owner pastes.
    func testAPasteDuringAReplayIsNotDropped() async {
        let view = makeView(pasting: "kept")
        view.dropsTerminalReplies = true
        view.paste(self)
        view.dropsTerminalReplies = false
        await drainMainQueueTurn()
        XCTAssertEqual(sent.map(\.text), ["kept"])
        XCTAssertEqual(sent.map(\.owner), [true])
    }

    /// A program with bracketed paste gets the markers with the text, once.
    func testABracketedPasteIsTheOwnersWithItsMarkers() async {
        let view = makeView(pasting: "a\nb")
        view.feed(byteArray: Array("\u{1B}[?2004h".utf8)[...])
        view.paste(self)
        await drainMainQueueTurn()
        let text = sent.map(\.text).joined()
        XCTAssertTrue(text.hasPrefix("\u{1B}[200~a") && text.hasSuffix("b\u{1B}[201~"), text.debugDescription)
        XCTAssertEqual(sent.map(\.owner), [true])
    }

    /// SwiftTerm refuses several lines without bracketed paste at first, then
    /// sends them: they go once.
    func testAPasteOfSeveralLinesIsSentOnce() async {
        let view = makeView(pasting: "a\nb")
        view.paste(self)
        await drainMainQueueTurn()
        XCTAssertEqual(sent.map(\.text), ["a\rb"])
        XCTAssertEqual(sent.map(\.owner), [true])
    }

    /// The reply after a paste is a reply again.
    func testAReplyAfterAPasteIsNotTheOwners() async {
        let view = makeView(pasting: "a")
        view.paste(self)
        ask(view)
        await drainMainQueueTurn()
        XCTAssertEqual(sent.map(\.owner), [true, false])
    }

    /// A grid resized outside `setFrameSize` (SwiftTerm's live resize) is
    /// reported too, and once.
    func testAGridResizedAfterSetFrameSizeReachesTheHost() {
        let view = makeView()
        var sizes: [[Int]] = []
        view.hostResize = { sizes.append([$0, $1]) }
        let grid = view.terminalDimensions
        view.resize(cols: grid.cols - 3, rows: grid.rows - 2)
        XCTAssertEqual(sizes, [[grid.cols - 3, grid.rows - 2]])
        view.resize(cols: grid.cols - 3, rows: grid.rows - 2)
        XCTAssertEqual(sizes.count, 1, "an unchanged grid sends nothing")
    }

    func testAWideCharacterKeepsTheColumnsAfterIt() {
        let spill = TerminalPathLinks.wideSpill
        XCTAssertEqual(PalettedTerminalView.cellText("a漢b", cellWidths: [1, 2, 0, 1], cols: 6), "a漢\(spill)b  ")
        XCTAssertEqual(PalettedTerminalView.cellText("", cellWidths: [], cols: 3), "   ")
    }
}
