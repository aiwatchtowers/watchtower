import ChatWire
import SwiftUI
import UIKit
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The Watchman chat's own screen (watchman manager spec 6.1, D35): the session's screen has the goal card, the row to
/// the chat and the journal; the chat has the goal in one line and starts when it opens.
@MainActor
final class WatchmanChatScreenTests: XCTestCase {
    private static let chat: Int64 = 9
    private static let goalLine = "watchman.goalLine"
    private static let goal = "Users can export and re-import all app settings as one file, on every Mac they have"
    private static let decision = WatchmanSession.Decision(
        itemID: 12, messageID: 9001, sessionID: 24, question: "Keep the v1 reader?", choice: "Keep it")

    override func setUp() {
        super.setUp()
        HostedStack.setAccessibilityAutomation(true)
    }

    override func tearDown() {
        HostedStack.setAccessibilityAutomation(false)
        super.tearDown()
    }

    // MARK: - On a linked hub

    /// The session's screen over a linked hub, at a phone's size.
    private struct Opened {
        let hub: LinkedChatHub
        let model: WatchmanSessionViewModel
        let host: HostedStack

        @MainActor var labels: [String] { HostedStack.accessibilityLabels(in: host.window) }
        @MainActor var identifiers: [String] { HostedStack.accessibilityIdentifiers(in: host.window) }
        @MainActor var depth: Int { host.navigationController?.viewControllers.count ?? 0 }
        @MainActor var field: UITextView? {
            WatchmanChatScreenTests.views(UITextView.self, in: host.window).first { $0.isEditable }
        }
        @MainActor var fieldFrame: CGRect? { field.map { $0.convert($0.bounds, to: nil) } }
    }

    private static func record(armed: Bool = true) -> WatchmanSession {
        WatchmanSession(
            sessionID: 412, targetID: 318, armed: armed, since: armed ? Date() : nil,
            goal: .init(targetID: 318, text: goal, revision: 1, criteria: []))
    }

    private func opened(size: CGSize = DuoLayoutTests.phone) async throws -> Opened {
        let hub = try await linkedChatHub()
        let model = WatchmanSessionViewModel(
            sessionID: 412,
            link: .init(send: { _, _, _, _ in }, dismiss: { _ in }, withdraw: { _ in }, sendError: { _ in "" }, undelivered: { "" }),
            now: { Date() },
            wait: { _ in try await sleepUntilCancelled() })
        model.receive(record: Self.record())
        let demo = try AppEnvironment(backend: .inMemoryDemo, defaults: makeDefaults())
        let linking = try AppRoot.demo(demo, defaults: makeDefaults()).linking
        let host = HostedStack(NavigationStack {
            SessionScreenContent(
                model: model, replica: hub.env.workbenchReplica, store: hub.env.store, requester: hub.env.chatRequests)
        }, env: hub.env, linking: linking, size: size)
        addTeardownBlock { @MainActor in host.close() }
        return Opened(hub: hub, model: model, host: host)
    }

    /// Taps the row and answers the chat's start; `feed`: the chat's record as the Mac publishes it.
    private func openChat(_ screen: Opened, feed: [String: Any]? = nil) async throws {
        try await screen.host.settle { WorkbenchHostedDemo.activate(WatchmanPhoneText.chatWithWatchman) }
        try await screen.host.settle { screen.identifiers.contains(Self.goalLine) && screen.hub.chatStart() != nil }
        try await screen.hub.answer(try XCTUnwrap(screen.hub.chatStart()), chat: Self.chat)
        let payload = try JSONSerialization.data(withJSONObject: feed ?? Self.feed(messages: []))
        try await screen.hub.publish([
            CloudRecordFactory.record(for: SliceRecord(kind: .tuneFeed, id: "\(Self.chat)", modifiedAt: Date(), payload: payload))
        ])
        try await pollBounded({ screen.hub.session.chats.snapshot.tuneFeeds[Self.chat] != nil }, "the chat's record read")
        try await screen.host.settle { screen.field != nil }
    }

    private static func feed(messages: [[String: Any]], proposals: [[String: Any]] = [], notice: String = "") -> [String: Any] {
        [
            "feed": [
                "conversation": [
                    "id": chat, "title": "Goal", "routing": ["mode": "auto"], "actual_provider": "", "actual_model": "",
                    "routing_reason": ""
                ],
                "messages": messages, "has_more": false, "artifacts": [], "actions": []
            ],
            "running": false, "stoppable": false, "proposals": proposals, "notice": notice, "more": false, "branches": true
        ]
    }

    func testSessionScreenShowsCardRowAndJournal() async throws {
        let screen = try await opened()
        try await screen.host.settle { screen.labels.contains(WatchmanPhoneText.chatWithWatchman) }
        let frame = { (wanted: (String) -> Bool) in
            HostedStack.labelledFrames(in: screen.host.window).first { wanted($0.label) }?.frame
        }
        let card = try XCTUnwrap(frame { $0.contains(Self.goal) }, "the goal card: \(screen.labels)")
        let row = try XCTUnwrap(frame { $0 == WatchmanPhoneText.chatWithWatchman })
        let journal = try XCTUnwrap(frame { $0 == WatchmanPhoneText.latestInJournal }, "\(screen.labels)")
        XCTAssertLessThanOrEqual(card.maxY, row.minY)
        XCTAssertLessThanOrEqual(row.maxY, journal.minY)
        XCTAssertGreaterThanOrEqual(row.height, PhoneMetrics.minTouch)
        XCTAssertTrue(screen.labels.contains(WatchmanPhoneText.journalUnavailable), "the journal's lines: \(screen.labels)")
        XCTAssertNil(screen.field, "no message field on the session's screen")
        XCTAssertFalse(screen.labels.contains(WatchmanPhoneText.chatHint), "the hint is the chat's")
    }

    func testRowOpensTheChatAndTheSessionScreenStartsNone() async throws {
        let screen = try await opened()
        try await screen.host.settle { screen.labels.contains { $0.contains(Self.goal) } }
        XCTAssertFalse(screen.host.pump { screen.hub.chatStart() != nil }, "no chat from the session's screen")
        XCTAssertEqual(screen.depth, 1)
        try await openChat(screen)
        XCTAssertEqual(screen.depth, 2, "the chat over the session's screen")
        XCTAssertFalse(screen.labels.contains(WatchmanPhoneText.latestInJournal), "\(screen.labels)")
        XCTAssertTrue(screen.labels.contains(WatchmanPhoneText.chatHint), "\(screen.labels)")
        let screenOnTop = AlertDestination.session(hubID: screen.hub.session.hubID, sessionID: 412)
        XCTAssertEqual(screen.hub.env.navigation.sessionScreenOnTop, screenOnTop, "the chat is the session's screen too")

        screen.host.navigationController?.popViewController(animated: false)
        try await screen.host.settle { screen.depth == 1 && screen.labels.contains(WatchmanPhoneText.latestInJournal) }
        XCTAssertTrue(screen.hub.env.navigation.localPushes.isEmpty, "Back forgets the push")
        XCTAssertEqual(screen.hub.env.navigation.sessionScreenOnTop, screenOnTop)
    }

    /// A message the Mac took waits in the open chat with its lines; back on the session's screen its return is told.
    func testAWaitingMessageShowsInTheChatAndItsReturnOnTheSessionScreen() async throws {
        let screen = try await opened()
        try await screen.host.settle { screen.labels.contains(WatchmanPhoneText.chatWithWatchman) }
        let phone = try XCTUnwrap(screen.hub.session.chats.taken.deviceID, "the session names this phone")
        var late = Self.messages[0]
        late["read_only"] = true
        late["pick_dropped"] = true
        let taken: (String) -> [String: Any] = { error in
            ["turn_id": "hub-key-1", "text": "And the import screen", "created_at": 1_764_496_900, "started_by": phone, "error": error]
        }
        var feed = Self.feed(messages: [late])
        feed["running"] = true
        feed["checking"] = true
        feed["taken"] = [taken("")]
        try await openChat(screen, feed: feed)
        let shows = { (text: String) in screen.labels.contains { $0.contains(text) } }
        // The waiting bubble and the chat's own rows come one after the other.
        let ownText = try XCTUnwrap(late["text"] as? String)
        try await screen.host.settle { shows("And the import screen") && shows(ownText) }
        let expected = [WatchmanPhoneText.takeBack, WatchmanPhoneText.finishingCheck, WatchmanPhoneText.onlyRead, WatchmanPhoneText.pickDropped]
        for text in expected { XCTAssertTrue(shows(text), "\(text) in \(screen.labels)") }

        screen.host.navigationController?.popViewController(animated: false)
        // The chat's `onDisappear` may come after the session's screen is drawn, and a return that finds the chat still
        // shown is told there, never on the session's screen.
        let chats = screen.hub.session.chats
        try await screen.host.settle {
            screen.depth == 1 && screen.labels.contains(WatchmanPhoneText.latestInJournal) && !chats.isTuneChatShown(Self.chat)
        }
        XCTAssertFalse(shows(WatchmanPhoneText.messageReturned))
        feed["taken"] = [taken("goal reached")]
        feed["running"] = false
        let payload = try JSONSerialization.data(withJSONObject: feed)
        try await screen.hub.publish([
            CloudRecordFactory.record(for: SliceRecord(
                kind: .tuneFeed, id: "\(Self.chat)", modifiedAt: Date().addingTimeInterval(1), payload: payload))
        ])
        try await pollBounded({ chats.taken.returnedLine(session: 412) != nil }, "the return read from the replica")
        try await screen.host.settle { shows(WatchmanPhoneText.messageReturned) }
        let draft = chats.drafts.draft(Self.chat)
        XCTAssertEqual(draft.text, "And the import screen")
        XCTAssertEqual(draft.notice, "Watchman couldn't start this message: goal reached.")
        try await screen.host.settle { WorkbenchHostedDemo.activate(WatchmanPhoneText.dismiss) }
        try await screen.host.settle { !shows(WatchmanPhoneText.messageReturned) }
    }

    /// The lines over the session's screen, drawn before its chat is known and by nothing else since: the chat's start
    /// and a return reach them on their own.
    func testAReturnReachesTheLinesDrawnBeforeTheChatWasKnown() async throws {
        let screen = try await opened()
        let chats = screen.hub.session.chats
        let phone = try XCTUnwrap(chats.taken.deviceID)
        let linking = try AppRoot.demo(try AppEnvironment(backend: .inMemoryDemo, defaults: makeDefaults()), defaults: makeDefaults()).linking
        let host = HostedStack(
            WatchmanLines(model: screen.model, feedback: screen.hub.env.watchmanSessions.feedback, taken: chats.taken) { _ in },
            env: screen.hub.env, linking: linking)
        defer { host.close() }
        let shows = { HostedStack.accessibilityLabels(in: host.window).contains(WatchmanPhoneText.messageReturned) }
        XCTAssertFalse(host.pump(until: shows))

        chats.taken.remember(session: 412, conversation: Self.chat)
        var feed = Self.feed(messages: [])
        feed["taken"] = [
            ["turn_id": "hub-key-1", "text": "And the import screen", "created_at": 1_764_496_900, "started_by": phone, "error": "goal reached"]
        ]
        var next = chats.snapshot
        next.tuneFeeds[Self.chat] = try TuneFeed.decode(payload: JSONSerialization.data(withJSONObject: feed))
        chats.apply(next)
        XCTAssertEqual(chats.taken.returnedLine(session: 412), WatchmanPhoneText.messageReturned)
        try await host.settle { shows() }
    }

    // MARK: - The header and the keyboard

    /// Raises a keyboard that leaves the chat the height an iPhone of `size` leaves it: the simulator's own bars are
    /// taller than that phone's.
    private func raiseKeyboard(_ screen: Opened, size: CGSize, top: CGFloat, keyboard: CGFloat) async throws {
        let bar = try XCTUnwrap(Self.views(UINavigationBar.self, in: screen.host.window).first)
        let content = size.height - top - keyboard
        let root = try XCTUnwrap(screen.host.window.rootViewController)
        let wanted = size.height - bar.convert(bar.bounds, to: nil).maxY - content
        root.additionalSafeAreaInsets.bottom = wanted - screen.host.window.safeAreaInsets.bottom
        let edge = size.height - wanted
        let isAbove = { () -> Bool in
            guard let field = screen.fieldFrame else { return false }
            return field.maxY <= edge + 1 && field.maxY > edge - 2 * PhoneMetrics.minTouch
        }
        XCTAssertTrue(screen.host.pump(until: isAbove), "the field over a keyboard at \(edge): \(String(describing: screen.fieldFrame))")
    }

    /// Only the goal's 44 pt line is between the bar and the feed, with a long goal and the keyboard open.
    func testHeaderIsOneLineWithTheKeyboardOpen() async throws {
        let size = CGSize(width: 375, height: 667)
        let screen = try await opened(size: size)
        try await openChat(screen, feed: Self.feed(messages: Self.messages))
        try await raiseKeyboard(screen, size: size, top: 64, keyboard: 260)
        let line = try XCTUnwrap(HostedStack.accessibilityFrame(identified: Self.goalLine, in: screen.host.window))
        XCTAssertEqual(line.height, PhoneMetrics.minTouch, accuracy: 0.5)
        XCTAssertEqual(line.width, size.width, accuracy: 0.5)
        let feed = try XCTUnwrap(Self.scrolls(in: screen.host.window).first)
        XCTAssertEqual(feed.minY, line.maxY, accuracy: 0.5, "the feed starts under the line")
        XCTAssertGreaterThan(feed.height, PhoneMetrics.minTouch, "the feed can be read")
        XCTAssertEqual(screen.labels.filter { $0.contains(Self.goal) }.count, 1, "no goal card: \(screen.labels)")
    }

    /// Two Approve cards and a notice at the two smallest sizes: every part keeps its own place.
    func testNothingAboveTheFeedOverlapsWithTheKeyboardOpen() async throws {
        let notice = "Your Mac could not save the end of this reply"
        for (size, keyboard) in [(CGSize(width: 375, height: 667), CGFloat(260)), (CGSize(width: 320, height: 568), 253)] {
            let screen = try await opened(size: size)
            try await openChat(screen, feed: Self.feed(
                messages: Self.messages, proposals: try [Self.proposal(1), Self.proposal(2)], notice: notice))
            try await screen.host.settle { screen.labels.contains(notice) }
            try await raiseKeyboard(screen, size: size, top: 64, keyboard: keyboard)
            let window = screen.host.window
            let bar = try XCTUnwrap(Self.views(UINavigationBar.self, in: window).first)
            let line = try XCTUnwrap(HostedStack.accessibilityFrame(identified: Self.goalLine, in: window))
            XCTAssertEqual(line.minY, bar.convert(bar.bounds, to: nil).maxY, accuracy: 1, "\(size): the line starts at the bar")
            let scrolls = Self.scrolls(in: window)
            XCTAssertEqual(scrolls.count, 2, "\(size): the feed and the cards: \(scrolls)")
            let said = try XCTUnwrap(HostedStack.accessibilityFrame(labelled: notice, in: window))
            let field = try XCTUnwrap(screen.fieldFrame)
            let parts = [line] + scrolls.prefix(1) + [said] + scrolls.dropFirst() + [field]
            for (above, below) in zip(parts, parts.dropFirst()) {
                XCTAssertLessThanOrEqual(above.maxY, below.minY + 0.5, "\(size): \(parts)")
            }
            XCTAssertGreaterThan(scrolls.last?.height ?? 0, 0, "\(size): the cards can be reached")
            screen.host.close()
        }
    }

    private static let messages: [[String: Any]] = (1...8).map { id in
        let text = "Message \(id) about the settings file"
        return [
            "id": id, "role": id.isMultiple(of: 2) ? "assistant" : "user", "text": text, "text_cut": false,
            "status": "complete", "created_at": 1_764_496_800 + id, "siblings": ["index": 1, "count": 1],
            "attachments": [], "steps": [],
            "parts": [["kind": "text", "payload": ["text": text, "text_cut": false], "fallback": ["text": text, "actions": []]]]
        ]
    }

    /// A pending proposal with the card the Mac's fixture carries, under its own number.
    private static func proposal(_ id: Int) throws -> [String: Any] {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let url = root.appendingPathComponent("WatchtowerKit/Tests/Fixtures/chat/tune.json")
        let fixture = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(contentsOf: url)) as? [String: Any])
        let feed = try XCTUnwrap(fixture["tune_feed"] as? [String: Any])
        var proposal = try XCTUnwrap((feed["proposals"] as? [[String: Any]])?.first)
        var card = try XCTUnwrap(JSONSerialization.jsonObject(
            with: Data(try XCTUnwrap(proposal["card"] as? String).utf8)) as? [String: Any])
        card["id"] = "a\(id)"
        proposal["action_id"] = id
        proposal["card"] = String(bytes: try JSONSerialization.data(withJSONObject: card), encoding: .utf8)
        return proposal
    }

    /// The frames of the screen's scroll views, from the top; a text field's own is not one.
    private static func scrolls(in window: UIWindow) -> [CGRect] {
        views(UIScrollView.self, in: window)
            .filter { !($0 is UITextView) && $0.window != nil && $0.bounds.width >= window.bounds.width * 0.8 }
            .map { $0.convert($0.bounds, to: nil) }
            .sorted { $0.minY < $1.minY }
    }

    fileprivate static func views<Found: UIView>(_ type: Found.Type, in view: UIView) -> [Found] {
        ((view as? Found).map { [$0] } ?? []) + view.subviews.flatMap { views(type, in: $0) }
    }

    // MARK: - Taken back

    /// The session taken back while its chat is open: the chat closes to the session's screen, which shows the
    /// workchat, and what was typed is kept. A record gone for a moment closes nothing.
    func testTakenBackClosesTheChatAndKeepsTheDraft() async throws {
        let screen = try await opened()
        try await openChat(screen)
        DuoFoldStateTests.type("half a thought", into: try XCTUnwrap(screen.field))
        try await screen.host.settle { screen.field?.text == "half a thought" }

        screen.model.receive(record: nil)
        XCTAssertFalse(screen.host.pump { screen.depth != 2 }, "a record gone for a moment keeps the chat")
        XCTAssertTrue(screen.labels.contains { $0.contains(Self.goal) }, "and its goal line: \(screen.labels)")

        screen.model.receive(record: Self.record(armed: false))
        try await screen.host.settle { screen.depth == 1 }
        XCTAssertEqual(screen.model.screen, .workchat)
        XCTAssertTrue(screen.hub.env.navigation.localPushes.isEmpty)
        XCTAssertEqual(screen.hub.session.chats.drafts.draft(Self.chat).text, "half a thought")
        XCTAssertEqual(
            try screen.hub.session.store.pendingActions().filter { $0.action.kind == .watchmanChatStart }.count, 0,
            "no new chat for a session taken back")
    }

    // MARK: - In the app's own tabs

    private static let sessionKey = LocalPushKey(tab: .workbench, slot: "session-24-watchman", scope: "d0")
    private static let chatDetailKey = LocalPushKey(tab: .workbench, slot: "session-24-watchman", scope: sessionKey.slot)

    /// The demo's session 24, which Watchman has, on the Workbench tab.
    private func workbench() async throws -> (AppRoot, HostedStack) {
        let root = try await WorkbenchHostedDemo.root(self)
        let navigation = root.env.navigation
        navigation.tab = .workbench
        navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.session(24)]
        let host = HostedStack(RootTabView(), env: root.env, linking: root.linking, size: DuoLayoutTests.phone)
        addTeardownBlock { @MainActor in host.close() }
        return (root, host)
    }

    private func openChat(_ root: AppRoot, _ host: HostedStack) async throws {
        try await DuoLayoutTests.turn(host, "the row to the chat") { WorkbenchHostedDemo.activate(WatchmanPhoneText.chatWithWatchman) }
        try await DuoLayoutTests.turn(host, "the chat") { Self.showsChat(host) }
        XCTAssertEqual(root.env.navigation.localPush(Self.sessionKey, as: WatchmanRoute.self).wrappedValue, .chat)
    }

    private static func showsChat(_ host: HostedStack) -> Bool {
        HostedStack.accessibilityIdentifiers(in: host.window).contains(goalLine)
    }

    /// Progress opened from the chat's menu lies over the chat: Back returns to it.
    func testDetailFromTheChatGoesBackToTheChat() async throws {
        let (root, host) = try await workbench()
        try await openChat(root, host)
        let navigation = root.env.navigation
        navigation.setLocalPush(WatchmanRoute.progress, for: Self.chatDetailKey)
        try await DuoLayoutTests.turn(host, "Progress over the chat") {
            !Self.showsChat(host) && DuoLayoutTests.leadingStack(host)?.viewControllers.count == 5
        }
        DuoLayoutTests.leadingStack(host)?.popViewController(animated: false)
        // The chat is on screen a moment before SwiftUI clears the binding of the screen that went.
        try await DuoLayoutTests.turn(host, "Back to the chat") { Self.showsChat(host) && navigation.localPushes.count == 1 }
        XCTAssertEqual(Set(navigation.localPushes.keys), [Self.sessionKey])
    }

    /// "In chat" on a decision opens the chat from the session's screen, and goes back to it from the chat's own.
    func testInChatFromAnyScreenOpensTheChat() async throws {
        let (root, host) = try await workbench()
        let navigation = root.env.navigation
        root.env.watchmanSessions.receive(.init(records: [24: WatchmanSession(
            sessionID: 24, targetID: 440, armed: true, since: Date(),
            goal: .init(targetID: 440, text: Self.goal, revision: 1, criteria: [], decisions: [Self.decision]))], rows: []))
        for key in [Self.sessionKey, Self.chatDetailKey] {
            navigation.setLocalPush(WatchmanRoute.decision(12), for: key)
            try await DuoLayoutTests.turn(host, "\(key.slot): the decision") {
                HostedStack.accessibilityLabels(in: host.window).contains { $0.contains(Self.decision.question) }
            }
            try await DuoLayoutTests.turn(host, "\(key.slot): In chat") { WorkbenchHostedDemo.activate(WatchmanPhoneText.inChat) }
            try await DuoLayoutTests.turn(host, "\(key.slot): the chat") { Self.showsChat(host) }
            XCTAssertEqual(navigation.localPush(Self.sessionKey, as: WatchmanRoute.self).wrappedValue, .chat)
            XCTAssertNil(navigation.localPushes[Self.chatDetailKey])
        }
    }

    /// The goal line opens the goal's sheet.
    func testTheGoalLineOpensTheGoal() async throws {
        let (root, host) = try await workbench()
        try await openChat(root, host)
        try await DuoLayoutTests.turn(host, "the goal's sheet") {
            let labels = HostedStack.accessibilityLabels(in: host.window)
            if let line = labels.first(where: { $0.hasPrefix(WatchmanPhoneText.goal + ", ") }) { _ = WorkbenchHostedDemo.activate(line) }
            guard case .watchmanGoal? = root.env.navigation.sheet[.workbench] else { return false }
            return true
        }
        XCTAssertEqual(root.env.watchmanSessions.model(sessionID: 24).form?.purpose, .goal)
    }

    func testAFoldKeepsTheChatOpen() async throws {
        let (root, host) = try await workbench()
        try await openChat(root, host)
        host.resize(to: DuoLayoutTests.inner)
        try await DuoLayoutTests.turn(host, "the chat on the inner display") {
            root.env.navigation.columnMode == .columns && Self.showsChat(host)
        }
        host.resize(to: DuoLayoutTests.phone)
        try await DuoLayoutTests.turn(host, "the chat on the outer display") {
            root.env.navigation.columnMode == .stack && Self.showsChat(host)
        }
        XCTAssertEqual(root.env.navigation.localPush(Self.sessionKey, as: WatchmanRoute.self).wrappedValue, .chat)
    }

    /// Close Session… chosen in the chat: once the tower closed it, the phone is back at the workbench, with neither
    /// of the session's two screens left.
    func testACloseFromTheChatGoesBackToTheWorkbench() async throws {
        let (root, host) = try await workbench()
        try await openChat(root, host)
        let starter = root.env.sessionStarts
        _ = try await starter.close(sessionID: 24, stop: true, listWorkbenchID: nil)
        var echo = ActionRequestPayload(
            id: try XCTUnwrap(starter.closeAttempts[24]?.actionID), kind: .sessionClose, entityID: "24", params: [:], createdAt: Date())
        echo.status = .applied
        echo.result = ["outcome": .string("closed"), "summary": .string("Session closed"), "kept": .array([])]
        starter.receiveApplied(echo)
        try await DuoLayoutTests.turn(host, "back at the workbench") {
            root.env.navigation.workbenchPath == [DuoLayoutTests.acme]
                && DuoLayoutTests.leadingStack(host)?.viewControllers.count == 2
        }
        XCTAssertTrue(root.env.navigation.localPushes.isEmpty)
    }
}
