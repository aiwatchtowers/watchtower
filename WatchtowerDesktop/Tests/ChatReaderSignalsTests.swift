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
        let vm = ChatViewModel(client: client, dbPool: pool, provider: .claude)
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
        let scroll = try await open(ChatThreadView(chatVM: vm, ownerName: "Sam").environment(appState))
        try await scrollUp(scroll)

        vm.composer.draft = "What is next?"
        await vm.sendDraft()
        await settle()
        // The host's answer: the message and the reply that has begun.
        let turn = [
            ChatFeed.Message(id: 101, role: "user", text: "What is next?", createdAt: Date(timeIntervalSince1970: 1_800_000_100)),
            ChatFeed.Message(id: 102, role: "assistant", text: "The plan.", status: "partial",
                             createdAt: Date(timeIntervalSince1970: 1_800_000_100))
        ]
        vm.conversation.store.apply(.snapshot(ChatFeed(conversation: chat, messages: messages + turn)))
        await settle()
        XCTAssertEqual(vm.messages.last?.id, 102)
        XCTAssertEqual(offset(scroll), 0, accuracy: 1)
    }

    func testAnOwnSendInAnEmbeddedChatGoesToTheEnd() async throws {
        let engine = try await embeddedChat(turns: 12)
        let scroll = try await open(EmbeddedChatView(engine: engine, placeholder: "Ask"))
        try await scrollUp(scroll)

        engine.draft = "What is next?"
        XCTAssertTrue(engine.sendDraft())
        await engine.finished()
        await settle()
        XCTAssertEqual(engine.messages.last { $0.message.isUser }?.message.text, "What is next?")
        XCTAssertEqual(offset(scroll), 0, accuracy: 1)
    }

    func testAnOwnSendInASessionChatGoesToTheEnd() async throws {
        let (vm, model) = try await sessionChat(entries: 40)
        let (appState, _) = LinearConnectionDetailTests.wired()
        let scroll = try await open(SessionChatView(vm: vm, sessionID: 7, projectID: 1).environment(appState))
        try await scrollUp(scroll)

        model.draft = "What is next?"
        await model.send()
        await settle()
        XCTAssertEqual(model.outgoing.map(\.text), ["What is next?"], "the line stands in the feed")
        XCTAssertEqual(offset(scroll), 0, accuracy: 1)
    }

    /// With no slot free the press still takes the reader to their line, which waits there. When the slot frees, the
    /// line goes by itself: one who has scrolled up again stays where they are.
    func testAQueuedOwnSendGoesToTheEndOnce() async throws {
        let blocker = UUID()
        XCTAssertTrue(gate.tryAcquire(blocker))
        let engine = try await embeddedChat(turns: 12)
        let marks = Marks()
        let scroll = try await open(
            EmbeddedChatView(engine: engine, placeholder: "Ask", accessory: { marks.mark($0.id) }, footer: { EmptyView() })
        )
        try await scrollUp(scroll)

        engine.draft = "What is next?"
        XCTAssertTrue(engine.sendDraft())
        await settle()
        XCTAssertTrue(engine.isQueued)
        XCTAssertEqual(engine.queuedText, "What is next?")
        XCTAssertEqual(offset(scroll), 0, accuracy: 1, "the waiting line is the last thing of the feed")

        try await scrollUp(scroll)
        let (before, height) = (marks.inView, scroll.frame.height)
        XCTAssertFalse(before.isEmpty)
        gate.release(blocker)
        await engine.finished()
        XCTAssertFalse(engine.isQueued)
        await settle()
        XCTAssertGreaterThan(offset(scroll), 500)
        // The composer under the feed drops its "waiting" line: the text keeps its place above the feed's lower edge.
        let lower = scroll.frame.height - height
        for (id, top) in before {
            XCTAssertEqual(try XCTUnwrap(marks.tops[id]), top + lower, accuracy: 1, "message \(id)")
        }
    }

    func testAnOwnSendInTheInboxTunePanelGoesToTheEnd() async throws {
        ProviderCatalogFixture.seedShared()
        let pool = try XCTUnwrap(pool)
        let conversation = try await InboxTuningChatSurface.latestOrNewConversation(
            dbPool: pool, writes: .fake(pool), folderID: 1)
        try await seedTurns(in: conversation.id)
        let chat = InboxTuningChat(folderID: 1, conversation: conversation, dbPool: pool, writes: .fake(pool),
                                   center: try center(), decideTools: { true }, feedRevision: nil, remember: nil,
                                   backstopWait: {}, now: { Date(timeIntervalSince1970: 1_791_417_600) })
        defer { chat.close() }
        await chat.refreshCards()
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner())
        let scroll = try await open(InboxTuningPanel(chat: chat, vm: vm) {})
        try await assertAnOwnSendGoesToTheEnd(scroll, engine: chat.engine)
    }

    func testAnOwnSendInTheWatchmanChatGoesToTheEnd() async throws {
        let pool = try XCTUnwrap(pool)
        try await pool.write { db in
            try db.execute(sql: """
                INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at)
                VALUES (1, 'Ship the cache layer', 'watchman_goal', '4', '2026-12-10T08:00:00Z', '2026-12-10T08:00:00Z')
                """)
        }
        try await seedTurns(in: 1)
        let chat = WatchmanChat(targetID: 4, conversationID: 1, dbPool: pool, center: try center(), writes: .fake(pool),
                                decide: { _, _ in nil }, lockHeld: { _ in false })
        let model = WatchmanSessionViewModel(sessionID: 42, deps: .init(
            read: { _ in throw CancellationError() },
            progress: { _, _, _ in .failure(.init(line: "No progress")) },
            ok: { _ in nil },
            correct: { _ in },
            tick: { _ in throw CancellationError() },
            now: { Date(timeIntervalSince1970: 1_796_900_000) },
            calendar: Calendar(identifier: .gregorian)))
        let scroll = try await open(WatchmanChatPane(chat: chat, model: model, actions: WatchmanSessionActions(), state: .unarmed))
        try await assertAnOwnSendGoesToTheEnd(scroll, engine: chat.engine)
    }

    // MARK: - A letter runs no body

    func testTypingInTheMainChatRunsNoBody() async throws {
        let client = RecordingChatClient()
        // The bubble stays on its way: each run of the thread's body asks the client for its stage.
        client.beforeAnswer = { _ in try? await Task.sleep(for: .seconds(600)) }
        let vm = ChatViewModel(client: client, dbPool: pool, provider: .claude)
        defer { vm.conversation.stop() }
        vm.select(conversationID: 4)
        vm.conversation.stop()
        let messages = (1...4).map { id in
            ChatFeed.Message(id: Int64(id), role: id.isMultiple(of: 2) ? "user" : "assistant",
                             text: Self.paragraph(id), createdAt: Date(timeIntervalSince1970: 1_800_000_000))
        }
        vm.conversation.store.apply(.snapshot(ChatFeed(conversation: .init(id: 4, title: "Plan"), messages: messages)))
        let (appState, _) = LinearConnectionDetailTests.wired()
        _ = try await open(ChatThreadView(chatVM: vm, ownerName: "Sam").environment(appState))
        vm.composer.draft = "What is next?"
        let sending = Task { await vm.sendDraft() }
        defer { sending.cancel() }
        for _ in 0..<10 where client.stageReads == 0 { await settle() }
        XCTAssertGreaterThan(client.stageReads, 0, "the bubble is drawn")
        await settle()

        let before = client.stageReads
        for letter in "Hello" {
            vm.composer.typedDraft += String(letter)
            await settle()
        }
        XCTAssertEqual(vm.composer.edits, 5)
        XCTAssertEqual(client.stageReads, before)
    }

    func testTypingInAnEmbeddedChatRunsNoBody() async throws {
        let engine = try await embeddedChat(turns: 4)
        let runs = Runs()
        _ = try await open(
            EmbeddedChatView(engine: engine, placeholder: "Ask", accessory: { _ in runs.row() }, footer: { runs.host() })
        )
        XCTAssertGreaterThan(runs.hosts, 0)
        XCTAssertGreaterThan(runs.rows, 0)
        (runs.hosts, runs.rows) = (0, 0)
        for letter in "Hello" {
            engine.typedDraft += String(letter)
            await settle()
        }
        XCTAssertEqual(engine.edits, 5)
        XCTAssertEqual(engine.readerSignals.edits(), 5)
        XCTAssertEqual(runs.hosts, 0, "host")
        XCTAssertEqual(runs.rows, 0, "feed")
        engine.appendLocal(role: "assistant", text: "One more")
        await engine.finished()
        await settle()
        XCTAssertGreaterThan(runs.hosts, 0, "the counter counts")
        XCTAssertGreaterThan(runs.rows, 0)
    }

    // MARK: - What counts

    /// A press counts once, as it is made. A message that waits for a slot does not count again when it goes by
    /// itself: the reader pressed nothing then.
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
        XCTAssertEqual(waiting.ownSends, 1)
        ai.finish(call: 1)
        let started = await waitForCondition { !waiting.isQueued }
        XCTAssertTrue(started)
        await waiting.finished()
        XCTAssertEqual(waiting.ownSends, 1, "it went by itself")
    }

    /// The slot frees while the surface holds its turns: the message waits on, and its release is no press either.
    func testAParkedPressCountsOnce() async throws {
        let blocker = UUID()
        XCTAssertTrue(gate.tryAcquire(blocker))
        var holds = false
        let engine = engine { holds }
        XCTAssertTrue(engine.send("waits"))
        holds = true
        gate.release(blocker)
        XCTAssertTrue(engine.isQueued)
        XCTAssertEqual(engine.ownSends, 1)
        holds = false
        engine.turnsReleased()
        XCTAssertFalse(engine.isQueued)
        await engine.finished()
        XCTAssertEqual(engine.ownSends, 1)
    }

    /// What the app sends by itself is no press: the failed connect error it hands to the open assistant, unlike the
    /// same error the reader asks about.
    func testOnlyAPressedConnectionErrorCounts() async throws {
        for pressed in [false, true] {
            let chat = EmailSetupChatViewModel(aiService: MockClaudeService(events: [.text("Use an app password."), .done]))
            chat.sendConnectionError("No answer", pressed: pressed)
            XCTAssertTrue(chat.isStreaming)
            XCTAssertEqual(chat.engine.ownSends, pressed ? 1 : 0)
            await chat.engine.finished()
        }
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

    nonisolated private static func paragraph(_ id: Int) -> String {
        "Message \(id). " + String(repeating: "A sentence of the conversation. ", count: 8)
    }

    /// Where the marked messages stand in the window.
    @MainActor
    private final class Marks {
        var tops: [Int64: CGFloat] = [:]
        var inView: [Int64: CGFloat] { tops.filter { (0...500).contains($0.value) } }

        func mark(_ id: Int64) -> some View {
            Color.clear.frame(height: 1)
                .onGeometryChange(for: CGFloat.self) { $0.frame(in: .global).minY } action: { self.tops[id] = $0 }
                .onDisappear { self.tops[id] = nil }
        }
    }

    /// Counts what a host's body and the feed's ask the host for.
    @MainActor
    private final class Runs {
        var hosts = 0
        var rows = 0

        func host() -> EmptyView {
            hosts += 1
            return EmptyView()
        }

        func row() -> EmptyView {
            rows += 1
            return EmptyView()
        }
    }

    private func center() throws -> EmbeddedChatCenter {
        let (pool, ai, gate) = try (XCTUnwrap(pool), XCTUnwrap(ai), XCTUnwrap(gate))
        return EmbeddedChatCenter(idleTTL: 300, clock: Date.init) { spec, _ in
            makeSurfaceEngine(spec, dbPool: pool, ai: ai, gate: gate)
        }
    }

    private func seedTurns(in conversationID: Int64) async throws {
        try await pool.write { db in
            for turn in 1...12 {
                _ = try TestDatabase.insertChatMessage(db, conversationID: conversationID, role: "user",
                                                       text: Self.paragraph(turn), turnID: "t\(turn)")
                _ = try TestDatabase.insertChatMessage(db, conversationID: conversationID, role: "assistant",
                                                       text: Self.paragraph(turn + 100), turnID: "t\(turn)")
            }
        }
    }

    private func assertAnOwnSendGoesToTheEnd(_ scroll: NSScrollView, engine: EmbeddedChatEngine) async throws {
        XCTAssertEqual(engine.messages.count, 24)
        try await scrollUp(scroll)
        engine.draft = "What is next?"
        XCTAssertTrue(engine.sendDraft())
        await engine.finished()
        await settle()
        XCTAssertEqual(engine.messages.last { $0.message.isUser }?.message.text, "What is next?")
        XCTAssertEqual(offset(scroll), 0, accuracy: 1)
    }

    private func engine(
        _ store: MemoryEmbeddedChatStore? = nil, holdsTurns: @escaping @MainActor () -> Bool = { false }
    ) -> EmbeddedChatEngine {
        let spec = ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: "test", contextID: UUID().uuidString, conversationID: nil),
            persistence: .memory, toolAccess: .draftOnly, ownerInstructions: false, systemPrompt: { "S" },
            holdsTurns: holdsTurns, emptyHint: "Ask")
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
        func mayReturn(_ sessionID: Int64) -> Bool { true }
        func isWorking(_ sessionID: Int64) -> Bool { false }
        func interrupt(_ sessionID: Int64) async throws -> SessionControl.InterruptResult { .notWorking }
        func pendingPermission(_ sessionID: Int64) async throws -> SessionControl.PermissionPrompt? { nil }
        func answerPermission(requestID: Int64, sessionID: Int64, allow: Bool, decidedBy: String) async throws
            -> SessionControl.PermissionAnswer { .notFound }
    }

    // MARK: - The feed in a window that is never shown

    private func open(_ view: some View) async throws -> NSScrollView {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 800, height: 600), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        let host = NSHostingView(rootView: view)
        window.contentView = host
        windows.append(window)
        await settle()
        return try XCTUnwrap(Self.feedScroll(in: host))
    }

    /// The feed's scroll view: the tallest content, so never the composer's field.
    private static func feedScroll(in view: NSView) -> NSScrollView? {
        func all(_ view: NSView) -> [NSScrollView] { ((view as? NSScrollView).map { [$0] } ?? []) + view.subviews.flatMap(all) }
        return all(view).max { ($0.documentView?.frame.height ?? 0) < ($1.documentView?.frame.height ?? 0) }
    }

    /// How far the view is above the newest end.
    private func offset(_ scroll: NSScrollView) -> CGFloat { scroll.contentView.bounds.origin.y }

    private func scrollUp(_ scroll: NSScrollView, file: StaticString = #filePath, line: UInt = #line) async throws {
        XCTAssertEqual(offset(scroll), 0, accuracy: 1, "starts at the end", file: file, line: line)
        for _ in 0..<5 {
            scroll.contentView.scroll(to: NSPoint(x: 0, y: offset(scroll) + 120))
            scroll.reflectScrolledClipView(scroll.contentView)
            await settle()
        }
        XCTAssertGreaterThan(offset(scroll), 500, "the reader is above the end", file: file, line: line)
    }

    /// The run loop alone is not enough: an async test runs in a block of the main queue, which hands out no other block
    /// until the test waits, and the feed ends a jump in such a block.
    private func settle() async {
        for _ in 0..<40 {
            await withCheckedContinuation { turn in DispatchQueue.main.async { turn.resume() } }
            for window in windows {
                window.contentView?.layoutSubtreeIfNeeded()
                window.displayIfNeeded()
            }
            RunLoop.main.run(until: Date().addingTimeInterval(0.005))
        }
    }
}
