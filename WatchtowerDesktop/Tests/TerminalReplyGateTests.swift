import AppKit
import SwiftTerm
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
