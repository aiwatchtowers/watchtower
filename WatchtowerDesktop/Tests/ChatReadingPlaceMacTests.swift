import AppKit
import ChatUI
import ChatWire
import GRDB
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The Mac's kept chats open where they were left (spec 2026-12-20-chat-reading-place): each screen's key, what counts
/// as in sight, and the paths that end the app or its data. The feeds are the screens' own.
@MainActor
final class ChatReadingPlaceMacTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var bench: ChatPlaceBench!

    override func setUpWithError() throws {
        ProviderCatalogFixture.seedShared()
        (pool, path) = try TestDatabase.createPool()
        bench = try ChatPlaceBench(pool: pool)
    }

    override func tearDown() {
        bench.close()
        bench = nil
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    // MARK: - Keys

    func testEverySurfaceHasItsKey() async throws {
        for kind in Surface.Kind.allCases {
            // A bench of its own: some screens share a conversation, and so a place.
            let bench = try ChatPlaceBench(pool: pool)
            defer { bench.close() }
            let surface = try await surface(kind)
            let screen = await bench.open(surface.view)
            XCTAssertEqual(try screen.offset, 0, accuracy: 1, "\(kind)")
            XCTAssertEqual(try bench.keptKeys(), [], "\(kind)")
            try await bench.scrollUpToAMessage(screen, of: surface.key)
            XCTAssertEqual(try bench.keptKeys(), [surface.key], "\(kind)")
            let left = try screen.texts
            XCTAssertFalse(left.isEmpty, "\(kind)")

            // Closed and opened again, by the same screen.
            await bench.close(screen)
            let again = await bench.open(surface.view)
            try assertUnmoved(again, from: left, "\(kind)")
        }
    }

    /// A subagent's feed has no place, and reading it leaves its session's alone.
    func testASubagentsFeedLeavesTheSessionsPlace() async throws {
        let runner = SessionRunner(tail: 1...40)
        let store = SessionFeedStore(sessionID: 5, runner: runner)
        let view = SessionChatSubagentView(
            store: store, subagent: SessionFeedSubagent(toolUseID: "tool-1"), parentToolUseID: nil,
            paneKey: "session-5/tool-1", memory: WorkchatPaneMemory(), status: { "finished" }, isActive: { false },
            isOnScreen: { true }, onOpenSubagent: { _ in }, highlights: AgentTextHighlighting(), liveLine: { _, _ in nil },
            followKey: "k")
        let kept = record("m1", newest: "m9")
        bench.store.keep(kept, for: "session:5")
        let screen = await bench.open(view)
        XCTAssertEqual(try screen.offset, 0, accuracy: 1)
        XCTAssertFalse(try screen.texts.isEmpty)
        try await bench.scrollUp(screen)
        XCTAssertGreaterThan(try screen.offset, 500)
        XCTAssertEqual(try bench.keptKeys(), ["session:5"])
        XCTAssertEqual(bench.store.record(for: "session:5"), kept)
    }

    func testTheNonGoalsHaveNone() async throws {
        let setup = EmailSetupChatViewModel(aiService: ScriptedAIService())
        let connect = engine(EmbeddedChatKey(contextType: "connect", contextID: "slack", conversationID: nil), .memory)
        let rows = try await embedded(EmbeddedChatKey(contextType: "target", contextID: "3", conversationID: nil))
        for engine in [setup.engine, connect] {
            for n in 1...30 { engine.appendLocal(role: "assistant", text: Self.paragraph(n)) }
            await engine.finished()
        }
        let harness = ConnectHarness(id: "h", name: "Agent", capability: .words)
        let panels: [(String, AnyView)] = [
            ("setup", AnyView(SetupAssistantPanel(chatVM: setup, placeholder: "Ask", dictationTargetID: "test") {})),
            ("connect", AnyView(ConnectAssistantPanel(
                presentation: ConnectAssistantPresentation(service: "Slack", harness: harness, mode: .words, state: .listening),
                harnesses: [harness], engine: connect))),
            // Rows in the screen's own scroll: that scroll is not the chat's.
            ("rows", AnyView(ScrollView { EmbeddedChatRows(engine: rows) { _ in EmptyView() } }))
        ]
        for (name, view) in panels {
            let screen = await bench.open(view)
            XCTAssertFalse(try screen.texts.isEmpty, name)
            try await bench.scrollUp(screen)
            XCTAssertGreaterThan(try screen.offset, 500, name)
            XCTAssertEqual(try bench.keptKeys(), [], name)
        }
    }

    /// A chat not yet stored has no key; it gets one with its id, and the view stays.
    func testANewChatGetsItsKeyWithItsID() async throws {
        let echo = HeldAnswer()
        let client = RecordingChatClient()
        client.beforeAnswer = { _ in await echo.wait() }
        let vm = ChatViewModel(client: client, dbPool: pool)
        defer {
            vm.conversation.stop()
            echo.release()
        }
        let screen = await bench.open(ChatThreadView(chatVM: vm, ownerName: "Sam"))
        vm.composer.draft = "Message 1. What is next?"
        let sending = Task { await vm.sendDraft() }
        defer { sending.cancel() }
        await bench.rest()
        XCTAssertNil(vm.conversationID)
        XCTAssertEqual(try bench.keptKeys(), [])

        vm.conversation.adopt(7)
        vm.conversation.stop()
        vm.conversation.store.apply(.snapshot(Self.feed(1...40)))
        await bench.rest()
        XCTAssertEqual(try screen.offset, 0, accuracy: 1)
        try await bench.scrollUp(screen)
        XCTAssertEqual(try bench.keptKeys(), ["chat:7"])
        XCTAssertGreaterThan(try screen.offset, 500)
    }

    func testTwoWorkspacesDoNotMix() async throws {
        let (otherPool, otherPath) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: otherPath) }
        let vm = mainChat(messages: 1...40)
        let view = ChatThreadView(chatVM: vm, ownerName: "Sam")
        let screen = await bench.open(view)
        try await bench.scrollUp(screen)
        let left = try screen.texts
        let kept = try XCTUnwrap(bench.store.record(for: "chat:7"))
        await bench.close(screen)

        let other = try ChatPlaceBench(pool: otherPool, appState: bench.appState)
        defer { other.close() }
        XCTAssertFalse(other.store === bench.store)
        let theirs = await other.open(view)
        XCTAssertEqual(try theirs.offset, 0, accuracy: 1, "the same chat id of another workspace")
        try await other.scrollUp(theirs, by: 8)
        XCTAssertNotNil(other.store.record(for: "chat:7"))
        XCTAssertEqual(bench.store.record(for: "chat:7"), kept)
        await other.close(theirs)

        bench.appState.databaseManager = DatabaseManager(pool: pool)
        try assertUnmoved(await bench.open(view), from: left)
    }

    // MARK: - In sight

    func testInSightFollowsTheFeedsOwnWindow() async throws {
        let feed = Seen(), other = Seen()
        let screen = await bench.open(SeenView(seen: feed))
        _ = await bench.open(SeenView(seen: other))
        for visible in [true, false] {
            for minimised in [true, false] {
                for uncovered in [true, false] {
                    for hidden in [true, false] {
                        let name = "visible \(visible), minimised \(minimised), uncovered \(uncovered), hidden \(hidden)"
                        let expected = visible && !minimised && uncovered && !hidden
                        let sight = ChatFeedSight.Window(isVisible: visible, isMiniaturized: minimised, isUncovered: uncovered)
                        XCTAssertEqual(ChatFeedSight.isInSight(sight, appHidden: hidden), expected, name)
                        for (notification, ofApp) in Self.sightNotifications {
                            // From the opposite answer, so each notification is seen to be heard.
                            feed.inSight = !expected
                            await bench.setSight(sight, of: screen, appHidden: hidden, telling: notification, ofApp: ofApp)
                            XCTAssertEqual(feed.inSight, expected, "\(name): \(notification.rawValue)")
                        }
                        XCTAssertEqual(other.inSight, !hidden, "the other window is visible: \(name)")
                    }
                }
            }
        }
        // What the app itself reads: a window that was never shown.
        XCTAssertFalse(ChatFeedSight.isInSight(ChatFeedWindowReading().window(screen.window), appHidden: false))
        XCTAssertTrue(ChatFeedSight.isInSight(window: true, underHelper: false))
        XCTAssertFalse(ChatFeedSight.isInSight(window: true, underHelper: true))
        XCTAssertFalse(ChatFeedSight.isInSight(window: false, underHelper: false))
    }

    func testACoveredWindowKeepsThePlace() async throws {
        for kind in Surface.Kind.allCases {
            let bench = try ChatPlaceBench(pool: pool)
            defer { bench.close() }
            let surface = try await surface(kind)
            let screen = await bench.open(surface.view)
            try await bench.scrollUpToAMessage(screen, of: surface.key)
            let left = try screen.texts
            let kept = try XCTUnwrap(bench.store.record(for: surface.key), "\(kind)")

            await bench.setCovered(true, screen)
            try await surface.arrive()
            await bench.rest()
            XCTAssertEqual(bench.store.record(for: surface.key), kept, "\(kind)")
            // Without the feed's own word for it: nothing is captured of a covered feed, wherever it stands.
            try await bench.scrollUp(screen, by: 1)
            XCTAssertEqual(bench.store.record(for: surface.key), kept, "\(kind)")

            await bench.setCovered(false, screen)
            await bench.rest()
            try assertUnmoved(screen, from: left, "\(kind)")
        }
    }

    func testAnOpenHelperKeepsThePlaceOfTheChatUnderIt() async throws {
        let vm = mainChat(messages: 1...40)
        let helper = Helper()
        let screen = await bench.open(UnderHelper(vm: vm, helper: helper))
        try await bench.scrollUp(screen)
        let left = try screen.texts
        let kept = try XCTUnwrap(bench.store.record(for: "chat:7"))

        helper.isOpen = true
        await bench.settle()
        vm.conversation.store.apply(.snapshot(Self.feed(1...45, running: true)))
        await bench.rest()
        try assertUnmoved(screen, from: left, "under the helper")
        XCTAssertEqual(bench.store.record(for: "chat:7"), kept)

        helper.isOpen = false
        await bench.rest()
        try assertUnmoved(screen, from: left, "the helper closed")
    }

    // MARK: - The end of the app and of its data

    /// The chat's window stays on screen until the app quits: its feed writes nothing into what was removed.
    func testRemoveEverythingClosesTheStores() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("remove-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: root) }
        let dirs = ["config", "data", "home"].map { root.appendingPathComponent($0) }
        for dir in dirs { try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true) }

        let screen = await bench.open(ChatThreadView(chatVM: mainChat(messages: 1...40), ownerName: "Sam"))
        try await bench.scrollUp(screen)
        XCTAssertEqual(try bench.keptKeys(), ["chat:7"])
        try await bench.scrollUp(screen, by: 1)

        var removed: [String] = []
        let bench = try XCTUnwrap(bench)
        DataSettings.removeEverything(
            configDir: dirs[0].path, dataDir: dirs[1].path, readingPlaces: bench.appState.readingPlaces, home: dirs[2].path
        ) { name in
            removed.append(name)
            XCTAssertNil(bench.store.record(for: "chat:7"), "closed before \(name) goes")
        }
        XCTAssertTrue(removed.contains("com.watchtower.desktop"))
        XCTAssertFalse(FileManager.default.fileExists(atPath: dirs[0].path))
        XCTAssertFalse(FileManager.default.fileExists(atPath: dirs[1].path))

        try await bench.scrollUp(screen, by: 2)
        bench.appState.readingPlaces.flushAll()
        XCTAssertEqual(try bench.keptKeys(), [])
    }

    func testQuittingWritesThePlace() throws {
        bench.appState.installLifecycleHooks()
        bench.store.keep(record("m3", newest: "m9"), for: "chat:7")
        XCTAssertEqual(try bench.writtenKeys(), [], "the write waits")
        NotificationCenter.default.post(name: NSApplication.willTerminateNotification, object: nil)
        XCTAssertEqual(try bench.writtenKeys(), ["chat:7"])
    }

    // MARK: - Typing

    /// A place two pages back. A letter in the screen's own field, then the page comes: nothing in view moves. Without
    /// the letter the same page leads to the place.
    func testTypingStopsALateJumpOnEveryScreen() async throws {
        for isTyping in [false, true] {
            for isPanel in [false, true] {
                let bench = try ChatPlaceBench(pool: pool)
                defer { bench.close() }
                let page = HeldAnswer()
                let client = RecordingChatClient()
                client.beforeAnswer = { if case .page = $0 { await page.wait() } }
                client.answer = { op in
                    guard case let .page(_, before) = op else { return nil }
                    let first = Int(before) - 20
                    return .applied(.page(ChatPage(messages: Self.messages(first...(first + 19)), hasMore: first > 1)))
                }
                let vm = mainChat(messages: 61...100, hasMore: true, client: client)
                bench.store.keep(record("m25", newest: "m100"), for: "chat:7")
                let view = isPanel ? AnyView(HelpChatPanel(chatVM: vm)) : AnyView(VStack(spacing: 0) {
                    ChatThreadView(chatVM: vm, ownerName: "Sam")
                    MainChatComposer(chatVM: vm, maxHeight: 120)
                })
                let screen = await bench.open(view)
                try await assertThePage(page, on: screen, bench, isTyping: isTyping, "main, panel \(isPanel)")
                XCTAssertEqual(vm.composer.edits, isTyping ? 1 : 0)
            }

            let bench = try ChatPlaceBench(pool: pool)
            defer { bench.close() }
            let runner = SessionRunner(tail: 61...100, pages: [61: 41...60, 41: 21...40, 21: 1...20])
            let (vm, model) = try await sessionChat(runner)
            vm.isTabOnScreen = { true }
            bench.store.keep(record("m\(WorkchatFeedAdapter.messageID("e25"))", newest: "m1"), for: "session:5")
            let screen = await bench.open(SessionChatView(vm: vm, sessionID: 5, projectID: 1))
            try await assertThePage(runner.page, on: screen, bench, isTyping: isTyping, "session")
            XCTAssertEqual(model.edits, isTyping ? 1 : 0)
        }
    }

    /// An embedded chat on the Mac holds all its messages: what comes late there is a row, never a page.
    func testTypingInAnEmbeddedChatMovesNothing() async throws {
        let engine = try await embedded(EmbeddedChatKey(contextType: "target", contextID: "3", conversationID: nil))
        let place = record("m\(try XCTUnwrap(engine.messages.dropFirst(5).first).message.id)", newest: "m1")
        bench.store.keep(place, for: "context:target:3")
        let screen = await bench.open(EmbeddedChatView(engine: engine, placeholder: "Ask"))
        XCTAssertEqual(try screen.top, 6)
        try await bench.type("a", in: screen)
        XCTAssertEqual(engine.edits, 1)
        let before = try screen.texts
        engine.appendLocal(role: "assistant", text: Self.paragraph(90))
        await engine.finished()
        await bench.settle()
        XCTAssertEqual(engine.messages.last?.message.text, Self.paragraph(90))
        try assertUnmoved(screen, from: before)
    }

    private func assertThePage(
        _ page: HeldAnswer,
        on screen: ChatPlaceBench.Screen,
        _ bench: ChatPlaceBench,
        isTyping: Bool,
        _ name: String,
        line: UInt = #line
    ) async throws {
        XCTAssertEqual(page.asked, 1, "\(name): the place is further back", line: line)
        XCTAssertEqual(try screen.offset, 0, accuracy: 1, name, line: line)
        if isTyping { try await bench.type("a", in: screen) }
        let before = try screen.texts
        page.release()
        await bench.settle()
        if isTyping {
            try assertUnmoved(screen, from: before, name, line: line)
            XCTAssertEqual(page.asked, 1, "\(name): no page is asked for after the letter", line: line)
        } else {
            XCTAssertEqual(try screen.top, 25, name, line: line)
        }
    }

    // MARK: - The Watchman's rows

    func testAWatchmanDecisionWithNoRowIsLetGo() {
        let loaded = Self.messages(1...4)
        XCTAssertFalse(WatchmanFeed.hasNoRow(nil, loaded: loaded, shown: loaded))
        XCTAssertFalse(WatchmanFeed.hasNoRow(2, loaded: loaded, shown: loaded))
        XCTAssertTrue(WatchmanFeed.hasNoRow(2, loaded: loaded, shown: [loaded[0]]), "loaded and not drawn")
        XCTAssertTrue(WatchmanFeed.hasNoRow(0, loaded: loaded, shown: loaded), "gone")
        XCTAssertFalse(WatchmanFeed.hasNoRow(5, loaded: loaded, shown: loaded), "it may still come")
        XCTAssertFalse(WatchmanFeed.hasNoRow(5, loaded: [], shown: []), "not loaded yet")
    }

    // MARK: - Screens

    /// A kept chat on one of its screens.
    private struct Surface {
        enum Kind: CaseIterable { case main, panel, embedded, target, tune, watchman, session }
        let key: String
        let view: AnyView
        /// Five more messages and, where the test can have one without a send, a turn that has begun.
        let arrive: () async throws -> Void
    }

    private func surface(_ kind: Surface.Kind) async throws -> Surface {
        switch kind {
        case .main, .panel:
            let vm = mainChat(messages: 1...40)
            let view = kind == .main ? AnyView(ChatThreadView(chatVM: vm, ownerName: "Sam")) : AnyView(HelpChatPanel(chatVM: vm))
            return Surface(key: "chat:7", view: view) {
                vm.conversation.store.apply(.snapshot(Self.feed(1...45, running: true)))
            }
        case .embedded:
            let engine = try await embedded(EmbeddedChatKey(contextType: "review", contextID: "1", conversationID: 7))
            return embeddedSurface("chat:7", engine, EmbeddedChatView(engine: engine, placeholder: "Ask"))
        case .target:
            let engine = try await embedded(EmbeddedChatKey(contextType: "target", contextID: "3", conversationID: nil))
            return embeddedSurface("context:target:3", engine, EmbeddedChatView(engine: engine, placeholder: "Ask"))
        case .tune:
            return try await tuneSurface()
        case .watchman:
            return try await watchmanSurface()
        case .session:
            let runner = SessionRunner(tail: 1...40)
            let (vm, _) = try await sessionChat(runner)
            return Surface(key: "session:5", view: AnyView(SessionChatView(vm: vm, sessionID: 5, projectID: 1))) {
                runner.after = 41...45
                await vm.feedStores[5]?.refresh()
                XCTAssertEqual(vm.feedStores[5]?.entries.count, 45)
            }
        }
    }

    private func embeddedSurface(_ key: String, _ engine: EmbeddedChatEngine, _ view: some View) -> Surface {
        Surface(key: key, view: AnyView(view)) {
            let count = engine.messages.count
            for n in 91...95 { engine.appendLocal(role: "assistant", text: Self.paragraph(n)) }
            await engine.finished()
            XCTAssertEqual(engine.messages.count, count + 5)
        }
    }

    private func tuneSurface() async throws -> Surface {
        let pool = try XCTUnwrap(pool)
        let conversation = try await InboxTuningChatSurface.latestOrNewConversation(dbPool: pool, writes: .fake(pool), folderID: 1)
        try await seedMessages(in: conversation.id)
        let chat = InboxTuningChat(folderID: 1, conversation: conversation, dbPool: pool, writes: .fake(pool),
                                   center: try center(), decideTools: { true }, feedRevision: nil, remember: nil,
                                   backstopWait: {}, now: { Date(timeIntervalSince1970: 1_791_417_600) })
        addTeardownBlock { @MainActor in chat.close() }
        await chat.refreshCards()
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner())
        return embeddedSurface("chat:\(conversation.id)", chat.engine, InboxTuningPanel(chat: chat, vm: vm) {})
    }

    private func watchmanSurface() async throws -> Surface {
        let pool = try XCTUnwrap(pool)
        try await seedConversation(70, type: "watchman_goal", context: "4")
        let chat = WatchmanChat(targetID: 4, conversationID: 70, dbPool: pool, center: try center(), writes: .fake(pool),
                                decide: { _, _ in nil }, lockHeld: { _ in false })
        let model = WatchmanSessionViewModel(sessionID: 42, deps: .init(
            read: { _ in throw CancellationError() },
            progress: { _, _, _ in .failure(.init(line: "No progress")) },
            ok: { _ in nil },
            correct: { _ in },
            tick: { _ in throw CancellationError() },
            now: { Date(timeIntervalSince1970: 1_796_900_000) },
            calendar: Calendar(identifier: .gregorian)))
        let pane = WatchmanChatPane(chat: chat, model: model, actions: WatchmanSessionActions(), state: .unarmed)
        return embeddedSurface("chat:70", chat.engine, pane)
    }

    // MARK: - Fixtures

    private static let sightNotifications: [(Notification.Name, ofApp: Bool)] = [
        (NSWindow.didChangeOcclusionStateNotification, false), (NSWindow.didMiniaturizeNotification, false),
        (NSWindow.didDeminiaturizeNotification, false), (NSApplication.didHideNotification, true),
        (NSApplication.didUnhideNotification, true)
    ]

    @MainActor
    @Observable
    final class Seen { var inSight = true }

    private struct SeenView: View {
        @Bindable var seen: Seen
        var body: some View { Color.clear.feedInSight($seen.inSight) }
    }

    @MainActor
    @Observable
    final class Helper { var isOpen = false }

    private struct UnderHelper: View {
        let vm: ChatViewModel
        let helper: Helper
        var body: some View { ChatThreadView(chatVM: vm, ownerName: "Sam", isUnderHelper: helper.isOpen) }
    }

    nonisolated private static func paragraph(_ id: Int) -> String {
        "Message \(id). " + String(repeating: "A sentence of the conversation. ", count: 8)
    }

    nonisolated private static func messages(_ ids: ClosedRange<Int>) -> [ChatFeed.Message] {
        ids.map { id in
            ChatFeed.Message(id: Int64(id), role: id.isMultiple(of: 2) ? "user" : "assistant", text: paragraph(id),
                             createdAt: Date(timeIntervalSince1970: 1_800_000_000 + Double(id)))
        }
    }

    /// `running`: a turn holds the conversation's lease, and its answer has begun.
    nonisolated private static func feed(_ ids: ClosedRange<Int>, hasMore: Bool = false, running: Bool = false) -> ChatFeed {
        let lease = running ? ChatFeed.Lease(owner: "hub", turnID: "t9") : nil
        let live = ChatFeed.Message(id: 900, role: "assistant", text: "It has begun.", status: "partial",
                                    createdAt: Date(timeIntervalSince1970: 1_800_001_000))
        return ChatFeed(conversation: ChatFeed.Conversation(id: 7, title: "Plan", lease: lease),
                        messages: messages(ids) + (running ? [live] : []), hasMore: hasMore)
    }

    private func mainChat(messages: ClosedRange<Int>, hasMore: Bool = false, client: RecordingChatClient = .init()) -> ChatViewModel {
        let vm = ChatViewModel(client: client, dbPool: pool)
        vm.select(conversationID: 7)
        vm.conversation.stop()
        vm.conversation.store.apply(.snapshot(Self.feed(messages, hasMore: hasMore)))
        addTeardownBlock { @MainActor in vm.conversation.stop() }
        return vm
    }

    private func record(_ item: String, newest: String) -> ChatReadingPlaceRecord {
        ChatReadingPlaceRecord(item: item, hidden: 10, newest: newest, atEnd: false, savedAt: Date(timeIntervalSince1970: 1_800_000_000))
    }

    private func center() throws -> EmbeddedChatCenter {
        let pool = try XCTUnwrap(pool)
        return EmbeddedChatCenter(idleTTL: 300, clock: Date.init) { spec, _ in
            makeSurfaceEngine(spec, dbPool: pool, ai: ScriptedAIService())
        }
    }

    private func engine(_ key: EmbeddedChatKey, _ persistence: ChatSurfaceSpec.Persistence) -> EmbeddedChatEngine {
        let spec = ChatSurfaceSpec(key: key, persistence: persistence, toolAccess: .draftOnly, ownerInstructions: false,
                                   systemPrompt: { "S" }, emptyHint: "Ask")
        return makeSurfaceEngine(spec, dbPool: pool, ai: ScriptedAIService())
    }

    /// A chat of 24 stored messages, "Message 1." to "Message 24.".
    private func embedded(_ key: EmbeddedChatKey) async throws -> EmbeddedChatEngine {
        let id = key.conversationID ?? 71
        try await seedConversation(id, type: key.contextType, context: key.contextID)
        let engine = engine(key, .database(conversationID: id))
        engine.refresh()
        await engine.finished()
        XCTAssertEqual(engine.messages.count, 24)
        return engine
    }

    /// Anew: a test that opens a screen twice starts from the same rows.
    private func seedConversation(_ id: Int64, type: String, context: String) async throws {
        try await pool.write { db in
            try db.execute(sql: "DELETE FROM chat_messages WHERE conversation_id = ?", arguments: [id])
            try db.execute(sql: """
                INSERT OR REPLACE INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at)
                VALUES (?, 'Plan', ?, ?, '2026-12-10T08:00:00Z', '2026-12-10T08:00:00Z')
                """, arguments: [id, type, context])
        }
        try await seedMessages(in: id)
    }

    private func seedMessages(in conversationID: Int64) async throws {
        try await pool.write { db in
            for n in 1...24 {
                _ = try TestDatabase.insertChatMessage(
                    db, conversationID: conversationID, role: n.isMultiple(of: 2) ? "assistant" : "user", text: Self.paragraph(n),
                    turnID: "t\((n + 1) / 2)", createdAt: 1_780_000_000 + Double(n))
            }
        }
    }

    private func sessionChat(_ runner: SessionRunner) async throws -> (WorkbenchesViewModel, WorkchatModel) {
        let center = TerminalCenter { FakeTerminalSession(pid: 0) }
        let suite = "ChatReadingPlaceMacTests-\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        addTeardownBlock { defaults.removePersistentDomain(forName: suite) }
        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults, terminalCenter: center)
        let store = SessionFeedStore(sessionID: 5, runner: runner)
        await store.refresh()
        XCTAssertEqual(store.entries.count, 40)
        vm.feedStores[5] = store
        // The session runs: its screen has a composer.
        let row = TerminalSession(id: 5, projectID: 1, kind: .claude, title: "Plan", titleSource: .auto, targetID: nil,
                                  folderPath: "/tmp", claudeSessionID: nil, createdAt: "", lastActiveAt: "")
        vm.terminalSessions[1] = [row]
        let run = SessionHostSessionInfo(row: 5, run: "r", pid: 1, startedAtMs: 0, exited: false, code: nil)
        center.setExtraHostRuns([run], row: 5, session: row)
        let model = WorkchatModel(sessionID: 5, control: IdleControl(),
                                  lineDelivery: SessionLineDelivery(terminalCenter: center)) { .claude }
        vm.workchatModels[5] = model
        return (vm, model)
    }

    /// A session's feed: its tail, the pages before it (held until `page` is released), and what came after.
    @MainActor
    private final class SessionRunner: CLIRunnerProtocol {
        private let tail: ClosedRange<Int>
        /// By the entry each comes before.
        private let pages: [Int: ClosedRange<Int>]
        let page = HeldAnswer()
        var after: ClosedRange<Int>?

        init(tail: ClosedRange<Int>, pages: [Int: ClosedRange<Int>] = [:]) {
            self.tail = tail
            self.pages = pages
        }

        func run(args: [String]) async throws -> Data {
            if let flag = args.firstIndex(of: "--before"), let entry = Int(args[flag + 1].dropFirst()) {
                await page.wait()
                return feed(try XCTUnwrap(pages[entry]))
            }
            if args.contains("--after") { return feed(after) }
            return feed(tail)
        }

        private func feed(_ ids: ClosedRange<Int>?) -> Data {
            let entries = (ids.map(Array.init) ?? []).map { id in
                let kind = id.isMultiple(of: 2) ? "owner" : "agent"
                return #"{"id":"e\#(id)","kind":"\#(kind)","at":"2026-10-16T10:00:00Z","text":"\#(paragraph(id))","conversation":"main"}"#
            }
            let before = ids.flatMap { pages[$0.lowerBound] == nil ? nil : "e\($0.lowerBound)" } ?? ""
            return Data(#"{"session_id":5,"cursor":"c1","before":"\#(before)","entries":[\#(entries.joined(separator: ","))],"subagents":[]}"#
                .utf8)
        }
    }

    private final class IdleControl: WorkchatControl {
        func lineCheck(_ sessionID: Int64) -> SessionControl.LineCheck { .hold(.agentBusy) }
        func workchatLineCheck(_ sessionID: Int64) -> SessionControl.LineCheck { .hold(.agentBusy) }
        func isWorking(_ sessionID: Int64) -> Bool { false }
        func interrupt(_ sessionID: Int64) async throws -> SessionControl.InterruptResult { .notWorking }
        func pendingPermission(_ sessionID: Int64) async throws -> SessionControl.PermissionPrompt? { nil }
        func answerPermission(requestID: Int64, sessionID: Int64, allow: Bool, decidedBy: String) async throws
            -> SessionControl.PermissionAnswer { .notFound }
    }

    /// The texts that were in view stand where they stood.
    private func assertUnmoved(
        _ screen: ChatPlaceBench.Screen,
        from before: [Int: CGFloat],
        _ name: String = "",
        line: UInt = #line
    ) throws {
        XCTAssertFalse(before.isEmpty, name, line: line)
        let now = try screen.texts
        for (id, top) in before {
            XCTAssertEqual(try XCTUnwrap(now[id], "\(name): message \(id) is in view", line: line), top, accuracy: 1,
                           "\(name): message \(id)", line: line)
        }
    }
}
