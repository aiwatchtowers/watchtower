import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// `HookNotice`, half of a Go/Swift pair: the table is the one Go's
/// `TestWithHookNotice` runs (internal/sessionstart/testdata/start_notice.json).
final class HookNoticeTests: XCTestCase {
    private static func hooks(_ reason: String) -> String {
        "Watchtower's Copilot hooks are not installed, so the board will not follow this session: \(reason)"
            + ". Watchtower tries again at the next start."
    }

    private let old = hooks("a: b. c")
    private let now = hooks("other")

    private struct Table: Decodable {
        struct Case: Decodable {
            let name: String
            let held: String
            let sentence: String
            let want: String
        }
        let agent: String
        let texts: [String: String]
        let cases: [Case]

        /// `{name}` in a case is one of the texts.
        func fill(_ text: String) -> String {
            texts.reduce(text) { $0.replacingOccurrences(of: "{\($1.key)}", with: $1.value) }
        }
    }

    private func table() throws -> Table {
        let url = URL(fileURLWithPath: #filePath) // …/WatchtowerDesktop/Tests/Core/<this file>
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("internal/sessionstart/testdata/start_notice.json")
        return try JSONDecoder().decode(Table.self, from: Data(contentsOf: url))
    }

    func testReplacingIsGosWithHookNotice() throws {
        let table = try table()
        XCTAssertFalse(table.cases.isEmpty)
        for c in table.cases {
            let sentence = table.fill(c.sentence)
            let got = HookNotice.replacing(in: table.fill(c.held), agent: table.agent, with: sentence)
            XCTAssertEqual(got, table.fill(c.want), c.name)
            XCTAssertEqual(HookNotice.replacing(in: got, agent: table.agent, with: sentence), got, "\(c.name), once more")
            if sentence.isEmpty {
                XCTAssertEqual(HookNotice.replacing(in: table.fill(c.held), agent: table.agent, with: nil), table.fill(c.want), c.name)
            }
        }
    }

    func testTheSentencesInANotice() throws {
        let doubt = try XCTUnwrap(try table().texts["doubt"])
        XCTAssertEqual(HookNotice.sentences(in: "Placed. " + old + " Setup failed.", agent: "Copilot"), [old])
        XCTAssertEqual(HookNotice.sentences(in: [doubt, "Placed.", old, doubt].joined(separator: " "), agent: "Copilot"), [old, doubt])
        XCTAssertEqual(HookNotice.sentences(in: "Placed.", agent: "Copilot"), [])
        XCTAssertEqual(HookNotice.sentences(in: old + doubt, agent: "Acme"), [])
    }

    /// Go's `freshNotice` with both of its reasons.
    func testStartedFreshIsGosSentence() throws {
        let texts = try table().texts
        let gone = HookNotice.startedFresh(.conversationGone, agent: "Copilot")
        XCTAssertEqual(gone, texts["fresh"])
        XCTAssertEqual(HookNotice.startedFresh(.noConversation, agent: "Copilot"), texts["noid"])
        XCTAssertEqual(HookNotice.sentences(in: "Placed. " + gone + " Setup failed.", agent: "Copilot"), [gone])
        XCTAssertFalse(HookNotice.saysHooksMissing(gone, agent: "Copilot"))
    }

    // MARK: - The row

    private func withRow(_ body: (DatabasePool, Int64) async throws -> Void) async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let id = try await pool.write { db in
            let workbench = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
            return try TerminalSessionQueries.create(db, .init(
                projectID: workbench, kind: .init(rawValue: "copilot"), title: "c", folderPath: "/tmp/acme",
                agentSessionID: "00000000-0000-4000-8000-000000000031"
            )).id
        }
        try await body(pool, id)
    }

    private func notice(_ pool: DatabasePool, _ id: Int64) async throws -> String? {
        try await pool.read { try String.fetchOne($0, sql: "SELECT start_notice FROM terminal_sessions WHERE id = ?", arguments: [id]) }
    }

    private func set(_ text: String, _ pool: DatabasePool, _ id: Int64) async throws {
        try await pool.write { try $0.execute(sql: "UPDATE terminal_sessions SET start_notice = ? WHERE id = ?", arguments: [text, id]) }
    }

    func testRecordAddsReplacesAndClears() async throws {
        try await withRow { pool, id in
            for (sentence, want) in [(old, old), (now, now), (nil, nil)] as [(String?, String?)] {
                try await HookNotice.record(sentence, row: id, agent: "Copilot", in: pool)
                let held = try await notice(pool, id)
                XCTAssertEqual(held, want, "an emptied notice is NULL")
            }
        }
    }

    /// A write is good only over the text that was read: another writer's wins.
    func testAWriteOverAnotherWritersTextIsRefused() async throws {
        try await withRow { pool, id in
            try await set("Placed.", pool, id)
            let stale = try await pool.write { [now] in
                try TerminalSessionQueries.replaceStartNotice($0, id: id, launchGen: nil, held: "", with: now)
            }
            XCTAssertFalse(stale)
            var held = try await notice(pool, id)
            XCTAssertEqual(held, "Placed.")
            try await HookNotice.record(now, row: id, agent: "Copilot", in: pool)
            held = try await notice(pool, id)
            XCTAssertEqual(held, "Placed. " + now, "read again, both texts stay")
        }
    }

    /// Only the launch that owns the row writes: a relaunch's sentence that
    /// comes after another launch, between the read and the write too, is dropped.
    func testAnOlderLaunchLeavesTheNotice() async throws {
        try await withRow { pool, id in
            try await set("Placed.", pool, id)
            let gen = try await pool.write { try TerminalSessionQueries.touch($0, id: id) }
            let own = try XCTUnwrap(gen)
            let later = try await pool.write { try TerminalSessionQueries.touch($0, id: id) }
            let late = try await pool.write { [now] in
                try TerminalSessionQueries.replaceStartNotice($0, id: id, launchGen: own, held: "Placed.", with: now)
            }
            XCTAssertFalse(late)
            try await HookNotice.record(now, row: id, launchGen: own, agent: "Copilot", in: pool)
            var held = try await notice(pool, id)
            XCTAssertEqual(held, "Placed.")
            try await HookNotice.record(now, row: id, launchGen: later, agent: "Copilot", in: pool)
            held = try await notice(pool, id)
            XCTAssertEqual(held, "Placed. " + now)
        }
    }

    /// A row that is gone or marked for deletion takes no notice, and that is
    /// no error.
    func testADeletingOrGoneRowIsLeftAlone() async throws {
        try await withRow { pool, id in
            try await pool.write {
                try $0.execute(sql: "UPDATE terminal_sessions SET delete_requested_at = '2026-01-01T00:00:00Z' WHERE id = ?", arguments: [id])
            }
            try await HookNotice.record(now, row: id, agent: "Copilot", in: pool)
            let held = try await notice(pool, id)
            XCTAssertNil(held)
            try await HookNotice.record(now, row: id + 100, agent: "Copilot", in: pool)
        }
    }
}
