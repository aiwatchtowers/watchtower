import AppKit
import XCTest
@testable import WatchtowerDesktop
@testable import WatchtowerCore

/// #2466: the Workchat live line's spinner word comes off the live screen's
/// rows; while the owner has scrolled back there is none (the word kept for
/// the turn stays, `SpinnerVerbMemory`).
@MainActor
final class TerminalSpinnerVerbTests: XCTestCase {
    func testScreenRowsGiveTheSpinnerWordAndNoneWhenScrolledBack() {
        let view = PalettedTerminalView(frame: NSRect(x: 0, y: 0, width: 400, height: 300))
        let history = (1...80).map { "line \($0)\r\n" }.joined()
        view.feedOutput(Array((history + "✻ Pondering… (12s · esc to interrupt)\r\n> ").utf8)[...])

        XCTAssertEqual(view.screenRowsText().flatMap(ClaudeSpinnerVerb.verb(in:)), "Pondering…")
        view.scrollUp(lines: 10)
        XCTAssertNil(view.screenRowsText(), "scrolled back: the shown rows are history")
        view.scroll(toPosition: 1)
        XCTAssertEqual(view.screenRowsText().flatMap(ClaudeSpinnerVerb.verb(in:)), "Pondering…")
    }

    func testCodexStatusLineGivesNoWord() {
        let view = PalettedTerminalView(frame: NSRect(x: 0, y: 0, width: 400, height: 300))
        view.feedOutput(Array("• Working (3s • esc to interrupt)\r\n› ".utf8)[...])
        XCTAssertNotNil(view.screenRowsText())
        XCTAssertNil(view.screenRowsText().flatMap(ClaudeSpinnerVerb.verb(in:)))
    }
}
