import XCTest
@testable import WatchtowerCore

final class RecordingSearchTests: XCTestCase {
    private func isMatch(
        _ query: String,
        title: String = "",
        event: String? = nil,
        notes: String? = nil,
        people: [String] = [],
        transcriptIDs: [String: Set<Int64>] = [:]
    ) -> Bool {
        RecordingSearch.isMatch(
            id: 1, haystack: RecordingHaystack(title: title, eventTitle: event, notes: notes, people: people),
            words: RecordingSearch.words(query), transcriptIDs: transcriptIDs)
    }

    // MARK: Words

    func testPunctuationSplitsTheQuery() {
        XCTAssertEqual(RecordingSearch.words("follow-up"), ["follow", "up"])
        XCTAssertEqual(RecordingSearch.words("anna@example.com"), ["anna", "example", "com"])
        XCTAssertEqual(RecordingSearch.words("  Q3 plan, v2 "), ["q3", "plan", "v2"])
        XCTAssertEqual(RecordingSearch.words("—!?"), [])
        XCTAssertEqual(RecordingSearch.words(""), [])
    }

    func testMarksStayWithTheirWord() {
        XCTAssertEqual(RecordingSearch.words("किताब"), ["किताब"])
        XCTAssertEqual(RecordingSearch.words("\u{0301}acme"), ["acme"], "a mark with no letter before it is not a word")
        XCTAssertEqual(RecordingSearch.words("\u{2764}\u{FE0F}acme"), ["acme"])
    }

    /// Foundation keeps a joiner inside one Character; the index splits there.
    func testAJoinerSplitsAWord() {
        XCTAssertEqual(RecordingSearch.words("می\u{200C}خواهم"), ["می", "خواهم"])
    }

    func testDecomposedQueryFindsTheSameWord() {
        let decomposed = "дизаи\u{0306}"
        XCTAssertEqual(RecordingSearch.words(decomposed).map { Array($0.utf8) }, [Array("дизай".utf8)])
        XCTAssertTrue(isMatch(decomposed, title: "Новый дизайн"))
        XCTAssertTrue(isMatch("дизай", title: "Новый дизаи\u{0306}н"))
        XCTAssertFalse(isMatch("дизаи", title: "Новый дизаи\u{0306}н"))
    }

    func testAStressMarkDoesNotHideAWord() {
        XCTAssertTrue(isMatch("замок", title: "За\u{0301}мок"))
        XCTAssertTrue(isMatch("за\u{0301}мок", title: "Замок"))
    }

    // MARK: Matching

    func testWordsMayMatchInDifferentFields() {
        let inTranscript: [String: Set<Int64>] = ["launch": [1], "budget": [2]]
        XCTAssertTrue(isMatch("acme launch", people: ["Acme"], transcriptIDs: inTranscript))
        XCTAssertFalse(isMatch("acme budget", people: ["Acme"], transcriptIDs: inTranscript))
        XCTAssertTrue(isMatch("wee pric ann ship", title: "Weekly", event: "Pricing", notes: "Ship it", people: ["Anna Smith"]))
    }

    func testAWordMatchesOnlyFromItsBeginning() {
        XCTAssertTrue(isMatch("meetin", title: "Team meeting"))
        XCTAssertFalse(isMatch("eeting", title: "Team meeting"))
        XCTAssertTrue(isMatch("anna@example.com", people: ["anna@example.com"]))
    }

    /// The index compares bytes, so a prefix may end inside a Character.
    func testAPrefixMayEndInsideACharacter() {
        XCTAssertTrue(isMatch("कित", title: "किताब"))
        XCTAssertTrue(isMatch("क", title: "किताब"))
    }

    func testMatchesReturnsTheWholeWordsInTheOriginalText() {
        let text = "Café, cafeteria – decaf ЁЛКА"
        let found = RecordingSearch.matches(in: text, words: RecordingSearch.words("cafe елк"))
        XCTAssertEqual(found.map { String(text[$0]) }, ["Café", "cafeteria", "ЁЛКА"])
        XCTAssertEqual(RecordingSearch.matches(in: text, words: []), [])
    }

    // MARK: Place

    private func place(_ text: String, _ query: String) throws -> (text: String, match: String) {
        let excerpt = try XCTUnwrap(RecordingSearch.place(in: text, words: RecordingSearch.words(query)))
        return (excerpt.text, String(excerpt.text[excerpt.match]))
    }

    func testPlaceIsAboutEightyCharactersAroundTheMatch() throws {
        let filler = Array(repeating: "filler", count: 40).joined(separator: " ")

        let start = try place("launch " + filler, "laun")
        XCTAssertEqual(start.match, "launch")
        XCTAssertTrue(start.text.hasPrefix("launch filler"))
        XCTAssertTrue(start.text.hasSuffix(" filler…"), start.text)

        let middle = try place(filler + " launch " + filler, "laun")
        XCTAssertEqual(middle.match, "launch")
        XCTAssertTrue(middle.text.hasPrefix("…filler "), middle.text)
        XCTAssertTrue(middle.text.hasSuffix(" filler…"), middle.text)

        let end = try place(filler + " launch", "laun")
        XCTAssertEqual(end.match, "launch")
        XCTAssertTrue(end.text.hasPrefix("…filler "), end.text)
        XCTAssertTrue(end.text.hasSuffix("filler launch"), end.text)

        for text in [start.text, middle.text, end.text] {
            XCTAssertTrue((66...82).contains(text.count), "\(text.count): \(text)")
        }
    }

    func testPlaceKeepsAnEmojiBesideTheMatchWhole() throws {
        let family = "👨‍👩‍👧‍👦"
        let filler = Array(repeating: "filler", count: 40).joined(separator: " ")
        let found = try place("\(filler) \(family)launch\(family) \(filler)", "launch")
        XCTAssertEqual(found.match, "launch")
        XCTAssertTrue(found.text.contains("filler \(family)launch\(family) filler"), found.text)
    }

    func testPlaceOfAShortTextIsTheWholeTextOnOneLine() throws {
        let found = try place("[Anna Smith] hello\n[Speaker 2] launch\n", "launch")
        XCTAssertEqual(found.text, "[Anna Smith] hello [Speaker 2] launch")
        XCTAssertEqual(found.match, "launch")
    }

    /// A language without spaces makes one long word: it is cut too.
    func testPlaceCutsAVeryLongWord() throws {
        let found = try place(String(repeating: "会", count: 500), "会")
        XCTAssertEqual(found.text, String(repeating: "会", count: 80) + "…")
        XCTAssertEqual(found.match, String(repeating: "会", count: 80))
    }

    func testPlaceIsNilWithoutAMatch() {
        XCTAssertNil(RecordingSearch.place(in: "nothing here", words: ["launch"]))
        XCTAssertNil(RecordingSearch.place(in: "nothing here", words: []))
        XCTAssertNil(RecordingSearch.place(in: "", words: ["launch"]))
    }
}
