import XCTest
import GRDB
import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// `RememberCenter.loadOutcomes`: the marks of a composed turn's recorded
/// `remember:` outcomes (`instruction_chat_outcomes`, falling back to the
/// ledger line), spec 2026-11-28 "Who writes which rows".
@MainActor
final class RememberCenterOutcomeTests: XCTestCase {
    private final class FakeCLI: RememberCLI, @unchecked Sendable {
        func remember(text: String, conversationID: Int64, messageID: Int64) async throws -> InstructionRememberResult {
            .init(outcome: "added", lineID: nil)
        }

        func forget(lineID: Int64) async throws -> Bool { true }
    }

    private var pool: DatabasePool!
    private var path: String!

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
    }

    override func tearDown() {
        TestDatabase.cleanup(path: path)
    }

    @discardableResult
    private func line(_ messageID: Int64) throws -> Int64 {
        try pool.write { db in
            try db.execute(sql: """
                INSERT INTO instruction_chat_lines (line, conversation_id, message_id, added_at)
                VALUES ('be brief', 1, ?, '2026-10-07T10:00:00Z')
                """, arguments: [messageID])
            return db.lastInsertedRowID
        }
    }

    private func outcome(_ messageID: Int64, _ outcome: String, lineID: Int64? = nil) throws {
        try pool.write { db in
            try db.execute(sql: """
                INSERT INTO instruction_chat_outcomes (message_id, conversation_id, outcome, line_id, added_at)
                VALUES (?, 1, ?, ?, '2026-10-07T10:00:00Z')
                """, arguments: [messageID, outcome, lineID])
        }
    }

    func testEveryRecordedOutcomeHasItsMark() throws {
        let added = try line(1)
        try outcome(1, "added", lineID: added)
        try outcome(2, "already_present")
        try outcome(3, "too_long")
        try outcome(4, "empty")
        try outcome(5, "not_owner_text")
        try outcome(6, "failed")
        let center = RememberCenter(cli: FakeCLI(), dbPool: pool)
        center.loadOutcomes(messageIDs: [1, 2, 3, 4, 5, 6, 7], announcing: [])
        XCTAssertEqual(center.mark(for: 1), .remembered(lineID: added))
        XCTAssertEqual(center.mark(for: 2), .alreadyPresent)
        XCTAssertEqual(center.mark(for: 3), .full)
        XCTAssertEqual(center.mark(for: 4), .empty)
        XCTAssertEqual(center.mark(for: 5), .failed(RememberCenter.notOwnerText))
        XCTAssertEqual(center.mark(for: 6), .failed(RememberCenter.notSaved))
        XCTAssertNil(center.mark(for: 7), "neither row: no mark")
        XCTAssertEqual(center.revision, 0)
    }

    /// `added` with a NULL `line_id` takes the ledger line for the message.
    func testAddedWithoutALineIDUsesTheLedgerLine() throws {
        let ledger = try line(1)
        try outcome(1, "added")
        let center = RememberCenter(cli: FakeCLI(), dbPool: pool)
        center.loadOutcomes(messageIDs: [1], announcing: [1])
        XCTAssertEqual(center.mark(for: 1), .remembered(lineID: ledger))
        XCTAssertEqual(center.revision, 1, "a new addition is announced")
    }

    /// The line was forgotten since (Settings, another device's Undo): no
    /// Undo that cannot succeed, the mark says it is gone.
    func testAddedWhoseLineIsGoneShowsItRemoved() throws {
        try outcome(1, "added", lineID: 99)
        try outcome(2, "added")
        let center = RememberCenter(cli: FakeCLI(), dbPool: pool)
        center.loadOutcomes(messageIDs: [1, 2], announcing: [1, 2])
        XCTAssertEqual(center.mark(for: 1), .notFound)
        XCTAssertEqual(center.mark(for: 2), .notFound)
        XCTAssertEqual(center.revision, 0, "nothing was added")
    }

    /// A mark already known stays: an Undo is not undone by a later read.
    func testAKnownMarkIsKept() async throws {
        let added = try line(1)
        try outcome(1, "added", lineID: added)
        let center = RememberCenter(cli: FakeCLI(), dbPool: pool)
        center.loadOutcomes(messageIDs: [1], announcing: [])
        await center.undo(messageID: 1)
        XCTAssertEqual(center.mark(for: 1), .undone)
        center.loadOutcomes(messageIDs: [1], announcing: [1])
        XCTAssertEqual(center.mark(for: 1), .undone)
    }
}
