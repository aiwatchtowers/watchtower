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

    // MARK: - Button caps and chip spacing (A2)

    /// On the inner display in landscape the buttons that would stretch across it stop at `gateButton`: the Inbox
    /// card's Done and Dismiss, Welcome's scan and the saved recording's "See recordings".
    func testGateButtonsCappedAt951() async throws {
        let size = CGSize(width: 951, height: 669)
        let (root, card) = try await hosted(try Self.inboxCard(), size: size)
        try await assertCapped([InboxText.done, InboxText.dismiss], in: card)
        card.close()

        let welcome = HostedStack(WelcomeView(), env: root.env, linking: root.linking, size: size)
        try await assertCapped([PairingText.scanButton], in: welcome)
        welcome.close()

        let recording = HostedStack(RecordingView(), env: try await savedRecordingEnv(), linking: root.linking, size: size)
        defer { recording.close() }
        try await assertCapped(["See recordings"], in: recording)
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

    private func assertCapped(_ labels: [String], in host: HostedStack, line: UInt = #line) async throws {
        for label in labels {
            var frame: CGRect?
            try await Self.turn(host, "\(label) is drawn", line: line) {
                frame = HostedStack.accessibilityFrame(labelled: label, in: host.window)
                return frame != nil
            }
            XCTAssertLessThanOrEqual(try XCTUnwrap(frame).width, PhoneMetrics.gateButton, label, line: line)
        }
    }

    /// The demo's roundup card, which carries the Done and Dismiss bar.
    private static func inboxCard() throws -> some View {
        let center = InboxCenter.detached()
        center.showForTour(feed: DemoSeed.Inbox.feed(now: Date()))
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
