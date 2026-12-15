import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// AppState wiring of Settings → assistant connectors (#737): the list is
/// asked of the CLI for the open database, and the section exists only when
/// a harness has assistant connectors.
@MainActor
final class AppStateAssistantConnectorsTests: XCTestCase {
    func testListIsAskedForTheOpenDatabase() async throws {
        let (seedPool, path) = try TestDatabase.createPool()
        try seedPool.close()
        defer { TestDatabase.cleanup(path: path) }

        let appState = AppState()
        appState.databaseManager = try DatabaseManager(path: path)
        let model = appState.assistantConnectors
        XCTAssertEqual(model.listArgs(), ["chat", "connectors", "--json", "--db-path", path])
        XCTAssertEqual(model.copy, AssistantConnectorsCopy.current())
        // The engine reads the list when it starts a session (no app pool to retire since the unified chat).
    }

    /// The section's copy, and so whether it shows, is the shared registry's
    /// at each read, never a snapshot taken when the model was made.
    func testTheCopyFollowsTheSharedRegistry() throws {
        let saved = AgentRegistry.shared.snapshot
        defer { AgentRegistry.shared.replace(saved) }
        let model = AppState().assistantConnectors
        XCTAssertNotNil(model.copy)
        var snapshot = saved
        snapshot.rows = snapshot.rows.map { row in
            var row = row
            row.connectors = nil
            return row
        }
        AgentRegistry.shared.replace(snapshot)
        XCTAssertNil(model.copy)
        AgentRegistry.shared.replace(saved)
        XCTAssertEqual(model.copy, AssistantConnectorsCopy.current())
    }
}
