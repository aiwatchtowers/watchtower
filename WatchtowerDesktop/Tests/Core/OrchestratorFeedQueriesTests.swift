import Foundation
import GRDB
import XCTest
@testable import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// The console feed's reads (#2731 §4.2) against Go's own cases
/// (`internal/orchestrator/testdata/feed_cases.json`, read by
/// `TestOrchestratorFeed_SharedCases` too): one order, sorted by `sort_key`
/// only, on both sides.
final class OrchestratorFeedQueriesTests: XCTestCase {
    private struct Cases: Decodable {
        struct Case: Decodable {
            let name: String
            let workbenchID: Int64
            let since: String
            let sql: [String]
            let want: [String]

            enum CodingKeys: String, CodingKey {
                case name, since, sql, want
                case workbenchID = "workbench_id"
            }
        }

        let cases: [Case]
    }

    private var paths: [String] = []

    override func tearDown() {
        paths.forEach { TestDatabase.cleanup(path: $0) }
        paths = []
        super.tearDown()
    }

    private static func cases() throws -> [Cases.Case] {
        let url = URL(fileURLWithPath: #filePath)   // …/WatchtowerDesktop/Tests/Core/<this file>
            .deletingLastPathComponent()             // …/Tests/Core
            .deletingLastPathComponent()             // …/Tests
            .deletingLastPathComponent()             // …/WatchtowerDesktop
            .deletingLastPathComponent()             // repo root
            .appendingPathComponent("internal/orchestrator/testdata/feed_cases.json")
        return try JSONDecoder().decode(Cases.self, from: Data(contentsOf: url)).cases
    }

    private func seeded(_ sql: [String]) throws -> DatabasePool {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        try pool.write { db in
            for statement in sql { try db.execute(sql: statement) }
        }
        return pool
    }

    func testSharedCases() throws {
        for item in try Self.cases() {
            let pool = try seeded(item.sql)
            let since = try XCTUnwrap(FeedStamp.parse(item.since), item.name).date
            let ids = try pool.read { try OrchestratorFeedQueries.feed($0, workbenchID: item.workbenchID, since: since) }
                .map(\.id)
            XCTAssertEqual(ids, item.want, item.name)
        }
    }

    // MARK: - The owner's merge card

    private func card(
        pr: Int,
        base: String = "main",
        branch: String = "feature/billing",
        title: String = "Billing",
        hasCI: Bool = true,
        notLanded: String? = nil,
        ask: String = ""
    ) -> OrchestratorMergeCardText {
        OrchestratorMergeCardText(OrchestratorMergeEntry(
            itemID: 50, sessionID: 62, targetID: 0, since: "2026-12-10T10:30:00Z",
            card: OrchestratorMergeCard(pr: pr, base: base, branch: branch, title: title, hasCI: hasCI,
                                        notLandedAt: notLanded),
            ask: ask))
    }

    func testOwnerMergeCard() {
        // A PR: open it or say it is merged.
        let pr = card(pr: 12)
        XCTAssertEqual(pr.line, "PR #12 is approved and green. Merging into main is yours on this project.")
        XCTAssertEqual(pr.buttons, [.openPR(12), .iMergedIt])
        XCTAssertNil(pr.command)
        XCTAssertEqual(card(pr: 12, hasCI: false).line,
                       "PR #12 is approved (this repo has no CI). Merging into main is yours on this project.")

        // No PR: the git command to copy.
        let local = card(pr: 0)
        XCTAssertEqual(local.line, "Task Billing is approved. Merging it into main is yours:")
        XCTAssertEqual(local.command,
                       "git switch main && git pull --ff-only && git merge feature/billing && git push")
        XCTAssertEqual(local.buttons, [.copy, .iMergedIt])

        // Checking…: the owner pressed, Go is looking; nothing to press.
        let checking = card(pr: 12, ask: "ask-1")
        XCTAssertEqual(checking.line, "Checking…")
        XCTAssertEqual(checking.buttons, [])

        // Not landed: Settle anyway only where nothing else could see the merge (no PR).
        let notLanded = "2026-12-10T11:00:00Z"
        let localMissing = card(pr: 0, notLanded: notLanded)
        XCTAssertEqual(localMissing.line,
                       "Not in main yet. Watchman could not see this merge. Settle it on your word?")
        XCTAssertEqual(localMissing.buttons, [.settleAnyway, .checkAgain])
        XCTAssertFalse(card(pr: 12, notLanded: notLanded).buttons.contains(.settleAnyway))
        let unknown = card(pr: -1, notLanded: notLanded)
        XCTAssertFalse(unknown.buttons.contains(.settleAnyway), "pr -1: no card was stored")
        XCTAssertEqual(unknown.buttons, [.iMergedIt])
    }

    /// Taking the session back hides its waiting merge card: the card is the
    /// Watchman's, shown only while the session is armed.
    func testOwnerMergeCardHiddenAfterTakeBack() throws {
        let first = try XCTUnwrap(Self.cases().first)
        let pool = try seeded(first.sql)
        let since = try XCTUnwrap(FeedStamp.parse(first.since)).date
        let before = try pool.read { try OrchestratorFeedQueries.feed($0, workbenchID: 1, since: since) }
        XCTAssertTrue(before.contains { $0.id == "merge-50" })

        try pool.write { try $0.execute(sql: "DELETE FROM watchman_arming WHERE scope = 'session' AND ref_id = 62") }
        let after = try pool.read { try OrchestratorFeedQueries.feed($0, workbenchID: 1, since: since) }
        XCTAssertFalse(after.contains { $0.id == "merge-50" })
    }
}
