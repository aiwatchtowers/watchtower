import WatchtowerChatText
@testable import WatchtowerCore
import WatchtowerTestSupport
import XCTest

/// What "Show changes" compares and how it says it.
final class ArtifactDiffTests: XCTestCase {
    private typealias Line = ArtifactDiff.Line

    private func words(_ line: Line) -> [String] {
        let characters = Array(line.text)
        return line.changed.map { String(characters[$0]) }
    }

    private func signs(_ lines: [Line]) -> [String] {
        lines.map { ArtifactDiffPresentation.sign($0.kind) + $0.text }
    }

    func testEqualTextsHaveOnlySameLines() {
        let lines = ArtifactDiff.lines(old: "One\n\nTwo", new: "One\n\nTwo")
        XCTAssertEqual(lines, ["One", "", "Two"].map { Line(kind: .same, text: $0) })
    }

    func testAnEmptyTextOnEitherSide() {
        XCTAssertEqual(signs(ArtifactDiff.lines(old: "", new: "One\nTwo\n")), ["+One", "+Two"])
        XCTAssertEqual(signs(ArtifactDiff.lines(old: "One", new: "")), ["−One"])
        XCTAssertEqual(ArtifactDiff.lines(old: "", new: ""), [])
    }

    func testOnlyTheChangedWordIsMarked() {
        let lines = ArtifactDiff.lines(old: "# Plan\nWe ship in May now\nEnd", new: "# Plan\nWe ship in June now\nEnd")
        XCTAssertEqual(signs(lines), [" # Plan", "−We ship in May now", "+We ship in June now", " End"])
        XCTAssertEqual(lines.map(words), [[], ["May"], ["June"], []])
        XCTAssertEqual(ArtifactDiffPresentation.runs(lines[1]).map(\.text), ["We ship in ", "May", " now"])
    }

    /// Lines with no word in common are two other lines.
    func testUnrelatedLinesAreMarkedWhole() {
        let lines = ArtifactDiff.lines(old: "Alpha beta", new: "Gamma delta")
        XCTAssertEqual(signs(lines), ["−Alpha beta", "+Gamma delta"])
        XCTAssertEqual(lines.map(\.changed), [[], []])
    }

    /// A removed run is paired with the added run after it by position; what is left over is whole.
    func testRunsArePairedByPosition() {
        let lines = ArtifactDiff.lines(old: "a 1\nb 1\nc 1\nend", new: "a 2\nb 2\nend")
        XCTAssertEqual(signs(lines), ["−a 1", "−b 1", "−c 1", "+a 2", "+b 2", " end"])
        XCTAssertEqual(lines.map(words), [["1"], ["1"], [], ["2"], ["2"], []])
    }

    func testRepeatedLinesAndAMovedLine() {
        XCTAssertEqual(signs(ArtifactDiff.lines(old: "x\nx\ny\nx", new: "x\ny\nx\nx")).filter { !$0.hasPrefix(" ") }.count, 2)
        let moved = ArtifactDiff.lines(old: "one\ntwo\nthree\nfour", new: "two\nthree\none\nfour")
        XCTAssertEqual(signs(moved), ["−one", " two", " three", "+one", " four"])
    }

    /// The fewest changed lines, also where the lines that stay repeat and the one that moved does not.
    func testRepeatedLinesStayAndTheOneThatMovedIsMarked() {
        XCTAssertEqual(signs(ArtifactDiff.lines(old: "marker\nx\nx\nx", new: "x\nx\nx\nmarker")), ["−marker", " x", " x", " x", "+marker"])
        // The largest middle that is compared as a whole.
        let repeated = Array(repeating: "x", count: 1_999).joined(separator: "\n")
        let lines = ArtifactDiff.lines(old: "marker\n" + repeated, new: repeated + "\nmarker")
        XCTAssertEqual(lines.count { $0.kind != .same }, 2)
    }

    /// Every comparison gives both texts back.
    func testTheLinesRebuildBothTexts() {
        var random = SystemRandomNumberGenerator()
        for _ in 0..<200 {
            let texts = (0..<2).map { _ in (0..<Int.random(in: 1...30, using: &random)).map { _ in "l\(Int.random(in: 0...12, using: &random))" } }
            let lines = ArtifactDiff.lines(old: texts[0].joined(separator: "\n"), new: texts[1].joined(separator: "\n"))
            XCTAssertEqual(lines.filter { $0.kind != .added }.map(\.text), texts[0])
            XCTAssertEqual(lines.filter { $0.kind != .removed }.map(\.text), texts[1])
        }
    }

    func testEmojiAndCombinedLettersGiveValidRanges() {
        let family = "👨‍👩‍👧‍👦"
        let lines = ArtifactDiff.lines(old: "\(family) cafe\u{301} 🇫🇷 old end", new: "\(family) cafe\u{301} 🇩🇪 new end")
        guard lines.count == 2 else { return XCTFail("\(lines.count) lines") }
        for line in lines {
            XCTAssertFalse(line.changed.isEmpty)
            XCTAssertTrue(line.changed.allSatisfy { $0.lowerBound >= 0 && $0.upperBound <= line.text.count })
            XCTAssertEqual(ArtifactDiffPresentation.runs(line).map(\.text).joined(), line.text)
        }
        XCTAssertTrue(words(lines[0]).joined().contains("old"))
        XCTAssertFalse(words(lines[0]).joined().contains("caf"))
        XCTAssertTrue(words(lines[1]).joined().contains("new"))
    }

    func testWindowsLineEndsAreLineEnds() {
        XCTAssertEqual(ArtifactDiff.lines(old: "One\r\nTwo\r\n", new: "One\nTwo\n").map(\.kind), [.same, .same])
    }

    /// 20,000 lines still have their words marked, one more has not.
    func testAboveTheCapWholeLinesAreMarked() {
        func lines(_ count: Int) -> [Line] {
            let same = Array(repeating: "same", count: count - 1).joined(separator: "\n")
            return ArtifactDiff.lines(old: same + "\nIn May", new: same + "\nIn June")
        }
        XCTAssertEqual(lines(ArtifactDiff.maxWordLines).suffix(2).map(words), [["May"], ["June"]])
        let above = lines(ArtifactDiff.maxWordLines + 1)
        XCTAssertEqual(signs(Array(above.suffix(2))), ["−In May", "+In June"])
        XCTAssertTrue(above.allSatisfy(\.changed.isEmpty))
    }

    /// More than the cap between the equal ends: one removed and one added block, also around lines found in both.
    func testALargeMiddleIsTwoBlocks() {
        func text(_ word: String) -> String {
            (["head"] + (0...ArtifactDiff.maxWordLines).map { $0 == 9 ? "kept" : "\(word) \($0)" } + ["tail"]).joined(separator: "\n")
        }
        let lines = ArtifactDiff.lines(old: text("a"), new: text("b"))
        let block = ArtifactDiff.maxWordLines + 1
        XCTAssertEqual(lines.map(\.kind), [.same] + Array(repeating: .removed, count: block) + Array(repeating: .added, count: block) + [.same])
    }

    func testACancelledComparisonStops() async {
        let lines = await Task {
            withUnsafeCurrentTask { $0?.cancel() }
            return ArtifactDiff.lines(old: "a 1\nb 1", new: "a 2\nb 2")
        }.value
        XCTAssertEqual(lines, [])
    }

    // MARK: - Tables

    private func signs(_ rows: [ArtifactDiff.Row]) -> [String] {
        rows.map { ArtifactDiffPresentation.sign($0.kind) + $0.cells.map { $0.isChanged ? "[\($0.text)]" : $0.text }.joined(separator: "|") }
    }

    func testAChangedCellAnAddedAndARemovedRow() {
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Month,Cost\nMay,10\nJune,12", newCSV: "Month,Cost\nMay,11\nJune,12")),
                       [" Month|Cost", "−May|[10]", "+May|[11]", " June|12"])
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Month\nMay", newCSV: "Month\nMay\nJune")), [" Month", " May", "+June"])
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Month\nMay\nJune", newCSV: "Month\nJune")), [" Month", "−May", " June"])
    }

    func testAnAddedColumnMarksItsOwnCells() {
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Month,Cost\nMay,10", newCSV: "Month,Owner,Cost\nMay,Ann,10")),
                       ["−Month|Cost", "−May|10", "+Month|[Owner]|Cost", "+May|[Ann]|10"])
    }

    /// Under the same headers a cell is compared with the one of its own column.
    func testCellsAreComparedByColumn() {
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "One,Two\nA,B", newCSV: "One,Two\nB,C")), [" One|Two", "−[A]|[B]", "+[B]|[C]"])
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "One,Two\nA,", newCSV: "One,Two\n,A")), [" One|Two", "−[A]|[]", "+[]|[A]"])
    }

    /// Other headers: the columns are aligned once, by the header rows, and every row follows them.
    func testTheHeadersAlignTheColumns() {
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Month,Cost\nMay,10\nJune,12", newCSV: "Month,Owner,Cost\nMay,10,10\nJune,Ann,13")),
                       ["−Month|Cost", "−May|10", "−June|[12]", "+Month|[Owner]|Cost", "+May|[10]|10", "+June|[Ann]|[13]"])
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Month,Owner,Cost\nMay,10,10", newCSV: "Month,Cost\nMay,10")),
                       ["−Month|[Owner]|Cost", "−May|[10]|10", "+Month|Cost", "+May|10"])
        // A column with another name in the same place is the same column.
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Month,Cost\nMay,10\nJune,12", newCSV: "Month,Price\nMay,10\nJune,13")),
                       ["−Month|[Cost]", "+Month|[Price]", " May|10", "−June|[12]", "+June|[13]"])
    }

    /// Columns of one name are taken in their order.
    func testColumnsOfOneName() {
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Cost,Cost\n1,2", newCSV: "Cost,Cost\n2,3")), [" Cost|Cost", "−[1]|[2]", "+[2]|[3]"])
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Cost,Cost\n1,2", newCSV: "Cost,New,Cost\n1,1,3")),
                       ["−Cost|Cost", "−1|[2]", "+Cost|[New]|Cost", "+1|[1]|[3]"])
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Cost,Cost\n1,2", newCSV: "Cost\n1")), ["−Cost|[Cost]", "−1|[2]", "+Cost", "+1"])
    }

    /// A cell the other row has no place for is changed; the cells past the header go by their place after it.
    func testRowsShorterAndLongerThanTheHeader() {
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "One,Two\nA,B", newCSV: "One,Two\nA")), [" One|Two", "−A|[B]", "+A"])
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "One,Two\nA,B,x,y", newCSV: "One,New,Two\nA,x,B,x,z")),
                       ["−One|Two", "−A|B|x|[y]", "+One|[New]|Two", "+A|[x]|B|x|[z]"])
    }

    func testAboveTheCapWholeRowsAreMarked() {
        let same = Array(repeating: "same,1", count: ArtifactDiff.maxWordLines).joined(separator: "\n")
        let rows = ArtifactDiff.table(oldCSV: same + "\nMay,10", newCSV: same + "\nMay,11")
        XCTAssertEqual(signs(Array(rows.suffix(2))), ["−May|10", "+May|11"])
    }

    // MARK: - What the panel gets

    private func artifact(_ kind: String, version: Int, _ content: String) -> ChatArtifact {
        ChatArtifact(id: Int64(version), conversationID: 1, messageID: 1, artifactKey: "plan", version: version, kind: kind,
                     title: "Plan", content: content, metaJSON: nil, edited: false, createdAt: 0)
    }

    private func changes(_ kind: String, _ old: String, _ new: String) -> ArtifactChanges {
        ArtifactChanges(.init(old: artifact(kind, version: 2, old), new: artifact(kind, version: 5, new)))
    }

    func testATableIsComparedByRowsAndItsColumnsAreAsWideAsTheirWidestCell() {
        let changes = changes("table", "Month,Cost\nMay,10", "Month,Cost\nSeptember,10")
        guard case .rows(_, let widths) = changes.body else { return XCTFail("no rows") }
        XCTAssertEqual(widths, [9, 4])
        XCTAssertEqual(ArtifactDiffPresentation.summary(changes), "Changes from v2: +1 −1")
    }

    /// A text that is no table, or was none before, is compared by lines.
    func testATableThatDoesNotParseIsComparedByLines() {
        guard case .lines(let lines) = changes("table", "Month\n\"May", "Month\n\"June").body else { return XCTFail("no lines") }
        XCTAssertEqual(signs(lines), [" Month", "−\"May", "+\"June"])
        let pair = ArtifactChanges.Pair(old: artifact("document", version: 1, "Month"), new: artifact("table", version: 2, "Month"))
        guard case .lines = ArtifactChanges(pair).body else { return XCTFail("no lines") }
    }

    /// A message to somewhere else is a change, in the words over the message; a thread has none there and no id here.
    func testAMessageGoesElsewhere() throws {
        func lines(_ kind: String, _ old: [String: String], _ new: [String: String]) throws -> [String] {
            let sides = try [old, new].map { meta in
                let json = try XCTUnwrap(String(bytes: JSONEncoder().encode(meta), encoding: .utf8))
                return ChatArtifact(id: 1, conversationID: 1, messageID: 1, artifactKey: "note", version: 1, kind: kind, title: "Note",
                                    content: "Hi", metaJSON: json, edited: false, createdAt: 0)
            }
            guard case .lines(let lines) = ArtifactChanges(.init(old: sides[0], new: sides[1])).body else { return [] }
            return signs(lines)
        }
        XCTAssertEqual(try lines("slack", ["channel": "#plans"], ["channel": "#sales"]), ["−Channel: #plans", "+Channel: #sales", " ", " Hi"])
        XCTAssertEqual(try lines("slack", ["channel": "#plans"], ["channel": "#plans", "thread_ts": "1.2"]),
                       [" Channel: #plans", "+Reply in a thread", " ", " Hi"])
        XCTAssertEqual(try lines("slack", ["channel": "#plans", "thread_ts": "1.2"], ["channel": "#plans", "thread_ts": "3.4"]),
                       [" Channel: #plans", "−Reply in a thread", "+Reply in another thread", " ", " Hi"])
        // The link is over the message only where no channel is, and then it is compared.
        XCTAssertEqual(try lines("slack", ["channel": "#plans", "permalink": "a"], ["channel": "#plans", "permalink": "b"]),
                       [" Channel: #plans", " ", " Hi"])
        XCTAssertEqual(try lines("slack", ["permalink": "a"], ["permalink": "b"]), ["−Channel: a", "+Channel: b", " ", " Hi"])
        XCTAssertEqual(try lines("email", ["to": "a@example.com"], ["to": "b@example.com"]),
                       ["−To: a@example.com", "+To: b@example.com", " ", " Hi"])
    }

    func testNoChangesAreSaid() {
        XCTAssertEqual(ArtifactDiffPresentation.summary(changes("document", "One", "One")), "No lines changed since v2")
    }

    func testAChangeIsNotSaidByColourAlone() {
        let spoken = ArtifactDiff.lines(old: "In May\n\nEnd", new: "In June\nEnd").map { ArtifactDiffPresentation.spoken($0.kind, $0.text) }
        XCTAssertEqual(spoken, ["Removed: In May", "Removed: empty line", "Added: In June", "End"])
        XCTAssertEqual(Set([Line.Kind.same, .added, .removed].map(ArtifactDiffPresentation.sign)).count, 3)
    }

    func testWhereItIsOffered() {
        for kind in ["document", "table", "code", "email", "slack"] {
            XCTAssertTrue(ArtifactDiff.isAvailable(kind: kind, hasPrevious: true, isEditing: false), kind)
            XCTAssertFalse(ArtifactDiff.isAvailable(kind: kind, hasPrevious: false, isEditing: false), kind)
            XCTAssertFalse(ArtifactDiff.isAvailable(kind: kind, hasPrevious: true, isEditing: true), kind)
        }
        for kind in ["html", "event"] {
            XCTAssertFalse(ArtifactDiff.isAvailable(kind: kind, hasPrevious: true, isEditing: false), kind)
        }
    }
}
