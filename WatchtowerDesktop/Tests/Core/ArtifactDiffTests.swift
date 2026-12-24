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

    /// Lines that repeat, between other ends; `count` of them with the ends.
    private func repeated(_ count: Int, _ first: String, _ last: String) -> String {
        ([first] + Array(repeating: "x", count: count - 2) + [last]).joined(separator: "\n")
    }

    /// The limit is on what both sides have together: a short side does not let a long one through.
    func testASkewedMiddleIsComparedUpToTheLimit() {
        let under = ArtifactDiff.lines(old: repeated(200, "a", "b"), new: repeated(3_800, "c", "d"))
        XCTAssertEqual(under.count { $0.kind == .same }, 198)
        let over = ArtifactDiff.lines(old: repeated(200, "a", "b"), new: repeated(3_801, "c", "d"))
        XCTAssertEqual(over.map(\.kind), Array(repeating: .removed, count: 200) + Array(repeating: .added, count: 3_801))
    }

    /// The same limit on a part between two lines that occur once.
    func testASkewedPartIsComparedUpToTheLimit() {
        func sides(_ count: Int) -> [Line] {
            let end = "\nonce\n" + repeated(2_000, "e", "f")
            return ArtifactDiff.lines(old: repeated(200, "a", "b") + end, new: repeated(count, "c", "d") + "\nonce\ng")
        }
        XCTAssertEqual(sides(3_800).count { $0.kind == .same }, 199)
        XCTAssertEqual(sides(3_801).count { $0.kind == .same }, 1)
    }

    /// More than `maxWordLines` on one side only is two blocks as well.
    func testALongTextAgainstAShortOneIsTwoBlocks() {
        let long = (0...ArtifactDiff.maxWordLines).map { $0 == 9 ? "kept" : "b \($0)" }.joined(separator: "\n")
        let lines = ArtifactDiff.lines(old: "a 1\nkept\na 2", new: long)
        XCTAssertEqual(lines.map(\.kind), Array(repeating: .removed, count: 3) + Array(repeating: .added, count: ArtifactDiff.maxWordLines + 1))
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
                       ["−Month|Cost", "+Month|[Owner]|Cost", "−May|10", "+May|[Ann]|10"])
    }

    /// Under the same headers a cell is compared with the one of its own column.
    func testCellsAreComparedByColumn() {
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "One,Two\nA,B", newCSV: "One,Two\nB,C")), [" One|Two", "−[A]|[B]", "+[B]|[C]"])
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "One,Two\nA,", newCSV: "One,Two\n,A")), [" One|Two", "−[A]|[]", "+[]|[A]"])
    }

    /// Other headers: the columns are aligned once, by the header rows, and every row follows them.
    func testTheHeadersAlignTheColumns() {
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Month,Cost\nMay,10\nJune,12", newCSV: "Month,Owner,Cost\nMay,10,10\nJune,Ann,13")),
                       ["−Month|Cost", "+Month|[Owner]|Cost", "−May|10", "−June|[12]", "+May|[10]|10", "+June|[Ann]|[13]"])
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Month,Owner,Cost\nMay,10,10", newCSV: "Month,Cost\nMay,10")),
                       ["−Month|[Owner]|Cost", "+Month|Cost", "−May|[10]|10", "+May|10"])
        // A column with another name in the same place is the same column.
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Month,Cost\nMay,10\nJune,12", newCSV: "Month,Price\nMay,10\nJune,13")),
                       ["−Month|[Cost]", "+Month|[Price]", " May|10", "−June|[12]", "+June|[13]"])
    }

    /// Columns of one name are taken in their order.
    func testColumnsOfOneName() {
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Cost,Cost\n1,2", newCSV: "Cost,Cost\n2,3")), [" Cost|Cost", "−[1]|[2]", "+[2]|[3]"])
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Cost,Cost\n1,2", newCSV: "Cost,New,Cost\n1,1,3")),
                       ["−Cost|Cost", "+Cost|[New]|Cost", "−1|[2]", "+1|[1]|[3]"])
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Cost,Cost\n1,2", newCSV: "Cost\n1")), ["−Cost|[Cost]", "+Cost", "−1|[2]", "+1"])
    }

    /// A column is the same one by its name and which of that name it is, wherever it stands.
    func testAColumnIsFoundByItsName() {
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Region,Cost,Cost\nEU,1,2", newCSV: "Cost\n1")),
                       ["−[Region]|Cost|[Cost]", "+Cost", "−[EU]|1|[2]", "+1"])
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "A,B,C\n1,2,3", newCSV: "C,B,A\n3,2,4")),
                       ["−A|B|C", "+C|B|A", "−[1]|2|3", "+3|2|[4]"])
    }

    /// Another name is a rename only at the same place of as many columns; else one column went and others came.
    func testARenameNeedsAsManyColumns() {
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Month,Cost\nMay,10", newCSV: "Month,Owner,Price\nMay,10,10")),
                       ["−Month|[Cost]", "+Month|[Owner]|[Price]", "−May|[10]", "+May|[10]|[10]"])
        // Cost went to the first place, so Owner there is not its old name.
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Month,Cost\nMay,10", newCSV: "Cost,Owner\n10,May")),
                       ["−[Month]|Cost", "+Cost|[Owner]", "−[May]|10", "+10|[May]"])
    }

    /// Cells past the header have no name: a name for their column marks them.
    func testNamingAColumnPastTheHeaderMarksItsCells() {
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Month\nMay,10", newCSV: "Month,Cost\nMay,10")),
                       ["−Month", "+Month|[Cost]", "−May|[10]", "+May|[10]"])
    }

    /// Rows are the same by the values in their columns, not by their text.
    func testRowsAreMatchedByColumn() {
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "A,B\n1,2\n2,1", newCSV: "B,A\n2,9\n1,2")),
                       ["−A|B", "+B|A", "−[1]|2", "+2|[9]", " 1|2"])
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "A,B\n1,2", newCSV: "B,A\n1,2")), ["−A|B", "+B|A", "−[1]|[2]", "+[1]|[2]"])
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Month,Cost\nMay,10\nJune", newCSV: "Month,Owner,Cost\nMay,10\nJune")),
                       ["−Month|Cost", "+Month|[Owner]|Cost", "−May|[10]", "+May|[10]", " June"])
    }

    /// Columns in another order change the header only; the rows are in the new order.
    func testReorderedColumnsLeaveTheRows() {
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "A,B,C\n1,2,3\n1,2,1\n4,5,6,x", newCSV: "C,A,B\n3,1,2\n1,1,2\n6,4,5,x")),
                       ["−A|B|C", "+C|A|B", " 3|1|2", " 1|1|2", " 6|4|5|x"])
    }

    /// An empty cell and no cell are the same.
    func testAnEmptyCellInAnAddedOrRemovedColumnIsNoChange() {
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Month,Cost\nMay,10\nJune,12\nJuly,13",
                                                newCSV: "Month,Owner,Cost\nMay,,10\nJune,Ann,12\nJuly,,14")),
                       ["−Month|Cost", "+Month|[Owner]|Cost", " May||10", "−June|12", "−July|[13]", "+June|[Ann]|12", "+July||[14]"])
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "Month,Owner,Cost\nMay,,10\nJune,Ann,12", newCSV: "Month,Cost\nMay,10\nJune,12")),
                       ["−Month|[Owner]|Cost", "+Month|Cost", " May|10", "−June|[Ann]|12", "+June|12"])
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "A,B\n1,\n2", newCSV: "A,B\n1\n2,,")), [" A|B", " 1", " 2||"])
    }

    /// Headers with no name in common, such as a title put above the table: the columns stay where they are.
    func testATitleAboveTheHeaderLeavesTheRows() {
        let (table, titled) = ("Month,Cost\nMay,10\nJune,12", "Plan\nMonth,Cost\nMay,10\nJune,12")
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: table, newCSV: titled)),
                       ["−[Month]|[Cost]", "+[Plan]", "+Month|Cost", " May|10", " June|12"])
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: titled, newCSV: table)),
                       ["−[Plan]", "+[Month]|[Cost]", "−Month|Cost", " May|10", " June|12"])
        // A column without a name is no name in common.
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: ",2024\nEU,1", newCSV: "Sales,,\n,2024,\nEU,1,")),
                       ["−[]|[2024]", "+[Sales]|[]|", "+|2024|", " EU|1|"])
    }

    /// Above the cap rows are still matched by column, and nothing in them is marked.
    func testAboveTheCapRowsAreMatchedByColumn() {
        let many = Array(repeating: "same,1", count: ArtifactDiff.maxWordLines).joined(separator: "\n")
        let rows = ArtifactDiff.table(oldCSV: "Month,Cost\n" + many, newCSV: "Month,Owner,Cost\n" + many)
        let block = ArtifactDiff.maxWordLines
        XCTAssertEqual(rows.map(\.kind), [.removed, .added] + Array(repeating: .removed, count: block) + Array(repeating: .added, count: block))
        XCTAssertFalse(rows.contains { $0.cells.contains(where: \.isChanged) })
    }

    /// Thousands of columns over many short rows: a row is matched by its own few cells, wherever their columns went.
    func testAWideHeaderOverManyShortRows() {
        let (columns, count) = (5_000, 4_000)
        let header = (0..<columns).map { "c\($0)" }
        func table(_ header: [String], _ row: (Int) -> String) -> String {
            ([header.joined(separator: ",")] + (0..<count).map(row)).joined(separator: "\n")
        }
        let old = table(header) { "r\($0),x" }
        let new = table(["New"] + header) { $0 == 7 ? ",r7,y" : ",r\($0),x" }
        let rows = ArtifactDiff.table(oldCSV: old, newCSV: new)
        XCTAssertEqual(rows.map(\.kind),
                       [.removed, .added] + Array(repeating: .same, count: 7) + [.removed, .added] + Array(repeating: .same, count: count - 8))
        XCTAssertEqual(signs(Array(rows[9...11])), ["−r7|[x]", "+|r7|[y]", " |r8|x"])
    }

    /// The same text in another column, or past the header, is another row; the columns' order in the file is not.
    func testAPlaceIsPartOfWhatARowHolds() {
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "A,B,Old\nx,,\n,,x\n,,,x\n1,2,3", newCSV: "B,A\nx\n,,x\n,x\n2,1,3")),
                       ["−A|B|[Old]", "+B|A", "−[x]|[]|", "−||x", "+[x]", " ||x", "−[1]|[2]|[3]", "+[]|[x]", "+2|1|3"])
    }

    /// Cancelled before its rows are matched: no result, also where nothing is to be paired.
    func testACancelledTableStopsAtItsKeys() async {
        let rows = await Task {
            withUnsafeCurrentTask { $0?.cancel() }
            return ArtifactDiff.table(oldCSV: "Month,Cost\nMay,10", newCSV: "Cost,Month\n10,May")
        }.value
        XCTAssertEqual(rows, [])
    }

    /// A cell the other row has no place for is changed; the cells past the header go by their place after it.
    func testRowsShorterAndLongerThanTheHeader() {
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "One,Two\nA,B", newCSV: "One,Two\nA")), [" One|Two", "−A|[B]", "+A"])
        XCTAssertEqual(signs(ArtifactDiff.table(oldCSV: "One,Two\nA,B,x,y", newCSV: "One,New,Two\nA,x,B,x,z")),
                       ["−One|Two", "+One|[New]|Two", "−A|B|x|[y]", "+A|[x]|B|x|[z]"])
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

    private func messageLines(
        _ kind: String, _ old: [String: String], _ new: [String: String], _ contents: (String, String) = ("Hi", "Hi")
    ) throws -> [String] {
        let sides = try [(old, contents.0), (new, contents.1)].map { meta, content in
            let json = try XCTUnwrap(String(bytes: JSONEncoder().encode(meta), encoding: .utf8))
            return ChatArtifact(id: 1, conversationID: 1, messageID: 1, artifactKey: "note", version: 1, kind: kind, title: "Note",
                                content: content, metaJSON: json, edited: false, createdAt: 0)
        }
        guard case .lines(let lines) = ArtifactChanges(.init(old: sides[0], new: sides[1])).body else { return [] }
        return signs(lines)
    }

    /// A message to somewhere else is a change, in the words over the message.
    func testAMessageGoesElsewhere() throws {
        XCTAssertEqual(try messageLines("slack", ["channel": "#plans"], ["channel": "#sales"]),
                       ["−Channel: #plans", "+Channel: #sales", " ", " Hi"])
        XCTAssertEqual(try messageLines("slack", ["permalink": "a"], ["permalink": "b"]), ["−Channel: a", "+Channel: b", " ", " Hi"])
        XCTAssertEqual(try messageLines("email", ["to": "a@example.com"], ["to": "b@example.com"]),
                       ["−To: a@example.com", "+To: b@example.com", " ", " Hi"])
    }

    /// Under one channel line the message can still open in another place, by its link or its thread: one line in words,
    /// with no address or id in it.
    func testASlackMessageOpensInAnotherPlace() throws {
        let link = "https://acme.slack.com/archives/general/p"
        let place = "+The place it opens in Slack changed"
        let moved: [([String: String], [String: String])] = [
            (["channel": "general", "permalink": link + "1"], ["channel": "general", "permalink": link + "2"]),
            (["channel": "general"], ["channel": "general", "permalink": link + "1"]),
            (["channel": "#general", "permalink": link + "1"], ["channel": "#general"]),
            (["channel": "general"], ["channel": "general", "thread_ts": "1.2"]),
            (["channel": "general", "thread_ts": "1.2"], ["channel": "general", "thread_ts": "3.4"]),
            (["channel": "general", "thread_ts": "1.2"], ["channel": "general"])
        ]
        for (old, new) in moved {
            XCTAssertEqual(try messageLines("slack", old, new), [" Channel: \(try XCTUnwrap(old["channel"]))", place, " ", " Hi"])
        }
        // The link comes before the thread, and a channel by its name alone opens nothing.
        let stays: [([String: String], [String: String])] = [
            (["channel": "general", "permalink": link + "1"], ["channel": "general", "permalink": link + "1", "thread_ts": "1.2"]),
            (["channel": "#general"], ["channel": "#general", "thread_ts": "1.2"]),
            (["channel": "general", "permalink": "a"], ["channel": "general", "permalink": "b"])
        ]
        for (old, new) in stays {
            XCTAssertEqual(try messageLines("slack", old, new), [" Channel: \(try XCTUnwrap(old["channel"]))", " ", " Hi"])
        }
    }

    /// The header and the text are compared apart: a line of the text is never one of the header.
    func testABodyLineIsNoHeaderLine() throws {
        XCTAssertEqual(try messageLines("email", ["to": "a@example.com"], ["to": "b@example.com"], ("Hi", "To: a@example.com\n\nHi")),
                       ["−To: a@example.com", "+To: b@example.com", " ", "+To: a@example.com", "+", " Hi"])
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
