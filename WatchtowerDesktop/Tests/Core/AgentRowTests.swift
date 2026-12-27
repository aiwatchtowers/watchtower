import XCTest
@testable import WatchtowerCore

final class AgentRowTests: XCTestCase {
    /// A row that does not say whether the agent is guarded reads as
    /// unguarded, as on the iPhone (the Kit): no hand-over is offered for an
    /// agent nothing is known to check.
    func testRowWithoutUnguardedReadsUnguarded() throws {
        XCTAssertTrue(try row(#"{"id": "x", "caps": {"quota": true}}"#).caps.unguarded)
        XCTAssertTrue(try row(#"{"id": "x"}"#).caps.unguarded)
    }

    func testRowKeepsItsExplicitUnguarded() throws {
        XCTAssertFalse(try row(#"{"id": "x", "caps": {"unguarded": false}}"#).caps.unguarded)
        XCTAssertTrue(try row(#"{"id": "x", "caps": {"unguarded": true}}"#).caps.unguarded)
    }

    /// An answer of `agents --json` that lacks the field does not take the
    /// bundled row's `false` either, so no agent is offered to Watchman.
    @MainActor
    func testAnAnswerWithoutUnguardedOffersNoAgentToWatchman() throws {
        let saved = AgentRegistry.shared.snapshot
        addTeardownBlock { @MainActor in AgentRegistry.shared.replace(saved) }
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: AgentRegistry.bundledData) as? [String: Any])
        json["harnesses"] = try XCTUnwrap(json["harnesses"] as? [[String: Any]]).map { row in
            var row = row
            var caps = row["caps"] as? [String: Any]
            caps?["unguarded"] = nil
            row["caps"] = caps
            return row
        }

        let answer = try AgentRegistry.decode(try JSONSerialization.data(withJSONObject: json))
        XCTAssertEqual(answer.rows.map(\.id), AgentRegistry.bundled.rows.map(\.id))
        XCTAssertEqual(answer.rows.filter { !$0.caps.unguarded }.map(\.id), [])
        AgentRegistry.shared.replace(answer)
        XCTAssertFalse(AgentKind.allCases.isEmpty)
        XCTAssertEqual(AgentKind.allCases.map(TerminalSession.Kind.init).filter(\.canBeHandedToWatchman), [])
    }

    /// An answer that says `false` still offers the agent.
    func testAnAnswerKeepsItsExplicitFalse() throws {
        let answer = try AgentRegistry.decode(AgentRegistry.bundledData)
        XCTAssertEqual(answer.rows.map(\.caps.unguarded), AgentRegistry.bundled.rows.map(\.caps.unguarded))
        XCTAssertTrue(answer.rows.contains { !$0.caps.unguarded })
    }

    private func row(_ json: String) throws -> AgentRow {
        try JSONDecoder().decode(AgentRow.self, from: Data(json.utf8))
    }
}
