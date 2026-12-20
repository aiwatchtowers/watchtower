import ChatUI
import ChatWire
import SwiftUI
import UIKit
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// What each phone screen's composer tells its feed (`ChatReaderSignals`): a send by the reader goes to the newest end
/// even from 600 pt above it, over the screen's real view.
@MainActor
final class ChatReaderSignalsPhoneTests: WatchmanBranchHarness {
    private static let text = "What is next?"
    private var window: UIWindow!

    override func tearDown() async throws {
        window?.isHidden = true
        window?.rootViewController = nil
        window = nil
        try await super.tearDown()
    }

    func testAnOwnSendInTheMainChatGoesToTheEnd() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        center.setGate(ChatsGateModel(ChatFixture.inputs()))
        var snapshot = center.snapshot
        snapshot.feeds[7] = ChatFixture.entry(ChatFixture.feed(messages: Self.long))
        center.apply(snapshot)
        let (conversation, composer) = center.conversation(ChatRoute(id: 7))
        let view = ChatUI.ChatConversationView(
            conversation: conversation, composer: composer,
            partActions: ChatPartActions(sendFixedText: { _ in }, openURL: { _ in }, copy: { _ in }))
        let scroll = try await open(view.environment(\.chatUIStyle, PhoneChatStyle()))
        try await scrollUp(scroll)

        composer.draft = Self.text
        let send = Task { await composer.send() }
        defer { send.cancel() }
        try await pollBounded({ !((try? self.recorder.params(ChatTurnParams.self)) ?? []).isEmpty }, "chat_turn sent")
        snapshot.feeds[7] = ChatFixture.entry(ChatFixture.feed(messages: Self.long + [ChatFixture.message(101, "user", Self.text)]))
        center.apply(snapshot)
        try await pollBounded({ conversation.messages.last?.id == 101 }, "the hub shows the message")
        await settle()
        XCTAssertEqual(scroll.contentOffset.y, 0, accuracy: 1)
    }

    func testAnOwnSendInTuneGoesToTheEnd() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let session = center.tuneSession(folderID: 7, deviceID: Self.phone)
        let inputs = ChatFixture.inputs(heartbeat: Self.tuneHeartbeat, grant: ChatFixture.grant(chat: true, device: Self.phone))
        session.setVisible(true)
        session.follow(inputs)
        addTeardownBlock { @MainActor in session.setVisible(false) }
        let started = { self.recorder.sent.firstIndex { $0.kind == .tuneStart } }
        try await pollBounded({ started() != nil }, "tune_start sent")
        let index = try XCTUnwrap(started()) + 1
        center.receiveApplied(applied(index, .tuneStart, ["conversation_id": .integer(Self.chat)]))
        try await pollBounded { session.conversation.conversationID == Self.chat && session.conversation.reachability == .connected }
        publish(center, Self.record(branches: false, messages: Self.long))
        try await pollBounded({ session.conversation.messages.count == Self.long.count }, "the record shows")

        try await ownSendGoesToTheEnd(session, center, inputs)
    }

    func testAnOwnSendInWatchmanGoesToTheEnd() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let session = try await openedWatchman(center, Self.record(messages: Self.long))
        try await ownSendGoesToTheEnd(session, center, Self.inputs())
    }

    // MARK: - Helpers

    /// Sends from 600 pt above the end through the pane's own Send.
    private func ownSendGoesToTheEnd(
        _ session: InboxTuneSession, _ center: ChatsCenter, _ gate: ChatsGateInputs, line: UInt = #line
    ) async throws {
        let follow = session.feedContext(openURL: { _ in }, copy: { _ in }).follow
        XCTAssertEqual(follow?.conversationID, Self.chat, line: line)
        XCTAssertEqual(follow?.anchorsBottom, true, "a short chat sits at the bottom", line: line)
        let shot = InboxTuneShot(gate: gate, inbox: InboxInputs(capability: "on", hubName: "Acme Mac", grants: .all, now: ChatFixture.now))
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: try makeDefaults())
        let pane = TuneChatPane(session: session, chats: center, inbox: InboxCenter(transport: FakeInboxHub().transport), shot: shot)
        let scroll = try await open(pane.environment(env))
        try await scrollUp(scroll, line: line)

        session.composer.draft = Self.text
        session.send()
        try await pollBounded({ session.conversation.provisional(of: session.composer)?.turn.text == Self.text },
                              "the message has its bubble", line: line)
        await settle()
        XCTAssertEqual(scroll.contentOffset.y, 0, accuracy: 1, line: line)
    }

    private static let long = (Int64(1)...40).map { id in
        ChatFixture.message(id, id.isMultiple(of: 2) ? "assistant" : "user",
                            "Message \(id). " + String(repeating: "A sentence of the conversation. ", count: 6))
    }

    private static let tuneHeartbeat = HeartbeatPayload(
        updatedAt: ChatFixture.now, appVersion: "1.0", hubID: "hub", macName: "Acme Mac", flavor: .default,
        lastPublishAt: nil, lastRelayAt: nil, relayBacklog: 0, accounts: [],
        enabledAt: ChatFixture.now, ownerUser: "", sharing: .none, hubKind: nil,
        capabilities: HeartbeatCapabilities(chat: "on", inboxTune: "on")
    )

    /// The view in a key window; its feed is the scroll view with the tallest content, never the composer's field.
    private func open(_ view: some View) async throws -> UIScrollView {
        let scene = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        window = UIWindow(windowScene: scene)
        window.rootViewController = UIHostingController(rootView: view)
        window.makeKeyAndVisible()
        await settle()
        func all(_ view: UIView) -> [UIScrollView] { ((view as? UIScrollView).map { [$0] } ?? []) + view.subviews.flatMap(all) }
        return try XCTUnwrap(all(window).max { $0.contentSize.height < $1.contentSize.height })
    }

    private func scrollUp(_ scroll: UIScrollView, line: UInt = #line) async throws {
        XCTAssertEqual(scroll.contentOffset.y, 0, accuracy: 1, "opens at the end", line: line)
        // The jump that opens the chat may still be landing, and takes back what no finger moved: go on until it ends.
        let deadline = Date().addingTimeInterval(5)
        while scroll.contentOffset.y < 599, Date() < deadline {
            scroll.contentOffset.y += 60
            await settle(5)
        }
        await settle()
        XCTAssertGreaterThan(scroll.contentOffset.y, 500, "the reader is above the end", line: line)
    }

    /// Turns the run loop with no wait; the yields let the main actor's tasks run between the turns.
    private func settle(_ times: Int = 60) async {
        for _ in 0..<times {
            CATransaction.flush()
            RunLoop.main.run(mode: .default, before: .distantPast)
            await Task.yield()
        }
    }
}
