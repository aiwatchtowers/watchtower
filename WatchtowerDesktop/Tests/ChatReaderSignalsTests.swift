import AppKit
import ChatUI
import ChatWire
import GRDB
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// What each screen's composer tells its feed (`ChatReaderSignals`): a send by the reader goes to the newest end even
/// from 600 pt above it, over the screen's real view.
@MainActor
final class ChatReaderSignalsTests: XCTestCase {
    private var windows: [NSWindow] = []
    private var pool: DatabasePool!
    private var path: String!
    private var ai: ScriptedAIService!
    private var gate: EmbeddedStreamGate!

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        ai = ScriptedAIService()
        gate = EmbeddedStreamGate(limit: 1)
    }

    override func tearDown() {
        windows.forEach { $0.close() }
        windows = []
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    // MARK: - One send per screen

    func testAnOwnSendInTheMainChatGoesToTheEnd() async throws {
        let client = RecordingChatClient()
        client.answer = { op in
            guard case .turn = op else { return nil }
            return .applied(.turn(ChatTurnStarted(userMessageID: 101, assistantMessageID: 102, turnID: "t1")))
        }
        let vm = ChatViewModel(client: client, dbPool: pool)
        defer { vm.conversation.stop() }
        vm.select(conversationID: 4)
        vm.conversation.stop()
        let messages = (1...40).map { id in
            ChatFeed.Message(id: Int64(id), role: id.isMultiple(of: 2) ? "user" : "assistant",
                             text: Self.paragraph(id), createdAt: Date(timeIntervalSince1970: 1_800_000_000))
        }
        let chat = ChatFeed.Conversation(id: 4, title: "Plan")
        vm.conversation.store.apply(.snapshot(ChatFeed(conversation: chat, messages: messages)))
        let (appState, _) = LinearConnectionDetailTests.wired()
        let scroll = try open(ChatThreadView(chatVM: vm, ownerName: "Sam").environment(appState))
        try scrollUp(scroll)

        vm.composer.draft = "What is next?"
        await vm.sendDraft()
        settle()
        // The host's answer: the message and the reply that has begun.
        let turn = [
            ChatFeed.Message(id: 101, role: "user", text: "What is next?", createdAt: Date(timeIntervalSince1970: 1_800_000_100)),
            ChatFeed.Message(id: 102, role: "assistant", text: "The plan.", status: "partial",
                             createdAt: Date(timeIntervalSince1970: 1_800_000_100))
        ]
        vm.conversation.store.apply(.snapshot(ChatFeed(conversation: chat, messages: messages + turn)))
        settle()
        XCTAssertEqual(vm.messages.last?.id, 102)
        XCTAssertEqual(offset(scroll), 0, accuracy: 1)
    }

    func testAnOwnSendInAnEmbeddedChatGoesToTheEnd() async throws {
        let engine = try await embeddedChat(turns: 12)
        let scroll = try open(EmbeddedChatView(engine: engine, placeholder: "Ask"))
        try scrollUp(scroll)

        engine.draft = "What is next?"
        XCTAssertTrue(engine.sendDraft())
        await engine.finished()
        settle()
        XCTAssertEqual(engine.messages.last { $0.message.isUser }?.message.text, "What is next?")
        XCTAssertEqual(offset(scroll), 0, accuracy: 1)
    }

    func testAnOwnSendInASessionChatGoesToTheEnd() async throws {
        let (vm, model) = try await sessionChat(entries: 40)
        let (appState, _) = LinearConnectionDetailTests.wired()
        let scroll = try open(SessionChatView(vm: vm, sessionID: 7, projectID: 1).environment(appState))
        try scrollUp(scroll)

        model.draft = "What is next?"
        await model.send()
        settle()
        XCTAssertEqual(model.outgoing.map(\.text), ["What is next?"], "the line stands in the feed")
        XCTAssertEqual(offset(scroll), 0, accuracy: 1)
    }

    // MARK: - What counts

    /// A press counts as its turn starts. A message that waits for a slot does not, nor when it goes by itself: the
    /// reader pressed nothing then.
    func testAnEmbeddedChatCountsThePressesThatStartATurn() async throws {
        let engine = engine()
        engine.send("first")
        await engine.finished()
        XCTAssertEqual(engine.ownSends, 1)
        ai.finish(throwing: WatchtowerAIError.exitCode(1, "boom"))
        let failed = await waitForCondition { !engine.isStreaming }
        XCTAssertTrue(failed)
        engine.retry()
        XCTAssertEqual(engine.ownSends, 2, "Retry starts a turn too")
        await engine.finished()

        let waiting = self.engine()
        waiting.send("waits for the slot")
        XCTAssertTrue(waiting.isQueued)
        XCTAssertEqual(waiting.ownSends, 0)
        ai.finish(call: 1)
        let started = await waitForCondition { !waiting.isQueued }
        XCTAssertTrue(started)
        await waiting.finished()
        XCTAssertEqual(waiting.ownSends, 0, "it went by itself")
    }

    /// A line counts at the press that puts it in the feed; an empty draft sends none.
    func testASessionChatCountsEachLineOnce() async throws {
        let (_, model) = try await sessionChat(entries: 1)
        await model.send()
        XCTAssertEqual(model.ownSends, 0)
        model.draft = "One"
        await model.send()
        XCTAssertEqual(model.ownSends, 1)
        await model.sendLine("An answer")
        XCTAssertEqual(model.ownSends, 2)
    }

    /// Only the text field's binding is typing: a draft set by the app is not.
    func testOnlyTheFieldCountsAsTyping() async throws {
        let engine = engine()
        engine.draft = "A starter prompt"
        XCTAssertEqual(engine.edits, 0)
        engine.typedDraft = "A starter prompt!"
        engine.typedDraft = "A starter prompt!"
        XCTAssertEqual(engine.draft, "A starter prompt!")
        XCTAssertEqual(engine.edits, 1, "the same text set again is no change")

        let (_, model) = try await sessionChat(entries: 1)
        model.draft = "Put back"
        XCTAssertEqual(model.edits, 0)
        model.typedDraft = "Put back?"
        XCTAssertEqual(model.draft, "Put back?")
        XCTAssertEqual(model.edits, 1)
    }

    // MARK: - Fixtures

    private static func paragraph(_ id: Int) -> String {
        "Message \(id). " + String(repeating: "A sentence of the conversation. ", count: 8)
    }

    private func engine(_ store: MemoryEmbeddedChatStore? = nil) -> EmbeddedChatEngine {
        let spec = ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: "test", contextID: UUID().uuidString, conversationID: nil),
            persistence: .memory, toolAccess: .draftOnly, ownerInstructions: false, systemPrompt: { "S" },
            emptyHint: "Ask")
        return EmbeddedChatEngine(spec: spec, store: store ?? MemoryEmbeddedChatStore(), aiService: ai, gate: gate)
    }

    private func embeddedChat(turns: Int) async throws -> EmbeddedChatEngine {
        let store = MemoryEmbeddedChatStore()
        for turn in 1...turns {
            let ids = try await store.beginTurn(ownerText: Self.paragraph(turn), turnID: "t\(turn)", provider: nil)
            try await store.saveProgress(messageID: ids.assistantID, text: Self.paragraph(turn + 100))
        }
        let engine = engine(store)
        engine.refresh()
        XCTAssertEqual(engine.messages.count, turns * 2)
        return engine
    }

    private func sessionChat(entries count: Int) async throws -> (WorkbenchesViewModel, WorkchatModel) {
        let entries = (1...count).map { id in
            let kind = id.isMultiple(of: 2) ? "owner" : "agent"
            return #"{"id":"e\#(id)","kind":"\#(kind)","at":"2026-10-16T10:00:00Z","text":"\#(Self.paragraph(id))","conversation":"main"}"#
        }
        let feed = #"{"session_id":7,"cursor":"c1","entries":[\#(entries.joined(separator: ","))],"subagents":[]}"#
        let center = TerminalCenter { FakeTerminalSession(pid: 0) }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "ChatReaderSignalsTests-\(UUID().uuidString)"))
        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults, terminalCenter: center)
        let store = SessionFeedStore(sessionID: 7, runner: FeedRunner(feed: Data(feed.utf8)))
        await store.refresh()
        XCTAssertEqual(store.entries.count, count)
        vm.feedStores[7] = store
        let model = WorkchatModel(sessionID: 7, control: HoldingControl(),
                                  lineDelivery: SessionLineDelivery(terminalCenter: center)) { .claude }
        vm.workchatModels[7] = model
        return (vm, model)
    }

    private struct FeedRunner: CLIRunnerProtocol {
        let feed: Data
        func run(args: [String]) async throws -> Data { feed }
    }

    /// Holds each line: it stays in the feed on its way.
    private final class HoldingControl: WorkchatControl {
        func lineCheck(_ sessionID: Int64) -> SessionControl.LineCheck { .hold(.agentBusy) }
        func workchatLineCheck(_ sessionID: Int64) -> SessionControl.LineCheck { .hold(.agentBusy) }
        func isWorking(_ sessionID: Int64) -> Bool { false }
        func interrupt(_ sessionID: Int64) async throws -> SessionControl.InterruptResult { .notWorking }
        func pendingPermission(_ sessionID: Int64) async throws -> SessionControl.PermissionPrompt? { nil }
        func answerPermission(requestID: Int64, sessionID: Int64, allow: Bool, decidedBy: String) async throws
            -> SessionControl.PermissionAnswer { .notFound }
    }

    // MARK: - The feed in a window that is never shown

    private func open(_ view: some View) throws -> NSScrollView {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 800, height: 600), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        let host = NSHostingView(rootView: view)
        window.contentView = host
        windows.append(window)
        settle()
        return try XCTUnwrap(Self.feedScroll(in: host))
    }

    /// The feed's scroll view: the tallest content, so never the composer's field.
    private static func feedScroll(in view: NSView) -> NSScrollView? {
        func all(_ view: NSView) -> [NSScrollView] { ((view as? NSScrollView).map { [$0] } ?? []) + view.subviews.flatMap(all) }
        return all(view).max { ($0.documentView?.frame.height ?? 0) < ($1.documentView?.frame.height ?? 0) }
    }

    /// How far the view is above the newest end.
    private func offset(_ scroll: NSScrollView) -> CGFloat { scroll.contentView.bounds.origin.y }

    private func scrollUp(_ scroll: NSScrollView, file: StaticString = #filePath, line: UInt = #line) throws {
        XCTAssertEqual(offset(scroll), 0, accuracy: 1, "opens at the end", file: file, line: line)
        for _ in 0..<5 {
            scroll.contentView.scroll(to: NSPoint(x: 0, y: offset(scroll) + 120))
            scroll.reflectScrolledClipView(scroll.contentView)
            settle()
        }
        XCTAssertGreaterThan(offset(scroll), 500, "the reader is above the end", file: file, line: line)
    }

    private func settle() {
        for _ in 0..<40 {
            for window in windows {
                window.contentView?.layoutSubtreeIfNeeded()
                window.displayIfNeeded()
            }
            RunLoop.main.run(until: Date().addingTimeInterval(0.005))
        }
    }
}
