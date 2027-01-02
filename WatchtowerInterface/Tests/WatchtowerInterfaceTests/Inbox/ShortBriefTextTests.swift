import WatchtowerInterface
import XCTest

/// The short brief's words over Go's own cases
/// (`internal/inboxfeed/testdata/short_brief_cases.json`): Go builds each
/// case's `short` on a real database, and this checks what it shows.
final class ShortBriefTextTests: XCTestCase {
    private typealias Fix = InboxFixtures

    private struct File: Decodable { let cases: [Case] }

    private struct Case: Decodable {
        struct Shown: Decodable {
            struct Line: Decodable, Equatable {
                let title: String
                let reason: String
                let button: String?
            }

            let row: String
            let sentence: String?
            let lines: [Line]?
        }

        let name: String
        let tz: String
        let short: ShortBrief?
        /// Nil: the feed fails, and there is nothing to show.
        let shown: Shown?
    }

    private func cases() throws -> [Case] {
        var url = URL(fileURLWithPath: #filePath)
        for _ in 0..<5 { url.deleteLastPathComponent() }
        url.appendPathComponent("internal/inboxfeed/testdata/short_brief_cases.json")
        return try JSONDecoder().decode(File.self, from: Data(contentsOf: url)).cases
    }

    func testSharedCases() throws {
        let cases = try cases().filter { $0.shown != nil }
        XCTAssertGreaterThan(cases.count, 70)
        for item in cases {
            let shown = try XCTUnwrap(item.shown, item.name)
            let zone = try XCTUnwrap(TimeZone(identifier: item.tz), item.name)

            let brief = try Fix.legacy("brief-2026-12-08", kind: .morningBrief) {
                $0.legacy?.dayTitle = shown.row
                $0.legacy?.short = item.short
            }
            let list = InboxListModel(
                feed: Fix.feed(folders: [Fix.root], cards: [brief]), filter: .all, platform: .phone, hidden: InboxHiddenRows(),
                now: try Fix.date("2026-12-08T07:00:00Z"), timeZone: zone, expanding: [], olderOpen: false
            )
            XCTAssertEqual(list.groups.first?.entries.first?.detail, shown.row, item.name)

            guard let short = item.short else {
                XCTAssertNil(shown.lines, item.name)
                continue
            }
            XCTAssertEqual(short.lines.map {
                Case.Shown.Line(title: $0.title, reason: ShortBriefText.reason($0, timeZone: zone), button: ShortBriefText.button($0))
            }, shown.lines, item.name)
            XCTAssertEqual(ShortBriefText.sentence(short), shown.sentence, item.name)
            XCTAssertEqual(try JSONDecoder().decode(ShortBrief.self, from: JSONEncoder().encode(short)), short, item.name)
        }
    }

    func testAMeetingsHourIsTheClients() throws {
        let line = try line(#"""
        {"title":"P","reason":"You run it","action":"prepare","ref_kind":"event","ref_id":"e1","start":"2026-12-08T10:00:00Z"}
        """#)
        XCTAssertEqual(ShortBriefText.reason(line, timeZone: try XCTUnwrap(TimeZone(identifier: "Europe/Berlin"))),
                       "You run it, starts at 11:00")
        XCTAssertEqual(ShortBriefText.reason(line, timeZone: try XCTUnwrap(TimeZone(identifier: "America/New_York"))),
                       "You run it, starts at 05:00")
        XCTAssertEqual(ShortBriefText.start(line), Date(timeIntervalSince1970: 1_796_724_000))
    }

    func testOpenBecomesClose() throws {
        let line = try line(#"{"title":"T","reason":"Due today","action":"open","ref_kind":"target","ref_id":"1"}"#)
        XCTAssertEqual(ShortBriefText.button(line), "Open")
        XCTAssertEqual(ShortBriefText.button(line, isOpen: true), "Close")
        XCTAssertNil(ShortBriefText.start(line))
        XCTAssertEqual(ShortBriefText.whatElse, "What else happened")
    }

    /// A newer tower's action, kind or sentence: the line keeps its words and has no button.
    func testUnknownActionOrKindHasNoButton() throws {
        for json in [
            #"{"title":"T","reason":"R","action":"dance","ref_kind":"target","ref_id":"1"}"#,
            #"{"title":"T","reason":"R","action":"open","ref_kind":"parcel","ref_id":"1"}"#,
            #"{"title":"T","reason":"R","ref_kind":"issue","ref_id":"DEMO-1"}"#
        ] {
            let line = try line(json)
            XCTAssertNil(ShortBriefText.button(line), json)
            XCTAssertNil(ShortBriefText.button(line, isOpen: true), json)
            XCTAssertEqual(line.title, "T")
            XCTAssertEqual(ShortBriefText.reason(line, timeZone: .gmt), "R")
        }
        let short = try JSONDecoder().decode(ShortBrief.self, from: Data(#"{"lines":[],"sentence":"later"}"#.utf8))
        XCTAssertNil(ShortBriefText.sentence(short))
    }

    /// An older tower says nothing of a short brief: the client draws the present card.
    func testAPayloadWithoutShortDecodesToNil() throws {
        let json = #"{"kind":"morning_brief","items":[],"attention":[],"history":[],"day_title":"Your day"}"#
        let section = try JSONDecoder().decode(LegacySection.self, from: Data(json.utf8))
        XCTAssertNil(section.short)
        XCTAssertFalse(String(bytes: try JSONEncoder().encode(section), encoding: .utf8)?.contains("short") ?? true)
    }

    private func line(_ json: String) throws -> BriefLine {
        try JSONDecoder().decode(BriefLine.self, from: Data(json.utf8))
    }
}
