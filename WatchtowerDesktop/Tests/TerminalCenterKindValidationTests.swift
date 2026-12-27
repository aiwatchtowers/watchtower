import GRDB
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// Spec P1 (#2850): a session kind is checked against the agent registry
/// before a row exists and before anything runs. An id no session row has
/// is refused: no row, no process, no `launch-args` call, never Claude Code
/// in its place.
@MainActor
final class TerminalCenterKindValidationTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var folder: URL!
    private var processes: [FakeTerminalSession] = []
    private var argsCalls: [AgentKind] = []
    private var center: TerminalCenter!

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt kind \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        processes = []
        argsCalls = []
        center = TerminalCenter { [weak self] in
            let process = FakeTerminalSession(pid: 0)
            self?.processes.append(process)
            return process
        }
        center.shell = { "/bin/zsh" }
        center.transcriptExists = { _ in false }
        center.agentLaunchArgs = { [weak self] agent, _, _ in
            self?.argsCalls.append(agent)
            return AgentLaunchArgs(binary: "/Users/example/bin/agent", pathPrepend: "", args: [])
        }
    }

    override func tearDown() {
        try? FileManager.default.removeItem(at: folder)
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    private func rowCount() async throws -> Int {
        try await pool.read { try Int.fetchOne($0, sql: "SELECT COUNT(*) FROM terminal_sessions") ?? 0 }
    }

    func testCreateRefusesAnUnknownKindAndWritesNoRow() async throws {
        let dir = folder.path
        for kind in [TerminalSession.Kind.unsupported("gemini"), .agent(AgentKind(registryID: "gemini")),
                     .agent(AgentKind(registryID: "ollama"))] {
            do {
                _ = try await pool.write {
                    let new = TerminalSessionQueries.NewSession(
                        projectID: nil, kind: kind, title: "x", folderPath: dir, agentSessionID: "0e5c5d2a-1b3c-4d5e-8f90-a1b2c3d4e5f6"
                    )
                    return try TerminalSessionQueries.create($0, new)
                }
                XCTFail("\(kind.rawValue) was accepted")
            } catch let error as TerminalSessionQueryError {
                XCTAssertEqual(error, .unsupportedKind(kind.rawValue))
                XCTAssertEqual(error.errorDescription, AgentKind.unsupportedRefusal(kind.rawValue), "the registry's one refusal")
            }
        }
        let count = try await rowCount()
        XCTAssertEqual(count, 0)
    }

    func testCreateAcceptsEveryRegistrySessionKind() async throws {
        let dir = folder.path
        for agent in AgentKind.allCases {
            _ = try await pool.write {
                let new = TerminalSessionQueries.NewSession(
                    projectID: nil, kind: .agent(agent), title: agent.rawValue, folderPath: dir,
                    agentSessionID: "0e5c5d2a-1b3c-4d5e-8f90-a1b2c3d4e5f6"
                )
                return try TerminalSessionQueries.create($0, new)
            }
        }
        let count = try await rowCount()
        XCTAssertEqual(count, AgentFixtures.sessionKinds.count)
    }

    /// A row of an unknown kind (written by a newer build) never runs, and
    /// an `.agent` value of an id no session row has is treated the same.
    func testTheCenterRunsNothingForAnUnknownKind() async throws {
        let dir = folder.path
        let stored = try await pool.write { db -> TerminalSession in
            try db.execute(sql: "INSERT INTO terminal_sessions (kind, title, folder_path) VALUES ('gemini', 'g', ?)",
                           arguments: [dir])
            return try XCTUnwrap(try TerminalSessionQueries.fetch(db, id: db.lastInsertedRowID))
        }
        XCTAssertEqual(stored.kind, .unsupported("gemini"))
        var forged = stored
        forged.kind = .agent(AgentKind(registryID: "gemini"))
        for row in [stored, forged] {
            let launched = await center.launch(row, fresh: true)
            XCTAssertNil(launched)
            XCTAssertNil(center.start(row, fresh: true))
            XCTAssertEqual(center.states[row.id], .unavailable(TerminalSession.Kind.unsupportedMessage("gemini")))
        }
        XCTAssertTrue(processes.isEmpty, "never a shell, never Claude Code in its place")
        XCTAssertTrue(argsCalls.isEmpty, "no launch-args resolution for an unknown agent")
    }
}
