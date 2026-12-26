#if os(macOS)
import AppKit
import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI

/// The hooks a chat lays its messages out with (#3675, the phone's Watchman chat): a frame around a message, its actions
/// in a menu, its own Send. Without them a chat draws what it always did.
@MainActor
final class ChatMessageFrameTests: XCTestCase {
    /// The plain style, counting the Copy buttons and Sends it draws.
    private final class Drawn {
        var copies = 0
        var framed: [Int64] = []
        var sends: [String] = []
    }

    private struct SpyStyle: ChatUIStyle {
        let drawn: Drawn

        func primaryButton(_ title: String, action: @escaping () -> Void) -> AnyView {
            drawn.sends.append(title)
            return AnyView(Button(title, action: action))
        }

        func secondaryButton(_ title: String, action: @escaping () -> Void) -> AnyView { AnyView(Button(title, action: action)) }
        func card<C: View>(@ViewBuilder _ content: () -> C) -> AnyView { AnyView(content()) }
        func chip(_ title: String) -> AnyView { AnyView(Text(title)) }

        func copyButton(_ action: @escaping () -> Void) -> AnyView {
            drawn.copies += 1
            return AnyView(Button("Copy", action: action))
        }
    }

    private struct RoundSend: ChatUIStyle {
        let drawn: Drawn

        func primaryButton(_ title: String, action: @escaping () -> Void) -> AnyView {
            SpyStyle(drawn: drawn).primaryButton(title, action: action)
        }

        func secondaryButton(_ title: String, action: @escaping () -> Void) -> AnyView { AnyView(Button(title, action: action)) }
        func card<C: View>(@ViewBuilder _ content: () -> C) -> AnyView { AnyView(content()) }
        func chip(_ title: String) -> AnyView { AnyView(Text(title)) }

        func sendButton(_ action: @escaping () -> Void) -> AnyView {
            drawn.sends.append("round")
            return AnyView(Button("Send", action: action))
        }
    }

    private func draw(_ context: ChatFeedContext, _ drawn: Drawn, _ messages: [ChatFeed.Message] = [
        .init(id: 1, role: "assistant", text: "Kept the old reader.", createdAt: Date()),
        .init(id: 2, role: "user", text: "Good.", createdAt: Date())
    ]) {
        let view = NSHostingView(rootView: ChatFeedView(messages: messages, context: context, reader: .none)
            .environment(\.chatUIStyle, SpyStyle(drawn: drawn))
            .frame(width: 400, height: 400))
        view.frame.size = view.fittingSize
        view.layoutSubtreeIfNeeded()
    }

    func testAMessageDrawsItsActionsUnderItUnlessTheyAreInItsMenu() {
        let plain = Drawn()
        draw(ChatFeedContext(), plain)
        XCTAssertGreaterThan(plain.copies, 0)
        var context = ChatFeedContext()
        context.rowActions.inMenu = true
        let inMenu = Drawn()
        draw(context, inMenu)
        XCTAssertEqual(inMenu.copies, 0)
    }

    /// A reply stopped before its first word draws nothing to press: its actions stay under it.
    func testABlankStoppedReplyKeepsItsActionsUnderIt() {
        let reply = { (status: String) in
            ChatFeed.Message(id: 3, role: "assistant", text: "", status: status, createdAt: Date())
        }
        let stopped = reply(ChatMessageStatus.partial)
        XCTAssertTrue(ChatMessageRow.isBlank(stopped, parts: [], isTurnRunning: false))
        XCTAssertFalse(ChatMessageRow.isBlank(stopped, parts: [], isTurnRunning: true), "it says Thinking…")
        XCTAssertFalse(ChatMessageRow.isBlank(stopped, parts: [ChatMessageParts.textPart("hi", cut: false)], isTurnRunning: false))
        var context = ChatFeedContext()
        context.rowActions.inMenu = true
        let drawn = Drawn()
        draw(context, drawn, [stopped])
        XCTAssertGreaterThan(drawn.copies, 0)
    }

    func testAFrameGetsEachMessageAndMayLeaveOneAlone() {
        XCTAssertNil(ChatFeedContext().messageFrame)
        let drawn = Drawn()
        var context = ChatFeedContext()
        context.messageFrame = { message, row in
            guard message.role == "assistant" else { return nil }
            drawn.framed.append(message.id)
            return row
        }
        draw(context, drawn)
        XCTAssertEqual(Set(drawn.framed), [1])
        XCTAssertGreaterThan(drawn.copies, 0, "the row inside the frame, and the one without, are the usual ones")
    }

    func testSendIsThePrimaryButtonUnlessTheStyleHasItsOwn() {
        let drawn = Drawn()
        _ = SpyStyle(drawn: drawn).sendStopButton(isStreaming: false, active: true) {}
        XCTAssertEqual(drawn.sends, [ChatComposerModel.sendLabel])
        _ = RoundSend(drawn: drawn).sendStopButton(isStreaming: false, active: true) {}
        XCTAssertEqual(drawn.sends, [ChatComposerModel.sendLabel, "round"])
    }
}
#endif
