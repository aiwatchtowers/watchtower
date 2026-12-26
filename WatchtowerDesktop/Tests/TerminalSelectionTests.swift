import AppKit
import SwiftTerm
import XCTest
@testable import WatchtowerDesktop

/// Board #1271: a selection survives the session's streaming output while
/// the program has not asked for the mouse; mouse reporting follows the
/// program's mouse mode.
@MainActor
final class TerminalSelectionTests: XCTestCase {
    private func makeTerminal() -> PalettedTerminalView {
        PalettedTerminalView(frame: NSRect(x: 0, y: 0, width: 400, height: 300))
    }

    private func bytes(_ text: String) -> ArraySlice<UInt8> { Array(text.utf8)[...] }

    func testMouseReportingOffUntilTheProgramAsks() {
        let terminal = makeTerminal()
        XCTAssertFalse(terminal.allowMouseReporting)

        terminal.feedOutput(bytes("\u{1b}[?1000h"))
        XCTAssertTrue(terminal.allowMouseReporting)

        terminal.feedOutput(bytes("\u{1b}[?1000l"))
        XCTAssertFalse(terminal.allowMouseReporting)
    }

    /// A selection never shows text other than what the owner selected: it goes
    /// when a selected row changes (SwiftTerm 1.99's own rule, ask #3135).
    func testSelectionClearsWhenItsTextChanges() {
        let terminal = selectedFirstRow()
        terminal.feedOutput(bytes("\u{1b}[H\u{1b}[2Kother text\u{1b}[3;1H"))
        XCTAssertFalse(terminal.selectionActive)
    }

    /// Select All covers the row the program is about to write on.
    func testSelectAllClearsOnTheNextOutput() {
        let terminal = makeTerminal()
        terminal.feedOutput(bytes("first line\r\nsecond line\r\n"))
        terminal.selectAll()
        XCTAssertTrue(terminal.selectionActive)

        terminal.feedOutput(bytes("\r\u{1b}[2K⠋ Working… (3s)\r\nmore\r\n"))
        XCTAssertFalse(terminal.selectionActive)
    }

    /// Rows above the program's own status line: its redraws leave them be.
    func testSelectionOfUntouchedRowsSurvivesARedrawBelow() {
        let terminal = selectedFirstRow()
        for second in 1...5 {
            terminal.feedOutput(bytes("\r\u{1b}[2K⠋ Working… (\(second)s)"))
        }
        XCTAssertTrue(terminal.selectionActive)
        XCTAssertEqual(terminal.getSelection(), "first line")
    }

    func testSelectionFollowsItsRowIntoTheScrollback() {
        let terminal = selectedFirstRow()
        for line in 0..<(terminal.terminalDimensions.rows * 2) {
            terminal.feedOutput(bytes("line \(line)\r\n"))
        }
        XCTAssertTrue(terminal.selectionActive)
        XCTAssertEqual(terminal.getSelection(), "first line")
    }

    /// A full-screen program repaints rows with the text they already hold.
    func testSelectionSurvivesARepaintWithTheSameText() {
        let terminal = selectedFirstRow()
        terminal.feedOutput(bytes("\u{1b}[H\u{1b}[2Kfirst line\u{1b}[3;1H"))
        XCTAssertTrue(terminal.selectionActive)
        XCTAssertEqual(terminal.getSelection(), "first line")
    }

    private func selectedFirstRow() -> PalettedTerminalView {
        let terminal = makeTerminal()
        terminal.feedOutput(bytes("first line\r\nsecond line\r\n"))
        terminal.setSelectionRange(start: Position(col: 0, row: 0), end: Position(col: 10, row: 0))
        XCTAssertEqual(terminal.getSelection(), "first line")
        return terminal
    }

    /// The program owns the mouse: SwiftTerm's own clearing stays.
    func testSelectionClearsWhileTheProgramTracksTheMouse() {
        let terminal = makeTerminal()
        terminal.feedOutput(bytes("\u{1b}[?1000htext\r\n"))
        terminal.selectAll()
        terminal.feedOutput(bytes("more\r\n"))
        XCTAssertFalse(terminal.selectionActive)
    }
}
