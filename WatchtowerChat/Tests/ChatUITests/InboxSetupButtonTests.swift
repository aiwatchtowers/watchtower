#if os(macOS)
import AppKit
import SwiftUI
import WatchtowerChatText
import XCTest
@testable import ChatUI

/// Where a Set Up Inbox link is a button on the Mac (spec 2026-12-31-chat-inbox-setup-button): in a chat answer of a
/// window that opens the Inbox, and nowhere else.
@MainActor
final class InboxSetupButtonTests: XCTestCase {
    /// Records each button the chat draws, with its action.
    @MainActor
    private final class Buttons {
        var actions: [String: () -> Void] = [:]
    }

    private struct RecordingStyle: ChatUIStyle {
        let buttons: Buttons
        private var plain: PlainChatUIStyle { PlainChatUIStyle() }

        func primaryButton(_ title: String, action: @escaping () -> Void) -> AnyView {
            MainActor.assumeIsolated { buttons.actions[title] = action }
            return plain.primaryButton(title, action: action)
        }

        func secondaryButton(_ title: String, action: @escaping () -> Void) -> AnyView {
            plain.secondaryButton(title, action: action)
        }

        func card<C: View>(@ViewBuilder _ content: () -> C) -> AnyView { plain.card(content) }
        func chip(_ title: String) -> AnyView { plain.chip(title) }
    }

    private static let link = "watchtower-nav://inbox-setup?words=finance"
    private static let text = "Press the button.\n\n[Open it](\(link))"

    private func draw(_ view: some View, screens: Set<String> = ["inbox"], opened: @escaping (URL) -> Void = { _ in }) -> Buttons {
        let buttons = Buttons()
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 500, height: 300), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        let hosting = NSHostingView(rootView: view
            .environment(\.chatUIStyle, RecordingStyle(buttons: buttons))
            .environment(\.markdownNavScreens, screens)
            .environment(\.openURL, OpenURLAction { opened($0); return .handled }))
        hosting.frame = window.contentLayoutRect
        window.contentView = hosting
        hosting.layoutSubtreeIfNeeded()
        RunLoop.main.run(until: Date())
        window.close()
        return buttons
    }

    func testAnAnswerDrawsTheButtonAndItsPressOpensTheLink() throws {
        for isFinal in [true, false] {
            var opened: [URL] = []
            let buttons = draw(ChatAnswerText(text: Self.text, isFinal: isFinal, isOwner: false, offersInboxSetup: true)) {
                opened.append($0)
            }
            XCTAssertEqual(Array(buttons.actions.keys), ["Set Up Inbox"], "not the model's label")
            try XCTUnwrap(buttons.actions["Set Up Inbox"])()
            XCTAssertEqual(opened.map(\.absoluteString), [Self.link])
        }
    }

    func testNoButtonOutsideAnAnswer() {
        let answer = ChatAnswerText(text: Self.text, isFinal: true, isOwner: false, offersInboxSetup: true)
        XCTAssertTrue(draw(answer, screens: []).actions.isEmpty, "a window that opens no screens")
        XCTAssertTrue(draw(ChatAnswerText(text: Self.text, isFinal: true, isOwner: false)).actions.isEmpty, "an artifact")
        XCTAssertTrue(draw(ChatAnswerText(text: Self.text, isFinal: true, isOwner: true, offersInboxSetup: true)).actions.isEmpty,
                      "the owner's own message")
        XCTAssertTrue(draw(MarkdownView(text: Self.text)).actions.isEmpty, "an Inbox card, memory")
    }

    /// Outside a chat answer the link is not even clickable.
    func testTheLinkGateDoesNotKeepIt() throws {
        XCTAssertFalse(AllowedURLSchemes.keepsLink(try XCTUnwrap(URL(string: Self.link)), navScreens: ["inbox"]))
    }
}
#endif
