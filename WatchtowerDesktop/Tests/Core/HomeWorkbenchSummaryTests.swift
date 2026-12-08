import XCTest
import GRDB
import WatchtowerTestSupport
@testable import WatchtowerCore

/// Home's Workbench summary (Home switches spec §3): the sessions ready to
/// check (at most 3), the header counts, one line per workbench (at most 5).
final class HomeWorkbenchSummaryTests: XCTestCase {
    /// Whole seconds: `created_at` keeps no fraction.
    private let now = Date(timeIntervalSince1970: Date().timeIntervalSince1970.rounded(.down))
    private static let day: TimeInterval = 24 * 3600

    private func stamp(_ ago: TimeInterval) -> String {
        AutomationDates.format(now.addingTimeInterval(-ago))
    }

    private func session(
        _ id: Int64,
        workbench: Int64 = 1,
        name: String = "acme",
        _ kind: SessionSwitcherPresentation.State.Kind,
        ago: TimeInterval? = nil
    ) -> SessionAgentStatus {
        SessionAgentStatus(
            sessionID: id, workbenchID: workbench, workbenchName: name, title: "Session \(id)",
            state: SessionSwitcherPresentation.State(kind: kind, live: true), at: ago.map(stamp))
    }

    /// Open asks read through the real query, so the rows are real `OwnerAsk`s.
    private func asks(_ build: (Database) throws -> Void) throws -> WorkbenchAskRows {
        let db = try TestDatabase.create()
        return try db.write { d in
            try build(d)
            return try OwnerAskQueries.openAsksAllWorkbenches(d)
        }
    }

    private static let noAsks = WorkbenchAskRows(rows: [], unreadableIDs: [])

    func testReadyCappedAtThreeOldestFirst() {
        let sessions = [
            session(1, .readyToCheck, ago: 60),
            session(2, .readyToCheck, ago: nil),
            session(3, .readyToCheck, ago: 3_600),
            session(4, .readyToCheck, ago: 600),
            session(5, .readyToCheck, ago: 7_200),
            session(6, .working, ago: 99_999)
        ]
        let summary = HomeWorkbenchSummary.build(sessions: sessions, asks: Self.noAsks, now: now)
        XCTAssertEqual(summary.ready.map(\.sessionID), [5, 3, 4])
        XCTAssertEqual(summary.header, "5 ready · 1 running", "the header counts every ready session")
        XCTAssertEqual(
            summary.ready.first?.link, .workbench(WorkbenchRoute(projectID: 1, pane: .review, subjectID: 5)),
            "Check opens Branch review")
        XCTAssertEqual(summary.ready.first?.title, "Session 5")
    }

    func testReadyWithoutAStampComesLast() {
        let sessions = [session(1, .readyToCheck), session(2, .readyToCheck, ago: 60)]
        let summary = HomeWorkbenchSummary.build(sessions: sessions, asks: Self.noAsks, now: now)
        XCTAssertEqual(summary.ready.map(\.sessionID), [2, 1])
    }

    func testHeaderLeavesOutZeroParts() throws {
        let rows = try asks { d in
            let id = try TestDatabase.insertWorkbench(d, name: "acme")
            for index in 0..<10 { try TestDatabase.insertOwnerAsk(d, projectID: id, title: "Ask \(index)") }
        }
        let summary = HomeWorkbenchSummary.build(sessions: [session(1, .readyToCheck)], asks: rows, now: now)
        XCTAssertEqual(summary.header, "1 ready · 10 asks")
        XCTAssertEqual(
            HomeWorkbenchSummary.build(sessions: [session(1, .working)], asks: Self.noAsks, now: now).header,
            "1 running")
    }

    func testPerWorkbenchOrderAndCap() throws {
        // Asks in three workbenches, ages 1 d (delta), 3 d (bravo), 2 h (echo);
        // four more workbenches with only a running session.
        let rows = try asks { d in
            let bravo = try TestDatabase.insertWorkbench(d, name: "bravo", folder: "/tmp/bravo")
            let delta = try TestDatabase.insertWorkbench(d, name: "delta", folder: "/tmp/delta")
            let echo = try TestDatabase.insertWorkbench(d, name: "echo", folder: "/tmp/echo")
            try TestDatabase.insertOwnerAsk(d, projectID: delta, createdAt: stamp(Self.day))
            try TestDatabase.insertOwnerAsk(d, projectID: bravo, createdAt: stamp(3 * Self.day))
            try TestDatabase.insertOwnerAsk(d, projectID: echo, createdAt: stamp(2 * 3_600))
            try TestDatabase.insertOwnerAsk(d, projectID: echo, createdAt: stamp(60))
        }
        let sessions = [
            session(10, workbench: 10, name: "golf", .working),
            session(11, workbench: 11, name: "alpha", .working),
            session(12, workbench: 12, name: "foxtrot", .needsApproval),
            session(13, workbench: 13, name: "charlie", .working),
            session(14, workbench: 14, name: "hotel", .finished)
        ]
        let summary = HomeWorkbenchSummary.build(sessions: sessions, asks: rows, now: now)
        XCTAssertEqual(summary.lines.map(\.name), ["bravo", "delta", "echo", "alpha", "charlie"])
        XCTAssertEqual(summary.moreLines, 2, "foxtrot and golf; hotel's finished session shows no line")
        XCTAssertEqual(summary.lines.map(\.oldest), ["oldest 3 d", "oldest 1 d", "oldest 2 h", nil, nil])
        XCTAssertEqual(summary.lines[3].link, .workbenchWaiting(projectID: 11))
        XCTAssertEqual(summary.lines[3].activity, "1 running")
    }

    func testAskKinds() throws {
        let rows = try asks { d in
            let id = try TestDatabase.insertWorkbench(d, name: "acme")
            try TestDatabase.insertOwnerAsk(d, projectID: id, kind: "review", docPath: "docs/spec.md")
            for _ in 0..<3 { try TestDatabase.insertOwnerAsk(d, projectID: id, kind: "question") }
        }
        let sessions = [session(1, .working), session(2, .working), session(3, .readyToCheck)]
        let summary = HomeWorkbenchSummary.build(sessions: sessions, asks: rows, now: now)
        XCTAssertEqual(summary.lines.map(\.activity), ["2 running · 4 asks · 3 questions, 1 review"])

        let single = try asks { d in
            let id = try TestDatabase.insertWorkbench(d, name: "acme")
            try TestDatabase.insertOwnerAsk(
                d, projectID: id, kind: "folder",
                payload: #"{"path":"/tmp/hub","repo_root":"/tmp/hub","touches":3,"why":"the API lives there"}"#)
            try TestDatabase.insertOwnerAsk(d, projectID: id, kind: "check")
        }
        XCTAssertEqual(
            HomeWorkbenchSummary.build(sessions: [], asks: single, now: now).lines.map(\.activity),
            ["2 asks · 1 check, 1 folder"], "kinds in the order question, review, check, folder")
    }

    func testSessionStatePartsAfterRunning() throws {
        let sessions = [
            session(1, workbench: 1, name: "alpha", .needsApproval),
            session(2, workbench: 2, name: "bravo", .failed),
            session(3, workbench: 2, name: "bravo", .working),
            session(4, workbench: 2, name: "bravo", .working)
        ]
        let summary = HomeWorkbenchSummary.build(sessions: sessions, asks: Self.noAsks, now: now)
        XCTAssertEqual(summary.lines.map(\.activity), ["1 needs approval", "2 running · 1 failed"])
        let two = HomeWorkbenchSummary.build(
            sessions: [session(1, .needsApproval), session(2, .needsApproval), session(3, .failed), session(4, .failed)],
            asks: Self.noAsks, now: now)
        XCTAssertEqual(two.lines.map(\.activity), ["2 needs approval · 2 failed"], "state labels for every count")
    }

    /// A workbench with only ready, background or spec review sessions and
    /// no ask has nothing to say on a line (spec D17): no bare name.
    func testNoBareNameLine() {
        let sessions = [
            session(1, workbench: 1, name: "alpha", .readyToCheck),
            session(2, workbench: 2, name: "bravo", .background),
            session(3, workbench: 3, name: "charlie", .specReview)
        ]
        let summary = HomeWorkbenchSummary.build(sessions: sessions, asks: Self.noAsks, now: now)
        XCTAssertTrue(summary.lines.isEmpty)
        XCTAssertEqual(summary.moreLines, 0)
        XCTAssertEqual(summary.ready.map(\.sessionID), [1], "the ready session still shows as a ready row")
        XCTAssertFalse(summary.isEmpty)
    }

    func testDroppedLinesIgnoredByCap() {
        let quiet = (1...4).map { index in
            session(Int64(index), workbench: Int64(index), name: "quiet \(index)", .background)
        }
        let busy = (5...10).map { index in
            session(Int64(index), workbench: Int64(index), name: "busy \(index)", .working)
        }
        let summary = HomeWorkbenchSummary.build(sessions: quiet + busy, asks: Self.noAsks, now: now)
        XCTAssertEqual(summary.lines.map(\.name), ["busy 10", "busy 5", "busy 6", "busy 7", "busy 8"])
        XCTAssertEqual(summary.moreLines, 1, "busy 9 only; the quiet workbenches are not lines")
    }

    func testSameCreatedAtKeepsTheQueryOrder() throws {
        let rows = try asks { d in
            let zulu = try TestDatabase.insertWorkbench(d, name: "zulu", folder: "/tmp/zulu")
            let alpha = try TestDatabase.insertWorkbench(d, name: "alpha", folder: "/tmp/alpha")
            let at = stamp(3_600)
            try TestDatabase.insertOwnerAsk(d, projectID: zulu, createdAt: at)
            try TestDatabase.insertOwnerAsk(d, projectID: alpha, createdAt: at)
        }
        let summary = HomeWorkbenchSummary.build(sessions: [], asks: rows, now: now)
        XCTAssertEqual(summary.lines.map(\.name), ["zulu", "alpha"], "a tie keeps the query's id order, not the name")
    }

    func testUnparseableCreatedAtHasNoOldest() throws {
        let rows = try asks { d in
            let id = try TestDatabase.insertWorkbench(d, name: "acme")
            try TestDatabase.insertOwnerAsk(d, projectID: id, createdAt: "not a date")
        }
        let line = try XCTUnwrap(HomeWorkbenchSummary.build(sessions: [], asks: rows, now: now).lines.first)
        XCTAssertNil(line.oldest)
        XCTAssertFalse(line.oldestStale)
        XCTAssertEqual(line.activity, "1 ask · 1 question", "the line still shows")
    }

    func testOldestAmberAfterSevenDays() throws {
        let week = 7 * Self.day
        for (ago, stale) in [(week + 1, true), (week - 1, false)] {
            let rows = try asks { d in
                let id = try TestDatabase.insertWorkbench(d, name: "acme")
                try TestDatabase.insertOwnerAsk(d, projectID: id, createdAt: stamp(ago))
            }
            let line = try XCTUnwrap(HomeWorkbenchSummary.build(sessions: [], asks: rows, now: now).lines.first)
            XCTAssertEqual(line.oldestStale, stale, "\(ago) s old")
        }
    }

    func testReadyDetailHasNoPRPart() {
        let summary = HomeWorkbenchSummary.build(sessions: [session(1, .readyToCheck)], asks: Self.noAsks, now: now)
        XCTAssertEqual(summary.ready.map(\.detail), ["acme · ready to check"])
    }

    func testSessionWithoutAWorkbenchIsLeftOut() {
        let lone = SessionAgentStatus(
            sessionID: 1, workbenchID: nil, workbenchName: nil, title: "Lone",
            state: SessionSwitcherPresentation.State(kind: .readyToCheck, live: true), at: nil)
        XCTAssertTrue(HomeWorkbenchSummary.build(sessions: [lone], asks: Self.noAsks, now: now).isEmpty)
    }

    func testEmpty() {
        let summary = HomeWorkbenchSummary.build(
            sessions: [session(1, .finished), session(2, .stopped)], asks: Self.noAsks, now: now)
        XCTAssertTrue(summary.isEmpty)
        XCTAssertEqual(summary.header, "")
        XCTAssertTrue(HomeWorkbenchSummary.build(sessions: [], asks: Self.noAsks, now: now).isEmpty)
    }
}
