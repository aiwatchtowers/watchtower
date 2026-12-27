import AppKit
import SwiftTerm
import XCTest
@testable import WatchtowerDesktop

/// Board #1271: a selection survives the session's streaming output while
/// its own text does not change.
@MainActor
final class TerminalSelectionTests: XCTestCase {
    private func makeTerminal() -> PalettedTerminalView {
        PalettedTerminalView(frame: NSRect(x: 0, y: 0, width: 400, height: 300))
    }

    private func bytes(_ text: String) -> ArraySlice<UInt8> { Array(text.utf8)[...] }

    /// A selection never shows text other than what the owner selected: it goes
    /// when a selected row changes (SwiftTerm 1.99's own rule, ask #3135).
    func testSelectionClearsWhenItsTextChanges() {
        let terminal = selectedFirstRow()
        terminal.feed(byteArray: bytes("\u{1b}[H\u{1b}[2Kother text\u{1b}[3;1H"))
        XCTAssertFalse(terminal.selectionActive)
    }

    /// Select All covers the row the program is about to write on.
    func testSelectAllClearsOnTheNextOutput() {
        let terminal = makeTerminal()
        terminal.feed(byteArray: bytes("first line\r\nsecond line\r\n"))
        terminal.selectAll()
        XCTAssertTrue(terminal.selectionActive)

        terminal.feed(byteArray: bytes("\r\u{1b}[2K⠋ Working… (3s)\r\nmore\r\n"))
        XCTAssertFalse(terminal.selectionActive)
    }

    /// Rows above the program's own status line: its redraws leave them be.
    func testSelectionOfUntouchedRowsSurvivesARedrawBelow() {
        let terminal = selectedFirstRow()
        for second in 1...5 {
            terminal.feed(byteArray: bytes("\r\u{1b}[2K⠋ Working… (\(second)s)"))
        }
        XCTAssertTrue(terminal.selectionActive)
        XCTAssertEqual(terminal.getSelection(), "first line")
    }

    func testSelectionFollowsItsRowIntoTheScrollback() {
        let terminal = selectedFirstRow()
        for line in 0..<(terminal.terminalDimensions.rows * 2) {
            terminal.feed(byteArray: bytes("line \(line)\r\n"))
        }
        XCTAssertTrue(terminal.selectionActive)
        XCTAssertEqual(terminal.getSelection(), "first line")
    }

    /// A full-screen program repaints rows with the text they already hold.
    func testSelectionSurvivesARepaintWithTheSameText() {
        let terminal = selectedFirstRow()
        terminal.feed(byteArray: bytes("\u{1b}[H\u{1b}[2Kfirst line\u{1b}[3;1H"))
        XCTAssertTrue(terminal.selectionActive)
        XCTAssertEqual(terminal.getSelection(), "first line")
    }

    private func selectedFirstRow() -> PalettedTerminalView {
        let terminal = makeTerminal()
        terminal.feed(byteArray: bytes("first line\r\nsecond line\r\n"))
        terminal.setSelectionRange(start: Position(col: 0, row: 0), end: Position(col: 10, row: 0))
        XCTAssertEqual(terminal.getSelection(), "first line")
        return terminal
    }

    /// A program that tracks the mouse follows the same rule.
    func testSelectionOfUntouchedRowsSurvivesWhileTheProgramTracksTheMouse() {
        let terminal = makeTerminal()
        terminal.feed(byteArray: bytes("\u{1b}[?1000hfirst line\r\nsecond line\r\n"))
        terminal.setSelectionRange(start: Position(col: 0, row: 0), end: Position(col: 10, row: 0))
        terminal.feed(byteArray: bytes("more\r\n"))
        XCTAssertTrue(terminal.selectionActive)
        XCTAssertEqual(terminal.getSelection(), "first line")
    }
}
