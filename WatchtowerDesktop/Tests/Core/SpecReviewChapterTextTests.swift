import XCTest
@testable import WatchtowerCore

/// A chapter's text on the Read by chapter step (spec 2026-12-08 §1): its
/// range of the one full render **Read the spec** shows, so selections,
/// anchors and highlights live in full-document coordinates.
final class SpecReviewChapterTextTests: XCTestCase {
    /// Chapters as Go's `specreview.Chapters` cuts them: `start`/`end` are
    /// UTF-8 bytes of `doc`.
    private func chapters(_ items: [(key: String, heading: String, start: Int, end: Int)]) throws -> [SpecReviewResult.Chapter] {
        let rows = items.map { item in
            ["key": item.key, "heading": item.heading, "start": item.start, "end": item.end] as [String: Any]
        }
        let data = try JSONSerialization.data(withJSONObject: rows)
        return try JSONDecoder().decode([SpecReviewResult.Chapter].self, from: data)
    }

    /// `doc`'s UTF-8 bytes `range` as text.
    private func bytes(_ doc: String, _ range: Range<Int>) -> String? {
        String(bytes: Array(doc.utf8)[range], encoding: .utf8)
    }

    private func text(_ doc: RenderedDocument, _ range: NSRange?) -> String? {
        range.map { (doc.text as NSString).substring(with: $0) }
    }

    private func headingOffset(_ doc: RenderedDocument, _ title: String, occurrence: Int = 0) -> Int? {
        doc.headings.filter { $0.title == title }.dropFirst(occurrence).first?.offset
    }

    // MARK: - Fixture: a spec with an Intro, a code-span heading and a quote twice

    // Bytes: the Intro is 0..<18 ("Ünïcode intro.\n\n" is 18 bytes: Ü, ï
    // are two each); "## A" starts at 18, its chapter runs to 52; the
    // recipe heading at 52..<99; "## B" at 99..<end.
    private let spec = "Ünïcode intro.\n\n## A\n\nAlpha says The same quote.\n\n"
        + "## 1. The recipe: `inputs:`\n\nRecipe **body**.\n\n## B\n\nBeta has The same quote too.\n"

    private func specChapters() throws -> [SpecReviewResult.Chapter] {
        let bytes = spec.utf8.count
        return try chapters([
            ("ch:0", "Intro", 0, 18),
            ("ch:1", "A", 18, 52),
            ("ch:2", "1. The recipe: `inputs:`", 52, 99),
            ("ch:3", "B", 99, bytes)
        ])
    }

    func testFixtureOffsetsAreGoBytes() {
        XCTAssertEqual(bytes(spec, 18..<22), "## A")
        XCTAssertEqual(bytes(spec, 52..<65), "## 1. The rec")
        XCTAssertEqual(bytes(spec, 99..<103), "## B")
    }

    func testFoldedLabel() {
        XCTAssertEqual(SpecReviewChapterText.folded(wordCount: 240), "Section text · 240 words")
        XCTAssertEqual(SpecReviewChapterText.wordCount("**Target:** board `#2`"), 3)
        XCTAssertEqual(SpecReviewChapterText.wordCount("- one\n- two\n\n```yaml\nkey: v\n```\n---\n1. three"), 5,
                       "list markers, fences and rules are not words")
        XCTAssertEqual(SpecReviewChapterText.folded(wordCount: 0), "Section text", "no count on an empty chapter")
    }

    func testChapterPaneStates() {
        let full = DocumentRendering.render("## A\n\n## B\n\nBeta text.\n")
        let a = NSRange(location: 0, length: headingOffset(full, "B") ?? 0)
        let b = NSRange(location: headingOffset(full, "B") ?? 0, length: full.text.utf16.count - (headingOffset(full, "B") ?? 0))
        XCTAssertEqual(SpecReviewChapterText.paneState(expanded: false, full: full, range: b), .folded)
        XCTAssertEqual(SpecReviewChapterText.paneState(expanded: true, full: nil, range: b), .loading)
        XCTAssertEqual(SpecReviewChapterText.paneState(expanded: true, full: full, range: nil), .unplaced)
        XCTAssertEqual(SpecReviewChapterText.paneState(expanded: true, full: full, range: a), .empty, "only its heading line")
        XCTAssertEqual(SpecReviewChapterText.paneState(expanded: true, full: full, range: NSRange(location: 0, length: 0)), .empty)
        guard case let .text(slice, range) = SpecReviewChapterText.paneState(expanded: true, full: full, range: b) else {
            return XCTFail("B has text")
        }
        XCTAssertTrue(slice.text.hasPrefix("Beta text."), "the heading the step title shows is not repeated: \(slice.text)")
        XCTAssertEqual(range.location, (full.text as NSString).range(of: "Beta text.").location, "in the full render")
        XCTAssertEqual((full.text as NSString).substring(with: range), slice.text)
        XCTAssertTrue(slice.headings.isEmpty)
    }

    /// The pane starts under the chapter's heading (the approved mock starts
    /// at "1.1 Where it sits"); its subheadings stay, shifted.
    func testChapterTextStartsUnderItsHeading() {
        let full = DocumentRendering.render("## 1. The export button\n\n### 1.1 Where it sits\n\nThe toolbar.\n")
        let all = NSRange(location: 0, length: full.text.utf16.count)
        guard case let .text(slice, range) = SpecReviewChapterText.paneState(expanded: true, full: full, range: all, key: "ch:1")
        else { return XCTFail("has text") }
        XCTAssertTrue(slice.text.hasPrefix("1.1 Where it sits"), slice.text)
        XCTAssertEqual(slice.headings.map(\.offset), [0])
        XCTAssertEqual((full.text as NSString).substring(with: range), slice.text)
    }

    /// The Intro has no heading of its own: a document's title stays in it.
    func testIntroWithATitleOnlyKeepsTheTitle() throws {
        let doc = "# Project Plan\n\n## Goals\n\nShip it.\n"
        let full = DocumentRendering.render(doc)
        let goals = try XCTUnwrap(bytes(doc, 16..<24))
        XCTAssertEqual(goals, "## Goals")
        let ranges = SpecReviewChapterText.ranges(of: try chapters([("ch:0", "Intro", 0, 16), ("ch:1", "Goals", 16, doc.utf8.count)]),
                                                  source: doc, in: full)
        let intro = try XCTUnwrap(ranges["ch:0"])
        guard case let .text(slice, _) = SpecReviewChapterText.paneState(expanded: true, full: full, range: intro, key: "ch:0") else {
            return XCTFail("the Intro holds the title")
        }
        XCTAssertTrue(slice.text.contains("Project Plan"))
        XCTAssertEqual(SpecReviewChapterText.body(of: "# Project Plan\n", key: "ch:0"), "# Project Plan\n")
    }

    /// A subheading deeper than Go's chapter level is never a chapter, even
    /// when its title is a later chapter's.
    func testChaptersMatchOnlyGoLevelHeadings() throws {
        let doc = "## Setup\n\n### Tests\n\nSetup tests.\n\n## Tests\n\nReal tests.\n"
        // "## Setup" 0..<35, "## Tests" 35..<end.
        XCTAssertEqual(bytes(doc, 35..<43), "## Tests")
        let full = DocumentRendering.render(doc)
        let ranges = SpecReviewChapterText.ranges(of: try chapters([
            ("ch:1", "Setup", 0, 35), ("ch:2", "Tests", 35, doc.utf8.count)
        ]), source: doc, in: full, level: SpecReviewChapterText.chapterLevel(docType: "spec"))
        XCTAssertTrue(text(full, ranges["ch:1"])?.contains("Setup tests.") == true, "Setup keeps its subsection")
        XCTAssertEqual(ranges["ch:2"]?.location, full.headings.first { $0.title == "Tests" && $0.level == 2 }?.offset)
        XCTAssertFalse(text(full, ranges["ch:2"])?.contains("Setup tests.") == true)
    }

    func testPlanTaskSubheadingIsNotALaterTask() throws {
        let doc = "### Task 1: Build\n\n#### Task 2: Ship\n\nA note.\n\n### Task 2: Ship\n\nDo two.\n"
        // "### Task 1" 0..<47, "### Task 2" 47..<end.
        XCTAssertEqual(bytes(doc, 47..<57), "### Task 2")
        let full = DocumentRendering.render(doc)
        let ranges = SpecReviewChapterText.ranges(of: try chapters([
            ("ch:1", "Task 1: Build", 0, 47), ("ch:2", "Task 2: Ship", 47, doc.utf8.count)
        ]), source: doc, in: full, level: SpecReviewChapterText.chapterLevel(docType: "plan"))
        XCTAssertTrue(text(full, ranges["ch:1"])?.contains("A note.") == true)
        XCTAssertTrue(text(full, ranges["ch:2"])?.contains("Do two.") == true)
        XCTAssertFalse(text(full, ranges["ch:2"])?.contains("A note.") == true)
    }

    func testExcerptBodyDropsItsHeadingOnCRLF() {
        XCTAssertEqual(SpecReviewChapterText.body(of: "## A\r\n\r\nOne two\r\n", key: "ch:1"), "One two\r\n")
        XCTAssertEqual(SpecReviewChapterText.wordCount(SpecReviewChapterText.body(of: "## A\r\nOne two\r\n", key: "ch:1")), 2)
        XCTAssertEqual(SpecReviewChapterText.body(of: "## A", key: "ch:1"), "")
    }

    func testChapterRangesFollowGoOrder() throws {
        let full = DocumentRendering.render(spec)
        let ranges = SpecReviewChapterText.ranges(of: try specChapters(), source: spec, in: full)
        let a = try XCTUnwrap(headingOffset(full, "A"))
        let recipe = try XCTUnwrap(headingOffset(full, "1. The recipe: inputs:"))
        let b = try XCTUnwrap(headingOffset(full, "B"))
        let length = full.text.utf16.count
        XCTAssertEqual(ranges["ch:0"], NSRange(location: 0, length: a))
        XCTAssertEqual(ranges["ch:1"], NSRange(location: a, length: recipe - a))
        XCTAssertEqual(ranges["ch:2"], NSRange(location: recipe, length: b - recipe), "a code-span heading matches its render")
        XCTAssertEqual(ranges["ch:3"], NSRange(location: b, length: length - b))
        XCTAssertTrue(text(full, ranges["ch:0"])?.contains("intro") == true)
        XCTAssertTrue(text(full, ranges["ch:2"])?.contains("Recipe body") == true)
    }

    func testDuplicateHeadingChaptersShowTheirOwnText() throws {
        let doc = "## Tests\n\nFirst tests text.\n\n## Middle\n\nIn between.\n\n## Tests\n\nSecond tests text.\n"
        // "## Tests" 0..<29, "## Middle" 29..<53, the second "## Tests" 53..<end.
        XCTAssertEqual(bytes(doc, 29..<38), "## Middle")
        XCTAssertEqual(bytes(doc, 53..<61), "## Tests")
        let full = DocumentRendering.render(doc)
        let ranges = SpecReviewChapterText.ranges(of: try chapters([
            ("ch:1", "Tests", 0, 29), ("ch:2", "Middle", 29, 53), ("ch:3", "Tests", 53, doc.utf8.count)
        ]), source: doc, in: full)
        let first = try XCTUnwrap(ranges["ch:1"])
        let second = try XCTUnwrap(ranges["ch:3"])
        XCTAssertEqual(NSIntersectionRange(first, second).length, 0, "disjoint")
        XCTAssertTrue(text(full, first)?.contains("First tests text.") == true)
        XCTAssertFalse(text(full, first)?.contains("Second") == true)
        XCTAssertTrue(text(full, second)?.contains("Second tests text.") == true)
        XCTAssertEqual(first.location, headingOffset(full, "Tests"))
        XCTAssertEqual(second.location, headingOffset(full, "Tests", occurrence: 1))
    }

    func testPlanTaskChapters() throws {
        let doc = "# Plan\n\nIntro.\n\n### Task 1: Build it\n\nDo one.\n\n### Task 2: Ship it\n\nDo two.\n"
        // Intro 0..<16, "### Task 1" 16..<47, "### Task 2" 47..<end.
        XCTAssertEqual(bytes(doc, 16..<26), "### Task 1")
        XCTAssertEqual(bytes(doc, 47..<57), "### Task 2")
        let full = DocumentRendering.render(doc)
        let ranges = SpecReviewChapterText.ranges(of: try chapters([
            ("ch:0", "Intro", 0, 16), ("ch:1", "Task 1: Build it", 16, 47), ("ch:2", "Task 2: Ship it", 47, doc.utf8.count)
        ]), source: doc, in: full, level: SpecReviewChapterText.chapterLevel(docType: "plan"))
        XCTAssertEqual(ranges.count, 3)
        XCTAssertTrue(text(full, ranges["ch:0"])?.contains("Plan") == true, "the Intro holds the title")
        XCTAssertEqual(text(full, ranges["ch:1"])?.contains("Do one."), true)
        XCTAssertEqual(text(full, ranges["ch:1"])?.contains("Do two."), false)
        XCTAssertEqual(text(full, ranges["ch:2"])?.contains("Do two."), true)
    }

    func testChapterAnchorIsTheReadTheSpecAnchor() throws {
        let full = DocumentRendering.render(spec)
        let ranges = SpecReviewChapterText.ranges(of: try specChapters(), source: spec, in: full)
        let b = try XCTUnwrap(ranges["ch:3"])
        guard case let .text(slice, range) = SpecReviewChapterText.paneState(expanded: true, full: full, range: b) else {
            return XCTFail("B has text")
        }
        let local = (slice.text as NSString).range(of: "The same quote")
        XCTAssertNotEqual(local.location, NSNotFound)
        let inFull = NSRange(location: local.location + range.location, length: local.length)
        XCTAssertTrue((full.text as NSString).range(of: "The same quote").location < range.location,
                      "the same quote occurs earlier, in chapter A")
        let anchor = try XCTUnwrap(SpecReviewChapterText.anchor(selection: local, chapter: range, in: full))
        XCTAssertEqual(anchor, OwnerAskReviewText.anchor(selection: inFull, in: full))
        XCTAssertEqual(OwnerAskReviewText.range(of: anchor, in: full), inFull, "the place, not just the text")
        XCTAssertEqual(SpecReviewChapterText.highlight(inFull, chapter: range), local, "shifted back into the slice")
        XCTAssertNil(SpecReviewChapterText.anchor(selection: NSRange(location: 0, length: 0), chapter: range, in: full))
    }

    func testHighlightAcrossChaptersIsClipped() throws {
        let full = DocumentRendering.render(spec)
        let ranges = SpecReviewChapterText.ranges(of: try specChapters(), source: spec, in: full)
        let a = try XCTUnwrap(ranges["ch:1"])
        let recipe = try XCTUnwrap(ranges["ch:2"])
        let span = NSRange(location: NSMaxRange(a) - 3, length: 6)
        XCTAssertEqual(SpecReviewChapterText.highlight(span, chapter: a), NSRange(location: a.length - 3, length: 3))
        XCTAssertEqual(SpecReviewChapterText.highlight(span, chapter: recipe), NSRange(location: 0, length: 3))
        XCTAssertNil(SpecReviewChapterText.highlight(span, chapter: try XCTUnwrap(ranges["ch:3"])))
    }

    func testSliceClipsAndShiftsRuns() throws {
        let full = DocumentRendering.render(spec)
        let ranges = SpecReviewChapterText.ranges(of: try specChapters(), source: spec, in: full)
        let recipe = try XCTUnwrap(ranges["ch:2"])
        let slice = SpecReviewChapterText.slice(full, recipe)
        let length = slice.text.utf16.count
        XCTAssertFalse(slice.runs.isEmpty)
        for run in slice.runs {
            XCTAssertGreaterThanOrEqual(run.location, 0)
            XCTAssertLessThanOrEqual(run.location + run.length, length)
            XCTAssertGreaterThan(run.length, 0)
        }
        let strong = try XCTUnwrap(slice.runs.first { $0.style == .strong })
        XCTAssertEqual((slice.text as NSString).substring(with: NSRange(location: strong.location, length: strong.length)), "body")
    }

    /// A chapter-sized text fits the page; past `fitLimit` it scrolls in a
    /// fixed box, never laid out whole on the main actor.
    func testHugeChapterDoesNotFitThePage() {
        let limit = SpecReviewChapterText.fitLimit
        XCTAssertEqual(limit, 100_000)
        XCTAssertTrue(SpecReviewChapterText.fitsPage(RenderedDocument(text: String(repeating: "a", count: limit), headings: [], runs: [])))
        XCTAssertFalse(SpecReviewChapterText.fitsPage(RenderedDocument(text: String(repeating: "a", count: limit + 1), headings: [], runs: [])))
    }

    /// A heading followed straight by the next heading: the pane is empty,
    /// yet a comment on its title still belongs to it (shown beside "No
    /// text in this section"), and not to the next chapter.
    func testHeadingOnlyChapterKeepsItsComments() throws {
        let doc = "## Out of scope\n## Next\n\nText.\n"
        // "## Out of scope" 0..<16, "## Next" 16..<end.
        XCTAssertEqual(bytes(doc, 16..<23), "## Next")
        let full = DocumentRendering.render(doc)
        let ranges = SpecReviewChapterText.ranges(of: try chapters([
            ("ch:1", "Out of scope", 0, 16), ("ch:2", "Next", 16, doc.utf8.count)
        ]), source: doc, in: full)
        let empty = try XCTUnwrap(ranges["ch:1"])
        XCTAssertEqual(SpecReviewChapterText.paneState(expanded: true, full: full, range: empty, key: "ch:1"), .empty)
        let title = (full.text as NSString).range(of: "Out of scope")
        XCTAssertTrue(SpecReviewChapterText.belongs(title, to: empty))
        XCTAssertFalse(SpecReviewChapterText.belongs(title, to: try XCTUnwrap(ranges["ch:2"])))
    }

    /// A quoted `> ## Tests` renders as a level-2 heading titled "Tests" but
    /// Go never cut there: the chapter starts at the real `## Tests`, and
    /// Setup keeps its quote.
    func testQuotedHeadingIsNotTheSameTitleChapter() throws {
        let doc = "## Setup\n\n> ## Tests\n> Quoted note.\n\n## Tests\n\nReal tests.\n"
        // "## Setup" 0..<37, "## Tests" 37..<end.
        XCTAssertEqual(bytes(doc, 37..<45), "## Tests")
        let full = DocumentRendering.render(doc)
        XCTAssertEqual(full.headings.filter { $0.title == "Tests" && $0.level == 2 }.count, 2, "the quote draws a heading too")
        let ranges = SpecReviewChapterText.ranges(of: try chapters([
            ("ch:1", "Setup", 0, 37), ("ch:2", "Tests", 37, doc.utf8.count)
        ]), source: doc, in: full)
        XCTAssertEqual(ranges["ch:2"]?.location, headingOffset(full, "Tests", occurrence: 1), "the real heading")
        XCTAssertTrue(text(full, ranges["ch:1"])?.contains("Quoted note.") == true, "Setup keeps its quote")
        XCTAssertFalse(text(full, ranges["ch:1"])?.contains("Real tests.") == true)
        XCTAssertFalse(text(full, ranges["ch:2"])?.contains("Quoted note.") == true)
        XCTAssertTrue(text(full, ranges["ch:2"])?.contains("Real tests.") == true)
    }

    /// Headings whose render differs from Go's text (trailing `#`s, a link)
    /// are placed by their line, not their title.
    func testHeadingRenderedUnlikeGoTitleStillMatches() throws {
        let doc = "## A ##\n\nAlpha.\n\n## See [the docs](https://example.com)\n\nBeta.\n"
        // "## A ##" 0..<17, "## See" 17..<end.
        XCTAssertEqual(bytes(doc, 17..<23), "## See")
        let full = DocumentRendering.render(doc)
        let ranges = SpecReviewChapterText.ranges(of: try chapters([
            ("ch:1", "A ##", 0, 17), ("ch:2", "See [the docs](https://example.com)", 17, doc.utf8.count)
        ]), source: doc, in: full)
        XCTAssertEqual(ranges["ch:1"]?.location, headingOffset(full, "A"))
        XCTAssertEqual(ranges["ch:2"]?.location, headingOffset(full, "See the docs"))
        XCTAssertFalse(text(full, ranges["ch:1"])?.contains("Beta.") == true)
    }

    /// Go cut at a `## ` line that Markdown reads as part of an HTML block:
    /// no heading there, so that chapter is unplaced, and the chapter
    /// before it stops where the next block starts — never running on into
    /// the chapter after.
    func testUnmatchedHeadingDoesNotJoinTheNextChapter() throws {
        let doc = "## A\n\nAlpha.\n\n<div>\n## Ghost\n</div>\n\n## B\n\nBeta.\n"
        // "## A" 0..<20, "## Ghost" 20..<37, "## B" 37..<end.
        XCTAssertEqual(bytes(doc, 20..<28), "## Ghost")
        XCTAssertEqual(bytes(doc, 37..<41), "## B")
        let full = DocumentRendering.render(doc)
        let ranges = SpecReviewChapterText.ranges(of: try chapters([
            ("ch:1", "A", 0, 20), ("ch:2", "Ghost", 20, 37), ("ch:3", "B", 37, doc.utf8.count)
        ]), source: doc, in: full)
        XCTAssertNil(ranges["ch:2"])
        XCTAssertEqual(SpecReviewChapterText.paneState(expanded: true, full: full, range: ranges["ch:2"]), .unplaced)
        let a = try XCTUnwrap(ranges["ch:1"])
        let b = try XCTUnwrap(ranges["ch:3"])
        XCTAssertEqual(b.location, headingOffset(full, "B"))
        XCTAssertLessThanOrEqual(NSMaxRange(a), b.location, "A never runs into B")
        XCTAssertFalse(text(full, a)?.contains("Beta.") == true)
    }

    /// A re-run that gives a key other text gives its pane a new identity.
    func testPaneIdentityFollowsTheRange() {
        XCTAssertEqual(SpecReviewChapterText.paneIdentity(key: "ch:3", start: 10, end: 20),
                       SpecReviewChapterText.paneIdentity(key: "ch:3", start: 10, end: 20))
        XCTAssertNotEqual(SpecReviewChapterText.paneIdentity(key: "ch:3", start: 10, end: 20),
                          SpecReviewChapterText.paneIdentity(key: "ch:3", start: 30, end: 40))
    }

    /// Text after an unplaced chapter's HTML block, up to the next placed
    /// chapter, stays in the chapter before it: every top-level block is in
    /// one chapter's range, so a comment there shows on a page.
    func testTextAfterAnUnplacedChapterStaysWithThePreviousOne() throws {
        let doc = "## A\n\nAlpha.\n\n<div>\n## Ghost\n</div>\n\nGhost text.\n\n## B\n\nBeta.\n"
        XCTAssertEqual(bytes(doc, 20..<28), "## Ghost")
        XCTAssertEqual(bytes(doc, 50..<54), "## B")
        let full = DocumentRendering.render(doc)
        let ranges = SpecReviewChapterText.ranges(of: try chapters([
            ("ch:1", "A", 0, 20), ("ch:2", "Ghost", 20, 50), ("ch:3", "B", 50, doc.utf8.count)
        ]), source: doc, in: full)
        XCTAssertNil(ranges["ch:2"])
        let a = try XCTUnwrap(ranges["ch:1"])
        XCTAssertTrue(text(full, a)?.contains("Ghost text.") == true, text(full, a) ?? "")
        XCTAssertEqual(NSMaxRange(a), headingOffset(full, "B"), "A runs up to B, not into it")
    }

    /// cmark ends a line at CR, LF or CRLF: a lone CR before a chapter still
    /// puts the chapter on the line its heading is drawn from.
    func testLoneCarriageReturnCountsAsALine() throws {
        let doc = "## A\r\rAlpha.\n\n## B\n\nBeta.\n"
        XCTAssertEqual(bytes(doc, 14..<18), "## B")
        let full = DocumentRendering.render(doc)
        let ranges = SpecReviewChapterText.ranges(of: try chapters([
            ("ch:1", "A", 0, 14), ("ch:2", "B", 14, doc.utf8.count)
        ]), source: doc, in: full)
        XCTAssertEqual(ranges["ch:2"]?.location, headingOffset(full, "B"))
        XCTAssertEqual(ranges["ch:1"].map(NSMaxRange), headingOffset(full, "B"))
    }

    /// A long plan: every chapter gets exactly its own text.
    func testLongPlanChaptersEachHoldTheirOwnText() throws {
        var doc = ""
        var items: [(key: String, heading: String, start: Int, end: Int)] = []
        for index in 1...2000 {
            let start = doc.utf8.count
            doc += "## C\(index)\n\nBody \(index).\n\n"
            items.append(("ch:\(index)", "C\(index)", start, doc.utf8.count))
        }
        let full = DocumentRendering.render(doc)
        let ranges = SpecReviewChapterText.ranges(of: try chapters(items), source: doc, in: full)
        XCTAssertEqual(ranges.count, 2000)
        for index in [1, 2, 999, 2000] {
            let shown = try XCTUnwrap(text(full, ranges["ch:\(index)"]))
            XCTAssertTrue(shown.hasPrefix("C\(index)") && shown.contains("Body \(index).")
                          && !shown.contains("Body \(index + 1)."), shown)
        }
    }
}
