@testable import ChatUI
import ChatWire
import SwiftUI
import UIKit
import WatchtowerChatText
@testable import WatchtowerMobile
import XCTest

/// Where a long press on the phone's chat is the menu's, and which texts carry the menu for VoiceOver: the real parts in
/// the app's style, on the test host's screen.
@MainActor
final class ChatPressZonesPhoneTests: XCTestCase {
    /// An accessibility element as UIKit hands it to VoiceOver.
    private struct Element {
        let label: String
        let frame: CGRect
        let isControl: Bool
        let actions: [UIAccessibilityCustomAction]
    }

    @MainActor
    private final class Record {
        var places: [String: ChatPressPlace] = [:]
        var performed: [ChatMessageMenuItem] = []
        var selections: [Bool] = []

        func perform(_ item: ChatMessageMenuItem) { performed.append(item) }
    }

    nonisolated private static let items: [ChatMessageMenuItem] = [.copy, .ask]
    private var window: UIWindow?

    override func setUp() async throws {
        HostedStack.setAccessibilityAutomation(true)
    }

    override func tearDown() async throws {
        window?.isHidden = true
        window = nil
        HostedStack.setAccessibilityAutomation(false)
    }

    // MARK: - Hosting

    /// Hosts `view` on the screen with the menu's action (none for nil `items`); its accessibility elements, depth first.
    private func host(_ view: some View, _ record: Record, items: [ChatMessageMenuItem]? = items) throws -> [Element] {
        let scene = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let action = items.map { ChatPressAction(press: { _, _, _ in }, items: $0, perform: record.perform) }
        let controller = UIHostingController(rootView: view
            .environment(\.chatUIStyle, PhoneChatStyle())
            .environment(\.chatPressAction, action)
            .environment(\.chatPressPlaced) { record.places[$0.id] = $0 }
            .environment(\.chatSelectionDrawn) { record.selections.append($0) })
        let window = UIWindow(windowScene: scene)
        window.rootViewController = controller
        window.makeKeyAndVisible()
        self.window = window
        settle()
        return Self.elements(in: controller.view)
    }

    private func settle() {
        for _ in 0..<HostedStack.maxTurns {
            CATransaction.flush()
            RunLoop.main.run(mode: .default, before: .distantPast)
        }
    }

    private static func elements(in root: UIView) -> [Element] {
        var found: [Element] = []
        // Kept alive to the end: SwiftUI frees an element with the array that handed it out, and a later one can take
        // its address.
        var visited: [NSObject] = []
        func walk(_ element: NSObject) {
            guard !visited.contains(where: { $0 === element }) else { return }
            visited.append(element)
            if element.isAccessibilityElement {
                found.append(Element(
                    label: element.accessibilityLabel ?? "", frame: element.accessibilityFrame,
                    isControl: element.accessibilityTraits.contains(.button) || element is UITextInput,
                    actions: element.accessibilityCustomActions ?? []
                ))
            }
            if let elements = element.accessibilityElements {
                elements.compactMap { $0 as? NSObject }.forEach(walk)
            } else {
                let count = element.accessibilityElementCount()
                if count != NSNotFound, count > 0 {
                    (0..<count).compactMap { element.accessibilityElement(at: $0) as? NSObject }.forEach(walk)
                }
            }
            (element as? UIView)?.subviews.forEach(walk)
        }
        walk(root)
        return found
    }

    // MARK: - The parts

    private func part(_ kind: String, _ payload: String, actions: [ChatAgentAction] = []) throws -> AnyView {
        let json = #"{"kind":"\#(kind)","payload":\#(payload),"fallback":{"text":"Newer words","actions":[]}}"#
        return ChatPartRegistry.view(for: try JSONDecoder().decode(ChatPart.self, from: Data(json.utf8)),
                                     context: context(actions: actions))
    }

    private func context(actions: [ChatAgentAction] = []) -> ChatPartContext {
        let message = ChatFeed.Message(id: 2, role: "assistant", text: "x", createdAt: Date(timeIntervalSince1970: 0))
        var context = ChatPartContext(message: message)
        context.settledActions = actions.map { ChatFeedLayout.SettledAction(action: $0) }
        return context
    }

    private let failed = ChatAgentAction(id: 8, tool: "create_target", argsJSON: #"{"text":"Ship it"}"#, status: "failed",
                                         error: "exit status 1")

    private var question: some View {
        QuestionPartView(card: ChatQuestionCard(questions: [
            ChatQuestion(id: "scope", question: "Which release?", options: [
                ChatQuestionOption(label: "v1"), ChatQuestionOption(label: "v2")
            ])
        ]), answerText: nil) { _ in }
    }

    /// A Slack message that waits for the owner, with its text and recipient open for editing.
    private var slackApproval: some View {
        let args = ##"{"target":{"account_id":1,"workspace":"acme","label":"#general","user_id":""},"text":"Hello team"}"##
        var services = ChatApprovalServices()
        services.approveEdited = true
        return AgentActionCard(action: ChatAgentAction(id: 5, tool: "send_slack_message", argsJSON: args, status: "pending"),
                               services: services, fallbackTitle: nil, drafts: nil, presentation: .feed)
    }

    // MARK: - VoiceOver

    func testVoiceOverActionsSitOnTexts() throws {
        let markdown = ##"{"text":"# Head\n\nPara\n\n- item\n\n```\ncode\n```\n\n| a | b |\n|---|---|\n| c | d |","text_cut":false}"##
        let draft = ArtifactDraft(key: "q3", kind: "document", title: "Q3 plan", meta: [:], content: "x", isComplete: true)
        let edited = ChatFeed.EditedArtifact(key: "q3", kind: "document", title: "Q3 plan", version: 2, passages: 1)
        let kinds: [(name: String, view: AnyView, texts: [String])] = [
            ("text", try part("text", markdown), ["Head", "Para", "item", "code", "a", "b", "c", "d"]),
            ("steps", try part("steps", #"{"steps":[{"name":"Read","ok":true}]}"#, actions: [failed]),
             ["Worked · 1 step · 1 action", "Create a target, Failed"]),
            ("sources", try part("sources", ##"{"sources":[{"kind":"slack","title":"#general thread","url":"https://acme.example.com/a"}]}"##),
             ["1 source, mostly #general. Show sources"]),
            ("remember mark", try part("remember_mark", #"{"rule":"I prefer short answers"}"#),
             ["Remembering for all chats: I prefer short answers"]),
            ("knowledge mark", try part("knowledge_mark", #"{"kind":"note"}"#), ["Saved as a fact"]),
            ("published link", try part("published_link", #"{"title":"Quarterly plan","url":"https://claude.ai/artifact/PrbbeQQQQQQQQQQQQQQQQQ"}"#),
             ["Published on claude.ai: Quarterly plan"]),
            ("attachment", try part("attachment", #"{"id":5,"name":"notes.pdf","mime":"application/pdf","size":20480}"#), ["notes.pdf"]),
            ("routing note", try part("routing_note", #"{"actual_model":"gpt-x","actual_provider":"codex","mode":"pinned"}"#),
             ["Current provider: codex · gpt-x"]),
            ("a newer kind", try part("newer", "{}"), ["Newer words"]),
            ("artifact", AnyView(ArtifactPartView(draft: draft, context: context())), ["Q3 plan, Document"]),
            ("edited artifact", AnyView(EditedArtifactCard(artifact: edited, stopped: false, context: context())), ["Q3 plan"]),
            ("question", AnyView(question), ["Which release?"]),
            ("approval", AnyView(slackApproval), ["Send to Slack"])
        ]
        for kind in kinds {
            let elements = try host(kind.view, Record())
            for text in kind.texts {
                XCTAssertTrue(elements.contains { $0.label == text && Self.names($0) == Self.menu },
                              "\(kind.name), \(text): \(elements.map { ($0.label, Self.names($0)) })")
            }
        }
    }

    func testAnErrorsTextsHaveTheMenuAndItsRetryHasNot() throws {
        let record = Record()
        let elements = try host(try part("error", #"{"code":"rate_limit","message":"429 too many requests"}"#), record)
        let texts = elements.filter { !$0.isControl }
        XCTAssertEqual(texts.count, 2, "what happened and its detail: \(elements.map(\.label))")
        XCTAssertTrue(texts.allSatisfy { Self.names($0) == Self.menu })
        let retry = try XCTUnwrap(elements.first { $0.label == "Retry" })
        XCTAssertEqual(retry.actions, [])
        // The action is the menu's item, not only its name.
        let copy = try XCTUnwrap(texts.first?.actions.first { $0.name == ChatMessageMenuItem.copy.title })
        XCTAssertEqual(copy.actionHandler?(copy), true)
        XCTAssertEqual(record.performed, [.copy])
    }

    private static let menu = Set(items.map(\.title))

    private static func names(_ element: Element) -> Set<String> { Set(element.actions.map(\.name)) }

    // MARK: - Press targets

    func testFieldsOptionsAndButtonsAreNoTargets() throws {
        let cards: [(name: String, view: AnyView, id: String, controls: Int)] = [
            // Two options, "Other…" and the send button.
            ("question", AnyView(question), "question:scope", 4),
            // The text field, Reject and Approve at the least.
            ("approval with an editor", AnyView(slackApproval), "approval:5", 3)
        ]
        for card in cards {
            let record = Record()
            let elements = try host(card.view, record)
            XCTAssertEqual(Array(record.places.keys), [card.id], card.name)
            let target = try XCTUnwrap(record.places[card.id]).frame
            XCTAssertFalse(target.isEmpty, card.name)
            let controls = elements.filter(\.isControl)
            XCTAssertGreaterThanOrEqual(controls.count, card.controls, "\(card.name): \(elements.map(\.label))")
            for control in controls {
                XCTAssertFalse(target.intersects(control.frame), "\(card.name): \(control.label) \(control.frame) in \(target)")
            }
        }
    }

    func testOpenFailedActionKeepsItsDetails() throws {
        let record = Record()
        let elements = try host(ActionRow(action: failed, services: ChatApprovalServices()), record)
        XCTAssertEqual(Array(record.places.keys), ["action:8"], "the headline only")
        let target = try XCTUnwrap(record.places["action:8"]).frame
        XCTAssertFalse(target.isEmpty)
        for detail in ["Ship it", "exit status 1"] {
            let frame = try XCTUnwrap(elements.first { $0.label == detail }, "\(elements.map(\.label))").frame
            XCTAssertFalse(target.intersects(frame), "\(detail) \(frame) in \(target)")
        }
        let row = try XCTUnwrap(elements.first { $0.label.contains("Failed") }).frame
        XCTAssertLessThan(target.maxX, row.maxX, "the state at the row's end is no target")
    }

    /// The menu grows out of the frame a press reports, so it must be the one on screen, after a scroll too.
    func testTheReportedFrameFollowsAScroll() throws {
        let card = question
        let rows = ForEach(0..<30, id: \.self) { Text("Row \($0)").frame(height: 60) }
        let feeds: [(name: String, view: AnyView)] = [
            ("a plain scroll", AnyView(ScrollView { VStack { rows; card; rows } })),
            ("the bottom-up feed", AnyView(BottomUpScroll { VStack { rows; card.bottomUpItem(); rows } }))
        ]
        for feed in feeds {
            let record = Record()
            _ = try host(feed.view, record)
            let root = try XCTUnwrap(window?.rootViewController?.view)
            let scroll = try XCTUnwrap(Self.scrollView(in: root), feed.name)
            let before = try XCTUnwrap(record.places["question:scope"], feed.name).frame
            for offset in [1500.0, 1610.0] {
                scroll.setContentOffset(CGPoint(x: 0, y: offset), animated: false)
                settle()
                let title = try XCTUnwrap(Self.elements(in: root).first { $0.label == "Which release?" }, feed.name).frame
                let reported = try XCTUnwrap(record.places["question:scope"]).frame
                XCTAssertGreaterThan(abs(reported.minY - before.minY), 1000, "\(feed.name): it moved")
                XCTAssertTrue(root.bounds.contains(reported), "\(feed.name): on screen, \(reported)")
                XCTAssertEqual(reported.minY, title.minY, accuracy: 1, "\(feed.name) at \(offset)")
                XCTAssertEqual(reported.maxY, title.maxY, accuracy: 1, "\(feed.name) at \(offset)")
                XCTAssertEqual(reported.minX, title.minX, accuracy: 1, "\(feed.name) at \(offset)")
            }
        }
    }

    private static func scrollView(in view: UIView) -> UIScrollView? {
        (view as? UIScrollView) ?? view.subviews.lazy.compactMap(scrollView).first
    }

    /// The window as it is on screen, pixel for pixel.
    private func picture() -> Data? {
        guard let window else { return nil }
        return UIGraphicsImageRenderer(bounds: window.bounds).pngData { _ in
            window.drawHierarchy(in: window.bounds, afterScreenUpdates: true)
        }
    }

    /// A wider and taller place to press must not move anything on the phone.
    func testTheMenuMovesNothing() throws {
        let cards: [(name: String, view: AnyView)] = [
            ("steps", try part("steps", #"{"steps":[{"name":"Read","ok":true}]}"#, actions: [failed])),
            ("question", AnyView(question)), ("approval", AnyView(slackApproval))
        ]
        _ = try host(Color.clear, Record())
        let empty = try XCTUnwrap(picture())
        for card in cards {
            let drawn = try [nil, [], Self.items].map { items in
                _ = try host(card.view, Record(), items: items)
                return try XCTUnwrap(picture(), card.name)
            }
            XCTAssertNotEqual(drawn[0], empty, "\(card.name): it is drawn")
            XCTAssertEqual(drawn[1], drawn[0], "\(card.name): no items")
            XCTAssertEqual(drawn[2], drawn[0], "\(card.name): with the menu")
        }
    }

    // MARK: - The Mac's Set Up Inbox button

    /// The setup is on the Mac: here its button is a line, without the model's label and with nothing to press.
    func testSetUpButtonIsALineOnThePhone() throws {
        let link = "watchtower-nav://inbox-setup?words=finance"
        let elements = try host(part("text", ##"{"text":"Check your words.\n\n[Open it](\##(link))"}"##), Record())
        let labels = elements.map(\.label)
        XCTAssertTrue(labels.contains("Check your words."), "\(labels)")
        XCTAssertTrue(labels.contains("Set up the Inbox on your Mac"), "\(labels)")
        XCTAssertFalse(labels.contains { $0.contains("Open it") }, "\(labels)")
        XCTAssertFalse(elements.contains(where: \.isControl))
    }

    // MARK: - Selection

    /// The phone's own Markdown; the cards that both apps share: `ChatPressTargetTests`.
    func testSelectionByPlace() throws {
        let own = ChatAnswerText(text: "Mine", isFinal: true, isOwner: true)
        let reply = ChatAnswerText(text: "Words\n\n```\ncode\n```", isFinal: true, isOwner: false)
        for (name, view) in [("own text", own), ("a reply with code", reply)] {
            let standard = Record()
            _ = try host(view, standard)
            XCTAssertEqual(standard.selections, [true], name)
            let menu = Record()
            _ = try host(view.environment(\.chatTextSelectable, false), menu)
            XCTAssertEqual(menu.selections, [false], name)
        }
    }
}
