import Foundation
import XCTest
@testable import WatchtowerCore

/// Go↔Swift dual path: the session host and the app read
/// `terminal_sessions.agent_open_tools` and the kept tool changes alike. Both
/// sides read `internal/db/testdata/open_tools_cases.json` (Go
/// `TestOpenTools_SharedCases`).
final class OpenToolsFixtureTests: XCTestCase {
    private struct Fixture: Decodable {
        struct Case: Decodable {
            let name: String
            let stored: String
            let open: Bool
        }
        let since: String
        let cases: [Case]
    }

    func testOpenToolsMatchGoFixtures() throws {
        let url = URL(fileURLWithPath: #filePath) // …/WatchtowerDesktop/Tests/Core/<this file>
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("internal/db/testdata/open_tools_cases.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        let since = try XCTUnwrap(SessionAgentStatus.parseStamp(fixture.since))
        XCTAssertFalse(fixture.cases.isEmpty)
        for item in fixture.cases {
            XCTAssertEqual(SessionAgentStatus.toolCallOpen(item.stored, startedAt: since), item.open, item.name)
        }
    }

    // MARK: - Kept tool changes

    /// The newest change the database missed, by its file's name and its
    /// agent's folder; any other file is none, a folder no agent is named by
    /// neither, and one that cannot be read counts for every run of its agent.
    func testKeptToolChangesUnrecorded() throws {
        let workspace = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: workspace) }
        let database = workspace.appendingPathComponent("watchtower.db").path
        func kept(_ id: Int64 = 7) -> [String: Date] { KeptToolChanges.unrecorded(databasePath: database, sessionID: id) }
        let tools = workspace.appendingPathComponent("sessions/7/tools-agy")
        XCTAssertEqual(kept(), [:], "no folder")

        try FileManager.default.createDirectory(at: tools, withIntermediateDirectories: true)
        for name in ["1790000005000-a1.json", "1790000009500-b2.json", "notes.json", "1790000099000-c3.tmp", "x-1.json"] {
            try Data("{}".utf8).write(to: tools.appendingPathComponent(name))
        }
        let kindless = workspace.appendingPathComponent("sessions/7/tools")
        try FileManager.default.createDirectory(at: kindless, withIntermediateDirectories: true)
        try Data("{}".utf8).write(to: kindless.appendingPathComponent("1790000099000-a1.json"))
        XCTAssertEqual(kept(), ["agy": Date(timeIntervalSince1970: 1_790_000_009.5)])
        XCTAssertEqual(kept(8), [:], "another session")

        try FileManager.default.removeItem(at: tools)
        try Data().write(to: tools)
        XCTAssertEqual(kept(), ["agy": .distantFuture], "not a folder")

        let session = workspace.appendingPathComponent("sessions/7")
        try FileManager.default.removeItem(at: session)
        try Data().write(to: session)
        XCTAssertEqual(kept(), ["agy": .distantFuture], "a session folder that cannot be listed: each agent that reports its calls")
        XCTAssertNil(kept()["claude"], "an agent that reports none never holds")
    }

    /// A database behind a link: the changes lie beside the real file (Go
    /// `db.keptToolsRoot`), so both processes read one folder.
    func testKeptToolChangesFollowALinkedDatabase() throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let tools = root.appendingPathComponent("real/sessions/7/tools-agy")
        try FileManager.default.createDirectory(at: tools, withIntermediateDirectories: true)
        try FileManager.default.createDirectory(at: root.appendingPathComponent("linked"), withIntermediateDirectories: true)
        let real = root.appendingPathComponent("real/watchtower.db"), link = root.appendingPathComponent("linked/watchtower.db")
        try Data().write(to: real)
        try FileManager.default.createSymbolicLink(at: link, withDestinationURL: real)
        try Data("{}".utf8).write(to: tools.appendingPathComponent("1790000005000-a1.json"))
        for path in [real.path, link.path] {
            XCTAssertEqual(KeptToolChanges.unrecorded(databasePath: path, sessionID: 7), ["agy": Date(timeIntervalSince1970: 1_790_000_005)])
        }
    }

    /// PROJ-12: a change of this run the database missed holds the Return;
    /// one of an earlier run does not, nor for a session with no process.
    func testProj12_KeptToolChangeHoldsTheReturn() throws {
        let started = Date(timeIntervalSince1970: 1_790_000_000)
        func open(_ unrecorded: Date?, started: Date? = started, live: Bool = true) throws -> Bool {
            var row = SessionAgentStateRow(id: 7, projectID: 1, title: "S", agentState: nil, agentStateAt: nil, workbenchName: nil)
            row.toolsUnrecordedAt = unrecorded
            let status = SessionAgentStatus.resolve([row], liveIDs: live ? [7] : [], startedAt: started.map { [7: $0] } ?? [:],
                                                    now: started ?? Date())[7]
            return try XCTUnwrap(status).toolCallOpen
        }
        XCTAssertEqual(try open(nil), false)
        XCTAssertEqual(try open(started), true)
        XCTAssertEqual(try open(started.addingTimeInterval(-1)), false, "an earlier run's")
        XCTAssertEqual(try open(started.addingTimeInterval(-1), started: nil), true, "the run's start is unknown")
        XCTAssertEqual(try open(.distantFuture), true, "a folder that cannot be read")
        XCTAssertEqual(try open(started, live: false), false, "no process, no prompt")
    }
}
