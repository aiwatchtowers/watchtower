import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// Why a recording has no recap or chapters: the rows of `ai_local_state`
/// (written by Go, internal/db/meeting_local_state.go) and the lines they give.
final class RecordingLocalStateTests: XCTestCase {
    // MARK: - The rows

    private func fetch(_ rows: String..., isPrivate: Bool = false) throws -> RecordingLocalState? {
        let queue = try TestDatabase.create()
        return try queue.write { db in
            try TestDatabase.insertMeetingTranscript(db, id: 7, isPrivate: isPrivate)
            for row in rows {
                try db.execute(sql: "INSERT INTO ai_local_state (kind, tag, item, attempts, at) VALUES \(row)")
            }
            return try RecordingLocalStateQueries.fetch(db, transcriptIDs: [7])[7]
        }
    }

    func testNoRowsGiveNoState() throws {
        XCTAssertNil(try fetch())
    }

    func testWaitingRowsAreReadPerResult() throws {
        let state = try fetch("('waiting', 'meeting.recap', '7', 0, '2026-12-24T10:00:00Z')",
                              "('waiting', 'meeting.chapters', '7', 0, '2026-12-24T10:00:00Z')")
        XCTAssertEqual(state, RecordingLocalState(recap: .waiting, chapters: .waiting))
    }

    func testAttemptsOfASkippedRowSayWhy() throws {
        let reasons: [(Int, RecordingLocalState.Reason)] = [(0, .tooLong), (1, .unusableAnswer), (3, .noAnswer)]
        for (attempts, reason) in reasons {
            let state = try fetch("('skipped', 'meeting.recap', '7', \(attempts), '2026-12-24T10:00:00Z')")
            XCTAssertEqual(state, RecordingLocalState(recap: reason), "attempts \(attempts)")
        }
    }

    func testRowsOfOthersAndFailingRowsAreLeftOut() throws {
        XCTAssertNil(try fetch("('waiting', 'meeting.recap', '70', 0, '2026-12-24T10:00:00Z')",
                               "('waiting', 'digest.channel', '7', 0, '2026-12-24T10:00:00Z')",
                               "('failing', 'meeting.recap', '7', 0, '2026-12-24T10:00:00Z')"))
    }

    /// MEETPRIV-01: nothing is ever made for it, so nothing waits.
    func testAPrivateRecordingHasNoState() throws {
        XCTAssertNil(try fetch("('waiting', 'meeting.recap', '7', 0, '2026-12-24T10:00:00Z')", isPrivate: true))
    }

    // MARK: - The lines

    func testRecapLines() {
        func text(_ reason: RecordingLocalState.Reason, hasRecap: Bool = false) -> String? {
            RecordingLocalState(recap: reason).recapLine(hasRecap: hasRecap)
        }
        XCTAssertEqual(text(.waiting), "Recap is waiting for the local model")
        XCTAssertEqual(text(.tooLong), "This meeting is too long for the local model")
        XCTAssertEqual(text(.unusableAnswer), "The local model's answer can't be used")
        XCTAssertEqual(text(.noAnswer), "The AI model took too long to answer")
        XCTAssertNil(RecordingLocalState().recapLine(hasRecap: false))
    }

    /// A skipped row outlives a later successful retry; a waiting one goes
    /// with its result, so beside a recap it is about another one.
    func testASkippedLineGoesWithTheRecapAndAWaitingOneWithItsRow() {
        for reason in [RecordingLocalState.Reason.tooLong, .unusableAnswer, .noAnswer] {
            XCTAssertNil(RecordingLocalState(recap: reason).recapLine(hasRecap: true))
        }
        XCTAssertNotNil(RecordingLocalState(recap: .waiting).recapLine(hasRecap: true))
    }

    func testChaptersLineUnderARecap() {
        let waiting = RecordingLocalState(chapters: .waiting)
        XCTAssertEqual(waiting.chaptersLine(hasRecap: true, hasChapters: false),
                       "Chapters are waiting for the local model")
        let tooLong = RecordingLocalState(chapters: .tooLong)
        XCTAssertEqual(tooLong.chaptersLine(hasRecap: true, hasChapters: false),
                       "This meeting is too long for the local model")
        XCTAssertNil(tooLong.chaptersLine(hasRecap: true, hasChapters: true))
        XCTAssertNil(waiting.chaptersLine(hasRecap: true, hasChapters: true))
    }

    /// The same file holds Go to them (internal/localonly/wait_test.go).
    func testTheItemTextsAreGos() throws {
        let fixture = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Core
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("internal/localonly/testdata/item_texts.json")
        let texts = try JSONDecoder().decode([String: String].self, from: Data(contentsOf: fixture))
        XCTAssertEqual(texts["too_long"], LocalItemText.tooLong)
        XCTAssertEqual(texts["bad_reply"], LocalItemText.unusableAnswer)
    }

    func testOneLineWhenBothWaitForTheSameReason() {
        let both = RecordingLocalState(recap: .tooLong, chapters: .tooLong)
        XCTAssertNil(both.chaptersLine(hasRecap: false, hasChapters: false))
        // The recap was pasted since: its own line is gone, the chapters' is not.
        XCTAssertNotNil(both.chaptersLine(hasRecap: true, hasChapters: false))
        let mixed = RecordingLocalState(recap: .unusableAnswer, chapters: .waiting)
        XCTAssertNotNil(mixed.chaptersLine(hasRecap: false, hasChapters: false))
    }
}
