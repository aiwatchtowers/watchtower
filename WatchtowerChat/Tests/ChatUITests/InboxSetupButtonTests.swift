#if os(macOS)
import AppKit
import SwiftUI
import WatchtowerChatText
import XCTest
@testable import ChatUI

/// Where a Set Up Inbox link is a button on the Mac (spec 2026-12-31-chat-inbox-setup-button): in a chat answer whose
/// window opens the Inbox, and nowhere else.
@MainActor
final class InboxSetupButtonTests: XCTestCase {
    /// What was drawn: each prominent button with its action, and the text of the native runs.
    @MainActor
    private final class Drawn {
        var actions: [String: () -> Void] = [:]
        var text = ""
        var height: CGFloat = 0
        /// The passages "Ask about this" can quote from.
        var quotable = 0
    }

    private struct RecordingStyle: ChatUIStyle {
        let drawn: Drawn
        private var plain: PlainChatUIStyle { PlainChatUIStyle() }

        init(drawn: Drawn) { self.drawn = drawn }

        func primaryButton(_ title: String, action: @escaping () -> Void) -> AnyView {
            MainActor.assumeIsolated { drawn.actions[title] = action }
            return plain.primaryButton(title, action: action)
        }

        func secondaryButton(_ title: String, action: @escaping () -> Void) -> AnyView {
            plain.secondaryButton(title, action: action)
        }

        func card<C: View>(@ViewBuilder _ content: () -> C) -> AnyView { plain.card(content) }
        func chip(_ title: String) -> AnyView { plain.chip(title) }
    }

    private static let link = "watchtower-nav://inbox-setup?words=finance"
    private static let button = "[Open it](\(link))"
    private static let text = "Press the button.\n\n\(button)\n\nThen check the words."

    private func draw(
        _ view: some View,
        screens: Set<String> = ["inbox"],
        codeLinks: Bool = false,
        opened: @escaping (URL) -> Void = { _ in }
    ) -> Drawn {
        let drawn = Drawn()
        let tracker = ChatSelectionQuoteTracker()
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 500, height: 300), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        let hosting = NSHostingView(rootView: view
            .environment(\.chatUIStyle, RecordingStyle(drawn: drawn))
            .environment(\.markdownNavScreens, screens)
            .environment(\.markdownCodeLinks, codeLinks)
            .environment(\.chatAnswerRegions, tracker)
            .environment(\.openURL, OpenURLAction { opened($0); return .handled }))
        hosting.frame = window.contentLayoutRect
        window.contentView = hosting
        hosting.layoutSubtreeIfNeeded()
        RunLoop.main.run(until: Date())
        drawn.height = hosting.fittingSize.height
        func read(_ view: NSView) {
            if let text = view as? NSTextView { drawn.text += text.string + "\n" }
            view.subviews.forEach(read)
        }
        read(hosting)
        drawn.quotable = tracker.regionCount
        window.close()
        return drawn
    }

    /// The answer's text as the feed draws it.
    private func part(_ text: String, isFinal: Bool = true, role: String = "assistant") -> TextPartView {
        let message = ChatUIFixtures.message(1, role: role, text: text, status: isFinal ? "complete" : ChatMessageStatus.pending)
        return TextPartView(payload: ChatTextPayload(text: text), context: ChatPartContext(message: message))
    }

    func testAnAnswerDrawsTheButtonAndItsPressOpensTheLink() throws {
        for isFinal in [true, false] {
            var opened: [URL] = []
            let drawn = draw(part(Self.text, isFinal: isFinal)) { opened.append($0) }
            XCTAssertEqual(Array(drawn.actions.keys), ["Set Up Inbox"], "not the model's label")
            try XCTUnwrap(drawn.actions["Set Up Inbox"])()
            XCTAssertEqual(opened.map(\.absoluteString), [Self.link])
        }
    }

    func testTheTextAroundTheButtonIsDrawn() {
        let drawn = draw(part(Self.text))
        XCTAssertTrue(drawn.text.contains("Press the button."), drawn.text)
        XCTAssertTrue(drawn.text.contains("Then check the words."), drawn.text)
        XCTAssertFalse(drawn.text.contains("Open it"), drawn.text)
        // A streaming answer has no native runs to read: two lines more than the button alone.
        let alone = draw(part(Self.button, isFinal: false)).height
        XCTAssertGreaterThan(draw(part(Self.text, isFinal: false)).height, alone + 20)
    }

    /// As without the button: a finished answer can be quoted, a streaming one hosts no text view.
    func testOnlyAFinishedAnswerIsQuotable() {
        XCTAssertEqual(draw(part(Self.text)).quotable, 1)
        let streaming = draw(part(Self.text, isFinal: false))
        XCTAssertEqual(streaming.quotable, 0)
        XCTAssertEqual(streaming.text, "", "no native text")
    }

    func testNoButtonWhereAPressCouldNotOpenTheInbox() {
        XCTAssertTrue(draw(part(Self.text), screens: ["home"]).actions.isEmpty, "no Inbox tab")
        XCTAssertTrue(draw(part(Self.text), codeLinks: true).actions.isEmpty, "a chat about code")
    }

    func testNoButtonOutsideAnAnswer() {
        XCTAssertTrue(draw(part(Self.text, role: "user")).actions.isEmpty, "the owner's own message")
        XCTAssertTrue(draw(ChatAnswerText(text: Self.text, isFinal: true, isOwner: false)).actions.isEmpty, "an artifact")
        XCTAssertTrue(draw(MarkdownView(text: Self.text)).actions.isEmpty, "an Inbox card, memory")
    }

    /// Outside a chat answer the link is not even clickable.
    func testTheLinkGateDoesNotKeepIt() throws {
        XCTAssertFalse(AllowedURLSchemes.keepsLink(try XCTUnwrap(URL(string: Self.link)), navScreens: ["inbox"]))
    }
}
#endif
