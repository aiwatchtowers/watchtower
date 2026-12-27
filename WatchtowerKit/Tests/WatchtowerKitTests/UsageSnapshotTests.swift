import Foundation
import WatchtowerKit
import WatchtowerSync
import XCTest

/// The phone side of the `usage-tower` payload: the Go hub's golden fixture
/// (`internal/hub/slices/sources/testdata/usage_tower.json`) decodes as is.
final class UsageSnapshotTests: XCTestCase {
    private static let fixtureURL = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // drops this file's name: now Tests/WatchtowerKitTests/
        .deletingLastPathComponent() // now WatchtowerKit/Tests/
        .deletingLastPathComponent() // now WatchtowerKit/
        .deletingLastPathComponent() // now the repository root
        .appendingPathComponent("internal/hub/slices/sources/testdata/usage_tower.json")

    private func fixture() throws -> UsageSnapshot {
        try RelayCoder.makeDecoder().decode(UsageSnapshot.self, from: Data(contentsOf: Self.fixtureURL))
    }

    func testDecodesTheGoFixture() throws {
        let snapshot = try fixture()
        XCTAssertEqual(snapshot.schema, 1)
        XCTAssertTrue(snapshot.plansEnabled)
        XCTAssertEqual(snapshot.generatedAt, Date(timeIntervalSince1970: 1_797_084_060))

        let claude = try XCTUnwrap(snapshot.plans.first { $0.provider == "claude" })
        XCTAssertEqual(claude.state, "ok")
        XCTAssertEqual(claude.plan, "Max")
        XCTAssertEqual(claude.title, "Claude")
        XCTAssertEqual(claude.tool, "Claude Code")
        XCTAssertEqual(snapshot.plans.map(\.provider), ["claude", "codex"], "a plan the Mac never read, such as agy here, has no entry")
        XCTAssertNil(claude.planClipped)
        let session = try XCTUnwrap(claude.limits.first { $0.key == "session" })
        XCTAssertEqual(session.percent, 42)
        XCTAssertTrue(session.primary)
        XCTAssertEqual(session.windowMins, 300)
        XCTAssertEqual(session.projectionState, "will_hit")
        XCTAssertEqual(session.hitAt, Date(timeIntervalSince1970: 1_797_092_700))
        XCTAssertNil(session.labelClipped)
        XCTAssertNil(session.keyClipped)
        XCTAssertFalse(try XCTUnwrap(claude.limits.first { $0.key == "weekly_scoped:opus" }).primary)

        let codex = try XCTUnwrap(snapshot.plans.first { $0.provider == "codex" })
        XCTAssertEqual(codex.state, "unavailable")
        XCTAssertEqual(codex.reason, "not_fetched")
        XCTAssertEqual(codex.title, "Codex")
        XCTAssertEqual(codex.tool, "Codex")
        XCTAssertNil(codex.fetchedAt)
        XCTAssertTrue(codex.limits.isEmpty)

        let spend = try XCTUnwrap(snapshot.spend)
        XCTAssertEqual(spend.ledgerSince, Date(timeIntervalSince1970: 1_796_198_400))
        XCTAssertEqual(spend.periods.map(\.period), ["today", "7d", "30d"])
        let today = try XCTUnwrap(spend.periods.first)
        XCTAssertEqual(try XCTUnwrap(today.costUsd), 3.20, accuracy: 0.000_1)
        XCTAssertEqual(today.tokens, 1_200_000)
        XCTAssertEqual(today.calls, 214)
        // Today is the Mac's day around generated_at; the rolling periods end at generated_at.
        XCTAssertLessThanOrEqual(today.start, snapshot.generatedAt)
        XCTAssertLessThan(snapshot.generatedAt, today.end)
        XCTAssertEqual(today.start, Date(timeIntervalSince1970: 1_797_033_600))
        XCTAssertEqual(today.end, Date(timeIntervalSince1970: 1_797_120_000))
        for rolling in spend.periods.dropFirst() {
            XCTAssertEqual(rolling.end, snapshot.generatedAt, rolling.period)
            XCTAssertLessThan(rolling.start, rolling.end, rolling.period)
        }
        XCTAssertEqual(snapshot.spendError, "")
    }

    func testRoundTripsThroughTheRelayCoder() throws {
        let snapshot = try fixture()
        let data = try RelayCoder.makeEncoder().encode(snapshot)
        XCTAssertEqual(try RelayCoder.makeDecoder().decode(UsageSnapshot.self, from: data), snapshot)
    }

    func testClippedFlagsAndMissingSpendDecode() throws {
        let json = """
        {"schema":1,"generated_at":1797084060,"plans_enabled":true,"spend":null,"spend_error":"failed",
         "plans":[{"provider":"codex","title":"Codex","tool":"Codex","state":"ok","reason":"",
           "plan":"Pro…","plan_clipped":true,"fetched_at":1797084000,
           "limits_more":3,"limits":[{"key":"abc~0123abcd","key_clipped":true,"label":"Long…","label_clipped":true,
             "window_mins":null,"percent":7,"resets_at":null,"primary":false,"projection_state":"","hit_at":null}]}],
         "future_field":"ignored"}
        """
        let snapshot = try RelayCoder.makeDecoder().decode(UsageSnapshot.self, from: Data(json.utf8))
        XCTAssertNil(snapshot.spend)
        XCTAssertEqual(snapshot.spendError, "failed")
        let plan = try XCTUnwrap(snapshot.plans.first)
        XCTAssertEqual(plan.planClipped, true)
        XCTAssertEqual(plan.limitsMore, 3)
        let limit = try XCTUnwrap(plan.limits.first)
        XCTAssertEqual(limit.keyClipped, true)
        XCTAssertEqual(limit.labelClipped, true)
        XCTAssertNil(limit.windowMins)
        XCTAssertNil(limit.resetsAt)
    }
}
