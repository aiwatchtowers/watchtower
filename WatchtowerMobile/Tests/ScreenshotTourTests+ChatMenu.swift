@testable import ChatUI
import ChatWire
import SwiftUI
import WatchtowerKit
@testable import WatchtowerMobile
import WatchtowerSync
import XCTest

/// C4a–C4c (messenger look, #3525): a message's menu in the full app, over an answer, over the owner's message and over
/// an answer taller than the screen. The title's menu is the system's and is not in a drawn frame.
extension ScreenshotTourTests {
    func captureMessageMenus(
        host: ScreenshotHost, list: ChatList, heartbeat: HeartbeatPayload, grant: DeviceGrant, now: Date
    ) async throws -> [ScreenshotHost.IndexRow] {
        let env = host.env
        let done = DemoSeed.Chat.Feeds.done(now: now)
        let answer = try XCTUnwrap(done.messages.last)
        let long = ChatFeed.Message(
            id: answer.id, role: answer.role, text: DemoSeed.Chat.ReleaseNotes.walkthrough, createdAt: answer.createdAt
        )
        let tall = ChatFeed(conversation: done.conversation, messages: done.messages.dropLast() + [long])
        let frames: [(number: String, slug: String, feed: ChatFeed, isOwn: Bool)] = [
            ("C4a", "chat-menu-answer", done, false), ("C4b", "chat-menu-own", done, true), ("C4c", "chat-menu-tall", tall, false)
        ]
        let holds: @Sendable (Duration) async throws -> Void = { _ in try await Task.sleep(for: .seconds(86_400)) }
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        var rows: [ScreenshotHost.IndexRow] = []
        for frame in frames {
            let center = ChatsCenter(sender: ChatSender { _, _, _ in "" }, sleep: holds)
            center.apply(ChatsSnapshot(list: list, feeds: [frame.feed.conversation.id: ChatFeedEntry(feed: frame.feed, payload: Data())]))
            env.navigation.tab = .chats
            env.navigation.chatsPath = [ChatRoute(id: frame.feed.conversation.id)]
            let presser = Presser(isOwn: frame.isOwn)
            let chats = ChatsShot(center: center, heartbeat: heartbeat, route: .hostedRelay(macDeviceID: "mac"), grant: grant)
            let screen = RootTabView(chatsShot: chats)
                .environment(\.chatPressPlaced) { presser.placed($0) }
            // At the narrow frame's text size the owner's message is above the screen, so not drawn and not pressed: the
            // feed scrolls to its oldest end first.
            try await host.captureThree(
                "\(frame.number)-\(frame.slug)", screen,
                settle: .milliseconds(1_800), narrowScroll: frame.isOwn ? Self.toTheEnd : nil, needs: "chat.menu.layer"
            )
            rows.append(ScreenshotHost.IndexRow(
                number: frame.number, view: "ChatMessageMenuLayer", source: "WatchtowerChat/Sources/ChatUI/Feed/ChatMessageMenuLayer.swift",
                reached: "full app, the menu open, light/dark/narrow"
            ))
        }
        env.navigation.chatsPath = []
        return rows
    }

    /// Presses the message in place of a finger, once its place has stopped moving.
    @MainActor
    private final class Presser {
        private let isOwn: Bool
        private var press: Task<Void, Never>?

        init(isOwn: Bool) { self.isOwn = isOwn }

        func placed(_ place: ChatPressPlace) {
            // The answer's text, not its sources, which are a target too.
            guard place.title == nil, place.id == (isOwn ? ChatMessageRow.ownPieceID : "text#0") else { return }
            press?.cancel()
            press = Task {
                guard (try? await Task.sleep(for: .milliseconds(700))) != nil else { return }
                place.action.press(place.id, nil, place.frame)
            }
        }
    }
}
