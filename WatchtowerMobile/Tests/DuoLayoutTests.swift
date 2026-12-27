import ChatUI
import ChatWire
import SwiftUI
import UIKit
import WatchtowerInterface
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

    // MARK: - Button caps and chip spacing (A2)

    /// On the inner display in landscape the buttons that would stretch across it stop at `gateButton`, centred:
    /// the Inbox card's Done and Dismiss, its Retry after a press that was not delivered, Welcome's scan and the
    /// saved recording's "See recordings".
    func testGateButtonsCappedAt951() async throws {
        let size = CGSize(width: 951, height: 669)
        let (root, card) = try await hosted(try Self.inboxCard(), size: size)
        defer { card.close() }
        try await assertCapped([InboxText.done, InboxText.dismiss], in: card)

        let request = ActRequest(requestID: "r", target: DemoSeed.Inbox.roundup, verb: .done, params: ActParams())
        let undelivered = [DemoSeed.Inbox.roundup: InboxRowState.refused("Not delivered", .outbox(actionID: "a1", request))]
        let retry = HostedStack(try Self.inboxCard(rows: undelivered), env: root.env, linking: root.linking, size: size)
        defer { retry.close() }
        try await assertCapped(["Retry Done"], in: retry)

        let welcome = HostedStack(WelcomeView(), env: root.env, linking: root.linking, size: size)
        defer { welcome.close() }
        try await assertCapped([PairingText.scanButton], in: welcome)

        let recording = HostedStack(RecordingView(), env: try await savedRecordingEnv(), linking: root.linking, size: size)
        defer { recording.close() }
        try await assertCapped(["See recordings"], in: recording)
    }

    /// A compact iPhone keeps the full-width scan button: capped, its title and icon wrap to two lines.
    func testScanButtonFullWidthOnCompactPhone() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let welcome = HostedStack(WelcomeView(), env: root.env, linking: root.linking, size: CGSize(width: 402, height: 874))
        defer { welcome.close() }
        var frame: CGRect?
        try await Self.turn(welcome, "the scan button is drawn") {
            frame = HostedStack.accessibilityFrame(labelled: PairingText.scanButton, in: welcome.window)
            return frame != nil
        }
        // Every turn, so a cap applied after the first layout would be seen.
        _ = welcome.pump { false }
        frame = HostedStack.accessibilityFrame(labelled: PairingText.scanButton, in: welcome.window)
        XCTAssertGreaterThan(try XCTUnwrap(frame).width, PhoneMetrics.gateButton)
    }

    /// On the outer display the hub chip of a tab root keeps the header row's top spacing under the safe area:
    /// Workbench, Apps, the Inbox and the Chats tab's centred message.
    func testHeaderChipBelowSafeAreaAt466() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let roots: [(String, AnyView)] = [
            ("Workbench", AnyView(WorkbenchListView())),
            ("Apps", AnyView(AppsView())),
            ("Inbox", AnyView(InboxTabView())),
            // No heartbeat: the gate's message, not the list.
            ("Chats", AnyView(ChatsTabView(shot: ChatsShot(center: root.env.chats))))
        ]
        for (name, view) in roots {
            let host = HostedStack(view, env: root.env, linking: root.linking, size: CGSize(width: 466, height: 678))
            defer { host.close() }
            var chip: CGRect?
            try await Self.turn(host, "\(name): the chip is drawn") {
                chip = HostedStack.accessibilityLabels(in: host.window)
                    .first { $0.contains(" · online") }
                    .flatMap { HostedStack.accessibilityFrame(labelled: $0, in: host.window) }
                return chip != nil
            }
            XCTAssertGreaterThanOrEqual(
                try XCTUnwrap(chip).minY, host.window.safeAreaInsets.top + RowInsets.flat.top, name
            )
        }
    }

    /// Each button no wider than `gateButton`, and the buttons together centred in the window.
    private func assertCapped(_ labels: [String], in host: HostedStack, line: UInt = #line) async throws {
        let frames = { labels.compactMap { HostedStack.accessibilityFrame(labelled: $0, in: host.window) } }
        try await Self.turn(host, "\(labels) are drawn", line: line) { frames().count == labels.count }
        // The cap follows the measured width, a layout pass after the first.
        _ = host.pump { frames().allSatisfy { $0.width <= PhoneMetrics.gateButton } }
        let drawn = frames()
        for (label, frame) in zip(labels, drawn) {
            XCTAssertLessThanOrEqual(frame.width, PhoneMetrics.gateButton, label, line: line)
        }
        let union = drawn.dropFirst().reduce(try XCTUnwrap(drawn.first)) { $0.union($1) }
        XCTAssertEqual(union.midX, host.window.bounds.midX, accuracy: 1, "\(labels) centred", line: line)
    }

    /// The demo's roundup card, which carries the Done and Dismiss bar; `rows` sets its press states.
    private static func inboxCard(rows: [String: InboxRowState] = [:]) throws -> some View {
        let center = InboxCenter.detached()
        center.showForTour(feed: DemoSeed.Inbox.feed(now: Date()), rows: rows)
        let inputs = InboxInputs(capability: "on", hubName: "Acme", grants: .all, now: Date(), host: .mac, startSessions: true)
        return NavigationStack {
            InboxCardDetailView(center: center, cardID: DemoSeed.Inbox.roundup, inputs: inputs, shot: nil)
        }
    }

    /// An environment whose recorder, over a fake engine and clock, has just saved a voice note.
    private func savedRecordingEnv() async throws -> AppEnvironment {
        let engine = FakeAudioEngine()
        let clock = FakeClock()
        let defaults = try makeDefaults()
        let session = try HubSession(
            transport: InMemoryCloudTransport(),
            replicaPath: try makeReplicaPath(),
            backend: .inMemoryDemo,
            defaults: defaults,
            recordingsDirectory: try makeRecordingsDirectory()
        ) { uploader in
            PhoneRecorderController(
                uploader: uploader, engine: engine, notificationCenter: NotificationCenter(),
                now: { clock.now }, tickInterval: nil
            )
        }
        addTeardownBlock { @MainActor in session.stop() }
        try await poll({ session.isBootstrapped }, "the recorder environment booted")
        let env = AppEnvironment.single(session, defaults: defaults)
        await env.recorder.recordVoiceNote()
        clock.advance(60)
        await env.recorder.tick()
        await env.recorder.stop()
        guard case .saved = env.recorder.phase else {
            XCTFail("the recording is not saved: \(env.recorder.phase)")
            throw CancellationError()
        }
        return env
    }

    // MARK: - Workbench (iPhone Duo spec §2, §4, §5)

    private static let landscape = CGSize(width: 951, height: 669)
    private static let portrait = CGSize(width: 669, height: 951)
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
    func testWorkbenchFoldScrollsListToOpenedRow() async throws {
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

    // MARK: - Inbox and Chats (Task 2)

    static let inner = CGSize(width: 951, height: 669)
    static let innerPortrait = CGSize(width: 669, height: 951)
    static let phone = CGSize(width: 402, height: 874)
    static let outer = CGSize(width: 466, height: 678)

    /// The app launched on the inner display: the Inbox's list beside "Pick a card", nothing open.
    func testLaunchInColumnsShowsHint() async throws {
        let (root, host) = try await hosted(RootTabView(), size: Self.inner)
        defer { host.close() }
        try await Self.turn(host, "the hint beside the list") {
            let ids = HostedStack.accessibilityIdentifiers(in: host.window)
            return HostedStack.accessibilityLabels(in: host.window).contains(DetailHint.card) && ids.contains(TabColumnsID.list)
        }
        XCTAssertTrue(root.env.navigation.inboxPath.isEmpty, "nothing opens by itself")
    }

    /// An open chat stays open through a fold, and through a turn to portrait: the path is the only truth.
    func testFoldKeepsChat() async throws {
        let shot = Self.chatsShot(3)
        let (root, host) = try await hosted(ChatsTabView(shot: shot), size: Self.phone)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.chatsPath = [ChatRoute(id: 2)]
        try await Self.turn(host, "the chat is open") { Self.showsChat(host) }
        for size in [Self.inner, Self.innerPortrait] {
            host.resize(to: size)
            try await Self.turn(host, "the chat is still open at \(size)") { Self.showsChat(host) }
            XCTAssertEqual(navigation.chatsPath, [ChatRoute(id: 2)], "\(size)")
        }
    }

    /// An open Inbox card stays open through a fold and a turn to portrait: the card's screen (its `ScreenID`) on
    /// top, the path still naming that card.
    func testFoldKeepsInboxCard() async throws {
        let (root, host) = try await hosted(InboxTabView(), size: Self.phone)
        defer { host.close() }
        let route = try await Self.firstCard(root.env, test: self)
        let navigation = root.env.navigation
        navigation.inboxPath = NavigationPath([route])
        try await Self.turn(host, "the card is open") { Self.detailTopIdentifiers(host).contains(ScreenID.inboxCard) }
        for size in [Self.inner, Self.innerPortrait] {
            host.resize(to: size)
            try await Self.turn(host, "the card is still open at \(size)") { Self.detailTopIdentifiers(host).contains(ScreenID.inboxCard) }
            XCTAssertEqual(navigation.inboxPath, NavigationPath([route]), "\(size)")
        }
    }

    /// A fold that lands before the push has drawn keeps the pushed chat on top; so does a tap in the overlay's list
    /// with the turn to landscape right behind it (review focus 4).
    func testFoldMidPushKeepsTop() async throws {
        let shot = Self.chatsShot(3)
        let (root, host) = try await hosted(ChatsTabView(shot: shot), size: Self.phone)
        defer { host.close() }
        let navigation = root.env.navigation
        try await Self.turn(host, "the list") { Self.row(1, in: host) != nil }
        navigation.open(ChatRoute(id: 2), in: .chats)
        host.resize(to: Self.inner)
        try await Self.turn(host, "chat two on top after the fold") { Self.showsChat(host) }
        XCTAssertEqual(navigation.chatsPath, [ChatRoute(id: 2)])

        host.resize(to: Self.innerPortrait)
        navigation.listOverlay.insert(.chats)
        try await Self.turn(host, "the overlay is over chat two") { Self.row(3, in: host) != nil }
        try await Self.turn(host, "row three takes the tap") { Self.activate(row: 3, in: host) }
        host.resize(to: Self.inner)
        try await Self.turn(host, "chat three on top after the turn") {
            navigation.chatsPath == [ChatRoute(id: 3)] && Self.showsChat(host)
        }
        XCTAssertTrue(navigation.listOverlay.isEmpty)
    }

    /// The open chat's row carries the selected trait, the others not.
    func testOpenedRowIsHighlighted() async throws {
        let shot = Self.chatsShot(3)
        let (root, host) = try await hosted(ChatsTabView(shot: shot), size: Self.inner)
        defer { host.close() }
        root.env.navigation.open(ChatRoute(id: 2), in: .chats)
        try await Self.turn(host, "row two is selected") { Self.row(2, in: host)?.contains(.selected) == true }
        XCTAssertEqual(Self.row(1, in: host)?.contains(.selected), false, "row one is not")
    }

    /// After a fold the list column is drawn anew: the open chat's row is brought into view.
    func testChatsFoldScrollsListToOpenedRow() async throws {
        let shot = Self.chatsShot(40)
        let (root, host) = try await hosted(ChatsTabView(shot: shot), size: Self.phone)
        defer { host.close() }
        root.env.navigation.chatsPath = [ChatRoute(id: 35)]
        try await Self.turn(host, "chat 35 is open") { Self.showsChat(host) }
        host.resize(to: Self.inner)
        try await Self.turn(host, "row 35 is in the list column's view") {
            guard let list = HostedStack.accessibilityFrame(identified: TabColumnsID.list, in: host.window),
                  let row = HostedStack.accessibilityFrame(identified: Self.rowID(35), in: host.window) else { return false }
            return list.contains(CGPoint(x: row.midX, y: row.midY))
        }
    }

    /// The conversation is a readable column on the inner display, the whole width on a phone.
    func testChatColumnIsCappedAt560() async throws {
        let shot = Self.chatsShot(3)
        let (root, host) = try await hosted(ChatsTabView(shot: shot), size: Self.phone)
        defer { host.close() }
        root.env.navigation.chatsPath = [ChatRoute(id: 1)]
        var width: CGFloat = 0
        try await Self.turn(host, "the composer row is drawn on the phone") {
            width = Self.composerRowWidth(host)
            return width > 0
        }
        // On the phone the row takes the window less the screen's own side margins, uncapped: the same inset on
        // each side, no wider than the screen's wide spacing.
        let phoneRow = try XCTUnwrap(Self.composerRow(host))
        let leading = phoneRow.minX - host.window.frame.minX
        let trailing = host.window.frame.maxX - phoneRow.maxX
        XCTAssertEqual(leading, trailing, accuracy: 1, "the phone's composer row is centred: \(phoneRow)")
        XCTAssertTrue(leading > 0 && leading <= Spacing.wide, "the phone's composer row spans the window less its margins: \(phoneRow)")
        let margins = leading + trailing
        host.resize(to: Self.inner)
        try await Self.turn(host, "the composer row is capped at 560") {
            width = Self.composerRowWidth(host)
            return width > 0 && width <= PhoneMetrics.readableColumn
        }
        XCTAssertEqual(width, PhoneMetrics.readableColumn - margins, accuracy: 1, "the readable column less the same margins")
        // The cap binds: the detail column is wider than the capped row would need, so uncapped it would be wider.
        let list = try XCTUnwrap(HostedStack.accessibilityFrame(identified: TabColumnsID.list, in: host.window))
        let detailWidth = host.window.frame.maxX - list.maxX
        XCTAssertLessThan(width, detailWidth - margins, "the detail (\(detailWidth)) is wider than the capped row")
    }

    /// In columns the first detail screen has no Back: there is nothing to go back to but the hint.
    func testFirstDetailScreenHasNoBackInColumns() async throws {
        let shot = Self.chatsShot(3)
        let (root, host) = try await hosted(ChatsTabView(shot: shot), size: Self.inner)
        defer { host.close() }
        root.env.navigation.open(ChatRoute(id: 1), in: .chats)
        try await Self.turn(host, "the chat has no Back") {
            Self.showsChat(host) && Self.detailTop(host)?.navigationItem.hidesBackButton == true
        }
    }

    /// On a phone and the outer display the first chat keeps its Back to the list.
    func testFirstScreenKeepsBackInStack() async throws {
        for size in [Self.phone, Self.outer] {
            let shot = Self.chatsShot(3)
            let (root, host) = try await hosted(ChatsTabView(shot: shot), size: size)
            defer { host.close() }
            root.env.navigation.chatsPath = [ChatRoute(id: 1)]
            try await Self.turn(host, "the chat keeps Back at \(size)") {
                Self.showsChat(host) && Self.detailTop(host)?.navigationItem.hidesBackButton == false
            }
            XCTAssertFalse(HostedStack.accessibilityLabels(in: host.window).contains("Show list"), "\(size)")
        }
    }

    /// In the overlay the first chat keeps Back (to the list) beside Show list.
    func testFirstScreenKeepsBackInOverlay() async throws {
        let shot = Self.chatsShot(3)
        let (root, host) = try await hosted(ChatsTabView(shot: shot), size: Self.innerPortrait)
        defer { host.close() }
        root.env.navigation.open(ChatRoute(id: 1), in: .chats)
        try await Self.turn(host, "Back and Show list") {
            Self.showsChat(host) && Self.detailTop(host)?.navigationItem.hidesBackButton == false
                && HostedStack.accessibilityLabels(in: host.window).contains("Show list")
        }
    }

    /// A row tapped in the overlay opens its chat and closes the overlay; the chat is reachable again.
    func testOverlayRowClosesOverlay() async throws {
        let shot = Self.chatsShot(3)
        let (root, host) = try await hosted(ChatsTabView(shot: shot), size: Self.innerPortrait)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.open(ChatRoute(id: 1), in: .chats)
        try await Self.turn(host, "chat one is open") { Self.showsChat(host) }
        try await Self.turn(host, "Show list opens the list") {
            Self.tapBarButton("Show list", in: host)
            return navigation.listOverlay == [.chats]
        }
        try await Self.turn(host, "the list is over the chat") { Self.row(2, in: host) != nil }
        try await Self.turn(host, "row two takes the tap") { Self.activate(row: 2, in: host) }
        XCTAssertEqual(navigation.chatsPath, [ChatRoute(id: 2)])
        XCTAssertTrue(navigation.listOverlay.isEmpty)
        try await Self.turn(host, "the overlay closed and chat two is reachable") {
            !HostedStack.accessibilityIdentifiers(in: host.window).contains(TabColumnsID.list)
                && HostedStack.reachableAccessibilityLabels(in: host.window).contains("Show list") && Self.showsChat(host)
        }
    }

    /// A notification's chat opens as the detail in columns, its row marked.
    func testChatPushInColumns() async throws {
        let shot = Self.chatsShot(3)
        let (root, host) = try await hosted(ChatsTabView(shot: shot), size: Self.inner)
        defer { host.close() }
        let navigation = root.env.navigation
        try await Self.turn(host, "the list beside the hint") {
            HostedStack.accessibilityLabels(in: host.window).contains(DetailHint.chat)
        }
        navigation.show(conversation: 3)
        XCTAssertEqual(navigation.chatsPath, [ChatRoute(id: 3)])
        try await Self.turn(host, "chat three is open, its row marked") {
            Self.showsChat(host) && Self.row(3, in: host)?.contains(.selected) == true
        }
    }

    /// A hub switch with the overlay open closes it and leaves both columns at their roots (review focus 2).
    func testHubSwitchEmptiesBothColumns() async throws {
        let shot = Self.chatsShot(3)
        let (root, host) = try await hosted(ChatsTabView(shot: shot), size: Self.innerPortrait)
        defer { host.close() }
        let env = root.env
        let navigation = env.navigation
        navigation.open(ChatRoute(id: 1), in: .chats)
        navigation.listOverlay.insert(.chats)
        try await Self.turn(host, "the overlay is over chat one") { Self.row(2, in: host) != nil && Self.showsChat(host) }

        let other = try HubSession(
            transport: InMemoryCloudTransport(), replicaPath: try makeReplicaPath(), backend: .inMemoryDemo,
            hubID: DemoSeed.secondary.hubID, defaults: try makeDefaults(), recordingsDirectory: try makeRecordingsDirectory()
        )
        addTeardownBlock { @MainActor in other.stop() }
        env.add(other)
        env.activate(DemoSeed.secondary.hubID)
        XCTAssertTrue(navigation.listOverlay.isEmpty, "the overlay closed")
        XCTAssertTrue(navigation.chatsPath.isEmpty)
        XCTAssertTrue(navigation.inboxPath.isEmpty)
        try await Self.turn(host, "the list full width, no chat") {
            !Self.showsChat(host) && !HostedStack.accessibilityLabels(in: host.window).contains(TabColumnsID.closeList)
        }
        host.resize(to: Self.inner)
        try await Self.turn(host, "the hint beside the list") {
            HostedStack.accessibilityLabels(in: host.window).contains(DetailHint.chat) && !Self.showsChat(host)
        }
    }

    /// The Inbox list's "All ▾" filter stays through a fold (review focus 5; the Inbox has no search field): the
    /// list in the new column is filtered.
    func testFoldKeepsInboxFilter() async throws {
        let (root, host) = try await hosted(InboxTabView(), size: Self.phone)
        defer { host.close() }
        let env = root.env
        let route = try await Self.firstCard(env, test: self)
        let feed = try XCTUnwrap(env.inbox.feed)
        let menu = InboxFilterMenu(feed: feed, hidden: env.inbox.hidden, now: Date())
        let item = try XCTUnwrap(menu.items.first { $0.filter != .all }, "the demo has a filter besides All")
        let label = InboxPhoneText.filterMenuLabel(item.title)
        env.inbox.listFilter = item.filter
        try await Self.turn(host, "the list shows \(label)") {
            HostedStack.accessibilityLabels(in: host.window).contains { $0.contains(label) }
        }
        env.navigation.inboxPath = NavigationPath([route])
        try await Self.turn(host, "the card is open") { Self.detailTop(host) != nil }
        host.resize(to: Self.inner)
        try await Self.turn(host, "the list column still shows \(label)") {
            HostedStack.accessibilityLabels(in: host.window).contains { $0.contains(label) } && Self.detailTop(host) != nil
        }
    }

    // MARK: - Task 2 helpers

    static let composer = "chat.composer"

    static func rowID(_ id: Int64) -> String { "chat.list.row.\(id)" }

    /// A Chats tab over its own center listing chats 1…`count`, newest first, the hub answering.
    private static func chatsShot(_ count: Int) -> ChatsShot {
        let now = Date()
        let conversations = (1...count).map { index in
            ChatList.Conversation(
                id: Int64(index), title: "Chat \(index)", pinned: false, updatedAt: now.addingTimeInterval(-Double(index) * 60),
                project: nil, state: .read, lastLine: ""
            )
        }
        let center = ChatsCenter(sender: ChatSender { _, _, _ in "" }) { _ in try await Task.sleep(for: .seconds(86_400)) }
        center.apply(ChatsSnapshot(list: ChatList(conversations: conversations), searches: [:]))
        return ChatsShot(
            center: center, heartbeat: ChatFixture.heartbeat(), route: .hostedRelay(macDeviceID: "mac"), grant: ChatFixture.grant(chat: true)
        )
    }

    /// The demo Inbox's first card's route.
    private static func firstCard(_ env: AppEnvironment, test: XCTestCase) async throws -> InboxRoute {
        try await test.pollBounded({ env.inbox.fetched && env.inbox.feed?.cards.isEmpty == false }, "the demo's Inbox arrived")
        return .card(try XCTUnwrap(env.inbox.feed?.cards.first).id)
    }

    /// Every navigation controller in the window, breadth first.
    private static func navigationControllers(_ host: HostedStack) -> [UINavigationController] {
        var queue = host.window.rootViewController.map { [$0] } ?? []
        var found: [UINavigationController] = []
        while !queue.isEmpty {
            let controller = queue.removeFirst()
            if let navigation = controller as? UINavigationController { found.append(navigation) }
            queue += controller.children
        }
        return found
    }

    /// The pushed screen on top of the tab's detail stack (the only stack with a screen over its root); nil when
    /// nothing is pushed.
    private static func detailTop(_ host: HostedStack) -> UIViewController? {
        navigationControllers(host).first { $0.viewControllers.count >= 2 }?.topViewController
    }

    private static func detailTopLabels(_ host: HostedStack) -> [String] {
        detailTop(host)?.viewIfLoaded.map(HostedStack.accessibilityLabels) ?? []
    }

    private static func detailTopIdentifiers(_ host: HostedStack) -> [String] {
        detailTop(host)?.viewIfLoaded.map(HostedStack.accessibilityIdentifiers) ?? []
    }

    /// A chat's screen is on top of the detail stack: its composer is drawn there.
    private static func showsChat(_ host: HostedStack) -> Bool {
        detailTop(host)?.viewIfLoaded.map { HostedStack.accessibilityIdentifiers(in: $0).contains(composer) } ?? false
    }

    /// Chat `id`'s row's traits; nil when the row is not drawn.
    private static func row(_ id: Int64, in host: HostedStack) -> UIAccessibilityTraits? {
        HostedStack.accessibilityTraits(identified: rowID(id), in: host.window)
    }

    /// Activates chat `id`'s row, as VoiceOver would; whether it took the activation.
    private static func activate(row id: Int64, in host: HostedStack) -> Bool {
        let selector = #selector(getter: UIAccessibilityIdentification.accessibilityIdentifier)
        return accessibilityElements(in: host.window).contains { element in
            element.responds(to: selector) && element.perform(selector)?.takeUnretainedValue() as? String == rowID(id)
                && element.accessibilityActivate()
        }
    }

    /// The open chat's composer row, Add's leading edge to Send's trailing edge; 0 while either is not drawn.
    private static func composerRowWidth(_ host: HostedStack) -> CGFloat {
        composerRow(host)?.width ?? 0
    }

    /// The open chat's composer row on screen, Add's leading edge to Send's trailing edge; nil while either is not
    /// drawn.
    private static func composerRow(_ host: HostedStack) -> CGRect? {
        guard showsChat(host), let view = detailTop(host)?.viewIfLoaded else { return nil }
        let elements = accessibilityElements(in: view)
        func frame(_ label: String) -> CGRect? { elements.first { $0.accessibilityLabel == label }?.accessibilityFrame }
        guard let add = frame("Add"), let send = frame("Send") else { return nil }
        let top = min(add.minY, send.minY)
        return CGRect(x: add.minX, y: top, width: send.maxX - add.minX, height: max(add.maxY, send.maxY) - top)
    }

    /// Every accessibility element and view under `root`, each once.
    private static func accessibilityElements(in root: NSObject) -> [NSObject] {
        var seen = Set<ObjectIdentifier>()
        var visited: [NSObject] = []
        func walk(_ element: NSObject) {
            guard seen.insert(ObjectIdentifier(element)).inserted else { return }
            visited.append(element)
            if let elements = element.accessibilityElements {
                elements.compactMap { $0 as? NSObject }.forEach(walk)
            } else {
                let count = element.accessibilityElementCount()
                if count != NSNotFound, count > 0 {
                    (0..<count).compactMap { element.accessibilityElement(at: $0) as? NSObject }.forEach(walk)
                }
            }
            (element as? UIView)?.subviews.forEach(walk)
        }
        walk(root)
        return visited
    }

    // MARK: - Inbox and Chats, review round 1

    /// An ask opened from the list over another one at the same depth shows the second ask, never the first's
    /// state under the new route (review C1).
    func testSameDepthOpenShowsTheSecondAsk() async throws {
        let (root, host) = try await hosted(InboxTabView(), size: Self.inner)
        defer { host.close() }
        let env = root.env
        try await pollBounded({ env.workbenchReplica.snapshot.asks.filter { $0.status == .open }.count >= 2 }, "two open asks")
        let open = env.workbenchReplica.snapshot.asks.filter { $0.status == .open }
        let first = try XCTUnwrap(open.first)
        let second = try XCTUnwrap(open.first { !$0.title.contains(first.title) && !first.title.contains($0.title) })
        env.navigation.open(AskRoute(id: first.id), in: .inbox)
        try await Self.turn(host, "the first ask is open") { Self.detailTopShows(first.title, host) }
        env.navigation.open(AskRoute(id: second.id), in: .inbox)
        try await Self.turn(host, "the second ask replaced it") {
            Self.detailTopShows(second.title, host) && !Self.detailTopShows(first.title, host)
        }
    }

    /// Each Inbox destination is its own screen per route (review C1), as Now's are (the hosted ask test above): a
    /// card opened over another at the same depth starts with its own state, so its mark-read on open runs. A source
    /// check: the demo hub never answers a press, so a hosted test cannot see the `read` the second card sends.
    func testInboxDestinationsAreKeyedByRoute() throws {
        let sources = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerMobile
            .appendingPathComponent("Sources/Features")
        let inbox = try String(contentsOf: sources.appendingPathComponent("Inbox/InboxTabView.swift"), encoding: .utf8)
        let destination = try XCTUnwrap(inbox.range(of: "InboxDestination(route: route, center: center, shot: shot)"))
        XCTAssertTrue(inbox[destination.upperBound...].prefix(80).contains(".id(route)"), "the Inbox's destination")
        let now = try String(contentsOf: sources.appendingPathComponent("Now/NowStackRoute.swift"), encoding: .utf8)
        let nowDestination = try XCTUnwrap(now.range(of: "NowStackDestination("))
        let call = now[nowDestination.upperBound...]
        let closing = try XCTUnwrap(call.range(of: ")\n"))
        XCTAssertTrue(call[closing.upperBound...].prefix(80).contains(".id(route)"), "Now's destination")
    }

    /// A card opened in the list column marks its row, the others not (review I2).
    func testOpenedInboxRowIsHighlighted() async throws {
        let (root, host) = try await hosted(InboxTabView(shot: Self.inboxShot(3)), size: Self.inner)
        defer { host.close() }
        _ = try await Self.firstCard(root.env, test: self)
        // Now's sections come first: the cards' rows may sit below the list column's view.
        try await Self.turn(host, "the list") { Self.inboxRow(Self.cardTitle(1), in: host, inView: false) != nil }
        root.env.navigation.open(InboxRoute.card(Self.cardID(2)), in: .inbox)
        try await Self.turn(host, "row two is selected") {
            Self.inboxRow(Self.cardTitle(2), in: host, inView: false)?.selected == true
        }
        XCTAssertEqual(Self.inboxRow(Self.cardTitle(1), in: host, inView: false)?.selected, false, "row one is not")
    }

    /// After a fold the Inbox's list column is drawn anew: the open card's row is brought into view (review I2).
    func testFoldScrollsInboxListToOpenedRow() async throws {
        let (root, host) = try await hosted(InboxTabView(shot: Self.inboxShot(40)), size: Self.phone)
        defer { host.close() }
        root.env.navigation.open(InboxRoute.card(Self.cardID(38)), in: .inbox)
        try await Self.turn(host, "card 38 is open") { Self.detailTopIdentifiers(host).contains(ScreenID.inboxCard) }
        host.resize(to: Self.inner)
        try await Self.turn(host, "row 38 is in the list column's view, marked") {
            Self.inboxRow(Self.cardTitle(38), in: host)?.selected == true
        }
    }

    /// A card pushed from the phone's list (its row's link, or a swipe's Open: a push onto the path, no `open`) is
    /// the open route too: after a fold its row is marked and in view (review I1).
    func testStackPushMarksTheRowAfterFold() async throws {
        let (root, host) = try await hosted(InboxTabView(shot: Self.inboxShot(40)), size: Self.phone)
        defer { host.close() }
        let navigation = root.env.navigation
        let route = InboxRoute.card(Self.cardID(38))
        navigation.inboxPath.append(route)
        try await Self.turn(host, "card 38 is open") { Self.detailTopIdentifiers(host).contains(ScreenID.inboxCard) }
        XCTAssertEqual(navigation.inboxOpened, AnyHashable(route))
        XCTAssertEqual(Self.inboxRow(Self.cardTitle(38), in: host)?.selected, nil, "no list column on the phone")
        host.resize(to: Self.inner)
        try await Self.turn(host, "row 38 is in the list column's view, marked") {
            Self.inboxRow(Self.cardTitle(38), in: host)?.selected == true
        }
    }

    /// A card opened from under the Older fold keeps the fold open through a fold of the phone, its row in view
    /// and marked (review C6).
    func testFoldKeepsTheOlderFoldOpen() async throws {
        let (root, host) = try await hosted(InboxTabView(shot: Self.olderShot()), size: Self.phone)
        defer { host.close() }
        let fold = InboxPhoneList.OlderFold(count: 2, isOpen: false).label
        try await Self.turn(host, "the Older fold takes the tap") { Self.activate(labelled: fold, in: host) }
        try await Self.turn(host, "the older rows are drawn") {
            HostedStack.accessibilityLabels(in: host.window).contains { $0.contains("Old o2") }
        }
        root.env.navigation.inboxPath.append(InboxRoute.card("o2"))
        try await Self.turn(host, "the older card is open") { Self.detailTopIdentifiers(host).contains(ScreenID.inboxCard) }
        host.resize(to: Self.inner)
        try await Self.turn(host, "the Older fold is still open, the card's row marked") {
            Self.inboxRow("Old o2", in: host)?.selected == true
        }
    }

    /// A hub switch sets the Inbox list back to All with Older closed, as it did when the list held them itself
    /// (review M1).
    func testHubSwitchResetsTheInboxList() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let env = root.env
        let first = env.inbox
        first.listFilter = .needsApproval
        first.listOlderOpen = true
        let other = try HubSession(
            transport: InMemoryCloudTransport(), replicaPath: try makeReplicaPath(), backend: .inMemoryDemo,
            hubID: DemoSeed.secondary.hubID, defaults: try makeDefaults(), recordingsDirectory: try makeRecordingsDirectory()
        )
        addTeardownBlock { @MainActor in other.stop() }
        env.add(other)
        env.activate(DemoSeed.secondary.hubID)
        XCTAssertEqual(first.listFilter, .all)
        XCTAssertFalse(first.listOlderOpen)
        other.inbox.listFilter = .needsApproval
        env.activate(DemoSeed.primary.hubID)
        XCTAssertEqual(env.inbox.listFilter, .all, "back on the first hub: All")
        XCTAssertEqual(other.inbox.listFilter, .all)
    }

    /// Pull to refresh sits on the Inbox detail stack over its destinations, as before the columns, and on the list
    /// column's root (review I3, round 2). A source check: on the simulator no pushed screen shows a refresh control
    /// either way, so a hosted test cannot tell the placements apart; the list root's is checked hosted below. The
    /// body is read without comments and whitespace, so each modifier is checked by what it is attached to: the
    /// detail's straight after `.nowDestinations` and inside its `NavigationStack` (not after the stack or the
    /// `detail:` closure), the list's on `root` inside the list column's stack.
    func testInboxRefreshSitsOverTheDestinations() throws {
        let file = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerMobile
            .appendingPathComponent("Sources/Features/Inbox/InboxTabView.swift")
        let source = try String(contentsOf: file, encoding: .utf8)
        let start = try XCTUnwrap(source.range(of: "TabColumns(tab: .inbox"))
        let end = try XCTUnwrap(source[start.upperBound...].range(of: "private var root: some View"))
        let body = source[start.lowerBound..<end.lowerBound]
            .split(separator: "\n", omittingEmptySubsequences: false)
            .map { line in line.range(of: "//").map { line[..<$0.lowerBound] } ?? line }
            .joined()
            .filter { !$0.isWhitespace }
        let refresh = ".refreshable{awaitenv.refresh(.pull)}"
        XCTAssertEqual(body.components(separatedBy: ".refreshable").count - 1, 2, "two refreshables: \(body)")
        XCTAssertTrue(
            body.hasPrefix("TabColumns(tab:.inbox,hasDetail:!navigation.inboxPath.isEmpty){NavigationStack{root\(refresh)}}detail:{"),
            "the list column's root refreshes: \(body)"
        )
        // The refreshable's `}`, then the detail stack's, the `detail:` closure's and the view body's.
        XCTAssertTrue(
            body.hasSuffix(".nowDestinations(replica:env.workbenchReplica)\(refresh)}}}"),
            "the refresh follows the destinations inside the detail stack: \(body)"
        )
    }

    /// The Inbox list pulls to refresh on the phone and in the list column.
    func testInboxListRefreshes() async throws {
        let (_, host) = try await hosted(InboxTabView(shot: Self.inboxShot(3)), size: Self.phone)
        defer { host.close() }
        try await Self.turn(host, "the phone's list pulls to refresh") { Self.refreshes(host.window) }
        host.resize(to: Self.inner)
        try await Self.turn(host, "the list column pulls to refresh") {
            guard let list = HostedStack.accessibilityFrame(identified: TabColumnsID.list, in: host.window) else { return false }
            return Self.refreshingFrames(host.window).contains { list.contains(CGPoint(x: $0.midX, y: $0.midY)) }
        }
    }

    /// A new chat's first send saves it: the Chats path then names the conversation, its screen kept; the next New
    /// chat is a fresh screen, and a tap on the saved chat's row builds that chat anew (review C2).
    func testNewChatBecomesItsConversation() async throws {
        var last: ChatProbe.Seen?
        let root = try await WorkbenchHostedDemo.root(self)
        let navigation = root.env.navigation
        let host = HostedStack(ChatProbeStack(navigation: navigation) { last = $0 }, env: root.env, linking: root.linking, size: Self.phone)
        defer { host.close() }
        func settle(_ message: String, line: UInt = #line, _ condition: () -> Bool) async throws {
            try await Self.turn(host, message, line: line, condition)
        }
        navigation.open(ChatRoute.new, in: .chats)
        try await settle("the new chat is drawn") { last?.route == 0 }
        let composer = last?.build
        navigation.adoptNewChat(5)
        XCTAssertEqual(navigation.chatsPath, [ChatRoute(id: 5)])
        XCTAssertTrue(navigation.isOpen(ChatRoute(id: 5), in: .chats), "its row is marked")
        try await settle("the saved chat is drawn on the same screen") { last?.route == 5 }
        XCTAssertEqual(last?.build, composer, "the composer it was typed in stays")

        navigation.open(ChatRoute.new, in: .chats)
        XCTAssertEqual(navigation.chatsPath, [ChatRoute.new])
        try await settle("New chat is a fresh screen") { last?.route == 0 && last?.build != composer }
        let second = last?.build
        navigation.adoptNewChat(6)
        navigation.adoptNewChat(7)
        XCTAssertEqual(navigation.chatsPath, [ChatRoute(id: 6)], "only a stack at a new chat adopts")
        navigation.open(ChatRoute(id: 5), in: .chats)
        try await settle("the first saved chat is built anew") { last?.route == 5 && last?.build != composer && last?.build != second }
        navigation.resetStacks()
        XCTAssertEqual(navigation.chatScreenKey(ChatRoute(id: 6)), AnyHashable(Int64(6)), "a hub switch forgets the adoption")
    }

    /// The saved new chat survives a fold: the list column marks its row and the detail is that chat (review C2).
    func testFoldAfterFirstSendKeepsTheSavedChat() async throws {
        let shot = Self.chatsShot(3)
        let (root, host) = try await hosted(ChatsTabView(shot: shot), size: Self.phone)
        defer { host.close() }
        let navigation = root.env.navigation
        navigation.open(ChatRoute.new, in: .chats)
        try await Self.turn(host, "the new chat is open") { Self.showsChat(host) }
        navigation.adoptNewChat(2)
        host.resize(to: Self.inner)
        try await Self.turn(host, "the saved chat is open, its row marked") {
            Self.showsChat(host) && Self.row(2, in: host)?.contains(.selected) == true
        }
        navigation.open(ChatRoute.new, in: .chats)
        try await Self.turn(host, "New chat opens a new one, no row marked") {
            Self.showsChat(host) && Self.row(2, in: host)?.contains(.selected) == false
        }
        XCTAssertEqual(navigation.chatsPath, [ChatRoute.new])
    }

    /// A fold between a new chat's first send and its `chat_new` reply rebuilds the screen; the saved id still
    /// becomes the route, and the sent message shows in the chat (review round 2).
    func testFoldBeforeTheNewChatIsSavedKeepsTheAdoption() async throws {
        let sleeper = TickSleeper()
        defer { sleeper.cancelAll() }
        let recorder = RecordingChatSender()
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        center.apply(ChatsSnapshot(list: ChatFixture.list, searches: [:]))
        let shot = ChatsShot(
            center: center, heartbeat: ChatFixture.heartbeat(), route: .hostedRelay(macDeviceID: "mac"), grant: ChatFixture.grant(chat: true)
        )
        let (root, host) = try await hosted(ChatsTabView(shot: shot), size: Self.phone)
        defer { host.close() }
        let navigation = root.env.navigation
        ChatsTabView.openNewChat(navigation, center: center)
        try await Self.turn(host, "the new chat is open") { Self.showsChat(host) }
        let send = Task { await center.sending.send(.init(conversationID: 0, text: "Plan the launch", restoresDraft: false)) }
        try await pollBounded({ !((try? recorder.params(ChatNewParams.self)) ?? []).isEmpty }, "chat_new")
        host.resize(to: Self.inner)
        try await Self.turn(host, "the new chat is open beside the list") { Self.showsChat(host) }

        center.receiveApplied(Self.applied(1, kind: .chatNew, result: ["conversation_id": .integer(88)]))
        try await Self.turn(host, "the route names the saved chat") { navigation.chatsPath == [ChatRoute(id: 88)] }
        try await pollBounded({ (try? recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        center.receiveApplied(Self.applied(2, kind: .chatTurn, result: ["user_message_id": .integer(5)]))
        var snapshot = center.snapshot
        snapshot.feeds[88] = ChatFixture.entry(ChatFixture.feed(88, messages: [ChatFixture.message(5, "user", "Plan the launch")]))
        center.apply(snapshot)
        try await Self.turn(host, "the sent message shows in the saved chat") { Self.detailTopShows("Plan the launch", host) }
        _ = await send.value
    }

    /// New chat over an unsent New chat is a fresh screen over the same draft 0 (review rounds 2 and 3).
    func testNewChatOverANewChatIsFresh() async throws {
        var last: ChatProbe.Seen?
        let root = try await WorkbenchHostedDemo.root(self)
        let navigation = root.env.navigation
        let center = Self.chatsShot(3).center
        let host = HostedStack(ChatProbeStack(navigation: navigation) { last = $0 }, env: root.env, linking: root.linking, size: Self.inner)
        defer { host.close() }
        ChatsTabView.openNewChat(navigation, center: center)
        try await Self.turn(host, "the new chat is drawn") { last?.route == 0 }
        let first = last?.build
        center.keepDraft(0, text: "Typed", quotes: [])
        ChatsTabView.openNewChat(navigation, center: center)
        try await Self.turn(host, "the second New chat is a fresh screen") { last?.route == 0 && last?.build != first }
        XCTAssertEqual(center.conversation(.new).1.draft, "Typed", "on the same draft 0")
    }

    /// One New chat at a time (review round 3): New chat while the first send waits for `chat_new` keeps the screen
    /// on display (its sent bubble with it), no second composer.
    func testNewChatWhileTheFirstSendWaitsKeepsItsScreen() async throws {
        let sleeper = TickSleeper()
        defer { sleeper.cancelAll() }
        let recorder = RecordingChatSender()
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        var last: ChatProbe.Seen?
        let root = try await WorkbenchHostedDemo.root(self)
        let navigation = root.env.navigation
        center.onNewChatCreated = { [weak navigation] id in navigation?.adoptNewChat(id) }
        let host = HostedStack(ChatProbeStack(navigation: navigation) { last = $0 }, env: root.env, linking: root.linking, size: Self.inner)
        defer { host.close() }
        ChatsTabView.openNewChat(navigation, center: center)
        try await Self.turn(host, "the new chat is drawn") { last?.route == 0 }
        let first = try XCTUnwrap(last?.build)
        let send = Task { await center.sending.send(.init(conversationID: 0, text: "From A", restoresDraft: false)) }
        try await pollBounded({ !((try? recorder.params(ChatNewParams.self)) ?? []).isEmpty }, "chat_new")
        ChatsTabView.openNewChat(navigation, center: center)
        _ = host.pump { false }
        XCTAssertEqual(navigation.chatsPath, [ChatRoute.new])
        XCTAssertEqual(last?.build, first, "the waiting New chat's own screen")
        center.receiveApplied(Self.applied(1, kind: .chatNew, result: ["conversation_id": .integer(88)]))
        try await Self.turn(host, "the route names the saved chat") { navigation.chatsPath == [ChatRoute(id: 88)] }
        XCTAssertEqual(last?.build, first, "adopted on the same screen")
        try await pollBounded({ (try? recorder.params(ChatTurnParams.self).count) == 1 }, "turn sent")
        let turn = try XCTUnwrap(recorder.sent.lastIndex { $0.kind == .chatTurn })
        center.receiveApplied(Self.applied(turn + 1, kind: .chatTurn, result: ["user_message_id": .integer(5)]))
        _ = await send.value
    }

    /// A New chat screen rebuilt by a fold while the first send waits to reconnect (two `chat_new` answers lost, no
    /// send pending in the coordinator) holds its Send with the waiting line, drawn (review round 4, N3 and N4); the
    /// line goes once that send gives up.
    func testAFoldedNewChatScreenShowsTheHoldWhileTheFirstWaits() async throws {
        let sleeper = TickSleeper()
        defer { sleeper.cancelAll() }
        let recorder = RecordingChatSender()
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        center.apply(ChatsSnapshot(list: ChatFixture.list, searches: [:]))
        let shot = ChatsShot(
            center: center, heartbeat: ChatFixture.heartbeat(), route: .hostedRelay(macDeviceID: "mac"), grant: ChatFixture.grant(chat: true)
        )
        let (root, host) = try await hosted(ChatsTabView(shot: shot), size: Self.phone)
        defer { host.close() }
        let navigation = root.env.navigation
        let waiting = ChatText.waitingForHub(.mac)
        ChatsTabView.openNewChat(navigation, center: center)
        try await Self.turn(host, "the new chat is open") { Self.showsChat(host) }
        XCTAssertFalse(Self.detailTopShows(waiting, host), "nothing waits yet")
        // The models of the screen the fold throws away: their send goes on.
        let (_, sender) = center.conversation(.new)
        sender.conversation.start()
        defer { sender.conversation.stop() }
        sender.draft = "Plan the launch"
        let send = Task { await sender.send() }
        let patience = { sleeper.requested.filter { $0 == ChatSendCoordinator.echoPatience }.count }
        try await pollBounded({ patience() == 1 }, "chat_new waits")
        sleeper.tick()
        try await pollBounded({ patience() == 2 }, "chat_new resent")
        sleeper.tick()
        try await pollBounded({ sleeper.requested.contains(ChatConversationModel.reconnectPatience) }, "waits to reconnect")
        XCTAssertNil(center.sending.pending[0], "nothing pending in the coordinator")
        host.resize(to: Self.inner)
        try await Self.turn(host, "the rebuilt New chat holds Send") { Self.showsChat(host) && Self.detailTopShows(waiting, host) }

        sleeper.tick()
        _ = await send.value
        try await Self.turn(host, "given up: the hold is gone") { !Self.detailTopShows(waiting, host) }
    }

    /// A chat found only by a message (its title does not match) is marked and brought into view through its search
    /// hit after a fold (review round 2).
    func testFoldScrollsListToTheOpenedSearchHit() async throws {
        let shot = Self.chatsShot(40)
        let now = Date()
        let hits = (1...40).map { index in
            ChatSearch.Hit(
                conversationID: Int64(index), title: "Hit \(index)", snippet: "…the \(ChatSearch.markStart)zebra\(ChatSearch.markEnd) line…",
                messageID: Int64(1_000 + index), date: now.addingTimeInterval(-Double(index) * 60)
            )
        }
        var snapshot = shot.center.snapshot
        snapshot.searches = [RelayChatClient.searchQuery("zebra"): ChatSearch(query: RelayChatClient.searchQuery("zebra"), hits: hits)]
        shot.center.apply(snapshot)
        shot.center.listQuery = "zebra"
        await shot.center.listModel.search("zebra")
        let (root, host) = try await hosted(ChatsTabView(shot: shot), size: Self.phone)
        defer { host.close() }
        root.env.navigation.chatsPath = [ChatRoute(id: 35, messageID: 1_035)]
        try await Self.turn(host, "chat 35 is open") { Self.showsChat(host) }
        host.resize(to: Self.inner)
        try await Self.turn(host, "hit 35 is in the list column's view") { Self.inboxRow("Hit 35", in: host) != nil }
    }

    /// Now's Not delivered link carries the route's scroll id only while the Inbox list draws no line of its own: one
    /// view per id, and a fold's scroll finds the link either way (review round 2).
    func testNotDeliveredScrollIDHasOneOwner() {
        let center = InboxCenter.detached()
        let undelivered = InboxOutboxModel(undeliveredTitle: "Not delivered · 1")
        center.showForTour(feed: nil, outbox: undelivered)
        XCTAssertFalse(InboxRootScreen.showsNotDeliveredLine(.ready, center: center), "no feed: no Inbox list")
        center.showForTour(feed: Self.olderFeed(now: Date()), outbox: undelivered)
        XCTAssertTrue(InboxRootScreen.showsNotDeliveredLine(.ready, center: center))
        XCTAssertTrue(InboxRootScreen.showsNotDeliveredLine(.macAway(hub: "Mac", asOf: Date()), center: center))
        XCTAssertFalse(InboxRootScreen.showsNotDeliveredLine(.policyOff, center: center))
        center.showForTour(feed: Self.olderFeed(now: Date()))
        XCTAssertFalse(InboxRootScreen.showsNotDeliveredLine(.ready, center: center), "nothing undelivered in the Inbox")
        XCTAssertEqual(NowTopBlocks.notDeliveredScrollID(inboxShowsLine: false), AnyHashable(InboxRoute.notDelivered))
        XCTAssertNotEqual(NowTopBlocks.notDeliveredScrollID(inboxShowsLine: true), AnyHashable(InboxRoute.notDelivered))
    }

    /// The Older fold opened, the list off screen while the last older card leaves and another comes: the list comes
    /// back with the fold closed (review round 2).
    func testOlderFoldClosesWhenNothingOlderLeftOffScreen() async throws {
        let shot = Self.olderShot()
        let center = shot.center
        let fold = InboxPhoneList.OlderFold(count: 2, isOpen: false).label
        do {
            let (_, host) = try await hosted(InboxTabView(shot: shot), size: Self.phone)
            defer { host.close() }
            try await Self.turn(host, "the Older fold takes the tap") { Self.activate(labelled: fold, in: host) }
            try await Self.turn(host, "the older rows are drawn") {
                HostedStack.accessibilityLabels(in: host.window).contains { $0.contains("Old o2") }
            }
        }
        XCTAssertTrue(center.listOlderOpen)
        let feed = Self.olderFeed(now: Date())
        center.showForTour(feed: Self.olderFeed(now: Date(), older: false))
        center.showForTour(feed: feed)
        let (_, host) = try await hosted(InboxTabView(shot: shot), size: Self.phone)
        defer { host.close() }
        try await Self.turn(host, "the list is back with the Older fold") {
            HostedStack.accessibilityLabels(in: host.window).contains { $0.contains(fold) }
        }
        XCTAssertFalse(HostedStack.accessibilityLabels(in: host.window).contains { $0.contains("Old o2") }, "the fold is closed")
        XCTAssertFalse(center.listOlderOpen)
    }

    /// The Older fold's check reads the filter as the screen shows it: a folder filter whose folder is gone shows
    /// All, whose Older fold stays open over a feed update (review round 3).
    func testOlderFoldStaysOpenUnderAVanishedFolderFilter() {
        let center = Self.olderShot().center
        center.listFilter = .folder(9_999)
        center.listOlderOpen = true
        center.showForTour(feed: Self.olderFeed(now: Date()))
        XCTAssertTrue(center.listOlderOpen, "All still has older rows")
        center.showForTour(feed: Self.olderFeed(now: Date(), older: false))
        XCTAssertFalse(center.listOlderOpen, "nothing older left: the fold closes")
    }

    private static func applied(_ index: Int, kind: ActionKind, result: [String: JSONValue]) -> ActionRequestPayload {
        var echo = ActionRequestPayload(id: RecordingChatSender.actionID(index), kind: kind, entityID: nil, createdAt: ChatFixture.now)
        echo.status = .applied
        echo.result = result
        return echo
    }

    // MARK: - Review round 1 helpers

    static func cardID(_ index: Int) -> String { "c\(100 + index)" }

    /// "Item 101" …: each a unique substring of the labels.
    static func cardTitle(_ index: Int) -> String { "Item \(100 + index)" }

    /// An Inbox over its own center with `count` waiting cards in the root, newest first.
    private static func inboxShot(_ count: Int) -> InboxShot {
        typealias Seed = DemoSeed.Inbox
        let now = Date()
        let cards = (1...count).map { index in
            Seed.card(
                cardID(index), Seed.rootID, .artifact, cardTitle(index), source: "Digest", at: now.addingTimeInterval(-Double(index) * 60),
                waiting: 1
            )
        }
        let rootFolder = Seed.folder(Seed.rootID, .root, "Inbox", parent: nil, position: 0, count: count, waiting: count)
        return shot(Feed(v: 1, builtAt: "", folders: [rootFolder], cards: cards), now: now)
    }

    /// One fresh waiting card and two older than 7 days in Release acme 2.0, as `InboxListScreenTests.olderFeed`.
    private static func olderShot() -> InboxShot {
        let now = Date()
        return shot(olderFeed(now: now), now: now)
    }

    /// `olderShot`'s feed; without `older`, the fresh card alone.
    private static func olderFeed(now: Date, older: Bool = true) -> Feed {
        typealias Seed = DemoSeed.Inbox
        let rootFolder = Seed.folder(Seed.rootID, .root, "Inbox", parent: nil, position: 0, count: 0)
        var release = Seed.folder(
            Seed.releaseID, .owner, "Release acme 2.0", parent: Seed.rootID, position: 1, count: older ? 3 : 1, waiting: older ? 3 : 1
        )
        release.waitingOlder = older ? 2 : 0
        let fresh = Seed.card("o1", Seed.releaseID, .artifact, "Fresh", source: "Digest", at: now.addingTimeInterval(-600), waiting: 1)
        let olderCards = [("o2", 9.0), ("o3", 12.0)].map { id, days in
            var card = Seed.card(id, Seed.releaseID, .artifact, "Old \(id)", source: "Digest", at: now.addingTimeInterval(-days * 86_400), waiting: 1)
            card.waitingOlder = 1
            return card
        }
        return Feed(v: 1, builtAt: "", folders: [rootFolder, release], cards: [fresh] + (older ? olderCards : []))
    }

    private static func shot(_ feed: Feed, now: Date) -> InboxShot {
        let center = InboxCenter.detached()
        center.showForTour(feed: feed)
        return InboxShot(center: center, inputs: InboxInputs(capability: "on", hubName: DemoSeed.macName, grants: .all, now: now))
    }

    /// The list column's element whose label holds `title`, and whether it is marked; nil when the list column does
    /// not draw it (`inView`: in its view, else anywhere across the column's width).
    private static func inboxRow(_ title: String, in host: HostedStack, inView: Bool = true) -> (selected: Bool, frame: CGRect)? {
        guard let list = HostedStack.accessibilityFrame(identified: TabColumnsID.list, in: host.window) else { return nil }
        let rows = accessibilityElements(in: host.window).compactMap { element -> (selected: Bool, frame: CGRect)? in
            guard element.accessibilityLabel?.contains(title) == true else { return nil }
            let frame = element.accessibilityFrame
            let inside = inView ? list.contains(CGPoint(x: frame.midX, y: frame.midY)) : (list.minX...list.maxX).contains(frame.midX)
            guard inside else { return nil }
            return (element.accessibilityTraits.contains(.selected), frame)
        }
        return rows.first { $0.selected } ?? rows.first
    }

    /// Whether the pushed screen shows `text` (in its view or as its title).
    private static func detailTopShows(_ text: String, _ host: HostedStack) -> Bool {
        guard let top = detailTop(host) else { return false }
        return top.navigationItem.title?.contains(text) == true || detailTopLabels(host).contains { $0.contains(text) }
    }

    /// Activates the first element labelled with `label`, as VoiceOver would; whether one took it.
    private static func activate(labelled label: String, in host: HostedStack) -> Bool {
        accessibilityElements(in: host.window).contains { $0.accessibilityLabel?.contains(label) == true && $0.accessibilityActivate() }
    }

    /// Whether a scroll view under `view` pulls to refresh.
    private static func refreshes(_ view: UIView) -> Bool {
        !refreshingFrames(view).isEmpty
    }

    /// The window frames of the scroll views under `view` that pull to refresh.
    private static func refreshingFrames(_ view: UIView) -> [CGRect] {
        let own = (view as? UIScrollView)?.refreshControl != nil ? [view.convert(view.bounds, to: nil)] : []
        return own + view.subviews.flatMap(refreshingFrames)
    }
}

/// A screen whose state is made from the route it is first built for, as `ChatConversationView`'s composer.
private struct ChatProbe: View {
    struct Seen: Equatable {
        let route: Int64
        let build: UUID
    }

    let route: ChatRoute
    let seen: (Seen) -> Void
    @State private var build = UUID()

    var body: some View {
        Text("\(route.id)")
            .onAppear { seen(Seen(route: route.id, build: build)) }
            .onChange(of: route) { seen(Seen(route: route.id, build: build)) }
    }
}

/// The Chats stack's destination as `ChatsTabView` builds it, keyed by `AppNavigation.chatScreenKey`.
private struct ChatProbeStack: View {
    @Bindable var navigation: AppNavigation
    let seen: (ChatProbe.Seen) -> Void

    var body: some View {
        NavigationStack(path: $navigation.chatsPath) {
            Color.clear.navigationDestination(for: ChatRoute.self) { route in
                ChatsTabView.chatScreen(route, key: navigation.chatScreenKey(route)) { ChatProbe(route: $0, seen: seen) }
            }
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
