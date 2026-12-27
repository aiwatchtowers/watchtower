@testable import ChatUI
import ChatWire
import SwiftUI
import UIKit
import WatchtowerChatText
import WatchtowerDesign
@testable import WatchtowerMobile
import XCTest

/// The long-press menu on the phone's real chat screens. A press goes through the action of the target that the screen
/// drew (`chatPressPlaced`); what stands on the screen is read from the accessibility tree and from its picture.
@MainActor
final class ChatMessageMenuPhoneTests: WatchmanBranchHarness {
    @MainActor
    private final class Record {
        var places: [ChatPressPlace] = []
        var openedArtifacts = 0
        var selections: [Bool] = []

        func place(_ id: String, _ title: String? = nil) throws -> ChatPressPlace {
            try XCTUnwrap(places.last { $0.id == id && (title == nil || $0.title == title) },
                          "\(id) in \(Set(places.map(\.id)).sorted())")
        }
    }

    @Observable
    final class Shown {
        var phase: ScenePhase = .active
        var isCovered = false
        var bottom: CGFloat = 0
    }

    /// The screen in a stack, as in the app; another one can come over it, and its height can change.
    private struct Host: View {
        let shown: Shown
        let root: AnyView

        var body: some View {
            @Bindable var shown = shown
            NavigationStack {
                root.padding(.bottom, shown.bottom)
                    .navigationDestination(isPresented: $shown.isCovered) { Color.red }
            }
            .environment(\.scenePhase, shown.phase)
        }
    }

    private struct Element {
        let id: String
        let label: String
        let frame: CGRect
        let object: NSObject
        let isModal: Bool
    }

    private var window: UIWindow!
    private var animated = true
    private var record: Record!

    override func setUp() async throws {
        try await super.setUp()
        record = Record()
        HostedStack.setAccessibilityAutomation(true)
        animated = UIView.areAnimationsEnabled
        UIView.setAnimationsEnabled(false)
    }

    override func tearDown() async throws {
        close()
        HostedStack.setAccessibilityAutomation(false)
        UIView.setAnimationsEnabled(animated)
        try await super.tearDown()
    }

    private func close() {
        window?.isHidden = true
        window?.rootViewController = nil
        window = nil
    }

    // MARK: - Screens

    private func open(_ view: some View) async throws -> Shown {
        close()
        record.places = []
        let shown = Shown()
        let host = Host(shown: shown, root: AnyView(view))
            .environment(AppEnvironment(backend: .inMemoryDemo, defaults: try makeDefaults()))
            .environment(\.chatPressPlaced) { [record] in record?.places.append($0) }
            .environment(\.chatSelectionDrawn) { [record] in record?.selections.append($0) }
        let scene = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        window = UIWindow(windowScene: scene)
        window.rootViewController = UIHostingController(rootView: host)
        window.makeKeyAndVisible()
        await settle()
        return shown
    }

    private func settle() async {
        for _ in 0..<60 {
            CATransaction.flush()
            RunLoop.main.run(mode: .default, before: .distantPast)
            await Task.yield()
        }
    }

    private struct MainChat {
        let center: ChatsCenter
        let shown: Shown
    }

    /// The Chats tab's own screen on chat 7.
    private func openMain(
        _ messages: [ChatFeed.Message], artifacts: [ChatFeed.Artifact] = [], lease: ChatFeed.Lease? = nil
    ) async throws -> MainChat {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        center.setGate(ChatsGateModel(ChatFixture.inputs()))
        publish(center, messages, artifacts: artifacts, lease: lease)
        return MainChat(center: center, shown: try await openMain(center))
    }

    private func openMain(_ center: ChatsCenter) async throws -> Shown {
        let shot = ChatsShot(center: center, heartbeat: ChatFixture.heartbeat(), route: .hostedRelay(macDeviceID: "mac"),
                             grant: ChatFixture.grant(chat: true))
        return try await open(WatchtowerMobile.ChatConversationView(route: ChatRoute(id: 7, messageID: nil), center: center, shot: shot))
    }

    private func publish(
        _ center: ChatsCenter, _ messages: [ChatFeed.Message], artifacts: [ChatFeed.Artifact] = [], lease: ChatFeed.Lease? = nil
    ) {
        var snapshot = center.snapshot
        snapshot.feeds[7] = ChatFixture.entry(ChatFixture.feed(messages: messages, lease: lease, artifacts: artifacts))
        center.apply(snapshot)
    }

    /// The shared chat in the phone's look with cards that can be edited, which the phone's hub does not take yet.
    private func openShared(_ messages: [ChatFeed.Message]) async throws -> Shown {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        center.setGate(ChatsGateModel(ChatFixture.inputs()))
        publish(center, messages)
        let (conversation, composer) = center.conversation(ChatRoute(id: 7))
        var services = ChatApprovalServices()
        services.approveEdited = true
        let actions = ChatPartActions(openArtifact: { [record] _ in record?.openedArtifacts += 1 }, approvals: services)
        return try await open(ChatUI.ChatConversationView(conversation: conversation, composer: composer, partActions: actions)
            .environment(\.chatUIStyle, PhoneChatStyle()))
    }

    // MARK: - Messages

    private static let tall = (1...13).map { "Line \($0) of the last answer." }.joined(separator: "\n\n")

    /// Takes the end of the feed, so what is over it has room for a menu under it. Its own target is not the one a test
    /// presses: `text#0` for a reply, `own` for the owner's message.
    private static func last(_ role: String = "user") -> ChatFeed.Message { ChatFixture.message(9, role, tall) }

    private static func question(_ title: String, id: String = "scope") -> String {
        """
        ```watchtower-question
        {"questions":[{"id":"\(id)","question":"\(title)","options":[{"label":"v1"},{"label":"v2"}]}]}
        ```
        """
    }

    private static func part(_ kind: String, _ json: String) throws -> ChatPart {
        try JSONDecoder().decode(ChatPart.self, from: Data(
            #"{"kind":"\#(kind)","payload":\#(json),"fallback":{"text":"Newer words","actions":[]}}"#.utf8))
    }

    /// A Slack message that waits for the owner.
    private static func slackApproval() throws -> ChatPart {
        let args = ##"{"target":{"account_id":1,"workspace":"acme","label":"#general","user_id":""},"text":"Hello team"}"##
        return ChatPart(kind: ChatPartKind.approval, payload: .object([
            "id": .integer(5), "tool": .string("send_slack_message"), "status": .string("pending"), "args_display": .string(args),
            "args_complete": .bool(true)
        ]), fallback: ChatPartFallback(text: "Send to Slack"))
    }

    private static func reply(_ parts: [ChatPart], edited: [ChatFeed.EditedArtifact] = []) -> ChatFeed.Message {
        ChatFeed.Message(id: 2, role: "assistant", text: "Text", createdAt: ChatFixture.now, parts: parts, editedArtifacts: edited)
    }

    private static let editedPlan = ChatFeed.EditedArtifact(key: "q3", kind: "document", title: "Q3 plan", version: 2, passages: 1)

    // MARK: - What is on the screen

    private func elements() -> [Element] {
        let identifier = #selector(getter: UIAccessibilityIdentification.accessibilityIdentifier)
        var found: [Element] = []
        // Kept alive to the end: SwiftUI frees an element with the array that handed it out.
        var visited: [NSObject] = []
        func walk(_ element: NSObject) {
            guard !visited.contains(where: { $0 === element }) else { return }
            visited.append(element)
            // SwiftUI's elements answer the identification selector without declaring the protocol.
            let id = element.responds(to: identifier) ? element.perform(identifier)?.takeUnretainedValue() as? String : nil
            found.append(Element(id: id ?? "",
                                 label: element.accessibilityLabel ?? "", frame: element.accessibilityFrame,
                                 object: element, isModal: element.accessibilityViewIsModal))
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
        if let window { walk(window) }
        return found
    }

    private func element(_ id: String, line: UInt = #line) throws -> Element {
        let all = elements()
        return try XCTUnwrap(all.first { $0.id == id }, "\(id) in \(all.map(\.id).filter { !$0.isEmpty })", line: line)
    }

    private var isUp: Bool { elements().contains { $0.id == "chat.menu.lifted" } }

    private var menuItems: [String] {
        elements().map(\.id).filter { $0.hasPrefix("chat.menu.") && !["chat.menu.layer", "chat.menu.lifted"].contains($0) }
    }

    private func press(_ id: String, _ title: String? = nil, line: UInt = #line) async throws -> ChatPressPlace {
        let place = try record.place(id, title)
        place.action.press(place.id, place.title, place.frame)
        await settle()
        XCTAssertTrue(isUp, "\(id) opened the menu", line: line)
        return place
    }

    private func choose(_ id: String) async throws {
        XCTAssertTrue(try element("chat.menu.\(id)").object.accessibilityActivate(), id)
        await settle()
    }

    private func closeMenu() async throws {
        XCTAssertTrue(try element("chat.menu.layer").object.accessibilityPerformEscape())
        await settle()
        XCTAssertFalse(isUp)
    }

    private func textView(_ text: String) -> UIView? {
        func find(in view: UIView) -> UIView? {
            if (view as? UITextView)?.text == text || (view as? UITextField)?.text == text { return view }
            return view.subviews.lazy.compactMap(find).first
        }
        return window.flatMap(find)
    }

    private func composerField() throws -> UITextView {
        func find(in view: UIView) -> UITextView? {
            if let field = view as? UITextView, field.isEditable { return field }
            return view.subviews.reversed().lazy.compactMap(find).first
        }
        return try XCTUnwrap(window.flatMap(find))
    }

    /// The screen's points in `frame`, as 8-bit greys.
    private func picture(_ frame: CGRect) throws -> [UInt8] {
        let area = frame.integral
        let format = UIGraphicsImageRendererFormat()
        format.scale = 1
        format.preferredRange = .standard
        let image = UIGraphicsImageRenderer(size: area.size, format: format).image { _ in
            window.drawHierarchy(in: window.bounds.offsetBy(dx: -area.minX, dy: -area.minY), afterScreenUpdates: true)
        }
        let drawn = try XCTUnwrap(image.cgImage)
        var pixels = [UInt8](repeating: 0, count: drawn.width * drawn.height)
        let context = try XCTUnwrap(CGContext(
            data: &pixels, width: drawn.width, height: drawn.height, bitsPerComponent: 8, bytesPerRow: drawn.width,
            space: CGColorSpaceCreateDeviceGray(), bitmapInfo: CGImageAlphaInfo.none.rawValue))
        context.draw(drawn, in: CGRect(x: 0, y: 0, width: drawn.width, height: drawn.height))
        return pixels
    }

    /// The share of points of `a` that `b` has nothing like in that place or beside it: the copy may be drawn a part of
    /// a point away, and what is around round corners and under a see-through card is blurred by the menu.
    private static func difference(_ a: [UInt8], _ b: [UInt8], width: Int) -> Double {
        guard a.count == b.count, !a.isEmpty, width > 0 else { return 1 }
        let beside = [-width - 1, -width, -width + 1, -1, 0, 1, width - 1, width, width + 1]
        let missing = a.indices.filter { point in
            !beside.contains { b.indices.contains(point + $0) && abs(Int(a[point]) - Int(b[point + $0])) <= 40 }
        }
        return Double(missing.count) / Double(a.count)
    }

    /// Presses the target; the lifted copy must stand in its place and look like it.
    private func assertLifted(_ id: String, name: String, line: UInt = #line) async throws {
        let frame = try record.place(id).frame
        let before = try picture(frame)
        _ = try await press(id, line: line)
        let lifted = try element("chat.menu.lifted", line: line).frame
        for (edge, a, b) in [("left", lifted.minX, frame.minX), ("right", lifted.maxX, frame.maxX),
                             ("top", lifted.minY, frame.minY), ("bottom", lifted.maxY, frame.maxY)] {
            XCTAssertEqual(a, b, accuracy: 1, "\(name): \(edge)", line: line)
        }
        XCTAssertGreaterThan(Set(before).count, 5, "\(name): something is drawn", line: line)
        let share = Self.difference(before, try picture(frame), width: Int(frame.integral.width))
        XCTAssertLessThan(share, 0.03, "\(name): the same picture", line: line)
    }

    // MARK: - The row

    func testNoActionButtonInTheRow() async throws {
        let two = ChatFeed.Siblings(index: 2, count: 2, ids: [3, 2])
        let messages = [ChatFixture.message(1, "user", "How far?"), ChatFixture.message(2, "assistant", "Two left", siblings: two)]
        _ = try await openMain(messages)
        let seen = elements()
        let titles: [ChatMessageMenuItem] = [.copy, .ask, .edit, .regenerate, .previousVersion(0), .nextVersion(0)]
        for title in titles.map(\.title) + ["Previous", "Next"] {
            XCTAssertFalse(seen.contains { $0.label == title && $0.object.accessibilityTraits.contains(.button) }, title)
        }
        XCTAssertFalse(seen.contains { $0.id == "chat.message.quote" })
        XCTAssertEqual(try element("chat.message.version").label, "Version 2 of 2")
        _ = try await press("text#0")
        XCTAssertEqual(menuItems, ["chat.menu.copy", "chat.menu.ask", "chat.menu.regenerate", "chat.menu.previous"])
    }

    func testEveryDrawnPieceHasATarget() async throws {
        let text = "Done.\n\n:::artifact key=\"notes\" kind=\"document\" title=\"Notes\"\nx\n:::\n\n"
            + Self.question("Which release?")
        let kinds: [(kind: String, json: String)] = [
            ("steps", #"{"steps":[{"name":"Read","ok":true}]}"#),
            ("sources", ##"{"sources":[{"kind":"slack","title":"#general","ref":"r1"}]}"##),
            ("remember_mark", #"{"rule":"I prefer short answers"}"#),
            ("knowledge_mark", #"{"kind":"note"}"#),
            ("published_link", #"{"title":"Quarterly plan","url":"https://claude.ai/artifact/PrbbeQQQQQQQQQQQQQQQQQ"}"#),
            ("attachment", #"{"id":5,"name":"notes.pdf","mime":"application/pdf","size":20480}"#),
            ("routing_note", #"{"actual_model":"gpt-x","actual_provider":"codex","mode":"pinned"}"#),
            ("error", #"{"code":"timeout"}"#),
            ("newer", "{}")
        ]
        let words = ChatPart(kind: ChatPartKind.text, payload: .object(["text": .string(text)]), fallback: ChatPartFallback(text: text))
        let message = Self.reply([words] + (try kinds.map { try Self.part($0.kind, $0.json) }) + [try Self.slackApproval()],
                                 edited: [Self.editedPlan])
        let parts = ChatMessageParts.parts(for: message)
        XCTAssertEqual(Set(parts.map(\.kind)), Set(ChatPartKind.all + ["newer"]), "one part of every kind")
        _ = try await openShared([message])

        let inTitle = [ChatPartKind.question, ChatPartKind.approval, ChatPartKind.steps]
        let pieces = ChatReplyPieces.split(parts, context: ChatPartContext(message: message)).filter { !inTitle.contains($0.part.kind) }
        let expected = Set(pieces.map(\.id) + ["question:scope", "approval:5", "steps", "edited:q3#2"])
        XCTAssertEqual(Set(record.places.map(\.id)), expected)
        for id in expected { XCTAssertFalse(try record.place(id).frame.isEmpty, id) }
    }

    // MARK: - What is lifted

    func testOwnMessageIsLifted() async throws {
        let file = ChatFeed.Attachment(id: 1, name: "plan.pdf", mime: "application/pdf", size: 120_000)
        // A file alone has no words to copy.
        for (name, text, items) in [
            ("text, skill and file", "Use skill notes: load it with load_skill first.\n\nLook", ["chat.menu.copy", "chat.menu.edit"]),
            ("a file alone", "", ["chat.menu.edit"])
        ] {
            let own = ChatFeed.Message(id: 1, role: "user", text: text, createdAt: ChatFixture.now, attachments: [file])
            _ = try await openMain([own, Self.last("assistant")])
            try await assertLifted("own", name: name)
            XCTAssertEqual(menuItems, items, name)
            let lifted = try element("chat.menu.lifted")
            let item = try element(items[0]).frame
            XCTAssertEqual(item.maxX, lifted.frame.maxX, accuracy: 1, "\(name): the menu is at the bubble's right edge")
            XCTAssertGreaterThanOrEqual(item.minY, lifted.frame.maxY, name)
            XCTAssertFalse(lifted.label.isEmpty, name)
        }
    }

    /// Nothing can be done to a file alone while an answer runs: no press target takes the touch, VoiceOver has no
    /// action, and a press that comes anyway opens no empty menu.
    func testAMessageWithoutItemsOpensNoMenu() async throws {
        let file = ChatFeed.Attachment(id: 1, name: "plan.pdf", mime: "application/pdf", size: 120_000)
        let own = ChatFeed.Message(id: 1, role: "user", text: "", createdAt: ChatFixture.now, attachments: [file])
        _ = try await openMain([own], lease: ChatFeed.Lease(owner: "hub", turnID: "t1"))
        let place = try record.place("own")
        XCTAssertEqual(place.action.items, [])
        place.action.press(place.id, place.title, place.frame)
        await settle()
        XCTAssertFalse(isUp)
    }

    func testAReplysTextIsLifted() async throws {
        _ = try await openMain([ChatFixture.message(2, "assistant", "**Two** criteria left"), Self.last()])
        try await assertLifted("text#0", name: "a reply")
        let lifted = try element("chat.menu.lifted")
        XCTAssertEqual(try element("chat.menu.copy").frame.minX, lifted.frame.minX, accuracy: 1, "at the bubble's left edge")
    }

    /// A reply that leaves no room for the menu keeps its top and ends above the menu; nothing of it is behind or below.
    func testALongReplyIsCutAboveTheMenu() async throws {
        _ = try await openMain([ChatFixture.message(2, "assistant", (1...60).map { "Line \($0)." }.joined(separator: "\n\n"))])
        _ = try await press("text#0")
        let lifted = try element("chat.menu.lifted").frame
        XCTAssertGreaterThan(lifted.height, 200)
        XCTAssertLessThan(lifted.maxY, try element("chat.menu.copy").frame.minY)
        XCTAssertGreaterThanOrEqual(lifted.minY, window.safeAreaInsets.top)
    }

    /// The bubble's own edge, beside its words: the same colour down a whole piece, faded at the end of a cut one. An own
    /// message: a reply's grey is nearly the cover's.
    func testOnlyACutPieceFadesAtItsEnd() async throws {
        for (name, text, isCut) in [("tall", (1...60).map { "Line \($0)." }.joined(separator: "\n\n"), true),
                                    ("short", "One.\n\nTwo.\n\nThree.", false)] {
            _ = try await openMain([ChatFixture.message(2, "user", text)])
            _ = try await press("own")
            let lifted = try element("chat.menu.lifted").frame
            func grey(_ y: CGFloat) throws -> Int { Int(try picture(CGRect(x: lifted.maxX - 5, y: y, width: 1, height: 1))[0]) }
            // At the height where the round corner has just begun.
            let (middle, end) = (try grey(lifted.midY), try grey(lifted.maxY - Radius.bubble))
            if isCut {
                XCTAssertGreaterThan(abs(middle - end), 20, name)
            } else {
                XCTAssertEqual(middle, end, accuracy: 1, name)
            }
            close()
        }
    }

    func testEditedArtifactIsLifted() async throws {
        let words = ChatPart(kind: ChatPartKind.text, payload: .object(["text": .string("I changed the plan.")]),
                             fallback: ChatPartFallback(text: "I changed the plan."))
        _ = try await openShared([Self.reply([words], edited: [Self.editedPlan]), Self.last("assistant")])
        try await assertLifted("edited:q3#2", name: "the changed artifact")
        XCTAssertEqual(menuItems, ["chat.menu.copy", "chat.menu.ask", "chat.menu.regenerate"])
        XCTAssertEqual(record.openedArtifacts, 0, "the viewer does not open")
    }

    /// The question is the whole reply: its title is the only place to press.
    func testReplyOfCardsAloneHasAMenu() async throws {
        _ = try await openMain([ChatFixture.message(2, "assistant", Self.question("Which release?"))])
        XCTAssertEqual(Set(record.places.map(\.id)), ["question:scope"])
        _ = try await press("question:scope")
        XCTAssertTrue(Set(menuItems).isSuperset(of: ["chat.menu.copy", "chat.menu.ask"]), "\(menuItems)")
        XCTAssertEqual(try element("chat.menu.lifted").label, "Which release?")
    }

    /// The model may number the questions of two cards alike.
    func testThePressedQuestionOfTwoWithOneIDIsLifted() async throws {
        let cards = ["Which release?", "Which day?"].map { title in
            ChatPart(kind: ChatPartKind.text, payload: .object(["text": .string(Self.question(title))]),
                     fallback: ChatPartFallback(text: title))
        }
        _ = try await openMain([Self.reply(cards), Self.last("assistant")])
        for title in ["Which day?", "Which release?"] {
            let place = try await press("question:scope", title)
            let lifted = try element("chat.menu.lifted")
            XCTAssertEqual(lifted.label, title)
            XCTAssertTrue(lifted.frame.insetBy(dx: -1, dy: -1).contains(place.frame), "around the title that was pressed")
            try await closeMenu()
        }
    }

    // MARK: - Under the menu

    /// The question and the approval keep their unsent state in their own views.
    func testMenuOverCardKeepsPicksAndEdits() async throws {
        let ask = ChatPart(kind: ChatPartKind.text, payload: .object(["text": .string(Self.question("Which release?"))]),
                           fallback: ChatPartFallback(text: "Which release?"))
        _ = try await openShared([Self.reply([try Self.slackApproval(), ask])])
        // Send works only once an option is picked.
        let isPicked = { [self] in
            elements().contains { $0.label == QuestionPartView.sendLabel && !$0.object.accessibilityTraits.contains(.notEnabled) }
        }
        XCTAssertFalse(isPicked())
        XCTAssertTrue(try XCTUnwrap(elements().first { $0.label == "v2" }).object.accessibilityActivate())
        let field = try XCTUnwrap(textView("Hello team"), "the approval's text can be edited")
        // No keyboard comes: it would change the screen's size at a moment of its own.
        (field as? UITextView)?.inputView = UIView()
        XCTAssertTrue(field.becomeFirstResponder())
        (field as? UIKeyInput)?.insertText(" and all")
        await settle()
        XCTAssertTrue(isPicked())
        XCTAssertNotNil(textView("Hello team and all"))
        for target in ["question:scope", "approval:5"] {
            _ = try await press(target)
            XCTAssertTrue(field.isFirstResponder, "\(target): the field keeps the keyboard, so the screen keeps its size")
            try await closeMenu()
            XCTAssertTrue(textView("Hello team and all") === field, "\(target): the edit is still there")
            XCTAssertTrue(isPicked(), "\(target): the pick is still there")
        }
    }

    /// The owner types an answer of their own and presses the question over it.
    func testMenuKeepsTheKeyboardOfAnAnswer() async throws {
        _ = try await openMain([ChatFixture.message(2, "assistant", Self.question("Which release?"))])
        let field = try XCTUnwrap(cardField(), "the answer's own field")
        // No keyboard comes: it would change the screen's size at a moment of its own.
        (field as? UITextView)?.inputView = UIView()
        XCTAssertTrue(field.becomeFirstResponder())
        (field as? UIKeyInput)?.insertText("v3")
        await settle()
        _ = try await press("question:scope")
        XCTAssertTrue(field.isFirstResponder)
        try await closeMenu()
        XCTAssertTrue(field.isFirstResponder)
        XCTAssertTrue(textView("v3") === field)
    }

    /// The one text field in the feed's cards.
    private func cardField() -> UIView? {
        func find(in view: UIView) -> UIView? {
            if view is UITextInput, view is UIKeyInput, !(view is PhoneComposerUITextView) { return view }
            return view.subviews.lazy.compactMap(find).first
        }
        return window.flatMap(find)
    }

    func testTheLayerIsModalAndEscapes() async throws {
        _ = try await openMain([ChatFixture.message(2, "assistant", "Two left"), Self.last()])
        _ = try await press("text#0")
        XCTAssertTrue(elements().contains(where: \.isModal), "VoiceOver stays in the layer")
        try await closeMenu()
        XCTAssertFalse(elements().contains(where: \.isModal))
    }

    // MARK: - Choices

    func testAskPutsTheMessageInThePassageSheet() async throws {
        _ = try await openMain([ChatFixture.message(2, "assistant", "Two left"), Self.last()])
        _ = try await press("text#0")
        try await choose("ask")
        XCTAssertFalse(isUp)
        XCTAssertEqual(try passagePicker().text, "Two left")
    }

    /// The words the owner asks about are the ones pressed, also when the message goes meanwhile.
    func testPassageSheetOutlivesItsMessage() async throws {
        let chat = try await openMain([ChatFixture.message(2, "assistant", "Two left"), Self.last()])
        _ = try await press("text#0")
        try await choose("ask")
        publish(chat.center, [Self.last()])
        await settle()
        let picker = try passagePicker()
        XCTAssertEqual(picker.text, "Two left")
        picker.selectedRange = NSRange(location: 0, length: 3)
        await settle()
        let button = try XCTUnwrap(elements().last { $0.label == PassagePickerSheet.askLabel && $0.object.accessibilityTraits.contains(.button) })
        XCTAssertTrue(button.object.accessibilityActivate())
        await settle()
        chat.shown.isCovered = true
        await settle()
        XCTAssertEqual(chat.center.drafts.draft(7).quotes.map(\.quote), ["Two"])
    }

    private func passagePicker() throws -> UITextView {
        func find(in view: UIView) -> UITextView? {
            if let field = view as? UITextView, !field.isEditable, field.isSelectable, field.text == "Two left" { return field }
            return view.subviews.lazy.compactMap(find).first
        }
        return try XCTUnwrap(window.flatMap(find), "the passage sheet is open")
    }

    // MARK: - What ends the menu, and what does not

    func testBackgroundKeepsTheMenu() async throws {
        let chat = try await openMain([ChatFixture.message(2, "assistant", "Two left"), Self.last()])
        _ = try await press("text#0")
        let sent = recorder.sent.count
        for (phase, name) in [(ScenePhase.background, UIApplication.didEnterBackgroundNotification),
                              (.active, UIApplication.willEnterForegroundNotification)] {
            chat.shown.phase = phase
            NotificationCenter.default.post(name: name, object: UIApplication.shared)
            await settle()
            XCTAssertTrue(isUp, "\(phase)")
        }
        XCTAssertEqual(recorder.sent.count, sent, "nothing was sent")
    }

    func testLeavingDropsTheMenu() async throws {
        let messages = [ChatFixture.message(2, "assistant", "Two left"), Self.last()]
        let chat = try await openMain(messages, lease: ChatFeed.Lease(owner: "hub", turnID: "t1"))
        try composerField().insertText("Queued words")
        await settle()
        let send = try XCTUnwrap(elements().first { $0.label == ChatComposerModel.sendLabel && $0.object.accessibilityTraits.contains(.button) })
        XCTAssertTrue(send.object.accessibilityActivate())
        await settle()
        XCTAssertEqual(try composerField().text, "", "the message waits for the answer")
        _ = try await press("text#0")
        chat.shown.isCovered = true
        await settle()
        XCTAssertEqual(chat.center.drafts.draft(7).text, "Queued words", "the queue went back, and the draft is kept")
        chat.shown.isCovered = false
        await settle()
        XCTAssertFalse(isUp, "back on the screen")

        _ = try await press("text#0")
        close()
        _ = try await openMain(chat.center)
        XCTAssertFalse(isUp, "a new screen")
        XCTAssertEqual(try composerField().text, "Queued words")
    }

    func testTheMenuGoesWithItsMessage() async throws {
        let message = ChatFixture.message(2, "assistant", "Two left")
        let chat = try await openMain([message, Self.last()])
        _ = try await press("text#0")
        publish(chat.center, [Self.last()])
        await settle()
        XCTAssertFalse(isUp, "the message is gone")

        publish(chat.center, [message, Self.last()])
        await settle()
        XCTAssertFalse(isUp, "the menu does not come back with its message")
        _ = try await press("text#0")
        publish(chat.center, [ChatFixture.message(3, "assistant", "Other"), ChatFixture.message(4, "assistant", Self.tall)])
        await settle()
        XCTAssertFalse(isUp, "another feed")
        XCTAssertTrue(elements().contains { $0.label == "Other" }, "the feed is there and usable")
    }

    /// A turn of the phone, the keyboard and a taller composer all change the size of what the menu covers.
    func testTheMenuGoesWithTheScreensSize() async throws {
        let chat = try await openMain([ChatFixture.message(2, "assistant", "Two left"), Self.last()])
        _ = try await press("text#0")
        chat.shown.bottom = 200
        await settle()
        XCTAssertFalse(isUp)
        _ = try await press("text#0")
        chat.shown.bottom = 0
        await settle()
        XCTAssertFalse(isUp)
    }

    // MARK: - The Tune chat

    private func openTune(_ tune: TuneFeed) async throws -> ChatsCenter {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let session = try await openedWatchman(center, tune)
        let inbox = InboxInputs(capability: "on", hubName: "Acme Mac", grants: .all, now: ChatFixture.now)
        let framed: (ChatFeed.Message, AnyView) -> AnyView? = { message, row in
            guard message.id == 2 else { return nil }
            return AnyView(VStack { row; HStack { Button("OK") {}; Button("Correct…") {} } })
        }
        _ = try await open(TuneChatPane(
            session: session, chats: center, inbox: InboxCenter(transport: FakeInboxHub().transport),
            shot: InboxTuneShot(gate: Self.inputs(), inbox: inbox), messageFrame: framed
        ) { EmptyView() })
        return center
    }

    func testTheMenuIsInTheTuneChat() async throws {
        let center = try await openTune(Self.record())
        let accessory = { [self] in Set(elements().map(\.label)).isSuperset(of: ["OK", "Correct…"]) }
        XCTAssertTrue(accessory())
        XCTAssertFalse(elements().contains { $0.label == ChatMessageMenuItem.regenerate.title }, "no button in the row")
        _ = try await press("text#0")
        XCTAssertEqual(menuItems, ["chat.menu.copy", "chat.menu.ask", "chat.menu.regenerate", "chat.menu.next"])
        XCTAssertTrue(accessory(), "the row's own answers stay")
        publish(center, Self.record(messages: [ChatFixture.message(1, "user", "How far?")]))
        await settle()
        XCTAssertFalse(isUp, "its message is gone")
        XCTAssertFalse(accessory())
    }

    // MARK: - The error card

    /// Its detail is selected where the text of a chat is; under the menu a long press is the menu's.
    func testAnErrorsDetailIsNotSelectableUnderTheMenu() async throws {
        let failed = ChatFeed.Message(id: 2, role: "assistant", text: "", status: "partial", errorCode: "rate_limit",
                                      errorMessage: "429 too many requests", createdAt: ChatFixture.now)
        _ = try await openMain([failed])
        XCTAssertFalse(record.selections.isEmpty, "the detail is drawn")
        XCTAssertFalse(record.selections.contains(true))
        record.selections = []
        let context = ChatPartContext(message: failed)
        let error = try Self.part("error", #"{"code":"rate_limit","message":"429 too many requests"}"#)
        _ = try await open(ChatPartRegistry.view(for: error, context: context).environment(\.chatUIStyle, PhoneChatStyle()))
        XCTAssertEqual(record.selections, [true], "outside a chat with a menu")
    }
}
