import AppKit
import XCTest
@testable import WatchtowerDesktop
@testable import WatchtowerCore

/// #2466: the Workchat live line's spinner word comes off the live screen's
/// rows; while the owner has scrolled back there is none (the word kept for
/// the turn stays, `SpinnerVerbMemory`).
@MainActor
final class TerminalSpinnerVerbTests: XCTestCase {
    private func view(_ output: String) -> PalettedTerminalView {
        let view = PalettedTerminalView(frame: NSRect(x: 0, y: 0, width: 400, height: 300))
        view.feedOutput(Array(output.utf8)[...])
        return view
    }

    func testScreenRowsGiveTheSpinnerWordAndNoneWhenScrolledBack() {
        let history = (1...80).map { "line \($0)\r\n" }.joined()
        let view = view(history + "✻ Pondering… (12s · esc to interrupt)\r\n\r\n───────\r\n> \r\n───────")

        XCTAssertEqual(view.screenRowsText().flatMap(ClaudeSpinnerVerb.verb(in:)), "Pondering…")
        view.scrollUp(lines: 10)
        XCTAssertNil(view.screenRowsText(), "scrolled back: the shown rows are history")
        view.scroll(toPosition: 1)
        XCTAssertEqual(view.screenRowsText().flatMap(ClaudeSpinnerVerb.verb(in:)), "Pondering…")
    }

    /// A program that moves the cursor over a column (`ESC [ C`) instead of
    /// writing a space leaves a never-written cell: it reads as a space.
    func testSkippedColumnsReadAsSpaces() {
        let view = view("✻\u{1b}[CPondering…\u{1b}[C(12s\u{1b}[C·\u{1b}[Cesc to interrupt)\r\n")
        XCTAssertEqual(view.screenRowsText()?.first, "✻ Pondering… (12s · esc to interrupt)")
        XCTAssertEqual(view.screenRowsText().flatMap(ClaudeSpinnerVerb.verb(in:)), "Pondering…")
    }

    /// A wide character's continuation cell adds nothing to the text.
    func testWideCharactersReadOnce() {
        let view = view("✻ 思考中… (3s · esc to interrupt)\r\n")
        XCTAssertEqual(view.screenRowsText()?.first, "✻ 思考中… (3s · esc to interrupt)")
        XCTAssertEqual(view.screenRowsText().flatMap(ClaudeSpinnerVerb.verb(in:)), "思考中…")
    }

    func testCodexStatusLineGivesNoWord() {
        let view = view("• Working (3s • esc to interrupt)\r\n› ")
        XCTAssertNotNil(view.screenRowsText())
        XCTAssertNil(view.screenRowsText().flatMap(ClaudeSpinnerVerb.verb(in:)))
    }
}
