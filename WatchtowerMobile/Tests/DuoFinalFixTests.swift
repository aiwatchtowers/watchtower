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
}
