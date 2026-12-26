import GRDB
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The title poll of an agent the Desktop has no transcript lookup for.
extension WorkbenchesViewModelSessionsTests {
    /// The Desktop looks up no transcript of such an agent, so it asks the CLI
    /// once the agent has reported a turn, never before.
    func testAnAgentWithoutATranscriptLookupIsAskedForATitleAfterItsFirstTurn() async throws {
        center.transcriptExists = { _ in false }
        let p = try await workbenchWithFolder()
        let row = try await insertSession(.init(
            projectID: p, kind: .opencode, title: "s", folderPath: acme, agentSessionID: "ses_0123456789ABCDEFGHIJKLMNOP"
        ))
        let vm = makeVM() // sets the launch arguments' source itself
        center.agentLaunchArgs = { _, _, _ in
            AgentLaunchArgs(binary: "/Users/example/bin/agent", pathPrepend: "", args: [], sessionFlag: "-s", promptFlag: "-p")
        }
        var asked: [Int64] = []
        vm.titleService = { row in
            asked.append(row.id)
            return TerminalTitleResult(title: "", written: false)
        }
        await vm.open(row)
        XCTAssertTrue(center.liveIDs.contains(row.id))

        asked = []
        await vm.refreshTitles()
        XCTAssertEqual(asked, [], "no turn yet: nothing typed")

        try await update(row.id, "agent_state = 'working'")
        await vm.refreshTitles()
        XCTAssertEqual(asked, [row.id])

        try await update(row.id, "title = 'Mine', title_source = 'user'")
        await vm.refreshTitles()
        XCTAssertEqual(asked, [row.id], "the owner's title is never asked over")
    }

    private func update(_ id: Int64, _ set: String) async throws {
        try await pool.write { db in
            try db.execute(sql: "UPDATE terminal_sessions SET \(set) WHERE id = ?", arguments: [id])
        }
    }
}
