#if os(macOS)
import AppKit
@testable import ChatUI
import ChatWire
import SwiftUI
import WatchtowerChatText
import XCTest

/// The press targets on card titles and text selection by place, through the real parts hosted in a window that is
/// never shown. VoiceOver's actions are the phone's (`ChatPressZonesPhoneTests`).
@MainActor
final class ChatPressTargetTests: XCTestCase {
    @MainActor
    private final class Places {
        private(set) var byID: [String: [ChatPressPlace]] = [:]
        private(set) var all: [ChatPressPlace] = []

        func add(_ place: ChatPressPlace) {
            all.append(place)
            byID[place.id, default: []].append(place)
        }

        /// The title of each target, by its id.
        var titles: [String: String?] { byID.compactMapValues(\.last).mapValues(\.title) }
    }

    private var windows: [NSWindow] = []

    override func tearDown() {
        windows.forEach { $0.contentView = nil }
        windows = []
        super.tearDown()
    }

    /// Hosts `view` at a phone's width and lays it out; the size it took.
    @discardableResult
    private func host(_ view: some View) -> CGSize {
        let hosting = NSHostingView(rootView: view.frame(width: 360).fixedSize(horizontal: false, vertical: true))
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 400, height: 700), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        window.contentView = hosting
        windows.append(window)
        for _ in 0..<5 {
            hosting.layoutSubtreeIfNeeded()
            RunLoop.main.run(mode: .default, before: .distantPast)
        }
        return hosting.fittingSize
    }

    private func pressable(_ view: some View, _ places: Places, items: [ChatMessageMenuItem] = [.copy]) -> some View {
        let perform: (ChatMessageMenuItem) -> Void = { _ in }
        return view
            .environment(\.chatPressAction, ChatPressAction(press: { _, _, _ in }, items: items, perform: perform))
            .environment(\.chatPressPlaced, places.add)
    }

    // MARK: - The views with a title

    private var question: some View {
        QuestionPartView(card: ChatQuestionCard(questions: [
            ChatQuestion(id: "scope", question: "Which **release**?", options: [
                ChatQuestionOption(label: "v1"), ChatQuestionOption(label: "v2")
            ])
        ]), answerText: nil) { _ in }
    }

    private func approval(_ action: ChatAgentAction, presentation: AgentActionCard.Presentation = .feed) -> some View {
        AgentActionCard(action: action, services: ChatApprovalServices(), fallbackTitle: nil, drafts: nil,
                        presentation: presentation)
    }

    private let target = ChatAgentAction(id: 4, tool: "create_target", argsJSON: #"{"text":"Ship it"}"#, status: "pending")
    private let failed = ChatAgentAction(id: 8, tool: "create_target", argsJSON: #"{"text":"Ship it"}"#, status: "failed",
                                         error: "exit status 1")

    private func builtin(_ status: String, createdAt: String = "") -> ChatAgentAction {
        ChatAgentAction(id: 7, tool: BuiltinCallProposal.tool, external: true,
                        argsJSON: #"{"tool":"Bash","input":{"command":"ls","description":"List files"},"cwd":"/work/acme"}"#,
                        status: status, createdAt: createdAt)
    }

    private func steps(_ count: Int, actions: [ChatAgentAction] = []) -> some View {
        let step: ChatJSONValue = .object(["name": .string("Read"), "ok": .bool(true)])
        let part = ChatPart(kind: ChatPartKind.steps,
                            payload: .object(["steps": .array(Array(repeating: step, count: count))]),
                            fallback: ChatPartFallback(text: "steps"))
        var context = ChatPartContext(message: ChatUIFixtures.message(3, text: "Done."))
        context.settledActions = actions.map { ChatFeedLayout.SettledAction(action: $0) }
        return ChatPartRegistry.view(for: part, context: context)
    }

    private var row: some View { ActionRow(action: failed, services: ChatApprovalServices()) }

    // MARK: - Targets

    func testNoActionLeavesTheTitleAsItIs() {
        let views: [(String, AnyView)] = [
            ("question", AnyView(question)), ("approval", AnyView(approval(target))),
            ("a built-in's approval", AnyView(approval(builtin("pending")))),
            ("steps", AnyView(steps(3))), ("action row", AnyView(row))
        ]
        for (name, view) in views {
            let silent = Places()
            let plain = host(view.environment(\.chatPressPlaced, silent.add))
            XCTAssertTrue(silent.all.isEmpty, "\(name): no action, no target")
            let noItems = host(pressable(view, silent, items: []))
            XCTAssertTrue(silent.all.isEmpty, "\(name): no items, no target")
            let places = Places()
            let targeted = host(pressable(view, places))
            XCTAssertFalse(places.all.isEmpty, "\(name): an action makes a target")
            XCTAssertGreaterThan(plain.height, 0, name)
            XCTAssertEqual(noItems, plain, name)
            XCTAssertEqual(targeted, plain, "\(name): a target takes no room")
        }
    }

    func testEachTitleReportsItself() {
        func titles(_ view: some View) -> [String: String?] {
            let places = Places()
            host(pressable(view, places))
            XCTAssertFalse(places.all.contains { $0.frame.isEmpty }, "a target has a frame")
            return places.titles
        }
        XCTAssertEqual(titles(question), ["question:scope": "Which release?"], "the question's text, without its marks")
        XCTAssertEqual(titles(approval(target)), ["approval:4": ActionHeadline.headline(
            for: target, proposal: nil, title: AgentActionCard.cardTitle(for: target, fallback: nil)
        )])
        XCTAssertEqual(titles(approval(builtin("pending"))), ["approval:7": "List files"])
        XCTAssertEqual(titles(approval(builtin("pending", createdAt: "2026-12-06T10:00:00Z"))), ["approval:7": "List files"],
                       "the header that counts the wait")
        XCTAssertEqual(titles(steps(3)), ["steps": "Worked · 3 steps"])
        let headline = ActionHeadline.headline(for: failed, proposal: nil,
                                               title: AgentActionCard.cardTitle(for: failed, fallback: nil))
        XCTAssertEqual(titles(steps(2, actions: [builtin("applied"), failed])), [
            "steps": "Worked · 2 steps · 2 actions", "action:7": "List files", "action:8": headline
        ], "an open list: its header and each action's own headline")
    }

    func testAnOpenActionsDetailsAreNoTarget() {
        let places = Places()
        host(pressable(approval(failed, presentation: .details), places))
        XCTAssertTrue(places.all.isEmpty)
    }

    // MARK: - Selection

    /// The texts of the last hosted view that AppKit lets the owner select.
    private func selectableTexts() -> Int {
        func count(_ view: NSView) -> Int {
            // SwiftUI backs a selectable Text with a selectable field up to macOS 26, with its own view after it.
            let selects = (view as? NSTextField)?.isSelectable == true || "\(type(of: view))" == "AppKitTextInteractionView"
            return (selects ? 1 : 0) + view.subviews.map(count).reduce(0, +)
        }
        return windows.last?.contentView.map(count) ?? 0
    }

    private func part(_ kind: String, _ payload: ChatJSONValue) -> some View {
        ChatPartRegistry.view(for: ChatPart(kind: kind, payload: payload, fallback: ChatPartFallback(text: "Newer words")),
                              context: ChatPartContext(message: ChatUIFixtures.message(3, text: "Done.")))
    }

    /// The phone's own text and code: `ChatPressZonesPhoneTests`.
    func testSelectionByPlace() {
        let message: [(String, AnyView)] = [
            ("an error's detail", AnyView(part(ChatPartKind.error, .object([
                "code": .string("rate_limit"), "message": .string("429 too many requests")
            ])))),
            ("the fallback card", AnyView(part("newer", .object([:]))))
        ]
        for (name, view) in message {
            host(view)
            XCTAssertEqual(selectableTexts(), 1, "\(name): selectable by default")
            host(view.environment(\.chatTextSelectable, false))
            XCTAssertEqual(selectableTexts(), 0, "\(name): the long press is the menu's")
        }
        let cards: [(String, AnyView)] = [
            ("an approval card", AnyView(approval(builtin("pending")))),
            ("an open action's details", AnyView(approval(builtin("failed"), presentation: .details)))
        ]
        for (name, view) in cards {
            host(view)
            let standard = selectableTexts()
            XCTAssertGreaterThan(standard, 0, "\(name): selectable by default")
            host(view.environment(\.chatTextSelectable, false))
            XCTAssertEqual(selectableTexts(), standard, "\(name): selectable everywhere")
        }
    }
}
#endif
