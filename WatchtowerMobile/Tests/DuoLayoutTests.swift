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

    private func hosted(_ view: some View, size: CGSize) async throws -> (AppRoot, HostedStack) {
        let root = try await WorkbenchHostedDemo.root(self)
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

    private static func session(_ id: Int64) -> WorkbenchScreen { .session(SessionRoute(id: id)) }
    private static func target(_ id: Int64) -> WorkbenchScreen { .target(BoardTargetRoute(id: id)) }

    /// The Workbench tab hosted alone at `size`, on screen.
    private func workbenchTab(size: CGSize) async throws -> (AppRoot, HostedStack) {
        let (root, host) = try await hosted(WorkbenchListView(), size: size)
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
    /// the session opens on the right. On an iPhone the stack starts from the list, as today.
    func testSessionPushWithOtherWorkbenchInList() async throws {
        let notes = WorkbenchScreen.workbench(WorkbenchRoute(id: DemoSeed.notesID))
        for (size, path) in [(Self.landscape, [notes, Self.session(10)]), (Self.phone, [Self.session(10)])] {
            let (root, host) = try await workbenchTab(size: size)
            defer { host.close() }
            let navigation = root.env.navigation
            navigation.workbenchPath = [notes, Self.target(500)]
            try await Self.turn(host, "\(size): notes open") { Self.stacks(host).contains { $0.viewControllers.count >= 2 } }
            let hubID = try XCTUnwrap(root.env.activeHubID)
            navigation.show(.session(hubID: hubID, sessionID: 10))
            XCTAssertEqual(navigation.workbenchPath, path, "\(size)")
            if size == Self.landscape {
                try await Self.turn(host, "notes on the left, the session on the right") {
                    Self.columns(host, list: 2, detail: 2)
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
