import ChatWire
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

    // MARK: - Inbox and Chats (Task 2)

    static let inner = CGSize(width: 951, height: 669)
    static let innerPortrait = CGSize(width: 669, height: 951)
    static let phone = CGSize(width: 402, height: 874)
    static let outer = CGSize(width: 466, height: 874)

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

    /// An open Inbox card stays open through a fold and a turn to portrait.
    func testFoldKeepsInboxCard() async throws {
        let (root, host) = try await hosted(InboxTabView(), size: Self.phone)
        defer { host.close() }
        let route = try await Self.firstCard(root.env, test: self)
        let navigation = root.env.navigation
        navigation.inboxPath = NavigationPath([route])
        // The card's screen is marked by its own first line: a card's screen need not show its title.
        var marker: String?
        try await Self.turn(host, "the card is open") {
            marker = Self.detailTopLabels(host).first { $0 != "Back" && !$0.contains("scroll bar") }
            return marker != nil
        }
        let line = try XCTUnwrap(marker)
        for size in [Self.inner, Self.innerPortrait] {
            host.resize(to: size)
            try await Self.turn(host, "the card (\(line)) is still open at \(size)") { Self.detailTopLabels(host).contains(line) }
            XCTAssertEqual(navigation.inboxPath.count, 1, "\(size)")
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
    func testFoldScrollsListToOpenedRow() async throws {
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
        // On the phone the row takes the window less the screen's own side margins, uncapped.
        let margins = Self.phone.width - width
        XCTAssertTrue((0..<60).contains(margins), "the phone's composer row spans the window less its margins: \(width)")
        host.resize(to: Self.inner)
        try await Self.turn(host, "the composer row is capped at 560") {
            width = Self.composerRowWidth(host)
            return width > 0 && width <= PhoneMetrics.readableColumn
        }
        XCTAssertEqual(width, PhoneMetrics.readableColumn - margins, accuracy: 1, "the readable column less the same margins")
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

    /// The Inbox list's filter stays through a fold (review focus 5): the list in the new column is filtered.
    func testFoldKeepsInboxSearch() async throws {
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
        guard showsChat(host), let view = detailTop(host)?.viewIfLoaded else { return 0 }
        let elements = accessibilityElements(in: view)
        func frame(_ label: String) -> CGRect? { elements.first { $0.accessibilityLabel == label }?.accessibilityFrame }
        guard let add = frame("Add"), let send = frame("Send") else { return 0 }
        return send.maxX - add.minX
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
