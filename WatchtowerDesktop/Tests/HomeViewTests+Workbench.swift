import XCTest
import SwiftUI
import GRDB
import ViewInspector
@testable import WatchtowerDesktop
@testable import WatchtowerCore
import WatchtowerTestSupport

/// Home's Workbench block as a summary (Home switches spec §3): the header's
/// counts, the sessions ready to check with Check, one line per workbench
/// that opens its Waiting for You stack, the coach row, the read failure.
@MainActor
extension HomeViewTests {
    private static func workbenchSession(
        _ id: Int64,
        workbench: Int64 = 1,
        name: String = "acme",
        title: String,
        _ kind: SessionSwitcherPresentation.State.Kind
    ) -> SessionAgentStatus {
        SessionAgentStatus(
            sessionID: id, workbenchID: workbench, workbenchName: name, title: title,
            state: SessionSwitcherPresentation.State(kind: kind, live: true), at: nil)
    }

    private static func workbenchContent(
        _ summary: HomeWorkbenchSummary,
        coach: HomeCoachProposal? = nil,
        failed: Bool = false,
        onLink: @escaping (HomeLink) -> Void = { _ in },
        onRetry: @escaping () -> Void = {}
    ) -> HomeContent {
        let hide: () -> Void = {}
        return HomeContent(
            snapshot: HomeSnapshot(
                gettingReady: .hidden, firstSync: nil,
                feed: HomeFeedBuilder.feed(HomeFeedData(), now: Date(), calendar: .current),
                workbenchSummary: summary, coach: coach, workbenchFailed: failed),
            today: Date(), onLink: onLink, onRetryWorkbench: onRetry, onHideGettingReady: hide)
    }

    private static func workbenchTexts(_ view: some View) throws -> [String] {
        try view.inspect().findAll(ViewType.Text.self).map { try $0.string() }
    }

    /// Two workbenches' open asks through the real query; acme (id 1) has the older one.
    private static func summaryAsks() throws -> WorkbenchAskRows {
        let now = Date()
        return try TestDatabase.create().write { d in
            let acme = try TestDatabase.insertWorkbench(d, name: "acme", folder: "/tmp/acme")
            let api = try TestDatabase.insertWorkbench(d, name: "acme-api", folder: "/tmp/acme-api")
            try TestDatabase.insertOwnerAsk(
                d, projectID: acme, kind: "question",
                createdAt: AutomationDates.format(now.addingTimeInterval(-3 * 3600 - 60)))
            try TestDatabase.insertOwnerAsk(
                d, projectID: api, kind: "review", docPath: "docs/spec.md", createdAt: AutomationDates.format(now.addingTimeInterval(-600)))
            return try OwnerAskQueries.openAsksAllWorkbenches(d)
        }
    }

    func testWorkbenchSummaryRows() throws {
        let sessions = [
            Self.workbenchSession(1, title: "Rate limiter", .readyToCheck),
            Self.workbenchSession(2, title: "Fix login redirect", .working),
            Self.workbenchSession(3, title: "Export to CSV", .working)
        ]
        let summary = HomeWorkbenchSummary.build(sessions: sessions, asks: try Self.summaryAsks(), now: Date())
        var tapped: [HomeLink] = []
        let view = Self.workbenchContent(summary) { tapped.append($0) }
        let all = try Self.workbenchTexts(view)
        let order = ["Workbench", "· 1 ready · 2 running · 2 asks", "Rate limiter", "acme · ready to check",
                     "acme", "2 running · 1 ask · 1 question", "oldest 3 h",
                     "acme-api", "1 ask · 1 review", "oldest 10 min"]
        XCTAssertEqual(all.filter(order.contains), order)
        XCTAssertFalse(all.contains("Fix login redirect"), "a running session is counted, not listed")

        let check = try view.inspect().find(button: "Check")
        XCTAssertTrue(try check.buttonStyle() is KitSecondaryButtonStyle, "Check is never prominent")
        try check.tap()
        XCTAssertEqual(tapped.last, .workbench(WorkbenchRoute(projectID: 1, pane: .review, subjectID: 1)))
        try view.inspect().find(button: "Open ›").tap()
        XCTAssertEqual(tapped.last, .workbenches)
    }

    func testWorkbenchLineOpensWaitingStack() throws {
        let sessions = (1...7).map { index in
            Self.workbenchSession(Int64(index), workbench: Int64(index), name: "bench \(index)", title: "S\(index)", .working)
        }
        let summary = HomeWorkbenchSummary.build(
            sessions: sessions, asks: WorkbenchAskRows(rows: [], unreadableIDs: []), now: Date())
        var tapped: [HomeLink] = []
        let view = Self.workbenchContent(summary) { tapped.append($0) }
        try view.inspect().find(button: "bench 2").tap()
        XCTAssertEqual(tapped, [.workbenchWaiting(projectID: 2)])
        XCTAssertThrowsError(try view.inspect().find(button: "bench 6"), "five lines at most")
        try view.inspect().find(button: "2 more ›").tap()
        XCTAssertEqual(tapped.last, .workbenches)
    }

    func testWorkbenchReadFailed() throws {
        let summary = HomeWorkbenchSummary.build(
            sessions: [Self.workbenchSession(1, title: "Rate limiter", .readyToCheck)],
            asks: WorkbenchAskRows(rows: [], unreadableIDs: []), now: Date())
        var retried = 0
        let view = Self.workbenchContent(summary, failed: true) { _ in } onRetry: { retried += 1 }
        let all = try Self.workbenchTexts(view)
        XCTAssertTrue(all.contains("Couldn't read the workbench."))
        XCTAssertTrue(all.contains("Rate limiter"), "the live sessions still show")
        try view.inspect().find(button: "Retry").tap()
        XCTAssertEqual(retried, 1)

        // With nothing else to show, the failure alone keeps the block.
        let bare = try Self.workbenchTexts(Self.workbenchContent(HomeWorkbenchSummary(), failed: true))
        XCTAssertTrue(bare.contains("Workbench"))
        XCTAssertTrue(bare.contains("Couldn't read the workbench."))
    }

    func testCoachAcceptIsSecondary() throws {
        let coach = HomeCoachProposal(
            proposal: CoachProposalFixture.make(id: 5, title: "Specs have no Non-goals", after: "Line 1."),
            targetWorkbench: 2)
        let view = Self.workbenchContent(HomeWorkbenchSummary(), coach: coach)
        XCTAssertTrue(try view.inspect().find(button: "Accept").buttonStyle() is KitSecondaryButtonStyle)
    }

    func testNoWorkbenchBlockWhenEmpty() throws {
        let summary = HomeWorkbenchSummary.build(
            sessions: [Self.workbenchSession(1, title: "Done", .finished)],
            asks: WorkbenchAskRows(rows: [], unreadableIDs: []), now: Date())
        let all = try Self.workbenchTexts(Self.workbenchContent(summary))
        XCTAssertFalse(all.contains("Workbench"))
        XCTAssertFalse(all.contains("Couldn't read the workbench."))
    }
}
