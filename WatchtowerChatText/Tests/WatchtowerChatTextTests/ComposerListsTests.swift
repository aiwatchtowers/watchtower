import XCTest
@testable import WatchtowerChatText

/// List editing in the composer (#2833 §4.1, D9). Offsets are UTF-16; `caret(n)` is an empty selection at `n`.
final class ComposerListsTests: XCTestCase {
    private func caret(_ location: Int) -> NSRange { NSRange(location: location, length: 0) }

    private func newline(_ text: String, at location: Int) -> ComposerTextEdit? {
        ComposerLists.newline(text: text, selection: caret(location))
    }

    private func end(_ text: String) -> Int { (text as NSString).length }

    func testDashContinues() {
        XCTAssertEqual(ComposerLists.newline(text: "- a", selection: NSRange(location: 3, length: 0)),
                       .init(text: "- a\n- ", selection: NSRange(location: 6, length: 0)))
    }

    func testEveryMarker() {
        XCTAssertEqual(newline("* a", at: 3), .init(text: "* a\n* ", selection: caret(6)))
        XCTAssertEqual(newline("• a", at: 3), .init(text: "• a\n• ", selection: caret(6)))
        XCTAssertEqual(newline("1. a", at: 4), .init(text: "1. a\n2. ", selection: caret(8)))
        XCTAssertEqual(newline("3) a", at: 4), .init(text: "3) a\n4) ", selection: caret(8)))
        XCTAssertEqual(newline("9. a", at: 4), .init(text: "9. a\n10. ", selection: caret(9)))
        XCTAssertEqual(newline("- [x] a", at: 7), .init(text: "- [x] a\n- [ ] ", selection: caret(14)))
        XCTAssertEqual(newline("- [ ] a", at: 7), .init(text: "- [ ] a\n- [ ] ", selection: caret(14)))
    }

    func testIndentKept() {
        XCTAssertEqual(newline("  - a", at: 5), .init(text: "  - a\n  - ", selection: caret(10)))
    }

    func testNonASCIIOffsets() {
        let text = "x\n- привет 👋"
        XCTAssertEqual(newline(text, at: end(text)), .init(text: text + "\n- ", selection: caret(end(text) + 3)))
        XCTAssertEqual(newline("- 👋b", at: 4), .init(text: "- 👋\n- b", selection: caret(7)))
    }

    func testSplitsAtTheCaret() {
        XCTAssertEqual(newline("- ab", at: 3), .init(text: "- a\n- b", selection: caret(6)))
    }

    func testEmptyItemRemovesMarker() {
        XCTAssertEqual(newline("- a\n- ", at: 6), .init(text: "- a\n", selection: caret(4)))
        XCTAssertEqual(newline("- a\n  - [ ] ", at: 12), .init(text: "- a\n", selection: caret(4)))
    }

    func testNoMarkerReturnsNil() {
        XCTAssertNil(ComposerLists.newline(text: "a", selection: NSRange(location: 1, length: 0)))
        XCTAssertNil(newline("-a", at: 2))
        XCTAssertNil(newline("- a", at: 1), "a caret inside the marker is a plain newline")
        XCTAssertNil(newline("- a\nb", at: 5))
    }

    func testSelectionReplacedFirst() {
        XCTAssertEqual(ComposerLists.newline(text: "- abc", selection: NSRange(location: 3, length: 2)),
                       .init(text: "- a\n- ", selection: caret(6)))
    }

    func testIndentOutdent() {
        XCTAssertEqual(ComposerLists.indent(text: "- a", selection: caret(3)), .init(text: "  - a", selection: caret(5)))
        XCTAssertEqual(ComposerLists.outdent(text: "x\n  - a", selection: caret(7)), .init(text: "x\n- a", selection: caret(5)))
        XCTAssertEqual(ComposerLists.outdent(text: "  - a", selection: caret(1)), .init(text: "- a", selection: caret(0)))
        XCTAssertNil(ComposerLists.outdent(text: "- a", selection: caret(3)))
        XCTAssertNil(ComposerLists.indent(text: "a", selection: caret(1)))
        XCTAssertNil(ComposerLists.outdent(text: "  a", selection: caret(3)))
    }

    func testIndentKeepsTheSelectionInsideTheText() {
        let text = "  8. a\n10. b"
        let edit = ComposerLists.outdent(text: text, selection: NSRange(location: 4, length: end(text) - 4))
        XCTAssertEqual(edit, .init(text: "8. a\n9. b", selection: NSRange(location: 2, length: 7)))
    }

    func testSelectionEndAtALineStartStaysThere() {
        XCTAssertEqual(ComposerLists.outdent(text: "  9. a\n1. b", selection: NSRange(location: 5, length: 2)),
                       .init(text: "9. a\n10. b", selection: NSRange(location: 3, length: 2)))
    }

    func testCaretAtTheLineStartMovesWithTheIndent() {
        XCTAssertEqual(ComposerLists.indent(text: "- a", selection: caret(0)), .init(text: "  - a", selection: caret(2)))
        XCTAssertEqual(ComposerLists.indent(text: "x\n- a", selection: caret(2)),
                       .init(text: "x\n  - a", selection: caret(4)))
        XCTAssertEqual(ComposerLists.indent(text: "- a", selection: NSRange(location: 0, length: 3)),
                       .init(text: "  - a", selection: NSRange(location: 2, length: 3)), "a selection start moves too")
    }

    func testCRLFLineEnds() {
        XCTAssertEqual(newline("- a\r\n- \r\nb", at: 7), .init(text: "- a\r\n\r\nb", selection: caret(5)))
        XCTAssertEqual(newline("- a\r\nb", at: 3), .init(text: "- a\n- \r\nb", selection: caret(6)))
        XCTAssertEqual(newline("1. a\r\n2. b\r\n", at: 4), .init(text: "1. a\n2. \r\n3. b\r\n", selection: caret(8)))
    }

    func testRenumberAfterInsert() {
        XCTAssertEqual(newline("1. a\n2. b", at: 4), .init(text: "1. a\n2. \n3. b", selection: caret(8)))
    }

    func testRenumberKeepsEachItemsDelimiter() {
        XCTAssertEqual(newline("1. a\n2) b\n3. c", at: 4), .init(text: "1. a\n2. \n3) b\n4. c", selection: caret(8)))
    }

    func testRenumberAfterIndentAndOutdent() {
        XCTAssertEqual(ComposerLists.indent(text: "1. a\n1. b\n  7. c", selection: caret(9)),
                       .init(text: "1. a\n  1. b\n  2. c", selection: caret(11)))
        XCTAssertEqual(ComposerLists.outdent(text: "1. a\n  2. b\n7. c", selection: caret(11)),
                       .init(text: "1. a\n2. b\n3. c", selection: caret(9)))
    }

    func testRenumberAfterEmptiedItem() {
        // The emptied item leaves the list: the items after it take its number.
        XCTAssertEqual(newline("1. a\n2. \n3. b\n4. c", at: 8), .init(text: "1. a\n\n2. b\n3. c", selection: caret(5)))
    }

    func testRenumberSkipsDeeperLines() {
        XCTAssertEqual(newline("1. a\n  - x\n2. b", at: 4), .init(text: "1. a\n2. \n  - x\n3. b", selection: caret(8)))
    }

    func testRenumberStopsAtBlankLine() {
        XCTAssertEqual(newline("1. a\n2. b\n\n5. c", at: 4), .init(text: "1. a\n2. \n3. b\n\n5. c", selection: caret(8)))
    }

    func testRenumberStopsAtAShallowerOrOtherLine() {
        XCTAssertEqual(newline("  1. a\n  2. b\n- c\n  9. d", at: 6),
                       .init(text: "  1. a\n  2. \n  3. b\n- c\n  9. d", selection: caret(12)))
        XCTAssertEqual(newline("1. a\n2. b\n- c\n9. d", at: 4), .init(text: "1. a\n2. \n3. b\n- c\n9. d", selection: caret(8)))
    }
}
