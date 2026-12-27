@testable import ChatUI
import ChatWire
import SwiftUI
import UIKit
import WatchtowerE2ETesting
import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The menu on a chat's title (#3691) on the phone's real screens: it comes with a late list and leaves the chat as it
/// is, the Watchman chat has one with the model only, the Inbox Tune chat has none.
@MainActor
final class ChatTitleMenuPhoneTests: WatchmanBranchHarness {
    private let list = ChatTitleMenuPhoneTests.list([ChatList.Project(id: 3, name: "acme-platform")])

    private static func list(_ projects: [ChatList.Project]) -> ChatList {
        ChatList(
            conversations: [ChatFixture.conversation(7, "Q3 roadmap summary", project: "acme-site")],
            projects: projects,
            models: [
                ChatList.Model(provider: "claude", model: "opus", displayName: "Claude", images: true, pdf: true),
                ChatList.Model(provider: "codex", model: "gpt-5.6-sol", displayName: "Codex", images: true, pdf: false)
            ]
        )
    }

    // MARK: - A screen in a window

    private struct Host<Root: View>: View {
        let root: Root
        var body: some View { NavigationStack { root } }
    }

    /// `env`: the environment the view runs in; nil: the demo's, for a view that takes nothing from it.
    private func open(_ view: some View, env: AppEnvironment? = nil, floor: TimeInterval = 0) async throws -> UIWindow {
        let scene = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        let animated = UIView.areAnimationsEnabled
        UIView.setAnimationsEnabled(false)
        let environment = try env ?? AppEnvironment(backend: .inMemoryDemo, defaults: makeDefaults())
        window.rootViewController = UIHostingController(rootView: view.environment(environment))
        window.makeKeyAndVisible()
        addTeardownBlock { @MainActor in
            window.isHidden = true
            window.rootViewController = nil
            UIView.setAnimationsEnabled(animated)
        }
        await settle(floor: floor)
        return window
    }

    private func turn(_ times: Int = 1) {
        for _ in 0..<times { RunLoop.main.run(until: Date().addingTimeInterval(0.01)) }
    }

    /// `floor`: a long feed's landing takes a second scroll; a screen without one only has to rest.
    private func settle(floor: TimeInterval = 0) async {
        var rest = FeedRest(floor: floor)
        repeat {
            turn()
            await Task.yield()
        } while !rest.isOver()
    }

    private func all<Found: UIView>(_ type: Found.Type, in view: UIView) -> [Found] {
        ((view as? Found).map { [$0] } ?? []) + view.subviews.flatMap { all(type, in: $0) }
    }

    private func item(_ window: UIWindow) throws -> UINavigationItem {
        try XCTUnwrap(all(UINavigationBar.self, in: window).first?.topItem, "a navigation bar")
    }

    /// The title's menu as UIKit would show it; nil: a plain title.
    private func menu(_ window: UIWindow) throws -> UIMenu? {
        try item(window).titleMenuProvider?([])
    }

    /// Every line of the menu, its submenus opened.
    private func lines(_ menu: UIMenu) -> [String] {
        menu.children.flatMap { child -> [String] in
            guard let sub = child as? UIMenu else { return [child.title] }
            return (sub.title.isEmpty ? [] : ["# " + sub.title]) + lines(sub)
        }
    }

    private func action(_ label: String, in menu: UIMenu) -> UIAction? {
        menu.children.lazy.compactMap { child in
            if let sub = child as? UIMenu { return self.action(label, in: sub) }
            return child.title == label ? child as? UIAction : nil
        }.first
    }

    // MARK: - The main chat

    private func mainScreen(_ center: ChatsCenter, _ route: ChatRoute) -> some View {
        center.setGate(ChatsGateModel(ChatFixture.inputs()))
        let shot = ChatsShot(center: center, heartbeat: ChatFixture.heartbeat(), route: .hostedRelay(macDeviceID: "mac"),
                             grant: ChatFixture.grant(chat: true))
        return Host(root: WatchtowerMobile.ChatConversationView(route: route, center: center, shot: shot))
    }

    private func deliverList(_ center: ChatsCenter, _ other: ChatList? = nil) {
        var snapshot = center.snapshot
        snapshot.list = other ?? list
        center.apply(snapshot)
    }

    func testLateListKeepsTheFieldAndFeed() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let messages = (Int64(1)...60).map { id in
            ChatFixture.message(id, "assistant", (1...(id.isMultiple(of: 3) ? 12 : 2)).map { "Line \($0) of \(id)." }.joined(separator: "\n\n"))
        }
        let names = messages.map { "m\($0.id)" }
        let screen = mainScreen(center, ChatRoute(id: 7))
        center.apply(ChatsSnapshot(feeds: [7: ChatFixture.entry(ChatFixture.feed(messages: messages))]))
        let window = try await open(screen, floor: 0.6)
        XCTAssertNil(try menu(window), "no list: a plain title")
        XCTAssertEqual(try item(window).title, "Q3 roadmap summary")

        let field = try XCTUnwrap(all(UITextView.self, in: window).first { $0.isEditable }, "the composer's field")
        XCTAssertTrue(field.becomeFirstResponder(), "typing in it")
        field.insertText("draft")
        await settle(floor: 0.6)
        let place = try XCTUnwrap(all(BottomUpScrollFinder.Probe.self, in: window).first?.place)
        let scroll = try XCTUnwrap(place.scroll)
        for _ in 0..<15 {
            scroll.contentOffset.y += 60
            turn(3)
            await Task.yield()
        }
        await settle(floor: 0.6)
        let before = try XCTUnwrap(place.topmost(among: Set(names), newest: "m60"))
        XCTAssertGreaterThan(scroll.contentOffset.y, 300, "the reader is above the end")

        deliverList(center)
        await settle(floor: 0.6)

        let shown = lines(try XCTUnwrap(try menu(window), "the title has a menu"))
        XCTAssertTrue(shown.contains("Only Codex"), "\(shown)")
        XCTAssertEqual(try item(window).title, "Q3 roadmap summary")
        XCTAssertTrue(all(UITextView.self, in: window).contains { $0 === field }, "the same field")
        XCTAssertEqual(field.text, "draft")
        XCTAssertTrue(field.isFirstResponder, "still typing in it")
        XCTAssertTrue(all(UIScrollView.self, in: window).contains { $0 === scroll }, "the same feed")
        let after = try XCTUnwrap(place.topmost(among: Set(names), newest: "m60"))
        XCTAssertEqual(after.name, before.name)
        XCTAssertEqual(after.hidden, before.hidden, accuracy: 2)
    }

    /// The Mac's projects change while a new chat is open: the added one is offered, and a picked one that went away is
    /// not picked any more. A list that is not there says nothing.
    func testANewListReplacesTheProjectsOfAnOpenChat() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let window = try await open(mainScreen(center, .new))
        deliverList(center)
        await settle()
        try XCTUnwrap(action("acme-platform", in: try XCTUnwrap(try menu(window)))).performWithSender(nil, target: nil)
        await settle()
        XCTAssertEqual(action("acme-platform", in: try XCTUnwrap(try menu(window)))?.state, .on)

        deliverList(center, Self.list([ChatList.Project(id: 4, name: "acme-docs")]))
        await settle()
        let shown = try XCTUnwrap(try menu(window))
        XCTAssertNil(action("acme-platform", in: shown), "\(lines(shown))")
        XCTAssertEqual(action("acme-docs", in: shown)?.state, .off, "\(lines(shown))")
        XCTAssertEqual(action("No project", in: shown)?.state, .on)

        var gone = center.snapshot
        gone.list = nil
        center.apply(gone)
        await settle()
        XCTAssertNotNil(action("acme-docs", in: try XCTUnwrap(try menu(window))), "no list changes nothing")
    }

    /// What the hub publishes when it could not read its chats: empty lists and an error, which is no list.
    private let failedList = ChatList(conversations: [], error: "read_failed")

    func testAFailedListKeepsTheProjectsAndThePick() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let window = try await open(mainScreen(center, .new))
        deliverList(center)
        await settle()
        try XCTUnwrap(action("acme-platform", in: try XCTUnwrap(try menu(window)))).performWithSender(nil, target: nil)
        await settle()

        deliverList(center, failedList)
        await settle()
        XCTAssertEqual(action("acme-platform", in: try XCTUnwrap(try menu(window)))?.state, .on)

        deliverList(center, Self.list([ChatList.Project(id: 4, name: "acme-docs")]))
        await settle()
        let shown = try XCTUnwrap(try menu(window))
        XCTAssertNil(action("acme-platform", in: shown), "\(lines(shown))")
        XCTAssertEqual(action("No project", in: shown)?.state, .on, "a good list without it still drops it")
    }

    func testAKeptProjectOutlivesAFailedList() {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        center.drafts.update(0) { $0.projectID = 3 }
        deliverList(center, failedList)
        let (_, composer) = center.conversation(.new)
        XCTAssertEqual(composer.projectID, 3)
        XCTAssertNil(composer.newChatChoices, "a failed list offers nothing")

        deliverList(center)
        XCTAssertEqual(center.conversation(.new).1.projectID, 3)
        deliverList(center, Self.list([ChatList.Project(id: 4, name: "acme-docs")]))
        XCTAssertNil(center.conversation(.new).1.projectID)
    }

    /// While a turn runs the models are there and cannot be pressed; a saved chat's project never can.
    func testARunningTurnTurnsTheModelsOff() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let messages = [ChatFixture.message(1, "user", "Hi")]
        let screen = mainScreen(center, ChatRoute(id: 7))
        center.apply(ChatsSnapshot(list: list))
        let window = try await open(screen)
        XCTAssertTrue(lines(try XCTUnwrap(try menu(window))).contains("acme-site"), "before its feed: the row's project")

        func show(_ lease: ChatFeed.Lease?) async {
            var snapshot = center.snapshot
            snapshot.feeds = [7: ChatFixture.entry(ChatFixture.feed(messages: messages, lease: lease))]
            center.apply(snapshot)
            await settle()
        }
        await show(ChatFeed.Lease(owner: "hub", turnID: "T"))
        let running = try XCTUnwrap(try menu(window))
        for label in ["Preferred + reserve · Auto model", "Only Codex", "opus", "No project"] {
            let line = try XCTUnwrap(action(label, in: running), "\(label) in \(lines(running))")
            XCTAssertTrue(line.attributes.contains(.disabled), label)
        }
        await show(nil)
        let idle = try XCTUnwrap(try menu(window))
        XCTAssertEqual(action("opus", in: idle)?.attributes.contains(.disabled), false)
        XCTAssertEqual(action("No project", in: idle)?.attributes.contains(.disabled), true)
    }

    /// The projects come with the list, so a new chat opened before it gets them too.
    func testALateListBringsTheProjectsToANewChat() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let window = try await open(mainScreen(center, .new))
        XCTAssertNil(try menu(window))
        deliverList(center)
        await settle()
        let shown = lines(try XCTUnwrap(try menu(window), "the title has a menu"))
        XCTAssertTrue(shown.contains("# Project") && shown.contains("acme-platform"), "\(shown)")
    }

    /// A choice made in the menu itself reaches the chat, and the menu marks it.
    func testAChoiceInTheMenuIsMarked() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let screen = mainScreen(center, .new)
        deliverList(center)
        let window = try await open(screen)
        for label in ["Only Codex", "acme-platform"] {
            let choice = try XCTUnwrap(action(label, in: try XCTUnwrap(try menu(window))), label)
            XCTAssertEqual(choice.state, .off, label)
            choice.performWithSender(nil, target: nil)
            await settle()
            XCTAssertEqual(action(label, in: try XCTUnwrap(try menu(window)))?.state, .on, label)
        }
    }

    /// The screen's own way out and back: the kept draft has the text, not the choices.
    func testLeavingTheScreenLosesTheChoice() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let screen = mainScreen(center, .new)
        deliverList(center)
        let left = try await open(screen)
        for label in ["Only Codex", "acme-platform"] {
            try XCTUnwrap(action(label, in: try XCTUnwrap(try menu(left))), label).performWithSender(nil, target: nil)
            await settle()
            XCTAssertEqual(action(label, in: try XCTUnwrap(try menu(left)))?.state, .on, label)
        }
        try XCTUnwrap(all(UITextView.self, in: left).first { $0.isEditable }, "the composer's field").insertText("Half a question")
        await settle()
        left.isHidden = true
        left.rootViewController = nil
        await settle()

        let next = try await open(mainScreen(center, .new))
        XCTAssertEqual(all(UITextView.self, in: next).first { $0.isEditable }?.text, "Half a question")
        let shown = try XCTUnwrap(try menu(next))
        for label in ["Preferred + reserve · Auto model", "No project"] {
            XCTAssertEqual(action(label, in: shown)?.state, .on, label)
        }
        for label in ["Only Codex", "acme-platform"] {
            XCTAssertEqual(action(label, in: shown)?.state, .off, label)
        }
    }

    // MARK: - The panes

    private static let inbox = InboxInputs(capability: "on", hubName: "Acme Mac", grants: .all, now: ChatFixture.now)

    /// The chat's record with the models it may run on.
    private var record: TuneFeed {
        TuneFeed(feed: Self.record().feed, running: false, stoppable: false, turnID: nil, startedBy: nil, proposals: [],
                 notice: nil, more: false, branches: true, routing: ChatRouting(mode: "auto"), models: list.models)
    }

    private func readAccessibility() {
        HostedStack.setAccessibilityAutomation(true)
        addTeardownBlock { @MainActor in HostedStack.setAccessibilityAutomation(false) }
    }

    /// The Watchman header's menu, opened, and the header's accessibility labels.
    private func openedHeader(_ window: UIWindow) async throws -> (lines: [String], labels: [String]) {
        let bar = try XCTUnwrap(all(UINavigationBar.self, in: window).first)
        // The bar may be redrawn and laid out a moment after the models are read.
        let found = { self.all(UIButton.self, in: bar).first { $0.menu != nil } }
        // The button has no label of its own: it lies over the two-line header, which another bar button would not.
        let headerFrame = { () -> CGRect? in
            guard let label = HostedStack.accessibilityLabels(in: bar).first(where: { $0.contains("#412") }) else { return nil }
            return HostedStack.accessibilityFrames(in: bar, labelled: label).first
        }
        // In screen coordinates, as the accessibility frames are.
        let screenArea = { (button: UIButton) in UIAccessibility.convertToScreenCoordinates(button.bounds, in: button) }
        // A wait that runs out fails on its own; the assertions below then say what was missing.
        try? await pollBounded({
            guard let button = found(), let header = headerFrame(), !header.isEmpty else { return false }
            return screenArea(button).contains(CGPoint(x: header.midX, y: header.midY))
        }, "the menu is laid over the header")
        let button = try XCTUnwrap(found(), "the header has a menu")
        let header = try XCTUnwrap(headerFrame(), "the header")
        let area = screenArea(button)
        XCTAssertFalse(header.isEmpty, "the header's frame \(header)")
        XCTAssertTrue(area.contains(CGPoint(x: header.midX, y: header.midY)), "the menu \(area) is on the header \(header)")
        button.sendActions(for: .menuActionTriggered)
        await settle()
        return (lines(try XCTUnwrap(button.menu)), HostedStack.accessibilityLabels(in: bar))
    }

    /// The Watchman pane under the header that `WatchmanChatView` draws: the menu is on the header itself.
    func testWatchmanTitleOffersTheModelOnly() async throws {
        readAccessibility()
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        deliverList(center)
        let session = try await openedWatchman(center, record)
        let pane = WatchmanChatView.pane(
            session, key: .init(sessionID: 412, targetID: 318), chats: center,
            inbox: InboxCenter(transport: FakeInboxHub().transport), shot: InboxTuneShot(gate: Self.inputs(), inbox: Self.inbox)
        ) { EmptyView() }
        let window = try await open(Host(root: Group { pane }.navigationBarTitleDisplayMode(.inline).toolbar {
            ToolbarItem(placement: .principal) {
                WatchmanTitleMenu(chat: session) { WatchmanScreenTitle(session: 412, title: "Fix login", since: nil) }
            }
        }))
        XCTAssertNil(try menu(window), "one menu, on the header")
        let (shown, labels) = try await openedHeader(window)
        XCTAssertTrue(shown.contains("Only Codex"), "\(shown)")
        XCTAssertFalse(shown.contains("# Project"), "\(shown)")
        XCTAssertTrue(labels.contains { $0.contains("#412") && $0.contains("Fix login") }, "\(labels)")
    }

    /// `WatchmanChatView` itself, on a linked hub: it starts its chat, the hub answers and publishes the chat's record,
    /// and the view's own header opens the model menu.
    func testWatchmanScreensHeaderOpensTheModelMenu() async throws {
        readAccessibility()
        let (env, session, transport) = try await linkedHub()
        let model = WatchmanSessionViewModel(
            sessionID: 412,
            link: .init(send: { _, _, _, _ in }, dismiss: { _ in }, withdraw: { _ in }, sendError: { _ in "" }, undelivered: { "" }),
            now: { ChatFixture.now },
            wait: { _ in try await sleepUntilCancelled() })
        model.receive(record: WatchmanSession(
            sessionID: 412, targetID: 318, armed: true, since: ChatFixture.now,
            goal: .init(targetID: 318, text: "Fix login", revision: 1, criteria: [])))
        let feedback = WatchmanFeedbackModel(
            link: .init(send: { _, _, _, _ in }, dismiss: { _ in }, sendError: { _ in "" }, undelivered: { "" }))
        let window = try await open(Host(root: WatchmanChatView(
            model: model, feedback: feedback, replica: env.workbenchReplica) { _ in }), env: env)

        let start = { try? session.store.pendingActions().first { $0.action.kind == .watchmanChatStart } }
        try await pollBounded({ start() != nil }, "watchman_chat_start sent")
        var echo = try XCTUnwrap(start()).action
        echo.status = .applied
        echo.result = ["conversation_id": .integer(Self.chat)]
        _ = try await session.outbox.applyEcho(echo)
        let feed = SliceRecord(kind: .tuneFeed, id: "\(Self.chat)", modifiedAt: ChatFixture.now, payload: Data(#"""
        {"feed":{"conversation":{"id":9,"title":"Goal","routing":{"mode":"auto"},"actual_provider":"","actual_model":"",
        "routing_reason":""},"messages":[],"has_more":false,"artifacts":[],"actions":[]},
        "running":false,"stoppable":false,"proposals":null,"more":false,"branches":true,"routing":{"mode":"auto"},
        "models":[{"provider":"claude","model":"opus","display_name":"Claude","images":true,"pdf":true},
        {"provider":"codex","model":"gpt-5.6-sol","display_name":"Codex","images":true,"pdf":false}]}
        """#.utf8))
        try await publish([CloudRecordFactory.record(for: feed)], transport, session)
        try await pollBounded({ session.chats.snapshot.tuneFeeds[Self.chat]?.models?.count == 2 }, "the chat's models read")
        await settle()

        let (shown, labels) = try await openedHeader(window)
        XCTAssertTrue(shown.contains("Only Codex"), "\(shown)")
        XCTAssertFalse(shown.contains("# Project"), "\(shown)")
        XCTAssertTrue(labels.contains { $0.contains("#412") }, "\(labels)")
    }

    /// A linked hub that is online and lets this phone use chat, in an environment that shows it.
    private func linkedHub() async throws -> (AppEnvironment, HubSession, InMemoryCloudTransport) {
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: try makeDefaults())
        let transport = InMemoryCloudTransport()
        let deviceID = TestE2E.deviceID.uuidString
        let session = try HubSession(
            transport: transport, replicaPath: try makeReplicaPath(), backend: .live, hubID: TestE2E.hubID.uuidString,
            linkedDevice: LinkedDevice(
                deviceID: deviceID, name: "Acme iPhone", model: "iPhone", appVersion: "1.0", scope: .private,
                userRecordName: "_owner-acme"),
            keys: try TestPhone.keys(), defaults: try makeDefaults(), recordingsDirectory: try makeRecordingsDirectory())
        closeAtTeardown(session)
        env.add(session)
        env.activate(session.hubID)
        await session.waitForBoot()
        let now = Date(timeIntervalSince1970: Date().timeIntervalSince1970.rounded(.down))
        let beat = HeartbeatPayload(
            updatedAt: now, appVersion: "1", hubID: session.hubID, macName: "Acme Mac", flavor: .default,
            lastPublishAt: now, lastRelayAt: now, relayBacklog: 0, accounts: [], enabledAt: now, ownerUser: "",
            sharing: .none, capabilities: HeartbeatCapabilities(chat: "on"))
        let grant = DeviceGrant(
            deviceID: deviceID, hubID: session.hubID, name: "Acme iPhone", scope: .private, linked: true, linkedAt: now,
            typingAllowed: true, startSessionsAllowed: true, chatAllowed: true, decidedAt: now)
        try await publish([
            CloudRecordFactory.record(for: beat, modifiedAt: now), CloudRecordFactory.record(for: grant, modifiedAt: now)
        ], transport, session)
        try await pollBounded({
            env.workbenchReplica.snapshot.heartbeat != nil && env.workbenchReplica.snapshot.grant(for: deviceID) != nil
        }, "the hub's heartbeat and grant read")
        return (env, session, transport)
    }

    /// The hub writes `records` and the phone pulls them.
    private func publish(_ records: [CloudRecord], _ transport: InMemoryCloudTransport, _ session: HubSession) async throws {
        try await transport.save(try records.map { try TestE2E.sealedDataRecord($0, seq: TestPhone.nextSeqBlock()) })
        await session.refresh(.pull)
    }

    /// A chat that is not there yet, or that is shut, has the header and no menu.
    func testWatchmanTitleIsPlainWithoutAChat() async throws {
        let window = try await open(Host(root: Color.clear.navigationBarTitleDisplayMode(.inline).toolbar {
            ToolbarItem(placement: .principal) {
                WatchmanTitleMenu(chat: nil) { WatchmanScreenTitle(session: 412, title: "Fix login", since: nil) }
            }
        }))
        let bar = try XCTUnwrap(all(UINavigationBar.self, in: window).first)
        XCTAssertNil(all(UIButton.self, in: bar).lazy.compactMap(\.menu).first)
    }

    func testTuneChatHasPlainTitle() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        deliverList(center)
        let session = try await openedTune(center, record)
        let window = try await open(InboxTuneSheet(
            session: session, chats: center, inbox: InboxCenter(transport: FakeInboxHub().transport),
            shot: InboxTuneShot(gate: Self.tuneInputs, inbox: Self.inbox)))
        XCTAssertEqual(try item(window).title, TuneText.title)
        XCTAssertNil(try menu(window), "the models are there, and the title is still plain")
    }
}
