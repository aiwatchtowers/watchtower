import XCTest
@testable import WatchtowerCore

/// The fixture is written by `BuildHistory` over synthetic events
/// (`internal/agentreport` `TestDesktopHistoryFixture`, `-update` rewrites
/// it); a renamed key on either side fails a test.
final class AgentHistoryDecodingTests: XCTestCase {
    private func fixture() throws -> Data {
        let url = URL(fileURLWithPath: #filePath)   // …/Tests/Core/<this file>
            .deletingLastPathComponent()
            .appendingPathComponent("Fixtures/agent-history.json")
        return try Data(contentsOf: url)
    }

    func testHistoryWithMarkersDecodes() throws {
        let history = try JSONDecoder().decode(AgentHistory.self, from: fixture())
        XCTAssertEqual(history.by, "day")
        XCTAssertEqual(history.agent, "all")
        XCTAssertNil(history.workbench, "the All view")
        XCTAssertEqual(history.from, "2026-11-17")
        XCTAssertEqual(history.to, "2026-12-16")
        XCTAssertEqual(history.buckets.count, 30)
        let first = try XCTUnwrap(history.buckets.first { $0.start == "2026-12-01" })
        XCTAssertEqual(first.sessions, 5)
        XCTAssertEqual(first.costPerSession, 2, accuracy: 1e-9)
        XCTAssertEqual(first.cost.tooling + first.cost.output, 10, accuracy: 1e-9)
        XCTAssertEqual(first.ownAIUSD, 0)
        XCTAssertEqual(history.buckets.last?.ownAIUSD ?? 0, 0.5, accuracy: 1e-9)
        XCTAssertEqual(history.totals.agentsUSD, 18.5, accuracy: 1e-9)
        XCTAssertEqual(history.totals.ownAIUSD ?? 0, 0.75, accuracy: 1e-9)
        XCTAssertEqual(history.totals.avgPerBucket, 18.5 / 30, accuracy: 1e-9)
        XCTAssertEqual(history.totals.workShare, 0)

        XCTAssertEqual(history.markers.count, 2)
        let tuned = history.markers[0]
        XCTAssertEqual(tuned.kind, "coach")
        XCTAssertEqual(tuned.label, "global: Keep answers short")
        XCTAssertEqual(tuned.at, "2026-12-06T10:00:00+03:00")
        XCTAssertEqual(tuned.before, AgentHistorySide(sessions: 5, medianCost: 2))
        XCTAssertEqual(tuned.after.medianCost, 1.5)
        XCTAssertEqual(tuned.effectPct ?? 0, -25, accuracy: 1e-9)
        XCTAssertNil(history.markers[1].effectPct, "too early to tell")
    }

    func testOneWorkbenchWithoutMarkersDecodes() throws {
        let json = """
        {"by":"week","agent":"claude","workbench":7,"from":"2026-06-22","to":"2026-12-16",
         "buckets":[{"start":"2026-06-22","sessions":0,
           "cost":{"work":0,"instructions":0,"tooling":0,"output":0,"not_measured":0},
           "own_ai_usd":null,"cost_per_session":0}],
         "totals":{"agents_usd":0,"own_ai_usd":null,"avg_per_bucket":0,"work_share":0},
         "markers":[]}
        """
        let history = try JSONDecoder().decode(AgentHistory.self, from: Data(json.utf8))
        XCTAssertEqual(history.workbench, 7)
        XCTAssertNil(history.buckets[0].ownAIUSD)
        XCTAssertNil(history.totals.ownAIUSD)
        XCTAssertTrue(history.markers.isEmpty)

        let noKey = json.replacingOccurrences(of: #","markers":[]"#, with: "")
        XCTAssertTrue(try JSONDecoder().decode(AgentHistory.self, from: Data(noKey.utf8)).markers.isEmpty,
                      "an absent markers key decodes as none")
    }
}
