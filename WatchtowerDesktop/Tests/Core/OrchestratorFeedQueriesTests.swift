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
            // The cases' days are UTC days (Go's test pins time.Local the same way).
            let ids = try pool.read {
                try OrchestratorFeedQueries.feed($0, workbenchID: item.workbenchID, since: since, timeZone: .gmt)
            }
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

    /// Open PR goes to the PR's own address (a fork's upstream included) before the checkout's origin.
    func testOpenPRUsesTheCardsURL() {
        func card(_ url: String?) -> OrchestratorMergeCard {
            OrchestratorMergeCard(pr: 12, prurl: url, base: "main", branch: "b", title: "t", hasCI: true)
        }
        XCTAssertEqual(OrchestratorMergeCardText.prURL(card("https://github.com/upstream/acme/pull/12")),
                       URL(string: "https://github.com/upstream/acme/pull/12"))
        XCTAssertNil(OrchestratorMergeCardText.prURL(card(nil)))
        XCTAssertNil(OrchestratorMergeCardText.prURL(card("")))
        XCTAssertNil(OrchestratorMergeCardText.prURL(card("file:///etc/passwd")))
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
        // A ref with shell syntax in it is quoted, so the copied line runs nothing else.
        XCTAssertEqual(card(pr: 0, base: "release 1", branch: "feature/x;echo hi").command,
                       "git switch 'release 1' && git pull --ff-only && git merge 'feature/x;echo hi' && git push")
        XCTAssertEqual(card(pr: 0, branch: "it's").command,
                       #"git switch main && git pull --ff-only && git merge 'it'\''s' && git push"#)
        // Without a stored branch there is nothing to copy.
        XCTAssertNil(card(pr: 0, branch: "").command)
        XCTAssertEqual(card(pr: 0, branch: "").buttons, [.iMergedIt])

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
        // pr -1 waiting: the PR form's sentence on the base, I merged it only.
        XCTAssertEqual(card(pr: -1).line, "Merging into main is yours on this project.")
        XCTAssertEqual(card(pr: -1).buttons, [.iMergedIt])
    }

    /// A watchman group's day is the local day of the zone given (Go's
    /// `time.Local`): an item at 09:00Z is the day before in UTC-10.
    func testWatchmanGroupDayFollowsTheZone() throws {
        let pool = try seeded([
            "INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme-web', '/repo/acme-web')",
            """
            INSERT INTO watchman_items (id, workbench_id, session_id, kind, ref_kind, ref_id, state, outcome,
                                        question, choice, created_at, decided_at)
            VALUES (30, 1, 62, 'check', 'round', 30, 'done', 'answered', 'Use EUR?', 'yes',
                    '2026-12-10T09:00:00Z', '2026-12-10T09:00:00Z')
            """
        ])
        let since = try XCTUnwrap(FeedStamp.parse("2026-12-01T00:00:00Z")).date
        let zone = try XCTUnwrap(TimeZone(identifier: "Pacific/Honolulu"))
        let utc = try pool.read { try OrchestratorFeedQueries.feed($0, workbenchID: 1, since: since, timeZone: .gmt) }
        let honolulu = try pool.read { try OrchestratorFeedQueries.feed($0, workbenchID: 1, since: since, timeZone: zone) }
        XCTAssertEqual(utc.map(\.id), ["watchman-62-2026-12-10"])
        XCTAssertEqual(honolulu.map(\.id), ["watchman-62-2026-12-09"])
    }

    /// The reread's gate: no commit, the same stamp; another connection's
    /// commit (another process's, as Go's) or the writer's own, a new one.
    func testChangeStampMovesOnEveryCommit() throws {
        let pool = try seeded([])
        let stamp = { try pool.writeWithoutTransaction { try OrchestratorFeedQueries.changeStamp($0) } }
        let first = try stamp()
        XCTAssertEqual(try stamp(), first, "nothing committed")

        let other = try DatabaseQueue(path: try XCTUnwrap(paths.last))
        try other.write { try $0.execute(sql: "INSERT INTO projects (name, folder_path) VALUES ('acme', '/repo/a')") }
        let afterOther = try stamp()
        XCTAssertNotEqual(afterOther, first, "another connection committed")

        try pool.write { try $0.execute(sql: "INSERT INTO projects (name, folder_path) VALUES ('acme2', '/repo/b')") }
        XCTAssertNotEqual(try stamp(), afterOther, "the writer itself committed")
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

    /// Now's age is read off the events that rebuild it (Go's `nowEvents`):
    /// a coach card or a chat's action row after the build is none; the
    /// target the chat moved (its status history row) is.
    func testNowNewestEventIsGosRebuildEvents() throws {
        let pool = try seeded([
            "INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme-web', '/repo/acme-web')",
            """
            INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path, claude_session_id, created_at, finished_at)
            VALUES (62, 1, 'claude', 'Build billing', '/repo/acme-web', 'cs-62', '2026-12-10T09:00:00Z', '2026-12-10T10:00:00Z')
            """,
            """
            INSERT INTO orchestrator_now (workbench_id, body, trigger, built_at)
            VALUES (1, 'Billing is in review.', '#62 finished', '2026-12-10T11:00:00Z')
            """,
            """
            INSERT INTO coach_proposals (id, fingerprint, kind, destination, workbench_id, title, why, metric, sources, created_at)
            VALUES (60, 'fp-a', 'add', 'session', 1, 'Shorter briefs', 'because', 'corrections', 2, '2026-12-10T12:00:00Z')
            """,
            """
            INSERT INTO agent_actions (id, tool, args_json, reason, surface, context_type, context_id, turn_id, status, created_at)
            VALUES (21, 'move_target', '{}', 'asked', 'orchestrator', 'orchestrator', '1', 'turn-0', 'applied', '2026-12-10T12:05:00Z')
            """
        ])
        let read = { try pool.read { try XCTUnwrap(OrchestratorFeedQueries.now($0, workbenchID: 1)) } }
        XCTAssertEqual(try read().newestEvent, FeedStamp.parse("2026-12-10T10:00:00Z")?.date,
                       "a coach card and an action row are no Now events")

        try pool.write { db in
            try db.execute(sql: """
                INSERT INTO targets (id, project_id, text, period_start, period_end)
                VALUES (9, 1, 'Billing', '2026-12-01', '2026-12-31')
                """)
            try db.execute(sql: """
                INSERT INTO target_status_history (target_id, from_status, to_status, changed_at, actor)
                VALUES (9, 'todo', 'in_progress', '2026-12-10T12:05:00Z', 'agent')
                """)
        }
        XCTAssertEqual(try read().newestEvent, FeedStamp.parse("2026-12-10T12:05:00Z")?.date,
                       "the target the chat moved")
    }
}
