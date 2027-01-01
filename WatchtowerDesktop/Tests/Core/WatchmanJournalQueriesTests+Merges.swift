import Foundation
import GRDB
import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The merges that wait for the owner (#3058): the Inbox journal's first
/// Waiting for you cards and Home's merges part. The read is the project
/// console's, moved; it still runs Go's merge cases
/// (`internal/orchestrator/testdata/feed_cases.json`, `TestOrchestratorFeed_SharedCases`).
extension WatchmanJournalQueriesTests {
    private struct FeedCases: Decodable {
        struct Case: Decodable {
            let name: String
            let workbenchID: Int64
            let sql: [String]
            let want: [String]

            enum CodingKeys: String, CodingKey {
                case name, sql, want
                case workbenchID = "workbench_id"
            }
        }

        let cases: [Case]
    }

    private static func feedCases() throws -> [FeedCases.Case] {
        let url = URL(fileURLWithPath: #filePath)   // …/WatchtowerDesktop/Tests/Core/<this file>
            .deletingLastPathComponent()             // …/Tests/Core
            .deletingLastPathComponent()             // …/Tests
            .deletingLastPathComponent()             // …/WatchtowerDesktop
            .deletingLastPathComponent()             // repo root
            .appendingPathComponent("internal/orchestrator/testdata/feed_cases.json")
        return try JSONDecoder().decode(FeedCases.self, from: Data(contentsOf: url)).cases
    }

    private func seeded(_ sql: [String]) throws -> DatabaseQueue {
        let queue = try TestDatabase.create()
        try queue.write { db in
            for statement in sql { try db.execute(sql: statement) }
        }
        return queue
    }

    /// One merge waiting for the owner on `workbench`, armed through its session.
    @discardableResult
    private func merge(
        _ db: Database,
        id: Int64,
        workbench: Int64,
        session: Int64,
        state: String = "queued",
        since: String = "2026-12-10T10:30:00Z",
        card: String? = #"{"pr":12,"base":"main","branch":"b","title":"t","has_ci":true}"#
    ) throws -> Int64 {
        try db.execute(sql: """
            INSERT INTO watchman_items (id, workbench_id, session_id, kind, ref_kind, ref_id, state, created_at,
                                        owner_merge_since, owner_merge_card)
            VALUES (?, ?, ?, 'merge', 'session', ?, ?, ?, ?, ?)
            """, arguments: [id, workbench, session, session, state, since, since, card])
        try db.execute(sql: """
            INSERT OR IGNORE INTO watchman_arming (scope, ref_id, armed_at, armed_by)
            VALUES ('session', ?, '2026-12-09T08:00:00Z', 'cli')
            """, arguments: [session])
        return id
    }

    private func ownerMerges(_ queue: DatabaseQueue, workbench: Int64? = nil, session: Int64? = nil) throws -> [Int64] {
        try queue.read { try WatchmanJournalQueries.ownerMerges($0, workbench: workbench, session: session) }.map(\.itemID)
    }

    /// Go's merge cases give the same merges (the twin's groups and the
    /// console's lines are not this read's).
    func testOwnerMergesMatchGoCases() throws {
        for item in try Self.feedCases() {
            let queue = try seeded(item.sql)
            let ids = try ownerMerges(queue, workbench: item.workbenchID).map { "merge-\($0)" }
            XCTAssertEqual(ids, item.want.filter { $0.hasPrefix("merge-") }, item.name)
        }
    }

    /// The card as Go stored it, the folder pinned at queue time; a card that
    /// is not JSON (an older writer) is nil, the placeholder card's.
    func testOwnerMergeCardAndMalformedCard() throws {
        let cases = try Self.feedCases().filter { $0.want.contains("merge-50") }
        let good = try XCTUnwrap(cases.first)
        let merges = try seeded(good.sql).read { try WatchmanJournalQueries.ownerMerges($0, workbench: 1, session: nil) }
        let merge = try XCTUnwrap(merges.first { $0.itemID == 50 })
        XCTAssertEqual(merge.sessionID, 62)
        XCTAssertEqual(merge.workbenchID, 1)
        XCTAssertEqual(merge.workbenchName, "acme-web", "the scope menu's name for a merge-only workbench")
        XCTAssertEqual(merge.ask, "")
        XCTAssertEqual(merge.since, AutomationDates.parse("2026-12-10T10:30:00Z"))
        XCTAssertEqual(merge.card, WatchmanOwnerMerge.Card(pr: 12, prURL: nil, base: "main", branch: "feature/billing",
                                                           title: "Billing", hasCI: true, notLandedAt: nil))
        XCTAssertFalse(merge.folder.isEmpty, "the home folder: the item names none")

        let malformed = try XCTUnwrap(cases.first { $0.sql.joined().contains("'not json'") })
        let bad = try seeded(malformed.sql).read { try WatchmanJournalQueries.ownerMerges($0, workbench: 1, session: nil) }
        XCTAssertEqual(bad.map(\.itemID), [50])
        XCTAssertNil(bad.first?.card)
    }

    /// A merge pinned to an attached folder carries that folder; one whose
    /// folder row is gone has no folder (no Open PR from the origin).
    func testOwnerMergeFolderIsPinned() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db, name: "acme-web", folder: "/repo/acme-web")
            try db.execute(sql: """
                INSERT INTO workbench_folders (id, workbench_id, folder_path, position, added_by, name)
                VALUES (77, ?, '/repo/side', 1, 'owner', 'side')
                """, arguments: [wb])
            try merge(db, id: 1, workbench: wb, session: 40)
            try merge(db, id: 2, workbench: wb, session: 41)
            try merge(db, id: 3, workbench: wb, session: 42)
            try db.execute(sql: "UPDATE watchman_items SET workbench_folder_id = 77 WHERE id = 2")
            try db.execute(sql: "UPDATE watchman_items SET workbench_folder_id = 88 WHERE id = 3")
        }
        let merges = try queue.read { try WatchmanJournalQueries.ownerMerges($0, workbench: nil, session: nil) }
        XCTAssertEqual(merges.map(\.folder), ["/repo/acme-web", "/repo/side", ""])
    }

    /// Taking the session back hides its waiting merge card: the card is the
    /// Watchman's, shown only while the session is armed.
    func testOwnerMergeHiddenAfterTakeBack() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db)
            try merge(db, id: 50, workbench: wb, session: 62)
        }
        XCTAssertEqual(try ownerMerges(queue), [50])
        try queue.write { try $0.execute(sql: "DELETE FROM watchman_arming WHERE scope = 'session' AND ref_id = 62") }
        XCTAssertEqual(try ownerMerges(queue), [])
    }

    func testOwnerMergesFollowScope() throws {
        let queue = try TestDatabase.create()
        var workbenches: [Int64] = []
        try queue.write { db in
            let first = try TestDatabase.insertWorkbench(db, name: "acme-web", folder: "/repo/acme-web")
            let second = try TestDatabase.insertWorkbench(db, name: "acme-api", folder: "/repo/acme-api")
            try merge(db, id: 1, workbench: first, session: 40)
            try merge(db, id: 2, workbench: second, session: 41)
            workbenches = [first, second]
        }
        XCTAssertEqual(try ownerMerges(queue, workbench: workbenches[0]), [1])
        XCTAssertEqual(try ownerMerges(queue, workbench: workbenches[1]), [2])
        XCTAssertEqual(try ownerMerges(queue), [1, 2])
    }

    func testOwnerMergesFollowSession() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db)
            try merge(db, id: 1, workbench: wb, session: 40)
            try merge(db, id: 2, workbench: wb, session: 41)
        }
        XCTAssertEqual(try ownerMerges(queue, session: 41), [2])
        XCTAssertEqual(try ownerMerges(queue, session: 40), [1])
    }

    /// Home counts the merges still open, from the same read as the night.
    func testHomeNightCountsMerges() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db)
            try db.execute(sql: """
                INSERT INTO watchman_items (workbench_id, kind, ref_kind, ref_id, state, outcome, unsure, question, created_at)
                VALUES (?, 'ask', 'ask', 900, 'done', 'answered', 1, 'Q', '2026-11-16T01:00:00Z')
                """, arguments: [wb])
            try merge(db, id: 11, workbench: wb, session: 40, since: "2026-11-16T02:00:00Z")
            try merge(db, id: 12, workbench: wb, session: 41, state: "deciding", since: "2026-11-16T02:00:00Z")
            // Settled weeks ago: not tonight's, and no longer waiting.
            try merge(db, id: 13, workbench: wb, session: 42, state: "done", since: "2026-11-01T02:00:00Z")
        }
        let counts = try queue.read {
            try WatchmanJournalQueries.homeNight($0, now: AutomationDates.parse("2026-11-16T07:00:00Z") ?? .distantPast,
                                                 calendar: Self.utcCalendar)
        }
        XCTAssertEqual(counts?.decided, 1)
        XCTAssertEqual(counts?.merges, 2)
    }

    /// A merge waits even on a day Watchman decided nothing: Home still shows it.
    func testHomeNightMergesWithoutNight() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db)
            try merge(db, id: 1, workbench: wb, session: 40, since: "2026-11-01T02:00:00Z")
        }
        let counts = try queue.read {
            try WatchmanJournalQueries.homeNight($0, now: AutomationDates.parse("2026-11-16T07:00:00Z") ?? .distantPast,
                                                 calendar: Self.utcCalendar)
        }
        let home = try XCTUnwrap(counts)
        XCTAssertEqual(home.merges, 1)
        XCTAssertEqual(home.decided, 0)
    }

    private static let utcCalendar: Calendar = {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .gmt
        return calendar
    }()

    // MARK: - The card's copy

    private func card(
        pr: Int,
        base: String = "main",
        branch: String = "feature/billing",
        title: String = "Billing",
        hasCI: Bool = true,
        notLanded: Date? = nil,
        ask: String = ""
    ) -> OrchestratorMergeCardText {
        OrchestratorMergeCardText(WatchmanOwnerMerge(
            itemID: 50, sessionID: 62, targetID: 0, workbenchID: 1, folder: "/repo/acme-web", since: .distantPast,
            card: .init(pr: pr, prURL: nil, base: base, branch: branch, title: title, hasCI: hasCI,
                        notLandedAt: notLanded),
            ask: ask))
    }

    /// Open PR goes to the PR's own address (a fork's upstream included) before the checkout's origin.
    func testOpenPRUsesTheCardsURL() {
        func card(_ url: String?) -> WatchmanOwnerMerge.Card {
            .init(pr: 12, prURL: url, base: "main", branch: "b", title: "t", hasCI: true, notLandedAt: nil)
        }
        XCTAssertEqual(OrchestratorMergeCardText.prURL(card("https://github.com/upstream/acme/pull/12")),
                       URL(string: "https://github.com/upstream/acme/pull/12"))
        XCTAssertNil(OrchestratorMergeCardText.prURL(card(nil)))
        XCTAssertNil(OrchestratorMergeCardText.prURL(card("")))
        XCTAssertNil(OrchestratorMergeCardText.prURL(card("file:///etc/passwd")))
        XCTAssertNil(OrchestratorMergeCardText.prURL(nil), "the placeholder card")
    }

    /// A card whose JSON did not decode: the PR form's sentence, I merged it only, no Open PR.
    func testPlaceholderCard() {
        let text = OrchestratorMergeCardText(WatchmanOwnerMerge(
            itemID: 50, sessionID: 62, targetID: 0, workbenchID: 1, folder: "", since: .distantPast, card: nil, ask: ""))
        XCTAssertEqual(text.line, "Merging into the base branch is yours on this project.")
        XCTAssertEqual(text.buttons, [.iMergedIt])
    }

    /// "Settle anyway" that waits for git says why, in place of "Checking…"; the word is given, so nothing to press.
    func testHeldSettleSaysWhy() throws {
        func text(_ held: String, ask: String = "settle") throws -> OrchestratorMergeCardText {
            let json = #"{"pr":0,"base":"feature/billing","branch":"wt/42-x","title":"T","has_ci":true,"#
                + #""not_landed_at":"2026-12-10T11:00:00Z""# + held + "}"
            let card = try XCTUnwrap(WatchmanOwnerMerge.Card.parse(json))
            return OrchestratorMergeCardText(WatchmanOwnerMerge(
                itemID: 50, sessionID: 62, targetID: 0, workbenchID: 1, folder: "", since: .distantPast, card: card,
                ask: ask))
        }
        XCTAssertEqual(try text("").line, "Checking…")
        let held = try text(#","settle_held":true"#)
        XCTAssertEqual(held.line,
                       "Not settled yet: Watchman could not read the umbrella task's repository. It keeps trying.")
        XCTAssertEqual(held.buttons, [])
        XCTAssertNil(held.command)
        XCTAssertEqual(try text(#","settle_held":true"#, ask: "check").line, "Checking…",
                       "a check that replaced the held settle")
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
        let notLanded = AutomationDates.parse("2026-12-10T11:00:00Z")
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

    /// Go's stored card with why the merge is the owner's; `reason` nil = a card from before the field.
    private func stored(
        pr: Int, base: String, title: String, reason: String?, hasCI: Bool = true, notLanded: Bool = false, ask: String = ""
    ) throws -> OrchestratorMergeCardText {
        var fields: [String: Any] = ["pr": pr, "base": base, "branch": "task/inbox-cleanup", "title": title, "has_ci": hasCI]
        fields["reason"] = reason
        if notLanded { fields["not_landed_at"] = "2026-12-10T11:00:00Z" }
        let json = try XCTUnwrap(String(bytes: JSONSerialization.data(withJSONObject: fields), encoding: .utf8))
        return OrchestratorMergeCardText(WatchmanOwnerMerge(
            itemID: 50, sessionID: 62, targetID: 0, workbenchID: 1, folder: "", since: .distantPast,
            card: try XCTUnwrap(WatchmanOwnerMerge.Card.parse(json)), ask: ask))
    }

    /// The owner wrote after the review: the card says that is why the merge is his, with today's buttons.
    func testMergeCardSaysTheOwnerWrote() throws {
        let pr = try stored(pr: 12, base: "main", title: "Quiet start", reason: "owner_wrote")
        XCTAssertEqual(pr.line, "PR #12 is approved and green. You wrote after the review, so merging into main is yours.")
        XCTAssertEqual(pr.buttons, [.openPR(12), .iMergedIt])
        XCTAssertNil(pr.command)

        let task = try stored(pr: 0, base: "feature/quiet-start", title: "Inbox cleanup", reason: "owner_wrote")
        XCTAssertEqual(
            task.line,
            "Task Inbox cleanup is approved. You wrote after the review, so merging it into feature/quiet-start is yours:")
        XCTAssertEqual(
            task.command,
            "git switch feature/quiet-start && git pull --ff-only && git merge task/inbox-cleanup && git push")
        XCTAssertEqual(task.buttons, [.copy, .iMergedIt])

        XCTAssertEqual(
            try stored(pr: 12, base: "main", title: "T", reason: "owner_wrote", hasCI: false).line,
            "PR #12 is approved (this repo has no CI). You wrote after the review, so merging into main is yours.")
        XCTAssertEqual(
            try stored(pr: 0, base: "main", title: "T", reason: "owner_wrote", hasCI: false).line,
            "Task T is approved (this repo has no CI). You wrote after the review, so merging it into main is yours:")
    }

    /// No reason, or one this app does not know: today's text. "Not in … yet" and "Checking…" never name it.
    func testMergeCardKeepsItsTextWithoutAKnownReason() throws {
        for reason in [nil, "", "later_reason"] {
            XCTAssertEqual(try stored(pr: 12, base: "main", title: "T", reason: reason).line,
                           "PR #12 is approved and green. Merging into main is yours on this project.")
            XCTAssertEqual(try stored(pr: 0, base: "main", title: "T", reason: reason).line,
                           "Task T is approved. Merging it into main is yours:")
        }
        for pr in [0, 12] {
            let missing = try stored(pr: pr, base: "main", title: "T", reason: "owner_wrote", notLanded: true)
            XCTAssertEqual(missing.line, "Not in main yet. Watchman could not see this merge. Settle it on your word?")
            XCTAssertEqual(missing.buttons, pr == 0 ? [.settleAnyway, .checkAgain] : [.openPR(12), .iMergedIt])
            let checking = try stored(pr: pr, base: "main", title: "T", reason: "owner_wrote", ask: "check")
            XCTAssertEqual(checking.line, "Checking…")
            XCTAssertEqual(checking.buttons, [])
        }
    }

    /// Only a string is a reason: `null` or another type is none, and the rest of the card still reads.
    func testReasonOfAnotherTypeIsNoReason() throws {
        for reason in ["null", "5", "true", #"{"kind":"owner_wrote"}"#, #"["owner_wrote"]"#] {
            let json = #"{"pr":12,"base":"main","branch":"b","title":"T","has_ci":true,"reason":"# + reason + "}"
            let card = try XCTUnwrap(WatchmanOwnerMerge.Card.parse(json), reason)
            XCTAssertEqual(card.reason, "", reason)
            XCTAssertEqual(card.pr, 12, reason)
        }
    }
}
