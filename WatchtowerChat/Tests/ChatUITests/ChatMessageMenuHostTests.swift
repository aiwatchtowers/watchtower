#if os(macOS)
import AppKit
@testable import ChatUI
import ChatWire
import SwiftUI
import XCTest

/// The message menu on a screen: what a row shows under a menu host, and what ends an open menu. The real feed in a
/// style whose actions are in the menu, in a window that is never shown. On the phone: `ChatMessageMenuPhoneTests`.
@MainActor
final class ChatMessageMenuHostTests: XCTestCase {
    /// What the bubbles read from the environment (`isEnabled` and `openURL`: the feed's), and the press targets.
    @MainActor
    private final class Seen {
        var actions: [ChatPressAction?] = []
        /// What each draw read, the last one last.
        var isEnabled: [Bool] = []
        var openURL: OpenURLAction?
        var places: [ChatPressPlace] = []

        func place(_ id: String) -> ChatPressPlace? { places.last { $0.id == id } }
    }

    /// Reads the environment of a bubble's content.
    private struct Probe: View {
        let seen: Seen
        let content: AnyView
        @Environment(\.chatPressAction) private var action
        @Environment(\.isEnabled) private var isEnabled
        @Environment(\.openURL) private var openURL

        var body: some View {
            seen.actions.append(action)
            // The lifted copy is outside the feed and has no action.
            if action != nil {
                seen.isEnabled.append(isEnabled)
                seen.openURL = openURL
            }
            return content
        }
    }

    private struct MenuStyle: ChatUIStyle {
        let seen: Seen
        private let plain = PlainChatUIStyle()
        init(seen: Seen) { self.seen = seen }
        var actionsInMenu: Bool { true }
        func primaryButton(_ title: String, action: @escaping () -> Void) -> AnyView { plain.primaryButton(title, action: action) }
        func secondaryButton(_ title: String, action: @escaping () -> Void) -> AnyView { plain.secondaryButton(title, action: action) }
        func card<C: View>(@ViewBuilder _ content: () -> C) -> AnyView { plain.card(content) }
        func chip(_ title: String) -> AnyView { plain.chip(title) }
        func ownerBubble(_ content: AnyView) -> AnyView { plain.ownerBubble(AnyView(Probe(seen: seen, content: content))) }
        func replyBubble(_ content: AnyView) -> AnyView { AnyView(Probe(seen: seen, content: content)) }
    }

    @Observable
    @MainActor
    final class Screen {
        var messages: [ChatFeed.Message]
        var context: ChatFeedContext
        var height: CGFloat = 600
        let hasHost: Bool

        init(_ messages: [ChatFeed.Message], _ context: ChatFeedContext, hasHost: Bool) {
            self.messages = messages
            self.context = context
            self.hasHost = hasHost
        }
    }

    private struct ScreenView: View {
        let screen: Screen

        var body: some View {
            let feed = ChatFeedView(messages: screen.messages, context: screen.context, reader: .none)
            Group {
                if screen.hasHost {
                    feed.chatMessageMenuHost(messages: screen.messages, context: screen.context)
                } else {
                    feed
                }
            }
            .frame(width: 360, height: screen.height)
        }
    }

    private static let versions = ChatFeed.Siblings(index: 2, count: 2, ids: [10, 11])
    private var windows: [NSWindow] = []
    private var opened: [URL] = []

    override func setUp() async throws {
        setScreenReader(true)
        opened = []
    }

    override func tearDown() async throws {
        windows.forEach { $0.contentView = nil }
        windows = []
        setScreenReader(false)
    }

    /// SwiftUI builds its accessibility tree only for a screen reader.
    private func setScreenReader(_ on: Bool) {
        NSApplication.shared.perform(NSSelectorFromString("accessibilitySetValue:forAttribute:"),
                                     with: on as NSNumber, with: "AXEnhancedUserInterface")
    }

    // MARK: - Hosting

    private func message(
        _ id: Int64 = 11,
        role: String = "assistant",
        text: String = "Hi.",
        status: String = ChatMessageStatus.complete,
        siblings: ChatFeed.Siblings = ChatFeed.Siblings()
    ) -> ChatFeed.Message {
        ChatFeed.Message(id: id, role: role, text: text, status: status, createdAt: ChatUIFixtures.date, siblings: siblings)
    }

    private static let quoteNothing: (String) -> Void = { _ in }

    private func context(
        _ rowActions: ChatRowActions = ChatRowActions(quote: ChatMessageMenuHostTests.quoteNothing), running: Bool = false
    ) -> ChatFeedContext {
        var context = ChatFeedContext()
        context.rowActions = rowActions
        context.isTurnRunning = running
        return context
    }

    private func open(_ messages: [ChatFeed.Message], _ context: ChatFeedContext? = nil, hasHost: Bool = true) -> (Screen, Seen) {
        let screen = Screen(messages, context ?? self.context(), hasHost: hasHost)
        let seen = Seen()
        let view = ScreenView(screen: screen)
            .environment(\.chatUIStyle, MenuStyle(seen: seen))
            .environment(\.chatPressPlaced) { seen.places.append($0) }
            .environment(\.openURL, OpenURLAction { [weak self] in
                self?.opened.append($0)
                return .handled
            })
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 400, height: 700), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        window.contentView = NSHostingView(rootView: view)
        windows.append(window)
        settle()
        return (screen, seen)
    }

    private func settle() {
        for _ in 0..<10 {
            windows.last?.contentView?.layoutSubtreeIfNeeded()
            RunLoop.main.run(mode: .default, before: .distantPast)
        }
    }

    private func press(_ id: String, _ seen: Seen, file: StaticString = #filePath, line: UInt = #line) throws {
        let place = try XCTUnwrap(seen.place(id), "\(seen.places.map(\.id))", file: file, line: line)
        place.action.press(place.id, place.title, place.frame)
        settle()
    }

    private struct Element {
        let object: AnyObject
        let id: String
        let words: [String]
    }

    private var elements: [Element] {
        var found: [Element] = []
        func walk(_ element: AnyObject) {
            // A SwiftUI text says its words as its value, and answers without declaring the protocol.
            let value = NSSelectorFromString("accessibilityValue")
            let words = element.responds?(to: value) == true ? element.perform?(value)?.takeUnretainedValue() as? String : nil
            found.append(Element(object: element, id: element.accessibilityIdentifier?() ?? "",
                                 words: [element.accessibilityLabel?(), words].compactMap { $0 }.filter { !$0.isEmpty }))
            (element.accessibilityChildren?() ?? []).forEach { walk($0 as AnyObject) }
        }
        if let root = windows.last?.contentView { walk(root) }
        return found
    }

    private var words: [String] { elements.flatMap(\.words) }
    private var ids: [String] { elements.map(\.id).filter { !$0.isEmpty } }
    private var isMenuUp: Bool { ids.contains("chat.menu.layer") }

    private func choose(_ name: String) throws {
        let button = try XCTUnwrap(elements.first { $0.id == "chat.menu.\(name)" }, "\(ids)")
        XCTAssertEqual(button.object.accessibilityPerformPress?(), true)
        settle()
    }

    // MARK: - The row

    /// A feed nobody hosts a menu for (Workchat) keeps its buttons, whatever the style says.
    func testNoHostShowsButtons() {
        _ = open([message()], hasHost: false)
        XCTAssertTrue(words.contains("Hi."), "\(words)")
        XCTAssertTrue(words.contains("Copy") && words.contains("Regenerate"), "\(words)")
        _ = open([message()])
        XCTAssertTrue(words.contains("Hi."), "\(words)")
        XCTAssertFalse(words.contains("Copy") || words.contains("Regenerate"), "\(words)")
    }

    func testCaptionsStayWithoutButtons() {
        var context = context()
        context.caption = { "at 1\($0.id):00" }
        _ = open([message()], context)
        XCTAssertTrue(words.contains("at 111:00"), "\(words)")
        context.captionView = { _ in AnyView(Text("Sent with a check")) }
        _ = open([message()], context)
        XCTAssertTrue(words.contains("Sent with a check"), "\(words)")
        XCTAssertFalse(words.contains("at 111:00"), "\(words)")
    }

    func testVersionLine() throws {
        _ = open([message(siblings: Self.versions)])
        let line = try XCTUnwrap(elements.first { $0.id == "chat.message.version" }, "\(ids)")
        XCTAssertEqual(line.words, ["Version 2 of 2"])
        XCTAssertFalse(elements.contains { ($0.object.accessibilityRole?() as NSAccessibility.Role?) == .button }, "no arrow: \(words)")
        _ = open([message()])
        XCTAssertFalse(ids.contains("chat.message.version"))
    }

    // MARK: - The row's action is the menu

    func testRowActionsEqualTheMenu() throws {
        let rowActions = ChatRowActions(quote: Self.quoteNothing)
        let rows: [(name: String, message: ChatFeed.Message, running: Bool)] = [
            ("own", message(role: "user", siblings: Self.versions), false),
            ("reply", message(siblings: Self.versions), false),
            ("own, a turn runs", message(role: "user", siblings: Self.versions), true),
            ("reply, a turn runs", message(siblings: Self.versions), true),
            ("pending", message(status: ChatMessageStatus.pending), true)
        ]
        for row in rows {
            let (_, seen) = open([row.message], context(rowActions, running: row.running))
            let action = try XCTUnwrap(try XCTUnwrap(seen.actions.last, row.name), row.name)
            XCTAssertEqual(action.items, ChatMessageMenu.items(message: row.message, rowActions: rowActions,
                                                               siblings: row.message.siblings, isTurnRunning: row.running), row.name)
            XCTAssertEqual(action.items.isEmpty, row.name == "pending", row.name)
        }
        // The bubble of a message that is still on its way is not a row's: it has no target.
        var sending = context(rowActions)
        let turn = ChatProvisionalTurn(clientKey: "k", text: "On its way", ownerMessageFloor: nil)
        sending.provisional = ChatFeedProvisional(turn: turn, caption: ChatProvisionalTurn.sendingLine)
        let (_, seen) = open([], sending)
        // macOS 26 joins the bubble's text and its caption into one label, macOS 27 keeps them apart.
        XCTAssertTrue(words.contains { $0.contains(ChatProvisionalTurn.sendingLine) }, "\(words)")
        XCTAssertFalse(seen.actions.isEmpty, "its bubble is drawn")
        XCTAssertTrue(seen.places.isEmpty && seen.actions.allSatisfy { $0 == nil }, "\(seen.places.map(\.id))")
    }

    func testAnActionIsDoneOnTheRowsMessage() throws {
        var copied: [String] = []
        let copy: (String) -> Void = { copied.append($0) }
        let (_, seen) = open([message(9, text: "Before"), message()], context(ChatRowActions(copy: copy)))
        let action = try XCTUnwrap(seen.place("text#0")).action
        action.perform(.copy)
        XCTAssertEqual(copied, ["Hi."])
    }

    // MARK: - An open menu

    func testFeedIsOffWhileMenuIsUp() throws {
        let (_, seen) = open([message()])
        let url = try XCTUnwrap(URL(string: "https://example.com"))
        XCTAssertEqual(seen.isEnabled.last, true)
        seen.openURL?(url)
        settle()
        XCTAssertEqual(opened, [url])
        try press("text#0", seen)
        XCTAssertTrue(isMenuUp, "\(ids)")
        XCTAssertEqual(seen.isEnabled.last, false)
        opened = []
        seen.openURL?(url)
        settle()
        XCTAssertEqual(opened, [], "the feed opens no link under the menu")
    }

    func testTheMenusItemsAndLabel() throws {
        let (_, seen) = open([message(siblings: Self.versions)])
        try press("text#0", seen)
        XCTAssertEqual(ids.filter { $0.hasPrefix("chat.menu.") && $0 != "chat.menu.layer" && $0 != "chat.menu.lifted" },
                       ["chat.menu.copy", "chat.menu.ask", "chat.menu.regenerate", "chat.menu.previous"])
        XCTAssertEqual(elements.first { $0.id == "chat.menu.lifted" }?.words, ["Hi."])
    }

    func testAChoiceClosesTheMenuFirst() throws {
        var isUpAtTheCall: [Bool] = []
        let copy: (String) -> Void = { [weak self] _ in
            guard let self else { return }
            settle()
            isUpAtTheCall.append(isMenuUp)
        }
        let (_, seen) = open([message()], context(ChatRowActions(copy: copy)))
        try press("text#0", seen)
        try choose("copy")
        XCTAssertEqual(isUpAtTheCall, [false])
        XCTAssertFalse(isMenuUp)
    }

    /// Every way the pressed piece can go while its menu is up; the feed takes touches again after each.
    func testTheMenuEndsWithWhatWasPressed() throws {
        let other = message(12, text: "Another version")
        let endings: [(name: String, change: (Screen) -> Void)] = [
            ("the message is removed", { $0.messages = [] }),
            ("another version is shown", { $0.messages = [other] }),
            ("another chat's feed", { $0.messages = [other, self.message(13)] }),
            ("the piece is gone", { $0.messages = [self.message(role: "user")] }),
            ("no item is left", { $0.messages = [self.message(status: ChatMessageStatus.pending)] }),
            ("the size changed", { $0.height = 400 })
        ]
        for ending in endings {
            let (screen, seen) = open([message()])
            try press("text#0", seen)
            XCTAssertTrue(isMenuUp, ending.name)
            ending.change(screen)
            settle()
            XCTAssertFalse(isMenuUp, ending.name)
            // It does not come back with the message.
            screen.messages = [message()]
            settle()
            XCTAssertFalse(isMenuUp, ending.name)
            XCTAssertEqual(seen.isEnabled.last, true, ending.name)
            try press("text#0", seen)
            XCTAssertTrue(isMenuUp, "\(ending.name): it opens again")
        }
    }

    /// A reply that grows and a turn that starts change the open menu in place.
    func testTheOpenMenuFollowsItsMessage() throws {
        let (screen, seen) = open([message(text: "Half")])
        try press("text#0", seen)
        XCTAssertTrue(ids.contains("chat.menu.regenerate"))
        screen.messages = [message(text: "Half and more"), message(12, role: "user", text: "Next")]
        screen.context = context(running: true)
        settle()
        XCTAssertTrue(isMenuUp)
        XCTAssertEqual(elements.first { $0.id == "chat.menu.lifted" }?.words, ["Half and more"])
        XCTAssertFalse(ids.contains("chat.menu.regenerate"), "\(ids)")
    }
}
#endif
