import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// `integrate status --json`'s `agents[]` (#2850): the Desktop reads each
/// agent's part from it, and decodes the older Claude-top-level + `codex{}`
/// shape only when `agents` is absent. Both shapes give the same view state.
final class IntegrateStatusAgentsTests: XCTestCase {
    private func decode(_ json: String) throws -> WorkbenchInstallStatus {
        try JSONDecoder().decode(WorkbenchInstallStatus.self, from: Data(json.utf8))
    }

    /// The fields the page and the session start read off a status.
    private struct ViewState: Equatable {
        let needsRepair: Bool
        let found: [String: Bool]
        let skill: [String: Bool]
        let groupPrompt: [String: Bool]
    }

    private func viewState(_ s: WorkbenchInstallStatus) -> ViewState {
        let ids = AgentRegistry.shared.sessionRows.map(\.id)
        let kinds = ids.map(AgentKind.init(registryID:))
        return ViewState(
            needsRepair: s.needsRepair,
            found: Dictionary(uniqueKeysWithValues: zip(ids, kinds.map(s.agentFound))),
            skill: Dictionary(uniqueKeysWithValues: zip(ids, kinds.map { s.agentParts[$0]?.skill ?? false })),
            groupPrompt: Dictionary(uniqueKeysWithValues: zip(ids, kinds.map(s.skillKnowsGroupPrompt)))
        )
    }

    private let oldTop = #""skill":"unchanged","hook":true,"mcp":true,"claude_found":true,"group_prompt":false"#

    private func oldShape(codex: String) -> String {
        "{\(oldTop),\"codex\":\(codex)}"
    }

    private func newShape(codex: String, agents: String) -> String {
        "{\(oldTop),\"codex\":\(codex),\"agents\":\(agents)}"
    }

    private let claudePart = #"{"id":"claude","found":true,"skill":true,"mcp":true,"group_prompt":false,"state":"ready","summary":"s","#
        + #""repair_argv":["integrate","claude-code","--workbench","7"]}"#

    func testBothShapesGiveTheSameViewState() throws {
        let readyCodex = #"{"found":true,"skill":true,"hooks_trusted":true,"imported_duplicates":false}"#
        let readyPart = #"{"id":"codex","found":true,"skill":true,"mcp":null,"group_prompt":true,"state":"ready","summary":"s","repair_argv":[]}"#
        XCTAssertEqual(viewState(try decode(oldShape(codex: readyCodex))),
                       viewState(try decode(newShape(codex: readyCodex, agents: "[\(claudePart),\(readyPart)]"))))

        let brokenCodex = #"{"found":true,"skill":true,"hooks_trusted":false,"imported_duplicates":false}"#
        let brokenPart = #"{"id":"codex","found":true,"skill":true,"mcp":null,"group_prompt":true,"state":"broken","summary":"s","repair_argv":[]}"#
        let old = try decode(oldShape(codex: brokenCodex))
        let new = try decode(newShape(codex: brokenCodex, agents: "[\(claudePart),\(brokenPart)]"))
        XCTAssertTrue(old.needsRepair)
        XCTAssertEqual(viewState(old), viewState(new))
    }

    /// The parts come from `agents[]` when it is there, not the old fields:
    /// a newer CLI's word wins.
    func testAgentsArrayWins() throws {
        let readyCodex = #"{"found":true,"skill":true,"hooks_trusted":true,"imported_duplicates":false}"#
        let gone = #"{"id":"codex","found":false,"skill":false,"mcp":null,"group_prompt":true,"state":"absent","summary":"","repair_argv":[]}"#
        let status = try decode(newShape(codex: readyCodex, agents: "[\(claudePart),\(gone)]"))
        XCTAssertFalse(status.agentFound(AgentKind(registryID: "codex")))
        XCTAssertEqual(status.agents.map(\.id), ["claude", "codex"])
    }

    /// A session agent a newer CLI knows and this build's fixture does not
    /// is still found; a broken one turns Repair on. Its id never becomes
    /// another agent (P1).
    func testAThirdAgentIsFound() throws {
        let third = #"{"id":"acme-agent","found":true,"skill":true,"mcp":null,"group_prompt":false,"state":"broken","#
            + #""summary":"Acme: broken","notice":"redo","repair_argv":["integrate","acme","--workbench","7"],"#
            + #""trust_error":"timeout","future_key":1}"#
        let status = try decode(#"{"skill":"unchanged","hook":true,"mcp":true,"agents":["# + claudePart + "," + third + "]}")
        let acme = AgentKind(registryID: "acme-agent")
        XCTAssertTrue(status.agentFound(acme))
        XCTAssertFalse(status.skillKnowsGroupPrompt(acme))
        XCTAssertTrue(status.needsRepair)
        let part = try XCTUnwrap(status.agents.last)
        XCTAssertEqual(part.state, .broken)
        XCTAssertEqual(part.notice, "redo")
        XCTAssertEqual(part.trustError, "timeout")
        XCTAssertEqual(part.repairArgv, ["integrate", "acme", "--workbench", "7"])
        XCTAssertNil(part.mcp)
        XCTAssertTrue(status.agentFound(AgentKind(registryID: "claude")))
    }

    /// An unknown state from a newer CLI is no break: no Repair for it.
    func testAnUnknownStateIsNoRepair() throws {
        let odd = #"{"id":"codex","found":true,"skill":true,"mcp":null,"group_prompt":true,"state":"warming_up","summary":"","repair_argv":[]}"#
        let status = try decode(#"{"skill":"unchanged","hook":true,"mcp":true,"agents":["# + claudePart + "," + odd + "]}")
        XCTAssertEqual(status.agents.last?.state, .ready)
        XCTAssertFalse(status.needsRepair)
    }

    /// The old shape without `codex` (a CLI older than Codex) has one part.
    func testOldShapeWithoutCodexHasOnePart() throws {
        let status = try decode(#"{"skill":"missing","hook":true,"mcp":true}"#)
        XCTAssertEqual(status.agents.count, 1)
        XCTAssertEqual(status.agents.first?.state, .broken)
        XCTAssertFalse(status.agentFound(AgentKind(registryID: "codex")))
    }
}
