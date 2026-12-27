import SwiftUI
import UIKit
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The column layout (iPhone Duo spec §1–§3): the mode by width alone, `TabColumns` at each Duo size and
/// `RouteLink` in a list column and in a stack.
@MainActor
final class DuoLayoutTests: XCTestCase {
    /// Inner landscape, inner portrait, outer display, CI's iPhone 17 Pro, and the edges between them.
    func testModeForEachDuoSize() {
        XCTAssertEqual(ColumnMode(width: 951), .columns)
        XCTAssertEqual(ColumnMode(width: 669), .overlay)
        XCTAssertEqual(ColumnMode(width: 466), .stack)
        XCTAssertEqual(ColumnMode(width: 402), .stack)
        XCTAssertEqual(ColumnMode(width: 599.9), .stack)
        XCTAssertEqual(ColumnMode(width: 600), .overlay)
        XCTAssertEqual(ColumnMode(width: 899.9), .overlay)
        XCTAssertEqual(ColumnMode(width: 900), .columns)
    }

    // MARK: - Hosted

    override func setUp() {
        super.setUp()
        HostedStack.setAccessibilityAutomation(true)
    }

    override func tearDown() {
        // Off again, so no later test in the run builds SwiftUI's accessibility tree.
        HostedStack.setAccessibilityAutomation(false)
        super.tearDown()
    }

    private func hosted(_ view: some View, size: CGSize, extra: [CloudRecord] = []) async throws -> (AppRoot, HostedStack) {
        let root = try await WorkbenchHostedDemo.root(self, extra: extra)
        let host = HostedStack(view, env: root.env, linking: root.linking, size: size)
        return (root, host)
    }

    /// In a list column a `RouteLink` replaces the detail.
    func testRouteLinkInListReplacesDetail() async throws {
        let (root, host) = try await hosted(
            RouteLink(ChatRoute(id: 2)) { Text("Chat two") }.environment(\.routeColumn, .list),
            size: CGSize(width: 402, height: 874)
        )
        defer { host.close() }
        root.env.navigation.tab = .chats
        root.env.navigation.chatsPath = [ChatRoute(id: 1)]
        try await Self.turn(host, "the link takes the tap") { WorkbenchHostedDemo.activate("Chat two") }
        try await Self.turn(host, "the detail is chat two") { root.env.navigation.chatsPath == [ChatRoute(id: 2)] }
    }

    /// In a stack a `RouteLink` pushes, as `NavigationLink(value:)` does.
    func testRouteLinkInStackPushes() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let navigation = root.env.navigation
        navigation.chatsPath = [ChatRoute(id: 1)]
        let stack = RouteStack(navigation: navigation)
        let host = HostedStack(stack, env: root.env, linking: root.linking, size: CGSize(width: 402, height: 874))
        defer { host.close() }
        try await Self.turn(host, "the stack pushed the path") { host.navigationController?.viewControllers.count == 2 }
        try await Self.turn(host, "the link takes the tap") { WorkbenchHostedDemo.activate("Chat two") }
        try await Self.turn(host, "chat two is pushed") { navigation.chatsPath == [ChatRoute(id: 1), ChatRoute(id: 2)] }
    }

    /// At 951 × 669 a `TabColumns` draws both columns; at 402 × 874 the detail alone, as today: no column
    /// container around it.
    func testTabsDrawColumnsAt951() async throws {
        for (size, columns) in [(CGSize(width: 951, height: 669), true), (CGSize(width: 402, height: 874), false)] {
            let (_, host) = try await hosted(Self.columns(hasDetail: false), size: size)
            defer { host.close() }
            try await Self.turn(host, "\(size)") {
                let ids = HostedStack.accessibilityIdentifiers(in: host.window)
                return HostedStack.accessibilityLabels(in: host.window).contains("The detail")
                    && ids.contains(TabColumnsID.detail) == columns && ids.contains(TabColumnsID.list) == columns
            }
        }
    }

    /// Landscape safe-area insets (a camera housing at each side) do not move 951 off `.columns`: the mode reads
    /// the tab's whole width.
    func testInsetsKeepColumnsAt951() async throws {
        let (_, host) = try await hosted(Self.columns(hasDetail: false), size: CGSize(width: 951, height: 669))
        defer { host.close() }
        host.window.rootViewController?.additionalSafeAreaInsets = UIEdgeInsets(top: 0, left: 60, bottom: 0, right: 60)
        try await Self.turn(host, "both columns inside the insets") {
            let ids = HostedStack.accessibilityIdentifiers(in: host.window)
            return ids.contains(TabColumnsID.detail) && ids.contains(TabColumnsID.list)
        }
    }

    /// Inner portrait with nothing open: the list full width, no Show list.
    func testOverlayEmptyShowsListFullWidth() async throws {
        let size = CGSize(width: 669, height: 951)
        let (_, host) = try await hosted(Self.columns(hasDetail: false), size: size)
        defer { host.close() }
        try await Self.turn(host, "the list spans the window") {
            HostedStack.accessibilityFrame(labelled: "The list", in: host.window)?.width == size.width
        }
        XCTAssertFalse(HostedStack.accessibilityLabels(in: host.window).contains("Show list"))
        XCTAssertFalse(HostedStack.accessibilityIdentifiers(in: host.window).contains(TabColumnsID.detail))
    }

    /// Inner portrait with an item open: the detail full width with Show list, which slides the list over it; an
    /// `open` from it closes the list again.
    func testOverlayOpenShowsDetailAndButton() async throws {
        let size = CGSize(width: 669, height: 951)
        let (root, host) = try await hosted(Self.columns(hasDetail: true), size: size)
        defer { host.close() }
        let navigation = root.env.navigation
        try await Self.turn(host, "the detail spans the window") {
            HostedStack.accessibilityFrame(labelled: "The detail", in: host.window)?.width == size.width
        }
        XCTAssertFalse(HostedStack.accessibilityIdentifiers(in: host.window).contains(TabColumnsID.list), "no list yet")

        try await Self.turn(host, "Show list is on the detail, which VoiceOver reaches") {
            HostedStack.accessibilityLabels(in: host.window).contains("Show list")
                && HostedStack.reachableAccessibilityLabels(in: host.window).contains("The detail")
        }
        try await Self.turn(host, "Show list opens the list") {
            Self.tapBarButton("Show list", in: host)
            return navigation.listOverlay == [.chats]
        }
        try await Self.turn(host, "the list is over the detail") {
            HostedStack.accessibilityIdentifiers(in: host.window).contains(TabColumnsID.list)
        }
        XCTAssertTrue(HostedStack.accessibilityLabels(in: host.window).contains(TabColumnsID.closeList), "the backdrop")
        try await Self.turn(host, "the covered detail is out of VoiceOver's reach") {
            let reachable = HostedStack.reachableAccessibilityLabels(in: host.window)
            return reachable.contains("The list") && !reachable.contains("The detail")
        }

        navigation.open(ChatRoute(id: 3), in: .chats)
        XCTAssertTrue(navigation.listOverlay.isEmpty)
        try await Self.turn(host, "the overlay closed") {
            !HostedStack.accessibilityIdentifiers(in: host.window).contains(TabColumnsID.list)
        }
    }

    /// Turns the run loop and yields until `condition` holds, as `ChatReadingPlacePhoneTests.turnUntil` does: a
    /// bound of turns alone ran out before a stack pushed or a toolbar came on a fast run, so the bound is a deadline
    /// that only a failing test reaches.
    private static func turn(
        _ host: HostedStack, _ message: String, line: UInt = #line, _ condition: () -> Bool
    ) async throws {
        let deadline = Date().addingTimeInterval(20)
        while !host.pump(until: condition) {
            guard Date() < deadline else {
                XCTFail("\(message): \(HostedStack.accessibilityLabels(in: host.window)), \(host.navigationState)", line: line)
                throw CancellationError()
            }
            await Task.yield()
        }
    }

    /// Taps the navigation bar's button labelled `label`. A `Button(_:systemImage:)` in a toolbar is the bar's own
    /// control, which takes no accessibility activation: its actions are sent as a tap would.
    private static func tapBarButton(_ label: String, in host: HostedStack) {
        var controls: [UIControl] = []
        func walk(_ view: UIView) {
            if let control = view as? UIControl, control.accessibilityLabel == label { controls.append(control) }
            view.subviews.forEach(walk)
        }
        walk(host.window)
        controls.first?.sendActions(for: .touchUpInside)
    }

    /// A Chats-shaped `TabColumns`: a list and a detail stack with one screen that carries `detailRoot`, each one
    /// element that fills its column, so its frame is the column's.
    private static func columns(hasDetail: Bool) -> some View {
        TabColumns(tab: .chats, hasDetail: hasDetail) {
            Self.filling("The list")
        } detail: {
            NavigationStack {
                Self.filling("The detail").detailRoot(isFirst: true)
            }
        }
    }

    private static func filling(_ label: String) -> some View {
        Color.clear
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .ignoresSafeArea()
            .accessibilityElement()
            .accessibilityLabel(label)
    }

    // MARK: - Workbench (iPhone Duo spec §2, §4, §5)

    private static let landscape = CGSize(width: 951, height: 669)
    private static let portrait = CGSize(width: 669, height: 951)
    private static let outer = CGSize(width: 466, height: 678)
    private static let phone = CGSize(width: 402, height: 874)
    private static let acme = WorkbenchScreen.workbench(WorkbenchRoute(id: DemoSeed.acmeID))
    private static let notes = WorkbenchScreen.workbench(WorkbenchRoute(id: DemoSeed.notesID))

    private static func session(_ id: Int64) -> WorkbenchScreen { .session(SessionRoute(id: id)) }
    private static func target(_ id: Int64) -> WorkbenchScreen { .target(BoardTargetRoute(id: id)) }

    /// The Workbench tab hosted alone at `size`, on screen, measured as `RootTabView` measures the tabs; its
    /// workbench screens draw the switcher's items inline, for a test to tap.
    private func workbenchTab(size: CGSize, extra: [CloudRecord] = []) async throws -> (AppRoot, HostedStack) {
        let (root, host) = try await hosted(
            WorkbenchListView().measuresColumnMode().environment(\.inlineWorkbenchSwitcher, true), size: size, extra: extra)
        root.env.navigation.tab = .workbench
        return (root, host)
    }

    /// Every navigation controller in the window, breadth first.
    private static func stacks(_ host: HostedStack) -> [UINavigationController] {
        var found: [UINavigationController] = []
        var queue = host.window.rootViewController.map { [$0] } ?? []
        while !queue.isEmpty {
            let controller = queue.removeFirst()
            if let navigation = controller as? UINavigationController { found.append(navigation) }
            queue += controller.children
        }
        return found
    }

    /// The stack drawn from the window's leading edge (the list column, or the one stack) and the one right of the
    /// list column (the detail column in `.columns`).
    private static func leadingStack(_ host: HostedStack) -> UINavigationController? {
        stacks(host).first { !$0.view.isHidden && $0.view.convert($0.view.bounds, to: host.window).minX < 1 }
    }

    private static func detailStack(_ host: HostedStack) -> UINavigationController? {
        stacks(host).first { $0.view.convert($0.view.bounds, to: host.window).minX >= PhoneMetrics.listColumn }
    }

    /// The two columns at their depths: the list column's stack (the list, plus the workbench when one is open) and
    /// the detail's (the hint, plus each screen).
    private static func columns(_ host: HostedStack, list: Int, detail: Int) -> Bool {
        leadingStack(host)?.viewControllers.count == list && detailStack(host)?.viewControllers.count == detail
            && detailStack(host)?.transitionCoordinator == nil
    }

    /// A close of `sessionID` sent from the Acme list's long press, which the tower answers kept (the demo's kept
    /// result), so the list opens the session to show its card.
    private func keptClose(_ root: AppRoot, sessionID: Int64) async throws {
        let starter = root.env.sessionStarts
        _ = try await starter.close(sessionID: sessionID, stop: false, listWorkbenchID: DemoSeed.acmeID)
        let actionID = try XCTUnwrap(starter.closeAttempts[sessionID]?.actionID, "the close is queued")
        let kept = try XCTUnwrap(DemoSeed.closeEchoes(now: Date()).first { $0.entityID == "15" })
        var echo = ActionRequestPayload(
            id: actionID, kind: .sessionClose, entityID: String(sessionID), params: [:], createdAt: Date())
        echo.status = .applied
        echo.result = kept.result
        starter.receiveApplied(echo)
        XCTAssertEqual(starter.keptToOpen[sessionID], DemoSeed.acmeID, "kept, for the Acme list to open")
    }

    /// A session open at 402 stays open through a fold to two columns (the right column), to the overlay and back.
    func testFoldKeepsSession() async throws {
        let (root, host) = try await workbenchTab(size: Self.phone)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.workbenchPath = [Self.acme, Self.session(10)]
        try await Self.turn(host, "the one stack") { host.navigationController?.viewControllers.count == 3 }

        host.resize(to: Self.landscape)
        try await Self.turn(host, "the workbench on the left, the session on the right") {
            Self.columns(host, list: 2, detail: 2)
        }
        host.resize(to: Self.portrait)
        try await Self.turn(host, "the session full width, Show list on it") {
            Self.leadingStack(host)?.viewControllers.count == 2
                && HostedStack.accessibilityLabels(in: host.window).contains("Show list")
        }
        host.resize(to: Self.phone)
        try await Self.turn(host, "the one stack again") { host.navigationController?.viewControllers.count == 3 }
        XCTAssertEqual(navigation.workbenchPath, [Self.acme, Self.session(10)], "the path never changed")
    }

    /// Two columns with nothing open hint at the list; once a workbench is in the left column, at its sessions.
    func testWorkbenchHintAfterSelectingWorkbench() async throws {
        let (root, host) = try await workbenchTab(size: Self.landscape)
        defer { host.close() }
        try await Self.turn(host, "Pick a workbench") {
            HostedStack.accessibilityLabels(in: host.window).contains(DetailHint.workbench)
        }
        root.env.navigation.open(WorkbenchRoute(id: DemoSeed.acmeID), in: .workbench)
        try await Self.turn(host, "the workbench on the left, Pick a session on the right") {
            let labels = HostedStack.accessibilityLabels(in: host.window)
            return labels.contains(DetailHint.session) && !labels.contains(DetailHint.workbench)
                && Self.columns(host, list: 2, detail: 1)
        }
        XCTAssertEqual(root.env.navigation.workbenchPath, [Self.acme])
    }

    /// A session New session started opens on the right, in place of what the right column showed; the left column
    /// keeps the workbench.
    func testStartSessionOpensOnRight() async throws {
        let (root, host) = try await workbenchTab(size: Self.landscape)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.workbenchPath = [Self.acme, Self.target(430)]
        try await Self.turn(host, "a target open") { Self.columns(host, list: 2, detail: 2) }
        WorkbenchView.openStarted(15, navigation: navigation)
        XCTAssertEqual(navigation.workbenchPath, [Self.acme, Self.session(15)])
        try await Self.turn(host, "the session on the right") {
            Self.columns(host, list: 2, detail: 2)
                && Self.detailStack(host)?.topViewController?.navigationItem.hidesBackButton == true
        }
    }

    /// A kept close result opens its session on the right, once: a fold, which builds the list again, does not
    /// push it a second time.
    func testCloseResultOpensOnRightOnce() async throws {
        let (root, host) = try await workbenchTab(size: Self.landscape)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.workbenchPath = [Self.acme]
        try await Self.turn(host, "the workbench on the left") { Self.columns(host, list: 2, detail: 1) }
        try await keptClose(root, sessionID: 15)
        try await Self.turn(host, "the session on the right") { Self.columns(host, list: 2, detail: 2) }
        XCTAssertEqual(navigation.workbenchPath, [Self.acme, Self.session(15)])
        XCTAssertTrue(root.env.sessionStarts.keptToOpen.isEmpty, "handled")

        host.resize(to: Self.portrait)
        try await Self.turn(host, "the overlay") { HostedStack.accessibilityLabels(in: host.window).contains("Show list") }
        host.resize(to: Self.landscape)
        try await Self.turn(host, "two columns again") { Self.columns(host, list: 2, detail: 2) }
        XCTAssertEqual(navigation.workbenchPath, [Self.acme, Self.session(15)], "pushed once")
    }

    /// A close result is pushed over an open target, never in its place, in two columns and on an iPhone; Back leads
    /// to the target.
    func testCloseResultPushesOverOpenTarget() async throws {
        for size in [Self.landscape, Self.phone] {
            let (root, host) = try await workbenchTab(size: size)
            defer { host.close() }
            let navigation = root.env.navigation
            let stack = { size == Self.landscape ? Self.detailStack(host) : host.navigationController }
            navigation.workbenchPath = [Self.acme, Self.target(430)]
            try await Self.turn(host, "\(size): the target open") {
                stack()?.viewControllers.count == (size == Self.landscape ? 2 : 3)
            }
            try await keptClose(root, sessionID: 15)
            try await Self.turn(host, "\(size): the session over the target") {
                stack()?.viewControllers.count == (size == Self.landscape ? 3 : 4)
            }
            XCTAssertEqual(navigation.workbenchPath, [Self.acme, Self.target(430), Self.session(15)], "\(size)")
            XCTAssertEqual(stack()?.topViewController?.navigationItem.hidesBackButton, false, "\(size): Back")

            stack()?.popViewController(animated: false)
            try await Self.turn(host, "\(size): Back to the target") {
                navigation.workbenchPath == [Self.acme, Self.target(430)] && stack()?.transitionCoordinator == nil
            }
            XCTAssertFalse(host.pump { navigation.workbenchPath.count > 2 }, "\(size): not pushed again")
        }
    }

    /// While another session is on top, a close result stays queued; once that session goes, it opens.
    func testCloseResultWaitsForOtherSession() async throws {
        let (root, host) = try await workbenchTab(size: Self.landscape)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.workbenchPath = [Self.acme, Self.session(10)]
        try await Self.turn(host, "session 10 on the right") { Self.columns(host, list: 2, detail: 2) }
        try await keptClose(root, sessionID: 15)
        XCTAssertFalse(host.pump { navigation.workbenchPath.count > 2 }, "not pushed over session 10")
        XCTAssertEqual(navigation.workbenchPath, [Self.acme, Self.session(10)])
        XCTAssertEqual(root.env.sessionStarts.keptToOpen[15], DemoSeed.acmeID, "still queued")

        navigation.open(BoardTargetRoute(id: 430), in: .workbench)
        try await Self.turn(host, "session 10 gone: the result opens over the target") {
            navigation.workbenchPath == [Self.acme, Self.target(430), Self.session(15)]
        }
        XCTAssertTrue(root.env.sessionStarts.keptToOpen.isEmpty)
    }

    /// An ask alert tapped in two columns: the list column stays at the list, the ask is on the right, as the
    /// detail's first screen, and the alert is the one on screen.
    func testAlertPushInColumns() async throws {
        let (root, host) = try await workbenchTab(size: Self.landscape)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.tab = .inbox
        try await Self.turn(host, "the list") { Self.columns(host, list: 1, detail: 1) }
        let hubID = try XCTUnwrap(root.env.activeHubID)
        navigation.show(.ask(hubID: hubID, askID: 109))
        XCTAssertEqual(navigation.tab, .workbench)
        XCTAssertEqual(navigation.workbenchPath, [.ask(AskRoute(id: 109))])
        try await Self.turn(host, "the list on the left, the ask on the right") {
            Self.columns(host, list: 1, detail: 2)
                && Self.detailStack(host)?.topViewController?.navigationItem.hidesBackButton == true
        }
        XCTAssertTrue(navigation.workbenchListPath.isEmpty, "the list column at the list")
        XCTAssertEqual(navigation.alertOnScreen, .ask(hubID: hubID, askID: 109))
    }

    /// A session alert tapped while the left column shows another workbench (Review Focus 3): that workbench stays,
    /// the session opens on the right on top of what it showed. On an iPhone the stack starts from the list, as today.
    func testSessionPushWithOtherWorkbenchInList() async throws {
        let notes = Self.notes
        for (size, path) in [(Self.landscape, [notes, Self.target(500), Self.session(10)]), (Self.phone, [Self.session(10)])] {
            let (root, host) = try await workbenchTab(size: size)
            defer { host.close() }
            let navigation = root.env.navigation
            navigation.workbenchPath = [notes, Self.target(500)]
            try await Self.turn(host, "\(size): notes open") { Self.stacks(host).contains { $0.viewControllers.count >= 2 } }
            let hubID = try XCTUnwrap(root.env.activeHubID)
            navigation.show(.session(hubID: hubID, sessionID: 10))
            XCTAssertEqual(navigation.workbenchPath, path, "\(size)")
            if size == Self.landscape {
                try await Self.turn(host, "notes on the left, the session over the target on the right") {
                    Self.columns(host, list: 2, detail: 3)
                }
            } else {
                try await Self.turn(host, "the session over the list") { host.navigationController?.viewControllers.count == 2 }
            }
        }
    }

    /// A workbench gone from the tower: the left column shows its missing state, the right keeps its screen.
    func testDeletedWorkbenchInLeftColumn() async throws {
        let (root, host) = try await workbenchTab(size: Self.landscape)
        defer { host.close() }
        let gone: Int64 = 999
        XCTAssertNil(root.env.workbenchReplica.snapshot.workbench(gone))
        root.env.navigation.workbenchPath = [.workbench(WorkbenchRoute(id: gone)), Self.session(10)]
        try await Self.turn(host, "the missing workbench on the left, the session on the right") {
            Self.columns(host, list: 2, detail: 2)
                && HostedStack.accessibilityLabels(in: host.window).contains("Workbench not found")
        }
        let missing = try XCTUnwrap(HostedStack.accessibilityFrame(labelled: "Workbench not found", in: host.window))
        XCTAssertLessThan(missing.maxX, PhoneMetrics.listColumn + 1, "in the left column")
    }

    /// In two columns the detail's first screen has no Back (there is no Back to the hint); a screen above it has.
    func testWorkbenchFirstDetailScreenHasNoBackInColumns() async throws {
        let (root, host) = try await workbenchTab(size: Self.landscape)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.workbenchPath = [Self.acme, Self.session(10)]
        try await Self.turn(host, "no Back on the first screen") {
            Self.columns(host, list: 2, detail: 2)
                && Self.detailStack(host)?.topViewController?.navigationItem.hidesBackButton == true
        }
        navigation.workbenchPath.append(Self.target(430))
        try await Self.turn(host, "Back above it") {
            Self.columns(host, list: 2, detail: 3)
                && Self.detailStack(host)?.topViewController?.navigationItem.hidesBackButton == false
        }
        XCTAssertEqual(
            Self.leadingStack(host)?.topViewController?.navigationItem.hidesBackButton, false, "‹ to the list stays")
    }

    /// On an iPhone and the outer display the first screen keeps Back: it leads to the workbench.
    func testWorkbenchFirstScreenKeepsBackInStack() async throws {
        for size in [Self.phone, Self.outer] {
            let (root, host) = try await workbenchTab(size: size)
            defer { host.close() }
            root.env.navigation.workbenchPath = [Self.acme, Self.session(10)]
            try await Self.turn(host, "\(size): Back on the session") {
                host.navigationController?.viewControllers.count == 3
                    && host.navigationController?.topViewController?.navigationItem.hidesBackButton == false
            }
            XCTAssertFalse(HostedStack.accessibilityLabels(in: host.window).contains("Show list"), "\(size)")
        }
    }

    /// In the overlay the first screen keeps Back, beside Show list.
    func testWorkbenchFirstScreenKeepsBackInOverlay() async throws {
        let (root, host) = try await workbenchTab(size: Self.portrait)
        defer { host.close() }
        root.env.navigation.workbenchPath = [Self.acme, Self.session(10)]
        try await Self.turn(host, "Back and Show list on the session") {
            Self.leadingStack(host)?.viewControllers.count == 2
                && Self.leadingStack(host)?.topViewController?.navigationItem.hidesBackButton == false
                && HostedStack.accessibilityLabels(in: host.window).contains("Show list")
        }
    }

    /// The session row whose session the right column shows is marked selected; the others are not.
    func testWorkbenchOpenedRowIsHighlighted() async throws {
        let (root, host) = try await workbenchTab(size: Self.landscape)
        defer { host.close() }
        root.env.navigation.workbenchPath = [Self.acme, Self.session(10)]
        try await Self.turn(host, "session 10's row marked") {
            let selected = HostedStack.selectedAccessibilityLabels(in: host.window)
            return selected.contains { $0.contains("Session report") } && !selected.contains { $0.contains("Board lanes") }
        }
    }

    // MARK: - Workbench, review round 1

    /// The layout `show()` reads follows the window while another tab is selected (the Apps tab here): folded to
    /// an iPhone's width there, an alert opens over the list alone; unfolded there, the workbench stays on the left.
    func testColumnModeFollowsWidthOnOtherTab() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let navigation = root.env.navigation
        let hubID = try XCTUnwrap(root.env.activeHubID)
        navigation.tab = .workbench
        navigation.workbenchPath = [Self.acme]
        let host = HostedStack(RootTabView(), env: root.env, linking: root.linking, size: Self.landscape)
        defer { host.close() }
        try await Self.turn(host, "two columns measured") { navigation.columnMode == .columns }
        navigation.tab = .apps
        _ = host.pump { false }
        host.resize(to: Self.phone)
        _ = host.pump { navigation.columnMode == .stack }
        navigation.show(.session(hubID: hubID, sessionID: 10))
        XCTAssertEqual(navigation.workbenchPath, [Self.session(10)], "an iPhone's stack, no workbench under it")

        navigation.tab = .apps
        navigation.workbenchPath = [Self.acme]
        _ = host.pump { false }
        host.resize(to: Self.landscape)
        _ = host.pump { navigation.columnMode == .columns }
        navigation.show(.session(hubID: hubID, sessionID: 10))
        XCTAssertEqual(navigation.workbenchPath, [Self.acme, Self.session(10)], "the workbench kept in the left column")
    }

    /// Picking another workbench in the switcher of the one in the left column opens it there: the right column
    /// empties, and the path is that workbench alone.
    func testSwitcherOpensWorkbenchOnPath() async throws {
        let (root, host) = try await workbenchTab(size: Self.landscape)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.workbenchPath = [Self.acme, Self.session(10)]
        try await Self.turn(host, "acme and session 10") { Self.columns(host, list: 2, detail: 2) }
        let name = try Self.notesName(root)
        try await Self.turn(host, "the switcher takes the pick") { WorkbenchHostedDemo.activate(name) }
        try await Self.turn(host, "notes on the left, the hint on the right") {
            navigation.workbenchPath == [Self.notes] && Self.columns(host, list: 2, detail: 1)
        }
        XCTAssertTrue(HostedStack.accessibilityLabels(in: host.window).contains(DetailHint.session))
    }

    /// A fold after a switch keeps the workbench switched to.
    func testFoldAfterSwitchKeepsWorkbench() async throws {
        let (root, host) = try await workbenchTab(size: Self.landscape)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.workbenchPath = [Self.acme]
        try await Self.turn(host, "acme on the left") { Self.columns(host, list: 2, detail: 1) }
        let name = try Self.notesName(root)
        try await Self.turn(host, "the switcher takes the pick") { WorkbenchHostedDemo.activate(name) }
        try await Self.turn(host, "notes picked") { navigation.workbenchPath == [Self.notes] }
        host.resize(to: Self.phone)
        try await Self.turn(host, "notes in the one stack") {
            host.navigationController?.viewControllers.count == 2 && host.navigationController?.transitionCoordinator == nil
        }
        XCTAssertEqual(navigation.workbenchPath, [Self.notes])
        XCTAssertFalse(HostedStack.accessibilityLabels(in: host.window).contains { $0.contains("Board lanes") }, "no acme rows")
    }

    /// On an iPhone, a close result for the workbench switched away from is not pushed over the new one.
    func testCloseResultAfterSwitchStaysQueued() async throws {
        let (root, host) = try await workbenchTab(size: Self.phone)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.workbenchPath = [Self.acme]
        try await Self.turn(host, "acme open") { host.navigationController?.viewControllers.count == 2 }
        let name = try Self.notesName(root)
        try await Self.turn(host, "the switcher takes the pick") { WorkbenchHostedDemo.activate(name) }
        try await Self.turn(host, "notes picked") { navigation.workbenchPath == [Self.notes] }
        try await keptClose(root, sessionID: 15)
        XCTAssertFalse(host.pump { navigation.workbenchPath.count > 1 }, "not pushed over notes")
        XCTAssertEqual(navigation.workbenchPath, [Self.notes])
        XCTAssertEqual(root.env.sessionStarts.keptToOpen[15], DemoSeed.acmeID, "queued for acme")
    }

    /// Back in the left column (to the list) keeps the right column's stack: the tab's view tree does not change
    /// shape with the workbench gone.
    func testDetailSurvivesListBack() async throws {
        let (root, host) = try await workbenchTab(size: Self.landscape)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.workbenchPath = [Self.acme, Self.session(10)]
        try await Self.turn(host, "acme and session 10") { Self.columns(host, list: 2, detail: 2) }
        let detail = try XCTUnwrap(Self.detailStack(host))
        let screen = try XCTUnwrap(detail.topViewController)
        navigation.workbenchListPath = []
        try await Self.turn(host, "the list on the left, the session on the right") { Self.columns(host, list: 1, detail: 2) }
        XCTAssertEqual(navigation.workbenchPath, [Self.session(10)])
        XCTAssertTrue(Self.detailStack(host) === detail, "the same detail stack")
        XCTAssertTrue(Self.detailStack(host)?.topViewController === screen, "the same session screen")
    }

    /// A close result pushed while the portrait list overlay is open closes the overlay: the result shows.
    func testCloseResultClosesListOverlay() async throws {
        let (root, host) = try await workbenchTab(size: Self.portrait)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.workbenchPath = [Self.acme, Self.target(430)]
        try await Self.turn(host, "the target with Show list") {
            HostedStack.accessibilityLabels(in: host.window).contains("Show list")
        }
        navigation.listOverlay.insert(.workbench)
        try await Self.turn(host, "the list over the target") {
            HostedStack.accessibilityIdentifiers(in: host.window).contains(TabColumnsID.list)
        }
        try await keptClose(root, sessionID: 15)
        try await Self.turn(host, "the session pushed, the overlay closed") {
            navigation.workbenchPath == [Self.acme, Self.target(430), Self.session(15)] && navigation.listOverlay.isEmpty
        }
    }

    /// A fold builds the list column again at the row the right column shows, even one below the first screen.
    func testFoldScrollsListToOpenedRow() async throws {
        let (root, host) = try await workbenchTab(size: Self.phone)
        defer { host.close() }
        let menu = try XCTUnwrap(WorkbenchMenuModel(
            workbenchID: DemoSeed.acmeID, snapshot: root.env.workbenchReplica.snapshot, now: Date(), asOf: nil))
        let row = try XCTUnwrap(menu.sections.last?.rows.last, "the list's last row")
        let navigation = root.env.navigation
        navigation.workbenchPath = [Self.acme, Self.session(row.id)]
        try await Self.turn(host, "the session open") { host.navigationController?.viewControllers.count == 3 }
        host.resize(to: Self.landscape)
        try await Self.turn(host, "the row on screen in the left column") {
            guard Self.columns(host, list: 2, detail: 2) else { return false }
            return HostedStack.labelledFrames(in: host.window).contains { element in
                element.label.contains(row.title) && element.frame.minX < PhoneMetrics.listColumn
                    && element.frame.minY >= 0 && element.frame.maxY <= Self.landscape.height
            }
        }
    }

    /// An open ask's row in the waiting stack is marked selected while the right column shows it.
    func testWaitingAskRowIsHighlighted() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let snapshot = root.env.workbenchReplica.snapshot
        let asks = snapshot.openAsks(in: DemoSeed.acmeID)
            .filter { [109, 111].contains($0.id) }
            .map { WaitingCardModel($0, snapshot: snapshot, now: Date()) }
        XCTAssertEqual(asks.count, 2)
        root.env.navigation.workbenchPath = [Self.acme, .ask(AskRoute(id: 109))]
        let host = HostedStack(TabColumns(tab: .workbench, hasDetail: true) {
            WaitingStack(asks: asks)
        } detail: {
            NavigationStack { Self.filling("The detail").detailRoot(isFirst: true) }
        }, env: root.env, linking: root.linking, size: Self.landscape)
        defer { host.close() }
        try await Self.turn(host, "ask 109's row marked") {
            let selected = HostedStack.selectedAccessibilityLabels(in: host.window)
            return selected.contains { $0.contains("Which menu wording?") }
                && !selected.contains { $0.contains("Check the archive menu") }
        }
    }

    /// The segment a workbench showed survives a fold, which builds its screen again.
    func testSegmentSurvivesFold() async throws {
        let (root, host) = try await workbenchTab(size: Self.landscape)
        defer { host.close() }
        root.env.navigation.workbenchPath = [Self.acme]
        try await Self.turn(host, "acme with its segments") {
            Self.columns(host, list: 2, detail: 1) && Self.segments(host) != nil
        }
        // A segment takes no accessibility activation: the control is driven as a tap would.
        let control = try XCTUnwrap(Self.segments(host))
        control.selectedSegmentIndex = try XCTUnwrap(
            (0..<control.numberOfSegments).first { control.titleForSegment(at: $0) == "Board" })
        control.sendActions(for: .valueChanged)
        try await Self.turn(host, "the board shown") { Self.selectedSegment(host) == "Board" && Self.showsBoard(host) }
        host.resize(to: Self.phone)
        try await Self.turn(host, "acme in the one stack") {
            host.navigationController?.viewControllers.count == 2 && Self.segments(host) != nil
        }
        _ = host.pump { Self.selectedSegment(host) == "Board" && Self.showsBoard(host) }
        XCTAssertEqual(Self.selectedSegment(host), "Board", "the board again after the fold")
        XCTAssertTrue(Self.showsBoard(host), "the board's cards")
    }

    /// A screen a detail screen pushes itself (an ask opened from a session's card) carries Show list in the
    /// overlay, and Back.
    func testLocalDestinationShowsListInOverlay() async throws {
        let (root, host) = try await workbenchTab(size: Self.portrait)
        defer { host.close() }
        root.env.navigation.workbenchPath = [Self.acme, Self.session(11)]
        let stack = { Self.stacks(host).first { $0.viewControllers.count >= 2 } }
        try await Self.turn(host, "session 11 with its ask card") {
            stack()?.viewControllers.count == 2 && HostedStack.accessibilityLabels(in: host.window).contains("Open")
        }
        try await Self.turn(host, "Open takes the tap") { WorkbenchHostedDemo.activate("Open") }
        try await Self.turn(host, "the ask pushed, with Show list and Back") {
            stack()?.viewControllers.count == 3 && stack()?.transitionCoordinator == nil
                && stack()?.topViewController?.navigationItem.hidesBackButton == false
                && HostedStack.accessibilityLabels(in: host.window).contains("Show list")
        }
        XCTAssertEqual(root.env.navigation.workbenchPath, [Self.acme, Self.session(11)], "a local push")
    }

    /// In two columns a session's chat sits in the readable column: no element wider than it, all inside it.
    func testWorkchatContentIsReadableInColumns() async throws {
        let (root, host) = try await workbenchTab(size: Self.landscape)
        defer { host.close() }
        root.env.navigation.workbenchPath = [Self.acme, Self.session(10)]
        try await Self.turn(host, "session 10 on the right") { Self.columns(host, list: 2, detail: 2) }
        let detail = try XCTUnwrap(Self.detailStack(host))
        let column = detail.view.convert(detail.view.bounds, to: host.window)
        let bar = detail.navigationBar.convert(detail.navigationBar.bounds, to: host.window)
        let readable = column.insetBy(dx: (column.width - PhoneMetrics.readableColumn) / 2, dy: 0)
        XCTAssertGreaterThan(column.width, PhoneMetrics.readableColumn, "the column is wider than the readable one")
        var content: [(label: String, frame: CGRect)] = []
        try await Self.turn(host, "the chat drawn") {
            content = HostedStack.labelledFrames(in: host.window).filter {
                $0.frame.minX >= column.minX && $0.frame.minY > bar.maxY && !$0.frame.isEmpty
            }
            return content.count > 3
        }
        let outside = content.filter { $0.frame.minX < readable.minX - 0.5 || $0.frame.maxX > readable.maxX + 0.5 }
        XCTAssertTrue(outside.isEmpty, "outside the readable column \(readable): \(outside)")
    }

    /// Popped back to one screen, the right column's first screen hides Back again.
    func testPopBackHidesBackAgain() async throws {
        let (root, host) = try await workbenchTab(size: Self.landscape)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.workbenchPath = [Self.acme, Self.session(10), Self.target(430)]
        try await Self.turn(host, "Back on the second screen") {
            Self.columns(host, list: 2, detail: 3)
                && Self.detailStack(host)?.topViewController?.navigationItem.hidesBackButton == false
        }
        navigation.workbenchPath.removeLast()
        try await Self.turn(host, "no Back on the first screen again") {
            Self.columns(host, list: 2, detail: 2)
                && Self.detailStack(host)?.topViewController?.navigationItem.hidesBackButton == true
        }
    }

    /// A close result while an ask is open on the right is pushed over the ask.
    func testCloseResultPushesOverOpenAsk() async throws {
        let (root, host) = try await workbenchTab(size: Self.landscape)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.workbenchPath = [Self.acme, .ask(AskRoute(id: 109))]
        try await Self.turn(host, "the ask on the right") { Self.columns(host, list: 2, detail: 2) }
        try await keptClose(root, sessionID: 15)
        try await Self.turn(host, "the session over the ask") { Self.columns(host, list: 2, detail: 3) }
        XCTAssertEqual(navigation.workbenchPath, [Self.acme, .ask(AskRoute(id: 109)), Self.session(15)])
    }

    /// Review Focus 3 in the inner portrait: a session alert opens over what the detail showed, the other
    /// workbench kept under it, Show list on the session.
    func testSessionAlertInOverlayKeepsWorkbench() async throws {
        let (root, host) = try await workbenchTab(size: Self.portrait)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.workbenchPath = [Self.notes, Self.target(500)]
        try await Self.turn(host, "the target with Show list") {
            HostedStack.accessibilityLabels(in: host.window).contains("Show list")
        }
        let hubID = try XCTUnwrap(root.env.activeHubID)
        navigation.show(.session(hubID: hubID, sessionID: 10))
        XCTAssertEqual(navigation.workbenchPath, [Self.notes, Self.target(500), Self.session(10)])
        try await Self.turn(host, "the session over the target, Show list on it") {
            Self.stacks(host).contains { $0.viewControllers.count == 3 && $0.transitionCoordinator == nil }
                && HostedStack.accessibilityLabels(in: host.window).contains("Show list")
        }
    }

    /// An ask opened from the closed asks: after a fold the list opens Closed, marks the row and scrolls to it.
    func testClosedAskFoldOpensClosedAfterFold() async throws {
        let (root, host) = try await workbenchTab(size: Self.landscape)
        defer { host.close() }
        let menu = try XCTUnwrap(WorkbenchMenuModel(
            workbenchID: DemoSeed.acmeID, snapshot: root.env.workbenchReplica.snapshot, now: Date(), asOf: nil))
        let ask = try XCTUnwrap(menu.closedAsks.last, "a closed ask")
        root.env.navigation.workbenchPath = [Self.acme, .ask(AskRoute(id: ask.id))]
        try await Self.turn(host, "the ask on the right") { Self.columns(host, list: 2, detail: 2) }
        host.resize(to: Self.portrait)
        try await Self.turn(host, "the ask alone, Show list on it") {
            HostedStack.accessibilityLabels(in: host.window).contains("Show list")
        }
        host.resize(to: Self.landscape)
        try await Self.turn(host, "Closed open, the row marked and on screen in the left column") {
            guard Self.columns(host, list: 2, detail: 2) else { return false }
            return HostedStack.selectedAccessibilityLabels(in: host.window).contains { $0.contains(ask.title) }
                && Self.onScreenInList(host, ask.title)
        }
    }

    /// A target nested under a folded group: after a fold the board opens the group and scrolls to the card.
    func testNestedTargetScrolledAfterFold() async throws {
        let (root, host) = try await workbenchTab(size: Self.portrait)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.workbenchPath = [Self.acme]
        try await Self.turn(host, "acme with its segments") { Self.segments(host) != nil }
        try await Self.pick(host, segment: "Board")
        try await Self.pick(host, chip: "All")
        let title = "Undo Archive Now"
        XCTAssertFalse(HostedStack.accessibilityLabels(in: host.window).contains { $0.contains(title) }, "folded under its group")
        navigation.workbenchPath = [Self.acme, Self.target(416)]
        try await Self.turn(host, "the target alone, Show list on it") {
            HostedStack.accessibilityLabels(in: host.window).contains("Show list")
        }
        host.resize(to: Self.landscape)
        try await Self.turn(host, "the nested card marked and on screen in the left column") {
            guard Self.columns(host, list: 2, detail: 2) else { return false }
            return HostedStack.selectedAccessibilityLabels(in: host.window).contains { $0.contains(title) }
                && Self.onScreenInList(host, title)
        }
    }

    /// The board's filter and search outlive a fold, per workbench.
    func testBoardFilterAndSearchSurviveFold() async throws {
        let (root, host) = try await workbenchTab(size: Self.landscape)
        defer { host.close() }
        root.env.navigation.workbenchPath = [Self.acme]
        try await Self.turn(host, "acme with its segments") {
            Self.columns(host, list: 2, detail: 1) && Self.segments(host) != nil
        }
        try await Self.pick(host, segment: "Board")
        try await Self.pick(host, chip: "Done")
        host.resize(to: Self.phone)
        try await Self.turn(host, "acme in the one stack") {
            host.navigationController?.viewControllers.count == 2 && Self.segments(host) != nil
        }
        _ = host.pump { Self.chipSelected(host, "Done") }
        XCTAssertTrue(Self.chipSelected(host, "Done"), "the filter again after the fold")
        let field = try XCTUnwrap(Self.textField(host), "the board's search")
        field.becomeFirstResponder()
        field.insertText("lane")
        let caption = try XCTUnwrap(BoardModel(
            workbenchID: DemoSeed.acmeID, snapshot: root.env.workbenchReplica.snapshot, filter: .done, query: "lane"
        ).searchCaption)
        try await Self.turn(host, "the search caption") { HostedStack.accessibilityLabels(in: host.window).contains(caption) }
        field.resignFirstResponder()
        host.resize(to: Self.landscape)
        try await Self.turn(host, "the search again after the fold") {
            Self.columns(host, list: 2, detail: 1) && Self.textField(host)?.text == "lane"
                && HostedStack.accessibilityLabels(in: host.window).contains(caption)
        }
    }

    /// On an iPhone the segment is not kept for a workbench reopened from the list: it opens on Sessions, as today.
    func testReopenedWorkbenchOpensOnSessionsInStack() async throws {
        let (root, host) = try await workbenchTab(size: Self.phone)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.workbenchPath = [Self.acme]
        try await Self.turn(host, "acme pushed") {
            host.navigationController?.viewControllers.count == 2 && Self.segments(host) != nil
        }
        try await Self.pick(host, segment: "Board")
        navigation.workbenchPath = []
        try await Self.turn(host, "back on the list") {
            host.navigationController?.viewControllers.count == 1 && host.navigationController?.transitionCoordinator == nil
        }
        navigation.workbenchPath = [Self.acme]
        try await Self.turn(host, "acme pushed again") {
            host.navigationController?.viewControllers.count == 2 && host.navigationController?.transitionCoordinator == nil
                && Self.segments(host) != nil
        }
        XCTAssertEqual(Self.selectedSegment(host), "Sessions")
    }

    /// A workbench picked in the switcher keeps over a fold the segment it showed after the pick.
    func testSwitchedWorkbenchKeepsSegmentOverFold() async throws {
        let (root, host) = try await workbenchTab(size: Self.landscape)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.workbenchPath = [Self.acme]
        try await Self.turn(host, "acme with its segments") {
            Self.columns(host, list: 2, detail: 1) && Self.segments(host) != nil
        }
        try await Self.pick(host, segment: "Board")
        let name = try Self.notesName(root)
        try await Self.turn(host, "the switcher takes the pick") { WorkbenchHostedDemo.activate(name) }
        try await Self.turn(host, "notes picked") { navigation.workbenchPath == [Self.notes] && Self.segments(host) != nil }
        _ = host.pump { false }
        let shown = try XCTUnwrap(Self.selectedSegment(host))
        host.resize(to: Self.phone)
        try await Self.turn(host, "notes in the one stack") {
            host.navigationController?.viewControllers.count == 2 && Self.segments(host) != nil
        }
        _ = host.pump { Self.selectedSegment(host) == shown }
        XCTAssertEqual(Self.selectedSegment(host), shown, "notes shows what it showed")
    }

    /// An alert for the session on top while its own Report covers it: the Report closes, the session is on top.
    func testAlertForCoveredSessionClosesItsReport() async throws {
        let (root, host) = try await workbenchTab(size: Self.landscape)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.workbenchPath = [Self.acme, Self.session(13)]
        try await Self.turn(host, "session 13 with its Report") {
            Self.columns(host, list: 2, detail: 2) && HostedStack.accessibilityLabels(in: host.window).contains("Report")
        }
        try await Self.turn(host, "Report takes the tap") { WorkbenchHostedDemo.activate("Report") }
        try await Self.turn(host, "the report pushed") { Self.columns(host, list: 2, detail: 3) }
        let hubID = try XCTUnwrap(root.env.activeHubID)
        navigation.show(.session(hubID: hubID, sessionID: 13))
        try await Self.turn(host, "the report gone, session 13 on top") { Self.columns(host, list: 2, detail: 2) }
        XCTAssertEqual(navigation.workbenchPath, [Self.acme, Self.session(13)])
        XCTAssertEqual(navigation.alertOnScreen, .session(hubID: hubID, sessionID: 13))
    }

    /// An alert for the ask a session's card opened: one ask screen, not a second copy over the first.
    func testAlertForAskOpenedFromCardShowsOneAsk() async throws {
        let (root, host) = try await workbenchTab(size: Self.landscape)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.workbenchPath = [Self.acme, Self.session(11)]
        try await Self.turn(host, "session 11 with its ask card") {
            Self.columns(host, list: 2, detail: 2) && HostedStack.accessibilityLabels(in: host.window).contains("Open")
        }
        try await Self.turn(host, "Open takes the tap") { WorkbenchHostedDemo.activate("Open") }
        try await Self.turn(host, "the ask pushed") { Self.columns(host, list: 2, detail: 3) }
        let hubID = try XCTUnwrap(root.env.activeHubID)
        navigation.show(.ask(hubID: hubID, askID: 109))
        _ = host.pump { false }
        XCTAssertTrue(Self.columns(host, list: 2, detail: 3), "session 11 and one ask: \(Self.detailStack(host)?.viewControllers.count ?? 0)")
        XCTAssertEqual(navigation.workbenchPath, [Self.acme, Self.session(11), .ask(AskRoute(id: 109))])
    }

    /// An alert for another session while a session's card ask covers its session: that session on top.
    func testAlertOverCardAskShowsOtherSession() async throws {
        let (root, host) = try await workbenchTab(size: Self.landscape)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.workbenchPath = [Self.acme, Self.session(11)]
        try await Self.turn(host, "session 11 with its ask card") {
            Self.columns(host, list: 2, detail: 2) && HostedStack.accessibilityLabels(in: host.window).contains("Open")
        }
        try await Self.turn(host, "Open takes the tap") { WorkbenchHostedDemo.activate("Open") }
        try await Self.turn(host, "the ask pushed") { Self.columns(host, list: 2, detail: 3) }
        let hubID = try XCTUnwrap(root.env.activeHubID)
        navigation.show(.session(hubID: hubID, sessionID: 10))
        _ = host.pump { false }
        XCTAssertTrue(Self.columns(host, list: 2, detail: 3), "session 11, then 10: \(Self.detailStack(host)?.viewControllers.count ?? 0)")
        XCTAssertEqual(navigation.workbenchPath, [Self.acme, Self.session(11), Self.session(10)])
        XCTAssertEqual(navigation.alertOnScreen, .session(hubID: hubID, sessionID: 10))
    }

    /// A fold opens the lane the owner folded, to show the detail's card, on screen only: the owner's folds keep it
    /// closed, and a Sessions → Board switch (no fold) shows it closed again.
    func testAutoOpenedLaneIsNotStored() async throws {
        let (root, host) = try await workbenchTab(size: Self.portrait)
        defer { host.close() }
        let navigation = root.env.navigation
        let store = root.env.boardFolds
        let hub = root.env.activeHubID
        navigation.workbenchPath = [Self.acme]
        try await Self.turn(host, "acme with its segments") { Self.segments(host) != nil }
        try await Self.pick(host, segment: "Board")
        try await Self.pick(host, chip: "All")
        store.update(hubID: hub, workbenchID: DemoSeed.acmeID) { $0.lanes["lane:Todo"] = false }
        let card = "Search the board from the phone, #434"
        navigation.workbenchPath = [Self.acme, Self.target(434)]
        try await Self.turn(host, "the target alone, Show list on it") {
            HostedStack.accessibilityLabels(in: host.window).contains("Show list")
        }
        host.resize(to: Self.landscape)
        try await Self.turn(host, "the folded lane open, its card on screen in the left column") {
            Self.columns(host, list: 2, detail: 2) && Self.onScreenInList(host, card)
        }
        XCTAssertEqual(store.folds(hubID: hub, workbenchID: DemoSeed.acmeID).lanes["lane:Todo"], false, "the owner's fold is kept")
        try await Self.pick(host, segment: "Sessions")
        try await Self.pick(host, segment: "Board")
        try await Self.pick(host, chip: "All")
        _ = host.pump { false }
        XCTAssertFalse(Self.inList(host, card), "a segment switch shows the owner's fold")
    }

    /// Board → Sessions → Board opens the board as before, in one stack and in two columns: the filter is kept only
    /// over a fold.
    func testSegmentSwitchResetsBoardFilter() async throws {
        for size in [Self.phone, Self.landscape] {
            let (root, host) = try await workbenchTab(size: size)
            defer { host.close() }
            root.env.navigation.workbenchPath = [Self.acme]
            try await Self.turn(host, "acme with its segments at \(size)") { Self.segments(host) != nil }
            try await Self.pick(host, segment: "Board")
            let opening = try XCTUnwrap(HostedStack.selectedAccessibilityLabels(in: host.window).first { $0 != "Board" })
            try await Self.pick(host, chip: "Done")
            try await Self.pick(host, segment: "Sessions")
            try await Self.pick(host, segment: "Board")
            _ = host.pump { false }
            XCTAssertFalse(Self.chipSelected(host, "Done"), "the filter is not kept at \(size)")
            XCTAssertTrue(HostedStack.selectedAccessibilityLabels(in: host.window).contains(opening), "the opening filter at \(size)")
        }
    }

    // MARK: - A long lane (iPhone Duo spec §5: the list scrolls to the row after a mode change)

    private static let deepCard = "Deep lane card"
    private static let deepNested = "Deep nested card"

    /// Acme's Todo lane made long: 30 high-priority cards on top, then a low group (780) holding 781 and a low card
    /// (799) at its bottom, both far below the first screen of the left column.
    private static func longLane() throws -> [CloudRecord] {
        let now = Date()
        func target(_ id: Int64, _ json: [String: Any]) throws -> CloudRecord {
            try DemoSeed.record(
                kind: .workbenchTarget, id: id, json: DemoSeed.JSON.target(id, workbench: DemoSeed.acmeID, json), modifiedAt: now)
        }
        var records = try (700..<730).map { id in
            try target(Int64(id), ["text": "Filler card \(id)", "priority": "high", "column": "Todo"])
        }
        records.append(try target(780, ["text": "Deep group", "priority": "low", "column": "Todo", "children_count": 1]))
        records.append(try target(781, ["parent_id": 780, "text": Self.deepNested, "priority": "low", "column": "Todo"]))
        records.append(try target(799, ["text": Self.deepCard, "priority": "low", "column": "Todo"]))
        return records
    }

    /// Acme's board under All with the long lane, at `size`.
    private func longLaneBoard(size: CGSize) async throws -> (AppRoot, HostedStack) {
        let (root, host) = try await workbenchTab(size: size, extra: try Self.longLane())
        root.env.navigation.workbenchPath = [Self.acme]
        try await Self.turn(host, "acme with its segments") { Self.segments(host) != nil }
        try await Self.pick(host, segment: "Board")
        try await Self.pick(host, chip: "All")
        return (root, host)
    }

    /// A card at the bottom of a long lane, top-level or nested in a folded group: a fold scrolls the rebuilt board
    /// to it, though its row was far below the rows the lazy stack had built.
    func testLongLaneCardScrolledAfterFold() async throws {
        for (id, title) in [(Int64(799), Self.deepCard), (781, Self.deepNested)] {
            let (root, host) = try await longLaneBoard(size: Self.portrait)
            defer { host.close() }
            let navigation = root.env.navigation
            XCTAssertFalse(Self.onScreenInList(host, title), "\(title) below the first screen")
            navigation.workbenchPath = [Self.acme, Self.target(id)]
            try await Self.turn(host, "\(title) alone, Show list on it") {
                HostedStack.accessibilityLabels(in: host.window).contains("Show list")
            }
            host.resize(to: Self.landscape)
            try await Self.turn(host, "\(title) marked and on screen in the left column") {
                guard Self.columns(host, list: 2, detail: 2) else { return false }
                return HostedStack.selectedAccessibilityLabels(in: host.window).contains { $0.contains(title) }
                    && Self.onScreenInList(host, title)
            }
        }
    }

    /// Two columns → the overlay (the list not drawn) → two columns: the board opens the card's folded lane again and
    /// scrolls to it, though the column mode is the one the board last showed.
    func testOverlayRoundTripOpensLaneAndScrolls() async throws {
        let (root, host) = try await longLaneBoard(size: Self.landscape)
        defer { host.close() }
        let navigation = root.env.navigation
        let hub = root.env.activeHubID
        root.env.boardFolds.update(hubID: hub, workbenchID: DemoSeed.acmeID) { $0.lanes["lane:Todo"] = false }
        navigation.workbenchPath = [Self.acme, Self.target(799)]
        try await Self.turn(host, "the card on the right") { Self.columns(host, list: 2, detail: 2) }
        XCTAssertFalse(Self.inList(host, Self.deepCard), "the owner's fold hides it")
        host.resize(to: Self.portrait)
        try await Self.turn(host, "the card alone, Show list on it") {
            HostedStack.accessibilityLabels(in: host.window).contains("Show list")
        }
        host.resize(to: Self.landscape)
        try await Self.turn(host, "the lane open, the card on screen in the left column") {
            Self.columns(host, list: 2, detail: 2) && Self.onScreenInList(host, Self.deepCard)
        }
        XCTAssertEqual(root.env.boardFolds.folds(hubID: hub, workbenchID: DemoSeed.acmeID).lanes["lane:Todo"], false, "not stored")
    }

    /// Two columns → one stack (the card pushed over the board) → two columns: as over the overlay.
    func testStackRoundTripOpensLaneAndScrolls() async throws {
        let (root, host) = try await longLaneBoard(size: Self.landscape)
        defer { host.close() }
        let navigation = root.env.navigation
        let hub = root.env.activeHubID
        root.env.boardFolds.update(hubID: hub, workbenchID: DemoSeed.acmeID) { $0.lanes["lane:Todo"] = false }
        navigation.workbenchPath = [Self.acme, Self.target(799)]
        try await Self.turn(host, "the card on the right") { Self.columns(host, list: 2, detail: 2) }
        host.resize(to: Self.phone)
        try await Self.turn(host, "the card pushed in the one stack") { host.navigationController?.viewControllers.count == 3 }
        host.resize(to: Self.landscape)
        try await Self.turn(host, "the lane open, the card on screen in the left column") {
            Self.columns(host, list: 2, detail: 2) && Self.onScreenInList(host, Self.deepCard)
        }
        XCTAssertEqual(root.env.boardFolds.folds(hubID: hub, workbenchID: DemoSeed.acmeID).lanes["lane:Todo"], false, "not stored")
    }

    /// `label` anywhere in the left column.
    private static func inList(_ host: HostedStack, _ label: String) -> Bool {
        HostedStack.labelledFrames(in: host.window).contains { $0.label.contains(label) && $0.frame.minX < PhoneMetrics.listColumn }
    }

    /// `label` drawn in the left column, inside the window.
    private static func onScreenInList(_ host: HostedStack, _ label: String) -> Bool {
        HostedStack.labelledFrames(in: host.window).contains { element in
            element.label.contains(label) && element.frame.minX < PhoneMetrics.listColumn
                && element.frame.minY >= 0 && element.frame.maxY <= host.window.bounds.height
        }
    }

    /// Picks a segment as a tap would (a segment takes no accessibility activation) and waits for it to show.
    private static func pick(_ host: HostedStack, segment title: String) async throws {
        let control = try XCTUnwrap(segments(host))
        control.selectedSegmentIndex = try XCTUnwrap((0..<control.numberOfSegments).first { control.titleForSegment(at: $0) == title })
        control.sendActions(for: .valueChanged)
        try await turn(host, "\(title) shown") {
            guard selectedSegment(host) == title else { return false }
            switch title {
            case "Board": return showsBoard(host)
            // The board gone (its All chip), so a pick back to Board builds a new one.
            case "Sessions": return !HostedStack.accessibilityLabels(in: host.window).contains { $0.hasPrefix("All, ") }
            default: return true
            }
        }
    }

    /// Taps the board's filter chip titled `title` and waits for it to be the selected one.
    private static func pick(_ host: HostedStack, chip title: String) async throws {
        try await turn(host, "the \(title) chip takes the tap") {
            guard let label = HostedStack.accessibilityLabels(in: host.window).first(where: { $0.hasPrefix(title) }) else { return false }
            return WorkbenchHostedDemo.activate(label)
        }
        try await turn(host, "the \(title) chip selected") { chipSelected(host, title) }
    }

    private static func chipSelected(_ host: HostedStack, _ title: String) -> Bool {
        HostedStack.selectedAccessibilityLabels(in: host.window).contains { $0.hasPrefix(title) }
    }

    private static func textField(_ host: HostedStack) -> UITextField? {
        func find(_ view: UIView) -> UITextField? {
            if let field = view as? UITextField, !field.isHidden, field.window != nil { return field }
            for subview in view.subviews { if let found = find(subview) { return found } }
            return nil
        }
        return find(host.window)
    }

    private static func notesName(_ root: AppRoot) throws -> String {
        try XCTUnwrap(root.env.workbenchReplica.snapshot.workbench(DemoSeed.notesID)?.name)
    }

    /// The Workbench's segmented control (Sessions | Board), when one is on screen.
    private static func segments(_ host: HostedStack) -> UISegmentedControl? {
        func find(_ view: UIView) -> UISegmentedControl? {
            if let control = view as? UISegmentedControl, !control.isHidden, control.window != nil { return control }
            for subview in view.subviews { if let found = find(subview) { return found } }
            return nil
        }
        return find(host.window)
    }

    /// The Acme board's top card is on screen.
    private static func showsBoard(_ host: HostedStack) -> Bool {
        HostedStack.accessibilityLabels(in: host.window).contains { $0.contains("Board archive") }
    }

    private static func selectedSegment(_ host: HostedStack) -> String? {
        segments(host).flatMap { $0.selectedSegmentIndex >= 0 ? $0.titleForSegment(at: $0.selectedSegmentIndex) : nil }
    }
}

/// A stack over the Chats path whose pushed screen holds a `RouteLink`.
private struct RouteStack: View {
    @Bindable var navigation: AppNavigation

    var body: some View {
        NavigationStack(path: $navigation.chatsPath) {
            Text("Root")
                .navigationDestination(for: ChatRoute.self) { route in
                    RouteLink(ChatRoute(id: 2)) { Text("Chat two") }
                        .id(route.id)
                }
        }
    }
}
