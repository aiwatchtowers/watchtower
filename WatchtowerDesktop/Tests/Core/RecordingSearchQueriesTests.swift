import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

final class RecordingSearchQueriesTests: XCTestCase {
    /// The ids whose transcript holds every word of `query`.
    private func ids(_ db: Database, _ query: String) throws -> Set<Int64>? {
        try RecordingSearch.words(query)
            .map { try RecordingSearchQueries.transcriptMatches(db, word: $0) }
            .reduce(nil) { $0?.intersection($1) ?? $1 }
    }

    // MARK: The index and `fold`

    func testFoldAgreesWithTheIndex() throws {
        let cases: [(text: String, query: String, found: Bool)] = [
            ("дизайн", "дизай", true),
            ("дизайн", "дизаи", false),
            ("ёлка", "елка", true),
            ("елка", "ёлка", true),
            ("ЁЛКА", "елка", true),
            ("їжак", "іжак", false),
            ("café", "cafe", true),
            ("cafe", "café", true),
            ("ACME", "acme", true),
            ("МОСКВА", "моск", true),
            ("किताब", "किता", true),
            ("שָׁלוֹם", "שָׁלוֹם", true),
            ("за\u{0301}мок", "замок", true),
            ("ΟΔΟΣ", "οδος", true),
            ("οδος", "ΟΔΟΣ", true)
        ]
        for (text, query, found) in cases {
            let queue = try TestDatabase.create()
            let inIndex = try queue.write { db in
                try TestDatabase.insertMeetingTranscript(db, id: 1, transcriptText: text)
                return try ids(db, query) == [1]
            }
            XCTAssertEqual(inIndex, found, "index: \(text)/\(query)")

            let inTitle = RecordingSearch.isMatch(
                id: 1, haystack: RecordingHaystack(title: text, eventTitle: nil, notes: nil, people: []),
                words: RecordingSearch.words(query), transcriptIDs: [:])
            XCTAssertEqual(inTitle, found, "title: \(text)/\(query)")
        }
    }

    func testRussianWordWithShortIEndToEnd() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            try TestDatabase.insertMeetingTranscript(db, id: 1, transcriptText: "обсудили новый дизайн")
            try TestDatabase.insertMeetingTranscript(db, id: 2, transcriptText: "обсудили бюджет")
            XCTAssertEqual(try ids(db, "дизай"), [1])
            XCTAssertEqual(try ids(db, "обсуд"), [1, 2])
        }
    }

    func testQuerySyntaxIsPlainText() throws {
        XCTAssertEqual(RecordingSearch.words("—!?"), [])
        let queue = try TestDatabase.create()
        try queue.write { db in
            try TestDatabase.insertMeetingTranscript(db, id: 1, transcriptText: "a and b")
            try TestDatabase.insertMeetingTranscript(db, id: 2, transcriptText: "a b near")
            try TestDatabase.insertMeetingTranscript(db, id: 3, transcriptText: "col says x")
            XCTAssertNil(try ids(db, "\""))
            XCTAssertNil(try ids(db, "*"))
            XCTAssertEqual(try ids(db, "a AND b"), [1], "AND is a word to find, not an operator")
            XCTAssertEqual(try ids(db, "NEAR(a b)"), [2])
            XCTAssertEqual(try ids(db, "col:x"), [3])
            XCTAssertEqual(try ids(db, "\"near*"), [2])
        }
    }

    /// `detail=none` answers a term it splits in two with an error.
    func testNoOutputOfWordsIsSplitByTheIndex() throws {
        let texts = ["می\u{200C}خواهم", "ที่นี่", "\u{0301}acme", "\u{2764}\u{FE0F}acme", "acme\u{2764}\u{FE0F}"]
        let queue = try TestDatabase.create()
        try queue.write { db in
            for (offset, text) in texts.enumerated() {
                let words = RecordingSearch.words(text)
                XCTAssertFalse(words.isEmpty, text)
                try TestDatabase.insertMeetingTranscript(
                    db, id: Int64(offset + 1), transcriptText: words.joined(separator: " "))
                for word in words {
                    XCTAssertTrue(try RecordingSearchQueries.transcriptMatches(db, word: word).contains(Int64(offset + 1)), text)
                }
            }
        }
    }

    func testAStoredWordWithAJoinerIsFoundByItsSecondPart() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            try TestDatabase.insertMeetingTranscript(db, id: 1, transcriptText: "می\u{200C}خواهم")
            XCTAssertEqual(try ids(db, "خواهم"), [1])
            XCTAssertEqual(try ids(db, "می\u{200C}خواهم"), [1])
        }
    }

    func testPrivateRecordingsAreFound() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            try TestDatabase.insertCalendarEvent(db, id: "evt-1", organizerEmail: "anna@example.com", attendees: Self.attendees)
            try TestDatabase.insertMeetingTranscript(
                db, id: 1, eventID: "evt-1", transcriptText: "launch", notesMD: "notes", isPrivate: true)
            XCTAssertEqual(try RecordingSearchQueries.transcriptMatches(db, word: "laun"), [1])
            XCTAssertEqual(try RecordingSearchQueries.fetchFields(db).map(\.id), [1])
            XCTAssertEqual(try RecordingSearchQueries.fetchPeople(db).map(\.names), [["Anna Smith", "bob@example.com"]])
            XCTAssertEqual(try RecordingSearchQueries.fetchTranscript(db, id: 1), "launch")
        }
    }

    // MARK: Fields and people

    private static let attendees = """
        [{"email":"anna@example.com","display_name":"Anna Smith","response_status":"accepted","slack_user_id":""},
         {"email":"bob@example.com","display_name":"","response_status":"","slack_user_id":""}]
        """

    private func segments(_ lines: [(speaker: String, deleted: Bool)]) throws -> String {
        try XCTUnwrap(TranscriptSegments.encode(lines.enumerated().map { offset, line in
            TranscriptUtterance(idx: offset, startSec: 0, endSec: 1, speaker: line.speaker, text: "hi", deleted: line.deleted)
        }))
    }

    func testFetchFieldsReadsNotesAndAttendees() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            try TestDatabase.insertCalendarEvent(db, id: "evt-1", organizerEmail: "anna@example.com", attendees: Self.attendees)
            try TestDatabase.insertCalendarEvent(db, id: "evt-2", attendees: "not json")
            try TestDatabase.insertMeetingTranscript(db, id: 1, eventID: "evt-1", notesMD: "# Plan")
            try TestDatabase.insertMeetingTranscript(db, id: 2)
            try TestDatabase.insertMeetingTranscript(db, id: 3, eventID: "evt-2")
            XCTAssertEqual(try RecordingSearchQueries.fetchFields(db), [
                RecordingFields(id: 1, notes: "# Plan", attendees: ["Anna Smith", "bob@example.com"]),
                RecordingFields(id: 2, notes: nil, attendees: []),
                RecordingFields(id: 3, notes: nil, attendees: [])
            ])
        }
    }

    func testFetchPeopleSkipsDeletedLinesAndBadJSON() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            try TestDatabase.insertCalendarEvent(db, id: "evt-1", organizerEmail: "anna@example.com", attendees: Self.attendees)
            try TestDatabase.insertCalendarEvent(db, id: "evt-2", attendees: "{broken")
            let lines = try segments([("Speaker 2", false), ("Anna Smith", false), ("Speaker 2", false), ("Carl Jones", true)])
            try TestDatabase.insertMeetingTranscript(db, id: 1, eventID: "evt-1", segmentsJSON: lines)
            try TestDatabase.insertMeetingTranscript(db, id: 2, segmentsJSON: "[broken")
            try TestDatabase.insertMeetingTranscript(db, id: 3, eventID: "evt-2")
            try TestDatabase.insertMeetingTranscript(db, id: 4, segmentsJSON: try segments([("Dana Lee", false)]))
            let people = try RecordingSearchQueries.fetchPeople(db)
            XCTAssertEqual(people.map(\.id), [1, 2, 3, 4])
            XCTAssertEqual(people.map(\.names), [["Speaker 2", "Anna Smith", "bob@example.com"], [], [], ["Dana Lee"]])
            XCTAssertEqual(people.map(\.speakers), [["Speaker 2", "Anna Smith"], [], [], ["Dana Lee"]])
        }
    }

    /// The people of an event are `CalendarEvent.attendeesIncludingOrganizer`.
    func testRoomsAreNotPeopleAndTheOrganizerIs() throws {
        let namedRoom = "room-1@resource.calendar.google.com" // leak-check:allow
        let unnamedRoom = "room-2@resource.calendar.google.com" // leak-check:allow
        let rooms = """
            {"email":"\(namedRoom)","display_name":"Room 4.12","response_status":"accepted","slack_user_id":""},
            {"email":"\(unnamedRoom)","display_name":"","response_status":"accepted","slack_user_id":""}
            """
        let anna = #"{"email":"anna@example.com","display_name":"Anna Smith","response_status":"accepted","slack_user_id":""}"#
        let queue = try TestDatabase.create()
        try queue.write { db in
            try TestDatabase.insertCalendarEvent(
                db, id: "evt-1", organizerEmail: "carl@example.com", attendees: "[\(rooms),\(anna)]")
            try TestDatabase.insertCalendarEvent(
                db, id: "evt-2", organizerEmail: "carl@example.com", attendees: "[\(rooms)]")
            try TestDatabase.insertMeetingTranscript(db, id: 1, eventID: "evt-1")
            try TestDatabase.insertMeetingTranscript(db, id: 2, eventID: "evt-2")
            let expected = [["Anna Smith", "carl@example.com"], []]
            XCTAssertEqual(try RecordingSearchQueries.fetchFields(db).map(\.attendees), expected)
            XCTAssertEqual(try RecordingSearchQueries.fetchPeople(db).map(\.names), expected)
        }
    }

    func testFetchTranscriptOfAMissingRowIsNil() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            try TestDatabase.insertMeetingTranscript(db, id: 1, transcriptText: "launch")
            XCTAssertEqual(try RecordingSearchQueries.fetchTranscript(db, id: 1), "launch")
            XCTAssertNil(try RecordingSearchQueries.fetchTranscript(db, id: 2))
        }
    }
}
