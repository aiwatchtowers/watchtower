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

    /// Rounds 2 and 3: a row outside the folds or in a fold whose content is built is scrolled to straight away,
    /// nothing left pending; a row in a fold not built yet (closed, or open on a list built again) goes to the fold
    /// first, and the fold's content, once built, takes the list on to the row once.
    func testOpenedScrollGoesFoldFirstUnlessTheFoldIsBuilt() {
        let row = WorkbenchRowAnchor.session(7)
        let built = WorkbenchView.OpenedScroll((.older, row)) { _ in true }
        XCTAssertEqual(built, WorkbenchView.OpenedScroll((nil, row)) { _ in false }, "as a row outside the folds")
        XCTAssertEqual(built.target, row)
        XCTAssertFalse(built.atTop)
        XCTAssertNil(built.pending, "nothing waits for a fold already built")

        // Open (or closed) but not built: the Older fold of a Sessions list shown again after Board.
        var notBuilt = WorkbenchView.OpenedScroll((.older, row)) { $0 == .closed }
        XCTAssertEqual(notBuilt.target, WorkbenchView.RowFold.older.scrollID)
        XCTAssertTrue(notBuilt.atTop)
        XCTAssertEqual(notBuilt.pending, .init(fold: .older, row: row))

        var pending = notBuilt.pending
        XCTAssertNil(WorkbenchView.OpenedScroll.consume(&pending, built: .closed), "another fold's content leaves it")
        XCTAssertEqual(WorkbenchView.OpenedScroll.consume(&pending, built: .older), row)
        XCTAssertNil(pending)
        XCTAssertNil(WorkbenchView.OpenedScroll.consume(&pending, built: .older), "taken once")
        notBuilt = WorkbenchView.OpenedScroll((.closed, row)) { _ in false }
        XCTAssertEqual(notBuilt.pending, .init(fold: .closed, row: row))
    }

    /// Round 3 item 1: the closed asks' fold stays open across Board and back; the Sessions list built again (lazy,
    /// the fold below its first screen) still comes back at the opened ask's row.
    func testSessionsAgainScrollsToTheOpenedRowInAnOpenFold() async throws {
        let (root, host) = try await workbenchTab(size: DuoLayoutTests.landscape)
        defer { host.close() }
        let closed = try XCTUnwrap(try menu(root).closedAsks.last, "the demo has a closed ask")
        let navigation = root.env.navigation
        navigation.workbenchPath = [DuoLayoutTests.acme, .ask(AskRoute(id: closed.id))]
        let onScreen = {
            HostedStack.labelledFrames(in: host.window).contains { element in
                element.label.contains(closed.title) && element.frame.minX < PhoneMetrics.listColumn
                    && element.frame.minY >= 0 && element.frame.maxY <= DuoLayoutTests.landscape.height
            }
        }
        try await DuoLayoutTests.turn(host, "the closed ask's row on screen") { navigation.columnMode == .columns && onScreen() }

        try await Self.select("Board", host)
        try await DuoLayoutTests.turn(host, "the board shown") { !onScreen() }
        try await Self.select("Sessions", host)
        try await DuoLayoutTests.turn(host, "the row on screen again, its fold still open") { onScreen() }
    }

    /// Picks `title` on the workbench's segments, as a tap does (a segment takes no accessibility activation).
    private static func select(_ title: String, _ host: HostedStack) async throws {
        try await DuoLayoutTests.turn(host, "the segments") { DuoLayoutTests.segments(host) != nil }
        let control = try XCTUnwrap(DuoLayoutTests.segments(host))
        control.selectedSegmentIndex = try XCTUnwrap((0..<control.numberOfSegments).first { control.titleForSegment(at: $0) == title })
        control.sendActions(for: .valueChanged)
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

    /// Item 3: a fold keeps the Run confirmation up; only leaving the segment closes it. Looked at once the fold
    /// has built the columns again and for a while after (`assertConfirmationStays`): SwiftUI closes a dialog of a
    /// view it builds again some turns later, after a check made right at the resize has passed (#1538).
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
        try await DuoLayoutTests.turn(host, "the confirmation is presented") { Self.confirmationShown(release, host) }

        host.resize(to: DuoLayoutTests.inner)
        try await DuoLayoutTests.turn(host, "two columns") {
            navigation.columnMode == .columns && DuoLayoutTests.detailStack(host) != nil
        }
        XCTAssertTrue(navigation.automationRuns[DemoSeed.acmeID] === run, "the same run")
        try await assertConfirmationStays(release, run: run, host, "after the fold")
        XCTAssertEqual(
            try XCTUnwrap(Self.confirmationAnchor(host)).maxX, PhoneMetrics.listColumn, accuracy: 1,
            "the dialog already up points at the list column after the fold")

        host.resize(to: DuoLayoutTests.phone)
        try await DuoLayoutTests.turn(host, "one stack") {
            navigation.columnMode == .stack && DuoLayoutTests.detailStack(host) == nil
        }
        XCTAssertTrue(navigation.automationRuns[DemoSeed.acmeID] === run, "the same run after the unfold")
        try await assertConfirmationStays(release, run: run, host, "after the unfold")
        XCTAssertEqual(Self.pendingRuns(root.env), 0, "a fold runs nothing")
    }

    /// The automation runs waiting in the outbox.
    private static func pendingRuns(_ env: AppEnvironment) -> Int {
        ((try? env.activeSession.store.pendingActions()) ?? []).filter { $0.action.kind == .automationRun }.count
    }

    private static func confirmationShown(_ automation: WorkbenchAutomation, _ host: HostedStack) -> Bool {
        AutomationRunModelTests.confirmationShown(automation, host)
    }

    /// The Run confirmation of `automation` is on screen and stays there: the run still holds it and its dialog is
    /// presented, before every turn of a second of the run loop (`AutomationRunModelTests.hold`). A dialog that a
    /// rebuild closes goes some turns after the rebuild, so the wait is what lets the check see it.
    private func assertConfirmationStays(
        _ automation: WorkbenchAutomation, run: AutomationRunModel, _ host: HostedStack, _ when: String, line: UInt = #line
    ) async throws {
        try await DuoLayoutTests.turn(host, "the confirmation is presented \(when)", line: line) {
            Self.confirmationShown(automation, host)
        }
        let stayed = await AutomationRunModelTests.hold(
            host, for: 1,
            "the confirmation closed \(when): confirming \(run.flow.confirming?.name ?? "nil"), presented "
                + "\(DuoFoldStateTests.presented(host).map { String(describing: type(of: $0)) })",
            line: line
        ) { run.flow.confirming == automation && Self.confirmationShown(automation, host) }
        if !stayed { throw CancellationError() }
    }

    /// #1538: where the list is a column beside or over an opened session, the host's confirmation opens over that
    /// column, where the segment's own dialog opened, not in the middle of the tab: the popover's source is the
    /// host's anchor, as wide as the list. Two columns, and the inner display's portrait with the list shown.
    func testTheRunConfirmationOpensOverTheListColumn() async throws {
        for size in [DuoLayoutTests.inner, DuoLayoutTests.innerPortrait] {
            let root = try await WorkbenchHostedDemo.root(self)
            let host = HostedStack(RootTabView(), env: root.env, linking: root.linking, size: size)
            defer { host.close() }
            let navigation = root.env.navigation
            navigation.tab = .workbench
            navigation.workbenchSegments[DemoSeed.acmeID] = .automations
            navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.session(10)]
            try await DuoLayoutTests.turn(host, "the layout is measured at \(size)") { navigation.columnMode != .stack }
            if navigation.columnMode == .overlay { navigation.listOverlay.insert(.workbench) }
            try await DuoLayoutTests.turn(host, "the Automations segment shows") { navigation.automationRuns[DemoSeed.acmeID] != nil }
            let run = try XCTUnwrap(navigation.automationRuns[DemoSeed.acmeID])
            let release = try XCTUnwrap(root.env.workbenchReplica.snapshot.workbench(DemoSeed.acmeID)?.automations?.first)
            run.tap(release)
            try await DuoLayoutTests.turn(host, "the confirmation is presented") { Self.confirmationShown(release, host) }

            let anchor = try XCTUnwrap(Self.confirmationAnchor(host))
            XCTAssertEqual(anchor.minX, 0, accuracy: 1, "\(navigation.columnMode): the anchor starts at the list's edge")
            XCTAssertEqual(anchor.maxX, PhoneMetrics.listColumn, accuracy: 1, "\(navigation.columnMode): as wide as the list")
        }
    }

    /// What the presented confirmation's popover points at, in the window.
    private static func confirmationAnchor(_ host: HostedStack) -> CGRect? {
        guard let popover = AutomationRunModelTests.confirmation(in: host)?.popoverPresentationController,
              let source = popover.sourceView else { return nil }
        return source.convert(popover.sourceRect, to: host.window)
    }

    /// #1538: the confirmation is the tab host's, which a fold does not build again, so a fold that covers the
    /// Automations segment closes it as a push does: out of two columns with a session beside the list, one stack
    /// shows the session over the workbench, and the inner display's portrait shows it alone until Show list.
    func testAFoldThatCoversAutomationsClosesTheRunConfirmation() async throws {
        let env = try await WorkbenchHostedDemo.root(self).env
        let navigation = env.navigation
        navigation.workbenchPath = [DuoLayoutTests.acme]
        navigation.workbenchSegments[DemoSeed.acmeID] = .automations
        let release = try XCTUnwrap(env.workbenchReplica.snapshot.workbench(DemoSeed.acmeID)?.automations?.first)
        let run = WorkbenchAutomationsView.run(DemoSeed.acmeID, replica: env.workbenchReplica, writer: env.boardWriter, env: env)
        navigation.columnMode = .columns
        navigation.workbenchPath.append(DuoLayoutTests.session(10))

        run.tap(release)
        navigation.columnMode = .stack
        XCTAssertNil(run.flow.confirming, "one stack: the session covers the segment")

        navigation.columnMode = .columns
        run.tap(release)
        navigation.columnMode = .overlay
        XCTAssertNil(run.flow.confirming, "portrait: the list is off screen")

        navigation.columnMode = .columns
        run.tap(release)
        navigation.listOverlay.insert(.workbench)
        navigation.columnMode = .overlay
        XCTAssertEqual(run.flow.confirming, release, "portrait with the list shown over the session keeps it")
        navigation.columnMode = .columns
        XCTAssertEqual(run.flow.confirming, release, "and back in two columns")
        navigation.columnMode = .overlay
        navigation.listOverlay.remove(.workbench)
        XCTAssertNil(run.flow.confirming, "the list closed over the session: the segment is off screen")

        navigation.columnMode = .columns
        run.tap(release)
        navigation.workbenchPath = [DuoLayoutTests.acme]
        navigation.columnMode = .overlay
        navigation.columnMode = .stack
        XCTAssertEqual(run.flow.confirming, release, "the workbench alone on the path: the segment is on screen")
        XCTAssertTrue(navigation.confirmingRun === run)
    }

    /// Round 3 item 2: a push over the workbench in one stack (here the close queue's next session) covers the
    /// Automations segment and closes its Run confirmation, so Back shows none; in two columns the list stays beside
    /// the detail and keeps it.
    func testAPushOverAutomationsClosesTheRunConfirmation() async throws {
        let env = try await WorkbenchHostedDemo.root(self).env
        let navigation = env.navigation
        navigation.workbenchPath = [DuoLayoutTests.acme]
        navigation.workbenchSegments[DemoSeed.acmeID] = .automations
        let release = try XCTUnwrap(env.workbenchReplica.snapshot.workbench(DemoSeed.acmeID)?.automations?.first)
        let run = WorkbenchAutomationsView.run(DemoSeed.acmeID, replica: env.workbenchReplica, writer: env.boardWriter, env: env)

        navigation.columnMode = .columns
        run.tap(release)
        navigation.workbenchPath.append(DuoLayoutTests.session(10))
        XCTAssertEqual(run.flow.confirming, release, "beside the detail the list is not covered")
        navigation.workbenchPath = [DuoLayoutTests.acme]

        navigation.columnMode = .stack
        XCTAssertEqual(run.flow.confirming, release, "a fold leaves it")
        navigation.workbenchPath.append(DuoLayoutTests.session(10))
        XCTAssertNil(run.flow.confirming, "the push covers the segment")
        navigation.workbenchPath = [DuoLayoutTests.acme]
        XCTAssertTrue(navigation.automationRuns[DemoSeed.acmeID] === run)
        XCTAssertNil(run.flow.confirming, "Back shows none")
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
