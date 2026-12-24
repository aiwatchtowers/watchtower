import AppKit
@testable import ChatUI
import ChatWire
import GRDB
import SwiftUI
import ViewInspector
import WatchtowerChatText
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// What the owner can reach around a helper's feed (spec 2026-12-19-chat-finish §6): Show brings the approval card into
/// the window, the keyboard goes back to the composer, the covered composer takes nothing, and the feed's own lines
/// and buttons do what they say. Which helper is open is in `MainChatHelperFeedTests`.
@MainActor
final class MainChatHelperReachTests: XCTestCase {
    private let start = Date(timeIntervalSince1970: 1_790_000_000)
    private var pool: DatabasePool!
    private var path: String!
    private var client: RecordingChatClient!
    private var vm: ChatViewModel!
    private var window: NSWindow?

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        client = RecordingChatClient()
        answer(page())
        vm = ChatViewModel(client: client, dbPool: pool, provider: .claude)
        vm.select(conversationID: 4)
    }

    override func tearDown() {
        window?.close()
        window = nil
        vm.conversation.stop()
        TestDatabase.cleanup(path: path)
    }

    // MARK: - Show

    /// The card is the last part of an answer far taller than the window.
    func testShowBringsTheCardIntoTheWindowAndTheFeedFollows() async throws {
        try await assertShowReachesTheCard(searchFocus: nil)
    }

    /// The chat was opened from a search hit: its place gives way to the card.
    func testShowLeavesASearchHit() async throws {
        try await assertShowReachesTheCard(searchFocus: 10)
    }

    /// The waiting card is an interrupted turn's, drawn under the last answer.
    func testShowBringsACardUnderTheAnswerIntoTheWindow() async throws {
        try await addOrphans(1)
        try await assertShowReachesTheCard(searchFocus: nil, cardInAnswer: false)
    }

    private func assertShowReachesTheCard(
        searchFocus: Int64?, cardInAnswer: Bool = true, file: StaticString = #filePath, line: UInt = #line
    ) async throws {
        answer(page(waiting: true))
        vm.conversation.focusMessageID = searchFocus
        // A search hit in the app's order: the window, the focus, then the messages. Without one they are there first:
        // a feed that grows past its window is held at its end for a second, and the reader could not be at the top.
        if searchFocus == nil { showLongAnswer(card: cardInAnswer) }
        let host = await hostChat()
        showLongAnswer(card: cardInAnswer)
        await spin(0.3)
        let feed = try feed(in: host)
        await scrollToTop(feed)
        XCTAssertFalse(try cardIsVisible(in: host, feed), "the reader is at the top", file: file, line: line)

        await open()
        await spin(0.2)
        vm.showHelperApproval()
        await spin(0.5)
        XCTAssertNil(vm.openHelperID, file: file, line: line)
        XCTAssertNil(vm.conversation.focusMessageID, file: file, line: line)
        XCTAssertTrue(try cardIsVisible(in: host, feed), "the card is in the window", file: file, line: line)
        XCTAssertEqual(belowTheWindow(feed), 0, accuracy: 2, file: file, line: line)

        let height = feed.documentView?.frame.height ?? 0
        XCTAssertGreaterThan(height, 1_200, "taller than the window", file: file, line: line)
        showLongAnswer(card: cardInAnswer, paragraphs: 70)
        await spin(0.5)
        XCTAssertGreaterThan(feed.documentView?.frame.height ?? 0, height + 100, "the answer grew", file: file, line: line)
        XCTAssertEqual(belowTheWindow(feed), 0, accuracy: 2, "the feed follows the answer", file: file, line: line)
    }

    func testEveryShowJumpsAgain() async throws {
        answer(page(waiting: true))
        showLongAnswer(card: true)
        let host = await hostChat()
        let feed = try feed(in: host)
        for _ in 0..<2 {
            await scrollToTop(feed)
            await open()
            vm.showHelperApproval()
            await spin(0.5)
            XCTAssertTrue(try cardIsVisible(in: host, feed))
        }
    }

    // MARK: - The keyboard

    /// ⌘/ asks for the composer's keyboard with a helper open: the helper goes first.
    func testAskingForTheComposerClosesTheHelper() async throws {
        showAnswer()
        let field = try composer(in: await hostChat())
        await open()
        await spin(0.3)
        vm.requestComposerFocus()
        await spin(0.3)
        XCTAssertNil(vm.openHelperID)
        XCTAssertTrue(window?.firstResponder === field)
    }

    /// A hint's Discuss with a helper open: the composer it fills is on screen, with the keyboard.
    func testAPrefillClosesTheHelper() async throws {
        showAnswer()
        vm.composer.draft = "Mine"
        let field = try composer(in: await hostChat())
        await open()
        await spin(0.3)
        vm.prefillComposer("Why is this slow?")
        await spin(0.3)
        XCTAssertNil(vm.openHelperID)
        XCTAssertEqual(vm.composer.draft, "Mine\nWhy is this slow?")
        XCTAssertTrue(window?.firstResponder === field)
    }

    func testTheCoveredComposerTakesNoKeyboardAndSendsNothing() async throws {
        showAnswer()
        vm.composer.draft = "Not this one"
        let field = try composer(in: await hostChat())
        XCTAssertEqual(window?.makeFirstResponder(field), true)
        await open()
        await spin(0.3)
        XCTAssertFalse(window?.firstResponder === field, "the owner was typing when the helper opened")
        window?.makeFirstResponder(field)
        XCTAssertFalse(window?.firstResponder === field)
        field.doCommand(by: #selector(NSResponder.insertNewline(_:)))
        for _ in 0..<100 { await Task.yield() }
        XCTAssertTrue(client.turns.isEmpty)
        XCTAssertEqual(vm.composer.draft, "Not this one")

        vm.closeHelper()
        await spin(0.3)
        XCTAssertEqual(window?.makeFirstResponder(field), true, "the draft is the owner's again")
        field.doCommand(by: #selector(NSResponder.insertNewline(_:)))
        for _ in 0..<10_000 where client.turns.isEmpty { await Task.yield() }
        XCTAssertEqual(client.turns.count, 1)
    }

    /// A composer that comes up under an open helper (the ⌘/ panel's takes the keyboard when it appears).
    func testAComposerAppearingUnderAHelperTakesNoKeyboard() async throws {
        showAnswer()
        await open()
        let chatVM: ChatViewModel = vm
        let host = await hostInWindow(ChatHelperCover(chatVM: chatVM) {
            ChatComposerField(text: .constant(""), isStreaming: false, config: ChatComposerFieldConfig(placeholder: "Ask", autoFocus: true),
                              onSend: {}, onStop: nil)
        }.environment(AppState()))
        let field = try composer(in: host)
        XCTAssertFalse(window?.firstResponder === field)
    }

    func testBackGivesTheKeyboardToTheComposer() async throws {
        try await assertTheKeyboardReturns { try self.helperFeed().find(AgentFeedHeader.self).find(ViewType.Button.self).tap() }
    }

    func testEscGivesTheKeyboardToTheComposer() async throws {
        try await assertTheKeyboardReturns {
            let esc = try XCTUnwrap(NSEvent.keyEvent(
                with: .keyDown, location: .zero, modifierFlags: [], timestamp: 0, windowNumber: self.window?.windowNumber ?? 0,
                context: nil, characters: "\u{1b}", charactersIgnoringModifiers: "\u{1b}", isARepeat: false, keyCode: 53
            ))
            self.window?.sendEvent(esc)
        }
    }

    func testShowGivesTheKeyboardToTheComposer() async throws {
        answer(page(waiting: true))
        try await assertTheKeyboardReturns { try self.helperFeed().find(button: "Show").tap() }
    }

    private func assertTheKeyboardReturns(
        file: StaticString = #filePath, line: UInt = #line, after close: () throws -> Void
    ) async throws {
        showAnswer()
        let field = try composer(in: await hostChat())
        await open()
        await spin(0.3)
        XCTAssertFalse(window?.firstResponder === field, file: file, line: line)
        try close()
        await spin(0.3)
        XCTAssertNil(vm.openHelperID, file: file, line: line)
        XCTAssertTrue(window?.firstResponder === field, file: file, line: line)
    }

    // MARK: - The feed's lines and buttons

    func testAWaitingHelperSaysSoAndShowLeadsToTheChat() async throws {
        answer(page(waiting: true))
        showAnswer()
        await open()
        let feed = try helperFeed()
        XCTAssertNoThrow(try feed.find(text: "Waiting for your approval in the chat"))
        try feed.find(button: "Show").tap()
        XCTAssertNil(vm.openHelperID)
    }

    func testAFailedReadSaysSoAndRetryReadsAgain() async throws {
        answer(nil)
        showAnswer()
        await open()
        let feed = try helperFeed()
        XCTAssertNoThrow(try feed.find(text: "Couldn’t read this helper’s work."))
        answer(page())
        try feed.find(button: "Retry").tap()
        for _ in 0..<10_000 where vm.openedHelper?.feed.page == nil { await Task.yield() }
        XCTAssertNotNil(vm.openedHelper?.feed.page)
        XCTAssertThrowsError(try helperFeed().find(button: "Retry"))
    }

    func testTheFeedSaysItIsReadOnly() async throws {
        showAnswer()
        await open()
        XCTAssertNoThrow(try helperFeed().find(text: "This helper works for the chat. Write in the chat itself."))
        XCTAssertThrowsError(try helperFeed().find(ChatComposerField.self))
        XCTAssertThrowsError(try helperFeed().find(text: "Waiting for your approval in the chat"))
    }

    func testTheEventsLeftOutAndTheFailureAreNamed() async throws {
        answer(ChatHelperPage(task: "Compare", status: "failed", error: "The file is gone", dropped: 12,
                              events: [text("Looking")], nextSeq: 0))
        showAnswer(helperStatus: "failed")
        await open()
        let feed = try helperFeed()
        XCTAssertNoThrow(try feed.find(text: "12 events not shown"))
        XCTAssertNoThrow(try feed.find(ViewType.Text.self) { try $0.string().contains("The file is gone") })
    }

    /// The feed is read only: a question stays readable, with no field and no Send.
    func testAQuestionInTheFeedTakesNoAnswer() async throws {
        let fence = #"{"questions":[{"question":"Which region?","options":[{"label":"North"},{"label":"South"}]}]}"#
        answer(ChatHelperPage(task: "Compare", status: "done",
                              events: [text("Before I go on.\n\n```watchtower-question\n\(fence)\n```")], nextSeq: 0))
        showAnswer(helperStatus: "done")
        await open()
        let card = try helperFeed().find(QuestionPartView.self)
        XCTAssertNoThrow(try card.find(text: "North"))
        XCTAssertThrowsError(try card.find(button: QuestionPartView.sendLabel))
        for option in card.findAll(ViewType.Button.self) { XCTAssertTrue(option.isDisabled()) }
        let host = try await hostInWindow(helperView())
        XCTAssertFalse(Self.views(NSTextView.self, in: host).contains(where: \.isEditable), "no field to type in")
        XCTAssertFalse(Self.views(NSTextField.self, in: host).contains(where: \.isEditable))
    }

    /// The Agent step of the answer, in the chat's own feed.
    func testAClickOnTheAgentStepOpensItsHelper() async throws {
        showAnswer(status: "partial")
        let thread = ChatThreadView(chatVM: vm, ownerName: "Alex").environment(AppState())
        try thread.inspect().find(viewWithAccessibilityIdentifier: "chat.step.helper").button().tap()
        XCTAssertEqual(vm.openHelperID, 3)
    }

    // MARK: - The data

    private func text(_ text: String) -> ChatHelperPage.Event { .init(seq: 0, kind: "text", text: text, startedAt: start) }

    private func page(waiting: Bool = false) -> ChatHelperPage {
        ChatHelperPage(task: "Compare the regions", status: "running", events: [
            .init(seq: 0, kind: "tool", name: "search", ok: waiting ? nil : true, isWaiting: waiting, summary: "Reading notes",
                  startedAt: start, endedAt: waiting ? nil : start)
        ], nextSeq: 0)
    }

    private func answer(_ page: ChatHelperPage?) {
        client.answer = { op in
            guard case .chatHelper = op else { return nil }
            return page.map { .applied(.helper($0)) } ?? .refused(code: "not_found", message: "no such helper")
        }
    }

    private func apply(_ messages: [ChatFeed.Message], running: Bool) {
        let lease = running ? ChatFeed.Lease(owner: "hub", turnID: "t1") : nil
        vm.conversation.store.apply(.snapshot(ChatFeed(conversation: .init(id: 4, title: "Q4 report", lease: lease), messages: messages)))
        vm.feedChanged()
    }

    private func helper(_ status: String) -> ChatFeed.Helper {
        .init(id: 3, toolID: "a", step: 0, type: "Explore", description: "The regions", status: status, startedAt: start,
              endedAt: status == "running" ? nil : start + 20)
    }

    private func showAnswer(status: String = "complete", helperStatus: String = "running") {
        apply([.init(id: 2, role: "assistant", text: "Answer", status: status, createdAt: start,
                     steps: [.init(name: "Agent", outcome: .running, summary: "Explore")], helpers: [helper(helperStatus)])],
              running: status == "partial")
    }

    private func showLongAnswer(card: Bool, paragraphs: Int = 60) {
        let long = Array(repeating: "A line of the answer.", count: paragraphs).joined(separator: "\n\n")
        var parts = [ChatMessageParts.textPart(long, cut: false)]
        if card {
            parts.append(ChatPart(kind: ChatPartKind.approval, payload: .object([
                "id": .integer(70), "tool": .string("create_target"), "status": .string("pending"),
                "args_display": .string(#"{"text":"Call the region"}"#), "turn_id": .string("t1")
            ]), fallback: ChatPartFallback(text: "card")))
        }
        apply([
            .init(id: 10, role: "user", text: "Compare the regions", createdAt: start),
            .init(id: 12, role: "assistant", text: long, status: "partial", createdAt: start, parts: parts, helpers: [helper("running")])
        ], running: true)
    }

    private func addOrphans(_ count: Int) async throws {
        try await pool.write { db in
            for _ in 0..<count { _ = try TestDatabase.insertAgentAction(db, conversationID: 4, turnID: "turn-gone") }
        }
        vm.actionFeed.refresh()
        vm.feedChanged()
        await vm.engineCallsSettled()
        XCTAssertEqual(vm.unattachedActions.count, count)
    }

    /// Opens helper 3 and returns once its read is in: it runs on a task the test cannot await.
    private func open(file: StaticString = #filePath, line: UInt = #line) async {
        vm.openHelper(3)
        for _ in 0..<10_000 {
            if let feed = vm.openedHelper?.feed, feed.page != nil || feed.loadFailed { return }
            await Task.yield()
        }
        XCTFail("the helper's feed was never read", file: file, line: line)
    }

    // MARK: - The views

    private func helperView() throws -> some View {
        ChatHelperFeedView(chatVM: vm, opened: try XCTUnwrap(vm.openedHelper), referenceDate: start + 72).environment(AppState())
    }

    private func helperFeed() throws -> InspectableView<ViewType.ClassifiedView> { try helperView().inspect() }

    private func hostChat() async -> NSView {
        let chatVM: ChatViewModel = vm
        return await hostInWindow(
            ChatHelperCover(chatVM: chatVM) {
                ChatThreadView(chatVM: chatVM, ownerName: "Alex")
                MainChatComposer(chatVM: chatVM, maxHeight: 120)
            }
            .environment(AppState())
            .environment(\.chatUIStyle, MarkedCardStyle())
            .macChatStyle(hooks: ChatMacArtifactHooks())
        )
    }

    private func composer(in host: NSView) throws -> PastingTextView {
        try XCTUnwrap(Self.views(PastingTextView.self, in: host).first)
    }

    /// The chat's feed: the tallest content in the window.
    private func feed(in host: NSView) throws -> NSScrollView {
        func height(_ scroll: NSScrollView) -> CGFloat { scroll.documentView?.frame.height ?? 0 }
        return try XCTUnwrap(Self.views(NSScrollView.self, in: host).max { height($0) < height($1) })
    }

    /// How far the feed's end is below the window: the feed is laid out from its end, which is at offset 0.
    private func belowTheWindow(_ feed: NSScrollView) -> CGFloat { feed.contentView.bounds.minY }

    private func scrollToTop(_ feed: NSScrollView) async {
        let clip = feed.contentView
        clip.scroll(to: NSPoint(x: 0, y: (feed.documentView?.frame.height ?? 0) - clip.bounds.height))
        feed.reflectScrolledClipView(clip)
        await spin(0.2)
    }

    private func cardIsVisible(in host: NSView, _ feed: NSScrollView) throws -> Bool {
        guard let card = Self.views(CardMarkerView.self, in: host).first else { return false }
        let frame = card.convert(card.bounds, to: nil)
        return frame.height > 20 && feed.contentView.convert(feed.contentView.bounds, to: nil).insetBy(dx: 0, dy: -1).contains(frame)
    }

    private func hostInWindow(_ view: some View) async -> NSView {
        let host = NSHostingView(rootView: view)
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 700, height: 600), styleMask: [.borderless],
                              backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        self.window = window
        await spin(0.3)
        return host
    }

    /// Runs the window's layout and the main queue's blocks. A nested run loop alone leaves those blocks waiting: an
    /// async test is itself one of them.
    private func spin(_ seconds: TimeInterval) async {
        let end = Date().addingTimeInterval(seconds)
        while Date() < end {
            RunLoop.main.run(until: Date().addingTimeInterval(0.02))
            await withCheckedContinuation { done in DispatchQueue.main.async { done.resume() } }
        }
    }

    private static func views<V: NSView>(_ type: V.Type, in view: NSView) -> [V] {
        (view as? V).map { [$0] } ?? view.subviews.flatMap { views(type, in: $0) }
    }
}

/// The app's card with an AppKit view behind it, so a test reads where the card stands in the window.
private struct MarkedCardStyle: ChatUIStyle {
    private let app = DesignKitChatStyle()

    func primaryButton(_ title: String, action: @escaping () -> Void) -> AnyView { app.primaryButton(title, action: action) }
    func secondaryButton(_ title: String, action: @escaping () -> Void) -> AnyView { app.secondaryButton(title, action: action) }
    func card<C: View>(@ViewBuilder _ content: () -> C) -> AnyView { app.card(content) }
    func chip(_ title: String) -> AnyView { app.chip(title) }
    func approvalCard(_ content: AnyView, outlined: Bool) -> AnyView {
        AnyView(app.approvalCard(content, outlined: outlined).background(CardMarker()))
    }
}

private struct CardMarker: NSViewRepresentable {
    func makeNSView(context: Context) -> CardMarkerView { CardMarkerView() }
    func updateNSView(_ view: CardMarkerView, context: Context) {}
}

private final class CardMarkerView: NSView {}
