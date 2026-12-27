import SwiftUI
import UIKit
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The fixes after the final review of the iPhone Duo branch: Workbench detail screens keyed by their slot (C1), a
/// host sheet owned by the local push it was opened from (C4), Show sessions (F5) and the opened row's anchor (F6).
@MainActor
final class DuoFinalFixTests: XCTestCase {
    override func setUp() {
        super.setUp()
        HostedStack.setAccessibilityAutomation(true)
    }

    override func tearDown() {
        HostedStack.setAccessibilityAutomation(false)
        super.tearDown()
    }

    /// The Workbench tab alone at `size`, measured as `RootTabView` measures the tabs.
    private func workbenchTab(size: CGSize) async throws -> (AppRoot, HostedStack) {
        let root = try await WorkbenchHostedDemo.root(self)
        let host = HostedStack(
            WorkbenchListView().measuresColumnMode().environment(\.inlineWorkbenchSwitcher, true),
            env: root.env, linking: root.linking, size: size)
        root.env.navigation.tab = .workbench
        return (root, host)
    }

    /// Whether the detail column's top screen shows `text`, as its title or in its view.
    private static func detailShows(_ text: String, _ host: HostedStack) -> Bool {
        guard let top = DuoLayoutTests.detailStack(host)?.topViewController else { return false }
        return top.navigationItem.title?.contains(text) == true
            || top.viewIfLoaded.map(HostedStack.accessibilityLabels)?.contains { $0.contains(text) } == true
    }

    private func menu(_ root: AppRoot) throws -> WorkbenchMenuModel {
        try XCTUnwrap(WorkbenchMenuModel(
            workbenchID: DemoSeed.acmeID, snapshot: root.env.workbenchReplica.snapshot, now: Date(), asOf: nil))
    }

    // MARK: - C1: a detail replaced at the same depth is built again

    /// A session opened from the list over another one shows the second session, not the first's chat under the
    /// second's route (its screen state, and so where it sends, is the second's).
    func testSessionOverSessionInColumnsShowsTheSecond() async throws {
        let (root, host) = try await workbenchTab(size: DuoLayoutTests.landscape)
        defer { host.close() }
        let rows = try menu(root).sections.flatMap(\.rows)
        let first = try XCTUnwrap(rows.first)
        let second = try XCTUnwrap(rows.first { !$0.title.contains(first.title) && !first.title.contains($0.title) })
        let navigation = root.env.navigation
        navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.session(first.id)]
        try await DuoLayoutTests.turn(host, "the first session on the right") { Self.detailShows(first.title, host) }
        navigation.open(SessionRoute(id: second.id), in: .workbench)
        XCTAssertEqual(navigation.workbenchPath, [DuoLayoutTests.acme, DuoLayoutTests.session(second.id)])
        try await DuoLayoutTests.turn(host, "the second session replaced it") {
            Self.detailShows(second.title, host) && !Self.detailShows(first.title, host)
        }
    }

    /// An ask opened from the list over another one shows the second ask.
    func testAskOverAskInColumnsShowsTheSecond() async throws {
        let (root, host) = try await workbenchTab(size: DuoLayoutTests.landscape)
        defer { host.close() }
        let asks = root.env.workbenchReplica.snapshot.openAsks(in: DemoSeed.acmeID)
        let first = try XCTUnwrap(asks.first)
        let second = try XCTUnwrap(asks.first { !$0.title.contains(first.title) && !first.title.contains($0.title) })
        let navigation = root.env.navigation
        navigation.workbenchPath = [DuoLayoutTests.acme, .ask(AskRoute(id: first.id))]
        try await DuoLayoutTests.turn(host, "the first ask on the right") { Self.detailShows(first.title, host) }
        navigation.open(AskRoute(id: second.id), in: .workbench)
        try await DuoLayoutTests.turn(host, "the second ask replaced it") {
            Self.detailShows(second.title, host) && !Self.detailShows(first.title, host)
        }
    }

    // MARK: - C4: a host sheet opened inside a local push goes with that push

    /// Pure: a sheet presented in a push's scope closes when the push is cleared; one presented on the path slot
    /// under it stays.
    func testSheetFromALocalPushClosesWithIt() {
        let navigation = AppNavigation()
        navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.session(10)]
        let key = LocalPushKey(tab: .workbench, slot: "workchat-10-target", scope: "d0")
        navigation.setLocalPush(BoardTargetRoute(id: 430), for: key)
        navigation.present(.newTarget(workbenchID: DemoSeed.acmeID, parentID: 430), in: .workbench, scope: key.slot)
        XCTAssertNotNil(navigation.sheet[.workbench])
        navigation.clearLocalPush(key)
        XCTAssertNil(navigation.sheet[.workbench], "the push that opened it is gone")

        navigation.setLocalPush(BoardTargetRoute(id: 430), for: key)
        navigation.present(.newTarget(workbenchID: DemoSeed.acmeID, parentID: nil), in: .workbench, scope: "d0")
        navigation.clearLocalPush(key)
        XCTAssertNotNil(navigation.sheet[.workbench], "opened on the session, under the push: it stays")
    }

    /// A target pushed over the session's workchat opens a New session sheet; an ask alert taps in: the workchat
    /// pops what it pushed (`dismissesOwnPushes`), and the sheet the target opened closes with it.
    func testAlertTapClosesTheSheetOfAPoppedTarget() async throws {
        let (root, host) = try await workbenchTab(size: DuoLayoutTests.landscape)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.session(10)]
        let key = LocalPushKey(tab: .workbench, slot: "workchat-10-target", scope: "d0")
        navigation.setLocalPush(BoardTargetRoute(id: 430), for: key)
        try await DuoLayoutTests.turn(host, "the target's Work on it") { WorkbenchHostedDemo.activate("Work on it in a session") }
        try await DuoLayoutTests.turn(host, "the start sheet on the host") {
            if case .startSession? = navigation.sheet[.workbench] { return true }
            return false
        }
        let hubID = try XCTUnwrap(root.env.activeHubID)
        navigation.show(.ask(hubID: hubID, askID: 109))
        try await DuoLayoutTests.turn(host, "the target popped, its sheet gone") {
            navigation.localPushes[key] == nil && navigation.sheet[.workbench] == nil
        }
        XCTAssertEqual(navigation.workbenchPath, [DuoLayoutTests.acme, DuoLayoutTests.session(10), .ask(AskRoute(id: 109))])
    }

    // MARK: - F5: Show sessions

    func testShowSessionsOpensTheSessionsList() {
        let navigation = AppNavigation()
        navigation.tab = .inbox
        navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.target(430)]
        navigation.workbenchSegments[DemoSeed.acmeID] = .board
        let request = StartSessionRequest(workbenchID: DemoSeed.acmeID, target: nil, fixed: false, opens: .workbench)
        navigation.present(.startSession(request), in: .workbench)
        navigation.showSessions(workbenchID: DemoSeed.acmeID)
        XCTAssertEqual(navigation.workbenchPath, [DuoLayoutTests.acme])
        XCTAssertEqual(navigation.workbenchSegments[DemoSeed.acmeID], .sessions)
        XCTAssertEqual(navigation.tab, .workbench)
        XCTAssertNil(navigation.sheet[.workbench], "the start sheet over the target closed")
    }

    /// In two columns: the list shows Sessions, the right column asks for a session.
    func testShowSessionsInColumns() async throws {
        let (root, host) = try await workbenchTab(size: DuoLayoutTests.landscape)
        defer { host.close() }
        let navigation = root.env.navigation
        let row = try XCTUnwrap(try menu(root).sections.first?.rows.first)
        navigation.workbenchSegments[DemoSeed.acmeID] = .board
        navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.target(430)]
        try await DuoLayoutTests.turn(host, "the target on the right") { DuoLayoutTests.columns(host, list: 2, detail: 2) }
        navigation.showSessions(workbenchID: DemoSeed.acmeID)
        try await DuoLayoutTests.turn(host, "Sessions on the left, Pick a session on the right") {
            let labels = HostedStack.accessibilityLabels(in: host.window)
            return DuoLayoutTests.columns(host, list: 2, detail: 1)
                && labels.contains(DetailHint.session) && labels.contains { $0.contains(row.title) }
        }
    }

    // MARK: - F6: the opened row's anchor

    func testOpenedAnchorNamesTheRowAndItsFold() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let menu = try menu(root)
        let listed = try XCTUnwrap(menu.sections.first?.rows.first)
        XCTAssertTrue(try XCTUnwrap(WorkbenchView.openedAnchor(menu, detail: DuoLayoutTests.session(listed.id))) ==
            (nil, WorkbenchRowAnchor.session(listed.id)))
        if let older = menu.older.first {
            XCTAssertTrue(try XCTUnwrap(WorkbenchView.openedAnchor(menu, detail: DuoLayoutTests.session(older.id))) ==
                (.older, WorkbenchRowAnchor.session(older.id)))
        }
        let closed = try XCTUnwrap(menu.closedAsks.first, "the demo has a closed ask")
        XCTAssertTrue(try XCTUnwrap(WorkbenchView.openedAnchor(menu, detail: .ask(AskRoute(id: closed.id)))) ==
            (.closed, WorkbenchRowAnchor.ask(closed.id)))
        XCTAssertNil(WorkbenchView.openedAnchor(menu, detail: DuoLayoutTests.session(999_999)), "no row for it")
        XCTAssertNil(WorkbenchView.openedAnchor(menu, detail: DuoLayoutTests.target(430)), "a target is not in Sessions")
        XCTAssertNil(WorkbenchView.openedAnchor(menu, detail: nil))
    }

    /// Round 2: a row outside the folds or in a fold already open is scrolled to straight away, nothing left
    /// pending; a closed fold is scrolled to and opens, its row waiting for the fold's content.
    func testOpenedScrollGoesStraightToARowInAnOpenFold() {
        let row = WorkbenchRowAnchor.session(7)
        let open = WorkbenchView.OpenedScroll((.older, row)) { _ in true }
        XCTAssertEqual(open, WorkbenchView.OpenedScroll((nil, row)) { _ in false }, "as a row outside the folds")
        XCTAssertEqual(open.target, row)
        XCTAssertFalse(open.atTop)
        XCTAssertNil(open.pending, "nothing waits for a fold already built")

        let closed = WorkbenchView.OpenedScroll((.closed, row)) { $0 == .older }
        XCTAssertEqual(closed.target, WorkbenchView.RowFold.closed.scrollID)
        XCTAssertTrue(closed.atTop)
        XCTAssertEqual(closed.pending, .init(fold: .closed, row: row))
    }

    // MARK: - Round 2: the goal sheet and the Run confirmation

    /// Item 1: the session's goal sheet closed from the navigation's side (here `dismissSheet`, as an alert tap or a
    /// pop does) closes the cached model's form, keeping what was typed: opening the session again shows no goal
    /// sheet, and the next hand-over opens with the text.
    func testANavigationDismissalClosesTheGoalAndKeepsItsText() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let host = HostedStack(RootTabView(), env: root.env, linking: root.linking, size: DuoLayoutTests.phone)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.tab = .workbench
        // The session's record and agent as the replica would hold them (the demo's session 10 has neither; the
        // center's replica watch may hand its own state in meanwhile, so it is fed again before the second open).
        let feed = {
            root.env.watchmanSessions.receive(.init(records: [10: WatchmanSession(
                sessionID: 10, targetID: 430, armed: false, since: nil, goal: nil, merging: .stored(.umbrella))],
                agents: [10: .claudeCode]))
        }
        feed()
        let model = root.env.watchmanSessions.model(sessionID: 10)
        navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.session(10)]
        model.openHandOver(targetText: "")
        try await DuoLayoutTests.turn(host, "the goal sheet on the host") {
            if case .watchmanGoal? = navigation.sheet[.workbench] { true } else { false }
        }
        model.form?.goal = "typed-goal"

        navigation.dismissSheet(in: .workbench)
        XCTAssertNil(model.form, "the form closes with the sheet")
        navigation.workbenchPath = [DuoLayoutTests.acme]
        try await DuoLayoutTests.turn(host, "back on the workbench") { navigation.workbenchPath.count == 1 }
        try await DuoLayoutTests.turn(host, "the dismissed sheet gone") { DuoFoldStateTests.presented(host).isEmpty }
        navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.session(10)]
        _ = host.pump { false }
        XCTAssertNil(navigation.sheet[.workbench], "no stale goal sheet on the session opened again")
        XCTAssertTrue(DuoFoldStateTests.presented(host).isEmpty, "nothing presented over it")

        feed()
        XCTAssertTrue(model.canHandOver)
        model.openHandOver(targetText: "")
        XCTAssertEqual(model.form?.goal, "typed-goal", "the draft is kept")
    }

    /// Item 3: a fold keeps the Run confirmation up; only leaving the segment closes it.
    func testAFoldKeepsTheRunConfirmation() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let host = HostedStack(RootTabView(), env: root.env, linking: root.linking, size: DuoLayoutTests.phone)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.tab = .workbench
        navigation.workbenchSegments[DemoSeed.acmeID] = .automations
        navigation.workbenchPath = [DuoLayoutTests.acme]
        try await DuoLayoutTests.turn(host, "the Automations segment shows") { navigation.automationRuns[DemoSeed.acmeID] != nil }
        let run = try XCTUnwrap(navigation.automationRuns[DemoSeed.acmeID])
        let release = try XCTUnwrap(root.env.workbenchReplica.snapshot.workbench(DemoSeed.acmeID)?.automations?.first)
        run.tap(release)
        XCTAssertEqual(run.flow.confirming, release)
        _ = host.pump { false }

        host.resize(to: DuoLayoutTests.inner)
        try await DuoLayoutTests.turn(host, "two columns") { navigation.columnMode == .columns }
        _ = host.pump { false }
        XCTAssertTrue(navigation.automationRuns[DemoSeed.acmeID] === run, "the same run")
        XCTAssertEqual(run.flow.confirming, release, "the confirmation is still up after the fold")
    }

    /// Item 3: switching the segment closes the confirmation, and leaving the workbench drops the run with it, so
    /// neither comes back when Automations shows again.
    func testLeavingTheSegmentClosesTheRunConfirmation() async throws {
        let env = try await WorkbenchHostedDemo.root(self).env
        let navigation = env.navigation
        navigation.workbenchPath = [DuoLayoutTests.acme]
        navigation.workbenchSegments[DemoSeed.acmeID] = .automations
        let release = try XCTUnwrap(env.workbenchReplica.snapshot.workbench(DemoSeed.acmeID)?.automations?.first)
        let run = WorkbenchAutomationsView.run(DemoSeed.acmeID, replica: env.workbenchReplica, writer: env.boardWriter, env: env)
        run.tap(release)

        navigation.workbenchSegments[DemoSeed.acmeID] = .automations
        XCTAssertEqual(run.flow.confirming, release, "a write of the same segment leaves it")
        navigation.workbenchSegments[DemoSeed.acmeID] = .board
        XCTAssertNil(run.flow.confirming, "the segment switch closes it")

        navigation.workbenchSegments[DemoSeed.acmeID] = .automations
        run.tap(release)
        navigation.workbenchPath = []
        navigation.workbenchPath = [DuoLayoutTests.acme]
        let back = WorkbenchAutomationsView.run(DemoSeed.acmeID, replica: env.workbenchReplica, writer: env.boardWriter, env: env)
        XCTAssertFalse(back === run, "the closed workbench's run is gone")
        XCTAssertNil(back.flow.confirming, "no confirmation when the workbench opens again")
    }
}
