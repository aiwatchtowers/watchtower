@testable import ChatUI
import ChatWire
import SwiftUI
import UIKit
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The menu on a chat's title (#3691) on the phone's real screens: it comes with a late list and leaves the chat as it
/// is, the Watchman chat has one with the model only, the Inbox Tune chat has none.
@MainActor
final class ChatTitleMenuPhoneTests: WatchmanBranchHarness {
    private let list = ChatList(
        conversations: [ChatFixture.conversation(7, "Q3 roadmap summary")],
        projects: [ChatList.Project(id: 3, name: "acme-platform")],
        models: [
            ChatList.Model(provider: "claude", model: "opus", displayName: "Claude", images: true, pdf: true),
            ChatList.Model(provider: "codex", model: "gpt-5.6-sol", displayName: "Codex", images: true, pdf: false)
        ]
    )

    // MARK: - A screen in a window

    private struct Host<Root: View>: View {
        let root: Root
        var body: some View { NavigationStack { root } }
    }

    private func open(_ view: some View) async throws -> UIWindow {
        let scene = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        let animated = UIView.areAnimationsEnabled
        UIView.setAnimationsEnabled(false)
        window.rootViewController = UIHostingController(
            rootView: view.environment(AppEnvironment(backend: .inMemoryDemo, defaults: try makeDefaults())))
        window.makeKeyAndVisible()
        addTeardownBlock { @MainActor in
            window.isHidden = true
            window.rootViewController = nil
            UIView.setAnimationsEnabled(animated)
        }
        await settle()
        return window
    }

    private func turn(_ times: Int = 1) {
        for _ in 0..<times { RunLoop.main.run(until: Date().addingTimeInterval(0.01)) }
    }

    private func settle() async {
        var rest = FeedRest(floor: 0.6)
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

    private func deliverList(_ center: ChatsCenter) {
        var snapshot = center.snapshot
        snapshot.list = list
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
        let window = try await open(screen)
        XCTAssertNil(try menu(window), "no list: a plain title")
        XCTAssertEqual(try item(window).title, "Q3 roadmap summary")

        let field = try XCTUnwrap(all(UITextView.self, in: window).first { $0.isEditable }, "the composer's field")
        field.insertText("draft")
        await settle()
        let place = try XCTUnwrap(all(BottomUpScrollFinder.Probe.self, in: window).first?.place)
        let scroll = try XCTUnwrap(place.scroll)
        for _ in 0..<15 {
            scroll.contentOffset.y += 60
            turn(3)
            await Task.yield()
        }
        await settle()
        let before = try XCTUnwrap(place.topmost(among: Set(names), newest: "m60"))
        XCTAssertGreaterThan(scroll.contentOffset.y, 300, "the reader is above the end")

        deliverList(center)
        await settle()

        let shown = lines(try XCTUnwrap(try menu(window), "the title has a menu"))
        XCTAssertTrue(shown.contains("Only Codex"), "\(shown)")
        XCTAssertEqual(try item(window).title, "Q3 roadmap summary")
        XCTAssertTrue(all(UITextView.self, in: window).contains { $0 === field }, "the same field")
        XCTAssertEqual(field.text, "draft")
        XCTAssertTrue(all(UIScrollView.self, in: window).contains { $0 === scroll }, "the same feed")
        let after = try XCTUnwrap(place.topmost(among: Set(names), newest: "m60"))
        XCTAssertEqual(after.name, before.name)
        XCTAssertEqual(after.hidden, before.hidden, accuracy: 2)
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
    func testLeavingTheScreenLosesTheChoice() throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        deliverList(center)
        let (_, left) = center.conversation(.new)
        let routing = center.routing(left)
        XCTAssertTrue(routing.pickIfOffered(try XCTUnwrap(routing.menu.flatMap(\.items).first { $0.pick == .provider("codex") })))
        XCTAssertTrue(left.pickProjectIfOffered(3))
        left.draft = "Half a question"
        center.keepDraft(0, text: left.draft, quotes: left.quotes, clientKey: left.keptDraft.clientKey)

        let (_, next) = center.conversation(.new)
        XCTAssertEqual(next.draft, "Half a question")
        XCTAssertTrue(center.routing(next).automatic)
        XCTAssertNil(next.projectID)
    }

    // MARK: - The panes

    private static let inbox = InboxInputs(capability: "on", hubName: "Acme Mac", grants: .all, now: ChatFixture.now)

    /// The chat's record with the models it may run on.
    private var record: TuneFeed {
        TuneFeed(feed: Self.record().feed, running: false, stoppable: false, turnID: nil, startedBy: nil, proposals: [],
                 notice: nil, more: false, branches: true, routing: ChatRouting(mode: "auto"), models: list.models)
    }

    /// The Watchman pane under a title that an outer view sets, as `WatchmanChatView` has it.
    func testWatchmanTitleOffersTheModelOnly() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        deliverList(center)
        let session = try await openedWatchman(center, record)
        let pane = WatchmanChatView.pane(
            session, key: .init(sessionID: 412, targetID: 318), chats: center,
            inbox: InboxCenter(transport: FakeInboxHub().transport), shot: InboxTuneShot(gate: Self.inputs(), inbox: Self.inbox)
        ) { EmptyView() }
        let window = try await open(Host(root: Group { pane }.navigationTitle("#412 Fix login").navigationBarTitleDisplayMode(.inline)))
        XCTAssertEqual(try item(window).title, "#412 Fix login")
        let shown = lines(try XCTUnwrap(try menu(window), "the title has a menu"))
        XCTAssertTrue(shown.contains("Only Codex"), "\(shown)")
        XCTAssertFalse(shown.contains("# Project"), "\(shown)")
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
