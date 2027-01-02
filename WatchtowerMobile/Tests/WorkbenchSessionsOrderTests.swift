import WatchtowerKit
import XCTest
@testable import WatchtowerMobile

/// A workbench opens on its sessions split as Now splits them (#1788):
/// Waiting for you (asks, approvals, verdicts), Working, Ended in the last
/// day, then "▸ N older" folded.
final class WorkbenchSessionsOrderTests: XCTestCase {
    /// Whole seconds: the payload stamps are Unix seconds, so the 24 h edge is exact.
    private let now = Date(timeIntervalSince1970: Date().timeIntervalSince1970.rounded(.down))

    private func menu(extra: [[String: Any]] = []) throws -> WorkbenchMenuModel {
        var snapshot = try demoSnapshot(now: now)
        snapshot.sessions += try extra.map { try mirror(TerminalSessionState.self, $0) }
        return try XCTUnwrap(WorkbenchMenuModel(workbenchID: DemoSeed.acmeID, snapshot: snapshot, now: now, asOf: nil))
    }

    func testSessionsSplitLikeNow() throws {
        let menu = try menu(extra: [DemoSeed.JSON.session(18, workbench: DemoSeed.acmeID, [
            "title": "Diff reviewer polish", "state_kind": "ready_to_check", "state_caption": "Ready for review · ask #112",
            "state_tone": "purple", "state_glyph": "checklist", "last_active_at": DemoSeed.JSON.stamp(now.addingTimeInterval(-2_400))
        ])])
        XCTAssertEqual(menu.sections.map(\.title), ["Waiting for you", "Working", "Ended"])
        // 11 ask, 12 approval, 18 a verdict, 14 finished with an ask open; 13 finished, 15 stopped, 16 failed.
        XCTAssertEqual(menu.sections.map { $0.rows.map(\.id) }, [[11, 12, 18, 14], [10, 24, 25], [13, 15, 16]])
        XCTAssertEqual(menu.sections.map(\.tone), [.waitingForYou, .secondary, .secondary])
        XCTAssertEqual(menu.older.map(\.id), [17], "ended more than a day ago folds")
        XCTAssertEqual(menu.olderLabel, "1 older")
    }

    /// A failed or stopped session waits only while something of it is
    /// open; with nothing the phone can do it is Ended, its caption red.
    func testAFailedSessionWaitsOnlyWithAnOpenAsk() throws {
        let menu = try menu(extra: [DemoSeed.JSON.session(19, workbench: DemoSeed.acmeID, [
            "title": "Retry migration", "state_kind": "failed", "state_caption": "Error: crashed", "state_tone": "red",
            "live": false, "is_ring": true, "open_asks": 1, "last_active_at": DemoSeed.JSON.stamp(now.addingTimeInterval(-60))
        ])])
        XCTAssertTrue(try XCTUnwrap(menu.sections.first).rows.contains { $0.id == 19 })
        let ended = try XCTUnwrap(menu.sections.first { $0.title == "Ended" })
        let failed = try XCTUnwrap(ended.rows.first { $0.id == 16 })
        XCTAssertEqual(failed.tone, .red)
    }

    /// The window and the order use when the session ended (`state_at`,
    /// Now's time), not its last activity: a long session that ended an
    /// hour ago is Ended; exactly 24 h still is, a second more is older.
    func testEndedUsesTheStateTime() throws {
        func ended(_ id: Int64, lastActive: TimeInterval, state: TimeInterval) -> [String: Any] {
            DemoSeed.JSON.session(id, workbench: DemoSeed.acmeID, [
                "title": "Ended \(id)", "state_kind": "finished", "live": false, "is_ring": true,
                "last_active_at": DemoSeed.JSON.stamp(now.addingTimeInterval(-lastActive)),
                "state_at": DemoSeed.JSON.stamp(now.addingTimeInterval(-state))
            ])
        }
        let menu = try menu(extra: [
            ended(40, lastActive: 3 * 86_400, state: 3_600),
            ended(41, lastActive: 600, state: 86_400),
            ended(42, lastActive: 600, state: 86_401)
        ])
        let rows = try XCTUnwrap(menu.sections.first { $0.title == "Ended" }).rows.map(\.id)
        XCTAssertEqual(rows.first, 40, "ended an hour ago, though active 3 days ago")
        XCTAssertEqual(rows.last, 41, "exactly 24 h is still Ended, and the oldest end reads last")
        XCTAssertTrue(menu.older.contains { $0.id == 42 })
        XCTAssertFalse(rows.contains(42))
    }

    /// #4097: a start in flight is not ended, however long its record stays: Working, never "Older". Without the
    /// flag, or failed, the same record groups as before.
    func testAStartInFlightSitsWithTheWorkingSessions() throws {
        func record(_ id: Int64, age: TimeInterval, _ overrides: [String: Any] = [:]) -> [String: Any] {
            let stamp = DemoSeed.JSON.stamp(now.addingTimeInterval(-age))
            return DemoSeed.JSON.session(id, workbench: DemoSeed.acmeID, [
                "title": "Start \(id)", "state_kind": "not_started", "state_caption": "Not running", "live": false,
                "is_ring": true, "starting": true, "created_at": stamp, "last_active_at": stamp
            ].merging(overrides) { _, new in new })
        }
        let menu = try menu(extra: [
            record(50, age: 5),
            record(51, age: 25 * 3_600),
            record(52, age: 5, ["starting": false]),
            record(53, age: 25 * 3_600, ["starting": false]),
            record(54, age: 5, ["state_kind": "failed"])
        ])
        func rows(_ title: String) -> [Int64] { menu.sections.first { $0.title == title }?.rows.map(\.id) ?? [] }

        XCTAssertTrue(rows("Working").contains(50))
        XCTAssertTrue(rows("Working").contains(51), "a day-old unconfirmed start is still not ended")
        XCTAssertFalse(menu.older.contains { $0.id == 51 })
        XCTAssertTrue(rows("Ended").contains(52))
        XCTAssertTrue(menu.older.contains { $0.id == 53 })
        XCTAssertTrue(rows("Ended").contains(54))
    }

    /// An unknown state from a newer Mac: working while live, else ended.
    func testAnUnknownStateFallsBackOnLive() throws {
        let menu = try menu(extra: [
            DemoSeed.JSON.session(30, workbench: DemoSeed.acmeID, ["title": "Live new", "state_kind": "paused_new", "live": true]),
            DemoSeed.JSON.session(31, workbench: DemoSeed.acmeID, [
                "title": "Gone new", "state_kind": "paused_new", "live": false,
                "last_active_at": DemoSeed.JSON.stamp(now.addingTimeInterval(-60))
            ])
        ])
        XCTAssertTrue(try XCTUnwrap(menu.sections.first { $0.title == "Working" }).rows.contains { $0.id == 30 })
        XCTAssertTrue(try XCTUnwrap(menu.sections.first { $0.title == "Ended" }).rows.contains { $0.id == 31 })
    }

    /// A spec review session (#1945) groups by `live` like any state with no
    /// group of its own: Working while live, Ended once it is not.
    func testASpecReviewSessionGroupsByLive() throws {
        let menu = try menu(extra: [
            DemoSeed.JSON.session(32, workbench: DemoSeed.acmeID, [
                "title": "Live review", "state_kind": "spec_review", "state_caption": "Spec review · round 1",
                "state_tone": "green", "state_glyph": "doc.text.magnifyingglass", "live": true
            ]),
            DemoSeed.JSON.session(33, workbench: DemoSeed.acmeID, [
                "title": "Gone review", "state_kind": "spec_review", "state_caption": "Spec review · round 1",
                "state_tone": "green", "state_glyph": "doc.text.magnifyingglass", "live": false, "is_ring": true,
                "last_active_at": DemoSeed.JSON.stamp(now.addingTimeInterval(-60))
            ])
        ])
        XCTAssertTrue(try XCTUnwrap(menu.sections.first { $0.title == "Working" }).rows.contains { $0.id == 32 })
        XCTAssertFalse(menu.sections.first { $0.title == "Waiting for you" }?.rows.contains { $0.id == 32 || $0.id == 33 } ?? false)
        XCTAssertTrue(try XCTUnwrap(menu.sections.first { $0.title == "Ended" }).rows.contains { $0.id == 33 })
        XCTAssertFalse(menu.sections.first { $0.title == "Working" }?.rows.contains { $0.id == 33 } ?? false)
    }

    /// A goal's sessions under their umbrella are in no section, whatever their state (#1509); the others stay in place.
    func testSessionsUnderAnUmbrellaAreInNoSection() throws {
        var snapshot = try demoSnapshot(now: now)
        snapshot.watchmanSessions = [(10, 0), (11, 10), (13, 10), (17, 10)].map { id, umbrella in
            WatchmanSession(
                sessionID: id, targetID: 430, armed: true, umbrellaSessionID: umbrella,
                goal: .init(targetID: 430, text: "Export settings", revision: 1, criteria: []))
        }
        let menu = try XCTUnwrap(WorkbenchMenuModel(workbenchID: DemoSeed.acmeID, snapshot: snapshot, now: now, asOf: nil))
        XCTAssertEqual(menu.watchman.map(\.id), [10])
        XCTAssertEqual(menu.watchman.first?.folded.map(\.id), [11, 13, 17], "the list's order: newest activity first")
        XCTAssertEqual(menu.sections.map { $0.rows.map(\.id) }, [[12, 14], [24, 25], [15, 16]])
        XCTAssertNil(menu.olderLabel)
        XCTAssertFalse(menu.unattachedAsks.contains { $0.id == .ask(109) }, "a folded session's ask is not one without a session")
    }

    func testEmptySectionsAreLeftOut() throws {
        var snapshot = try demoSnapshot(now: now)
        snapshot.sessions.removeAll { $0.workbenchID == DemoSeed.acmeID && $0.id != 10 }
        let menu = try XCTUnwrap(WorkbenchMenuModel(workbenchID: DemoSeed.acmeID, snapshot: snapshot, now: now, asOf: nil))
        XCTAssertEqual(menu.sections.map(\.title), ["Working"])
        XCTAssertNil(menu.olderLabel, "no fold with nothing older")
    }

    func testARowShowsTheCaptionAndATrailingTime() throws {
        var snapshot = try demoSnapshot(now: now)
        snapshot.heartbeat = nil
        let menu = try XCTUnwrap(WorkbenchMenuModel(workbenchID: DemoSeed.acmeID, snapshot: snapshot, now: now, asOf: nil))
        let working = try XCTUnwrap(menu.sections.first { $0.title == "Working" }?.rows.first)
        XCTAssertEqual(working.panelMetaItems.first?.text, "Working · running tests")
        XCTAssertEqual(working.time, "3:14", "a working session counts up")
        let waiting = try XCTUnwrap(menu.sections.first?.rows.first)
        XCTAssertEqual(waiting.icon, .state(glyph: "questionmark", tone: .waitingForYou))
        XCTAssertEqual(waiting.time, "2m", "a waiting one shows its age")
    }

    func testAsleepMacStopsTheWorkingTimer() throws {
        let snapshot = try demoSnapshot(now: now)
        let lastSeen = now.addingTimeInterval(-2_400)
        let menu = try XCTUnwrap(WorkbenchMenuModel(workbenchID: DemoSeed.acmeID, snapshot: snapshot, now: now, asOf: lastSeen))
        let working = try XCTUnwrap(menu.sections.first { $0.title == "Working" }?.rows.first)
        XCTAssertEqual(working.time, "as of 40 min ago", "a stale Mac's session does not look live")
        let stopped = try XCTUnwrap(menu.sections.first { $0.title == "Ended" }?.rows.first { $0.id == 15 })
        XCTAssertEqual(stopped.time, "3h", "a session that is not live keeps its age")
    }

    func testOpenAsksShowInTheRowUnlessTheCaptionSaysSo() throws {
        let menu = try menu(extra: [DemoSeed.JSON.session(18, workbench: DemoSeed.acmeID, [
            "title": "Diff reviewer polish", "state_kind": "ready_to_check", "state_caption": "Ready to check · ask #112",
            "state_tone": "purple", "state_glyph": "checklist", "open_asks": 2
        ])])
        let ready = try XCTUnwrap(menu.sections.first?.rows.first { $0.id == 18 })
        XCTAssertEqual(Array(ready.panelMetaItems.map(\.text).prefix(2)), ["Ready to check · ask #112", "2 asks open"])
        XCTAssertEqual(ready.panelMetaItems[1].tone, .waitingForYou)
        let finished = try XCTUnwrap(menu.sections.first?.rows.first { $0.id == 14 })
        XCTAssertFalse(finished.panelMetaItems.dropFirst().contains { $0.text == "1 ask open" }, "the caption already says it")
    }
}
