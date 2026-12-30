@testable import ChatUI
import ChatWire
import GRDB
import ViewInspector
import WatchtowerChatText
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// A `ChatClient` that records each operation and answers from a script; no socket.
final class RecordingChatClient: ChatClient, @unchecked Sendable {
    private let lock = NSLock()
    private var recorded: [ChatOperation] = []
    /// Answers by operation; nil applies it with no result.
    var answer: @Sendable (ChatOperation) -> ChatEcho? = { _ in nil }
    /// Awaited before an operation is answered (a test holds a turn's echo back with it).
    var beforeAnswer: @Sendable (ChatOperation) async -> Void = { _ in }

    var ops: [ChatOperation] { lock.withLock { recorded } }

    /// How often a feed asked where a sent message is: once for each run of the body that draws its bubble.
    @MainActor private(set) var stageReads = 0
    @MainActor func sendStage(clientKey: String) -> ChatSendStage {
        stageReads += 1
        return .sending
    }

    /// The connection is down: every send is a lost answer (`ChatConnectionError`).
    var disconnected = false
    struct Dropped: ChatConnectionError {}
    private var watchers: [AsyncStream<ChatReachability>.Continuation] = []
    private var sendWaiters: [(count: Int, match: @Sendable (ChatOperation) -> Bool, done: CheckedContinuation<Void, Never>)] = []

    /// Returns once `count` sent operations match `match` (a send made by a task the test cannot await).
    func sent(_ count: Int, matching match: @escaping @Sendable (ChatOperation) -> Bool) async {
        await withCheckedContinuation { done in
            let reached = lock.withLock { () -> Bool in
                if recorded.filter(match).count >= count { return true }
                sendWaiters.append((count, match, done))
                return false
            }
            if reached { done.resume() }
        }
    }

    /// Reports `state` to every reachability stream (a reconnect: `.connected`).
    func report(_ state: ChatReachability) {
        lock.withLock { watchers }.forEach { $0.yield(state) }
    }

    var turns: [ChatTurnRequest] {
        ops.compactMap { op in
            guard case .turn(let request) = op else { return nil }
            return request
        }
    }

    func send(_ op: ChatOperation) async throws -> ChatEcho {
        let (down, ready) = lock.withLock { () -> (Bool, [CheckedContinuation<Void, Never>]) in
            recorded.append(op)
            let recorded = recorded
            let ready = sendWaiters.filter { recorded.filter($0.match).count >= $0.count }.map(\.done)
            sendWaiters.removeAll { recorded.filter($0.match).count >= $0.count }
            return (disconnected, ready)
        }
        ready.forEach { $0.resume() }
        if down { throw Dropped() }
        await beforeAnswer(op)
        return answer(op) ?? .applied(.none)
    }

    func feed(_ conversation: Int64) -> AsyncStream<ChatFeedUpdate> { AsyncStream { _ in } }
    func list() -> AsyncStream<ChatListUpdate> { AsyncStream { _ in } }
    var reachability: AsyncStream<ChatReachability> {
        let (stream, continuation) = AsyncStream.makeStream(of: ChatReachability.self)
        lock.withLock { watchers.append(continuation) }
        return stream
    }
}

/// The Mac chat's window shell over ChatUI's models (unified chat T8).
@MainActor
final class ChatViewModelShellTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var client: RecordingChatClient!
    private var vm: ChatViewModel!

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        client = RecordingChatClient()
        client.answer = { op in
            switch op {
            case .new: .applied(.conversation(id: 9))
            case .turn: .applied(.turn(ChatTurnStarted(userMessageID: 1, assistantMessageID: 2, turnID: "t1")))
            default: nil
            }
        }
        vm = ChatViewModel(client: client, dbPool: pool, provider: .claude)
    }

    override func tearDown() {
        vm.conversation.stop()
        TestDatabase.cleanup(path: path)
    }

    /// `running`: a turn holds the conversation's lease.
    private func feed(_ id: Int64, messages: [ChatFeed.Message] = [], running: Bool = false) -> ChatFeed {
        let lease = running ? ChatFeed.Lease(owner: "hub", turnID: "t1") : nil
        return ChatFeed(conversation: ChatFeed.Conversation(id: id, title: "Plan", lease: lease), messages: messages)
    }

    /// ⌘/: the turn carries the current-screen block, and the stored text is the typed text alone.
    func testHelpPanelSendsScreenContext() async throws {
        vm.select(conversationID: 4)
        vm.conversation.store.apply(.snapshot(feed(4)))
        vm.composer.draft = "How do I add a source?"
        await vm.sendDraft(screen: ScreenContext(tab: "connections", selected: "Slack"))
        let turn = try XCTUnwrap(client.turns.last)
        XCTAssertEqual(turn.text, "How do I add a source?", "the stored owner text is unaffected")
        XCTAssertEqual(turn.screenContext, ScreenContext(tab: "connections", selected: "Slack").block)
        XCTAssertEqual(vm.composer.draft, "", "applied: the field clears")

        vm.composer.draft = "And in the chat window?"
        await vm.sendDraft()
        XCTAssertNil(client.turns.last?.screenContext)
    }

    /// The landing's first send creates the chat in the landing's project with the pill's routing, and the
    /// chat is then the one on screen.
    func testLandingFirstSendCreatesTheChatThere() async throws {
        var created: Int64?
        vm.onConversationCreated = { created = $0 }
        vm.showLanding(inProject: 5)
        vm.routing.selectProvider("codex")
        vm.composer.draft = "Start the brief"
        await vm.sendDraft()
        guard case let .new(projectID, routing)? = client.ops.first else { return XCTFail("no chat_new first") }
        XCTAssertEqual(projectID, 5)
        XCTAssertEqual(routing, ChatRouting(mode: "pinned", provider: "codex", model: nil))
        XCTAssertEqual(client.turns.first?.conversationID, 9)
        XCTAssertEqual(created, 9)
        XCTAssertEqual(vm.conversationID, 9)
        XCTAssertFalse(vm.isOnLanding)
    }

    /// The Mac behaves as on main (#1822 T17 fix round, I1 and I2): on a chat stuck on the reserve, "Preferred +
    /// reserve · Auto model" clears the stickiness (`chat_manage use_preferred`), and the attach gating follows a pick
    /// at once (Only Claude on an automatic chat sitting on Codex takes PDFs again).
    func testTheAutoPickClearsAStickyReserveAndThePickMovesTheAttachGating() async throws {
        ProviderCatalogFixture.seedShared()
        await vm.refreshRoutingStatus()
        vm.select(conversationID: 4)
        vm.conversation.store.apply(.snapshot(ChatFeed(
            conversation: ChatFeed.Conversation(id: 4, title: "Plan", actualProvider: "codex", actualModel: "gpt-x",
                                                routingReason: "quota_exhausted"),
            messages: [ChatFeed.Message(id: 1, role: "user", text: "Hi", createdAt: Date())]
        )))
        vm.conversation.reachability = .connected
        XCTAssertEqual(vm.pdfUnavailableReason, "PDFs need a provider that reads them.", "on the reserve: its row")
        vm.routing.selectProvider("claude")
        XCTAssertNil(vm.pdfUnavailableReason, "Only Claude picked: Claude's row")
        vm.routing.pick(try XCTUnwrap(vm.routing.menu.first?.items.first))
        await vm.routing.writesSettled()
        XCTAssertTrue(client.ops.contains(.manage(conversationID: 4, op: .usePreferred, title: nil, projectID: nil)))
    }

    /// The picked mentions still in the text and the `/` skill go in the turn's compose.
    func testPickedMentionsAndSkillRideAlong() async throws {
        vm.select(conversationID: 4)
        vm.conversation.store.apply(.snapshot(feed(4)))
        client.answer = { op in
            if case .entitySearch = op { return .applied(.entities([ChatEntityHit(kind: "jira", id: "PAY-1", label: "PAY-1")])) }
            if case .turn = op { return .applied(.turn(ChatTurnStarted(userMessageID: 1, assistantMessageID: 2, turnID: "t"))) }
            return nil
        }
        vm.composer.picker.update(text: "look at @PA", cursor: 11)
        await vm.composer.picker.searchSettled()
        let edit = try XCTUnwrap(vm.composer.picker.accept(index: 0, text: "look at @PA", cursor: 11))
        vm.composer.draft = edit.text
        await vm.sendDraft()
        let compose = try XCTUnwrap(client.turns.last?.compose)
        XCTAssertEqual(compose.mentions, [ChatCompose.Mention(kind: "jira", id: "PAY-1", label: "PAY-1")])
        XCTAssertTrue(vm.composer.picker.mentions.isEmpty, "sent: the picker starts over")
    }

    /// Switching chats keeps each chat's draft for it.
    /// A chat left with quotes, a file, a mention and a skill in its field gets them all back (the file stays on the
    /// engine for its send).
    func testEachChatKeepsItsWholeDraft() {
        vm.select(conversationID: 4)
        vm.composer.draft = "See @Anna"
        vm.composer.quotes = [ChatQuoteDraft(quote: "the plan", comment: "")]
        vm.composer.mentions = [ChatCompose.Mention(kind: "person", id: "U1", label: "Anna")]
        vm.composer.skill = "review"
        vm.composer.absorb(ChatComposerDraft(attachments: [ChatComposerAttachment(id: 41, name: "plan.pdf")]))
        let kept = vm.composer.keptDraft
        vm.select(conversationID: 5)
        XCTAssertEqual(vm.composer.keptDraft, ChatComposerDraft())
        vm.select(conversationID: 4)
        XCTAssertEqual(vm.composer.keptDraft, kept)
        XCTAssertEqual(vm.composer.attachments.map(\.id), [41])
        XCTAssertFalse(client.ops.contains { if case .attachDiscard = $0 { true } else { false } })
    }

    func testEachChatKeepsItsDraft() {
        vm.select(conversationID: 4)
        vm.composer.draft = "for four"
        vm.select(conversationID: 5)
        XCTAssertEqual(vm.composer.draft, "")
        vm.composer.draft = "for five"
        vm.select(conversationID: 4)
        XCTAssertEqual(vm.composer.draft, "for four")
    }

    /// A message sent while the answer runs queues (nothing goes to the engine); leaving the chat puts it back into
    /// that chat's kept draft, never into the next chat.
    func testAQueuedMessageGoesBackToItsChatsDraftWhenTheChatIsLeft() async {
        vm.select(conversationID: 4)
        vm.conversation.store.apply(.snapshot(ChatFeed(
            conversation: ChatFeed.Conversation(id: 4, title: "Plan", lease: ChatFeed.Lease(owner: "desktop", turnID: "t1")),
            messages: []
        )))
        vm.composer.draft = "and then?"
        await vm.sendDraft()
        XCTAssertTrue(client.turns.isEmpty, "queued, not sent")
        XCTAssertEqual(vm.composer.queued.map(\.preview), ["and then?"])
        vm.composer.draft = "typed"
        vm.select(conversationID: 5)
        XCTAssertEqual(vm.composer.draft, "")
        XCTAssertTrue(vm.composer.queued.isEmpty)
        vm.select(conversationID: 4)
        XCTAssertEqual(vm.composer.draft, "and then?\n\ntyped")
        XCTAssertTrue(client.turns.isEmpty)
    }

    /// The queued send is on its way when the chat is left and the engine refuses it: the message lands in the left
    /// chat's kept draft (and in the field when that chat is on screen again).
    func testARefusedQueuedSendOnItsWayLandsInTheLeftChatsDraft() async {
        let release = AsyncStream<Void>.makeStream()
        client.beforeAnswer = { op in
            guard case .turn = op else { return }
            for await _ in release.stream { return }
        }
        client.answer = { op in
            if case .turn = op { return .refused(code: "invalid", message: "No.") }
            return nil
        }
        vm.select(conversationID: 4)
        let reply = ChatFeed.Message(id: 2, role: "assistant", text: "", status: "partial", createdAt: Date())
        vm.conversation.store.apply(.snapshot(ChatFeed(
            conversation: ChatFeed.Conversation(id: 4, title: "Plan", lease: ChatFeed.Lease(owner: "desktop", turnID: "t1")),
            messages: [reply]
        )))
        vm.composer.draft = "and then?"
        await vm.sendDraft()
        let done = ChatFeed.Message(id: 2, role: "assistant", text: "Done.", status: "complete", createdAt: Date())
        vm.conversation.store.apply(.snapshot(feed(4, messages: [done])))
        await client.sent(1) { if case .turn = $0 { true } else { false } }
        vm.select(conversationID: 5)
        release.continuation.yield()
        release.continuation.finish()
        for _ in 0..<1_000 { await Task.yield() }
        vm.select(conversationID: 4)
        XCTAssertEqual(vm.composer.draft, "and then?", "the refused message is the left chat's draft")
    }

    /// The queued send's answer is lost and the chat is left while it waits: the message lands in the left chat's
    /// kept draft under its key, so Send there is answered with the first turn if the engine took it.
    func testAnUnansweredQueuedSendKeepsItsKeyInTheLeftChatsDraft() async {
        vm.select(conversationID: 4)
        let reply = ChatFeed.Message(id: 2, role: "assistant", text: "", status: "partial", createdAt: Date())
        vm.conversation.store.apply(.snapshot(ChatFeed(
            conversation: ChatFeed.Conversation(id: 4, title: "Plan", lease: ChatFeed.Lease(owner: "desktop", turnID: "t1")),
            messages: [reply]
        )))
        vm.composer.draft = "and then?"
        await vm.sendDraft()
        client.disconnected = true
        let done = ChatFeed.Message(id: 2, role: "assistant", text: "Done.", status: "complete", createdAt: Date())
        vm.conversation.store.apply(.snapshot(feed(4, messages: [done])))
        await client.sent(2) { if case .turn = $0 { true } else { false } }
        for _ in 0..<100 { await Task.yield() }
        vm.select(conversationID: 5)
        for _ in 0..<1_000 { await Task.yield() }
        client.disconnected = false
        vm.select(conversationID: 4)
        XCTAssertEqual(vm.composer.draft, "and then?")
        await vm.sendDraft()
        let keys = client.turns.map(\.clientKey)
        XCTAssertEqual(keys.count, 3)
        XCTAssertEqual(Set(keys).count, 1, "the send from the kept draft reuses the lost send's key")
    }

    /// A Send still on its way when the owner switches chats is applied afterwards: the kept draft loses exactly that
    /// message and its files (now the engine's), and keeps what was typed after it.
    func testASendAppliedAfterSwitchingChatsLeavesOnlyWhatFollowedIt() async {
        let release = AsyncStream<Void>.makeStream()
        client.beforeAnswer = { op in
            guard case .turn = op else { return }
            for await _ in release.stream { return }
        }
        vm.select(conversationID: 4)
        vm.conversation.store.apply(.snapshot(feed(4, messages: [])))
        vm.composer.absorb(ChatComposerDraft(text: "Ship it", attachments: [ChatComposerAttachment(id: 31, name: "plan.pdf")]))
        let anna = ChatCompose.Mention(kind: "person", id: "U1", label: "Anna")
        vm.composer.draft = "Ship it @Anna"
        vm.composer.mentions = [anna]
        vm.composer.skill = "plan"
        let send = Task { await vm.sendDraft() }
        await client.sent(1) { if case .turn = $0 { true } else { false } }
        vm.composer.draft = "Ship it @Anna\n\nand more"
        vm.select(conversationID: 5)
        release.continuation.yield()
        release.continuation.finish()
        await send.value
        vm.select(conversationID: 4)
        XCTAssertEqual(vm.composer.draft, "and more")
        XCTAssertTrue(vm.composer.attachments.isEmpty, "the sent file is the engine's now")
        XCTAssertTrue(vm.composer.mentions.isEmpty, "the sent mention went with it")
        XCTAssertNil(vm.composer.skill, "the sent skill went with it")
        XCTAssertEqual(client.turns.count, 1)
    }

    /// The same, with the chat on screen again before the answer: its field loses the sent message.
    func testASendAppliedAfterReturningToTheChatLeavesItsField() async {
        let release = AsyncStream<Void>.makeStream()
        client.beforeAnswer = { op in
            guard case .turn = op else { return }
            for await _ in release.stream { return }
        }
        vm.select(conversationID: 4)
        vm.conversation.store.apply(.snapshot(feed(4, messages: [])))
        vm.composer.draft = "Ship it"
        let send = Task { await vm.sendDraft() }
        await client.sent(1) { if case .turn = $0 { true } else { false } }
        vm.select(conversationID: 5)
        vm.select(conversationID: 4)
        XCTAssertEqual(vm.composer.draft, "Ship it")
        release.continuation.yield()
        release.continuation.finish()
        await send.value
        XCTAssertEqual(vm.composer.draft, "")
    }

    /// The feed caps a reply's text at 40 000 characters; the Mac shows the whole stored answer.
    func testACutReplyShowsItsWholeText() async throws {
        let whole = String(repeating: "x", count: 41_000)
        let (conv, reply) = try await pool.write { d -> (Int64, Int64) in
            let conv = try TestDatabase.insertChatConversation(d, title: "Long")
            let reply = try TestDatabase.insertChatMessage(d, conversationID: conv, role: "assistant", text: whole)
            return (conv, reply)
        }
        vm.select(conversationID: conv)
        let cut = ChatFeed.Message(id: reply, role: "assistant", text: String(whole.prefix(40_000)), textCut: true,
                                   createdAt: Date())
        vm.conversation.store.apply(.snapshot(feed(conv, messages: [cut])))
        vm.feedChanged()
        await vm.fullTextLoad?.value
        XCTAssertEqual(vm.messages.first?.text.count, 41_000)
        XCTAssertEqual(vm.messages.first?.textCut, false)
    }

    /// The whole text put back changes the text alone: every other field of the message stays, its edit cards too.
    func testTheWholeTextKeepsTheMessagesOtherFields() {
        let edited = ChatFeed.EditedArtifact(key: "q4", kind: "document", title: "Q4 plan", version: 4, passages: 2)
        func message(_ text: String, cut: Bool) -> ChatFeed.Message {
            ChatFeed.Message(
                id: 7, role: "assistant", text: text, textCut: cut, status: ChatMessageStatus.partial, errorCode: "timeout",
                errorMessage: "Timed out", createdAt: Date(timeIntervalSince1970: 1),
                siblings: ChatFeed.Siblings(index: 1, count: 2, ids: [7, 8]),
                attachments: [ChatFeed.Attachment(id: 5, name: "a.txt", mime: "text/plain", size: 1)],
                steps: [ChatFeed.Step(name: "artifact_edit", outcome: .succeeded, summary: "Edit")], editedArtifacts: [edited],
                helpers: [ChatFeed.Helper(id: 3, toolID: "a", status: "done", startedAt: Date(timeIntervalSince1970: 1))],
                helpersMore: 2
            )
        }
        XCTAssertEqual(ChatViewModel.replacingText(of: message("cu", cut: true), with: "cut no more"),
                       message("cut no more", cut: false))
    }

    /// A reply writing an artifact opens the panel and feeds it the draft and the cut flag; a panel the owner closed
    /// stays closed for the rest of that turn.
    func testAStreamingArtifactOpensThePanelAndAClosedOneStaysClosed() {
        vm.select(conversationID: 4)
        func writing(_ body: String, cut: Bool = false) -> ChatFeed.Message {
            ChatFeed.Message(id: 7, role: "assistant", text: ":::artifact key=\"page\" kind=\"html\" title=\"Page\"\n\(body)",
                             textCut: cut, status: ChatMessageStatus.partial, createdAt: Date())
        }
        vm.conversation.store.apply(.snapshot(feed(4, messages: [writing("<html>")], running: true)))
        vm.feedChanged()
        XCTAssertEqual(vm.artifactPanel?.key, "page")
        XCTAssertEqual(vm.artifactPanel?.writing?.placeholderTitle, "Writing Page…")
        vm.conversation.store.apply(.snapshot(feed(4, messages: [writing("<html><body>", cut: true)], running: true)))
        vm.feedChanged()
        XCTAssertEqual(vm.artifactPanel?.liveTextCut, true, "the message's textCut reaches the panel")
        vm.closeInspector()
        vm.conversation.store.apply(.snapshot(feed(4, messages: [writing("<html><body><p>more", cut: true)], running: true)))
        vm.feedChanged()
        XCTAssertNil(vm.artifactPanel, "closed during the turn: the next update does not reopen it")
        vm.openArtifact(key: "page")
        XCTAssertEqual(vm.artifactPanel?.writing?.placeholderTitle, "Writing Page…",
                       "opened from the card mid-write: the draft shows at once")
        XCTAssertEqual(vm.artifactPanel?.liveTextCut, true)
    }

    /// A new turn's reply arriving before the panel saw the old one end: the old turn ends first, with its status.
    func testANewTurnEndsThePanelsOldTurnFirst() throws {
        vm.select(conversationID: 4)
        let open = ":::artifact key=\"page\" kind=\"html\" title=\"Page\"\n<html>"
        let first = ChatFeed.Message(id: 7, role: "assistant", text: open, status: ChatMessageStatus.partial, createdAt: Date())
        vm.conversation.store.apply(.snapshot(feed(4, messages: [first], running: true)))
        vm.feedChanged()
        XCTAssertEqual(vm.artifactPanel?.liveMessageID, 7)
        let failed = ChatFeed.Message(id: 7, role: "assistant", text: open, status: ChatMessageStatus.error, createdAt: Date())
        let next = ChatFeed.Message(id: 9, role: "assistant", text: "Thinking", status: ChatMessageStatus.partial, createdAt: Date())
        vm.conversation.store.apply(.snapshot(feed(4, messages: [failed, next], running: true)))
        vm.feedChanged()
        XCTAssertNil(vm.artifactPanel?.liveDraft, "the old turn's draft is gone")
        XCTAssertEqual(vm.artifactPanel?.turnNote, .failedFirst(title: "Page"), "ended with the old reply's status")
    }

    /// Regenerate moves the leaf to the new reply: the panel shows that branch's version at once, also while the reply
    /// has not written the key, and reads the rows once per reply, not per update.
    func testAPendingReplyOnAnotherBranchRefreshesThePanel() throws {
        let (chat, ids) = try pool.write { db -> (Int64, [Int64]) in
            let chat = try TestDatabase.insertChatConversation(db)
            let question = try TestDatabase.insertChatMessage(db, conversationID: chat, role: "user", text: "q")
            let base = try TestDatabase.insertChatMessage(db, conversationID: chat, role: "assistant", text: "", parentID: question)
            let again = try TestDatabase.insertChatMessage(db, conversationID: chat, role: "user", text: "q", parentID: base)
            let first = try TestDatabase.insertChatMessage(db, conversationID: chat, role: "assistant", text: "", parentID: again)
            for (message, content) in [(base, "shared"), (first, "first answer")] {
                let draft = ArtifactDraft(key: "page", kind: "document", title: "Page", meta: [:], content: content, isComplete: true)
                _ = try ChatArtifactQueries.saveVersion(db, conversationID: chat, messageID: message, draft: draft, edited: false)
            }
            try ChatTreeQueries.setActiveLeaf(db, conversationID: chat, messageID: first)
            return (chat, [again, first])
        }
        vm.select(conversationID: chat)
        vm.openArtifact(key: "page")
        XCTAssertEqual(vm.artifactPanel?.displayed?.content, "first answer")

        let second = try pool.write { db in
            let second = try TestDatabase.insertChatMessage(db, conversationID: chat, role: "assistant", text: "", parentID: ids[0],
                                                            status: ChatMessageStatus.partial)
            try ChatTreeQueries.setActiveLeaf(db, conversationID: chat, messageID: second)
            return second
        }
        func stream(_ text: String) {
            let reply = ChatFeed.Message(id: second, role: "assistant", text: text, status: ChatMessageStatus.partial, createdAt: Date())
            vm.conversation.store.apply(.snapshot(feed(chat, messages: [reply], running: true)))
            vm.feedChanged()
        }
        stream("Thinking")
        XCTAssertEqual(vm.artifactPanel?.displayed?.content, "shared", "the first answer's version is not on this branch")

        try pool.write { try ChatTreeQueries.setActiveLeaf($0, conversationID: chat, messageID: ids[1]) }
        stream("Thinking on")
        XCTAssertEqual(vm.artifactPanel?.displayed?.content, "shared", "the same reply's next update reads nothing")
    }

    /// `artifact_edit` writes mid-answer, with no block in the text: the open panel reads the rows when the running reply
    /// shows another edit of its key, so Open on the card shows that version and an open editor warns before the end.
    /// It never opens the panel.
    func testAnEditOfTheRunningReplyRefreshesTheOpenPanel() throws {
        func draft(_ content: String) -> ArtifactDraft {
            ArtifactDraft(key: "plan", kind: "document", title: "Plan", meta: [:], content: content, isComplete: true)
        }
        let (chat, reply) = try pool.write { db -> (Int64, Int64) in
            let chat = try TestDatabase.insertChatConversation(db)
            let old = try TestDatabase.insertChatMessage(db, conversationID: chat, role: "assistant", text: "")
            let reply = try TestDatabase.insertChatMessage(db, conversationID: chat, role: "assistant", text: "",
                                                           status: ChatMessageStatus.partial)
            _ = try ChatArtifactQueries.saveVersion(db, conversationID: chat, messageID: old, draft: draft("one"), edited: false)
            return (chat, reply)
        }
        func save(_ content: String) throws {
            try pool.write {
                _ = try ChatArtifactQueries.saveVersion($0, conversationID: chat, messageID: reply, draft: draft(content), edited: false)
            }
        }
        func stream(_ edits: [ChatFeed.EditedArtifact]) {
            let message = ChatFeed.Message(id: reply, role: "assistant", text: "On it", status: ChatMessageStatus.partial,
                                           createdAt: Date(), editedArtifacts: edits)
            vm.conversation.store.apply(.snapshot(feed(chat, messages: [message], running: true)))
            vm.feedChanged()
        }
        func edit(_ passages: Int) -> ChatFeed.EditedArtifact {
            ChatFeed.EditedArtifact(key: "plan", kind: "document", title: "Plan", version: 2, passages: passages)
        }
        vm.select(conversationID: chat)
        stream([])
        try save("two")
        stream([edit(1)])
        XCTAssertNil(vm.artifactPanel, "an edit never opens the panel")
        vm.openArtifact(key: "plan")
        let panel = try XCTUnwrap(vm.artifactPanel)
        XCTAssertEqual(panel.displayed?.content, "two")
        panel.beginEdit()
        panel.editText = "mine"
        try save("two, again")
        stream([edit(2)])
        XCTAssertEqual(panel.editConflict, .changedInPlace(2))
        XCTAssertEqual(panel.editText, "mine")
    }

    /// A client may also give the running reply as `pending`, with no lease.
    func testAPendingReplyOpensThePanelToo() {
        vm.select(conversationID: 4)
        let reply = ChatFeed.Message(id: 7, role: "assistant", text: ":::artifact key=\"page\" kind=\"html\" title=\"Page\"\n<html>",
                                     status: ChatMessageStatus.pending, createdAt: Date())
        vm.conversation.store.apply(.snapshot(feed(4, messages: [reply])))
        vm.feedChanged()
        XCTAssertEqual(vm.artifactPanel?.writing?.placeholderTitle, "Writing Page…")
    }

    func testArtifactOutcomeFollowsTheReplyStatus() {
        XCTAssertEqual(ChatViewModel.artifactOutcome(status: ChatMessageStatus.complete), .complete)
        XCTAssertEqual(ChatViewModel.artifactOutcome(status: ChatMessageStatus.partial), .stopped)
        XCTAssertEqual(ChatViewModel.artifactOutcome(status: ChatMessageStatus.error), .failed)
        XCTAssertEqual(ChatViewModel.artifactOutcome(status: nil), .complete)
    }

    /// Entering the tab resumes a chat the list shows as answering, whatever the time; else the landing.
    func testEnterTabResumesAnAnsweringChat() throws {
        let old = Date().addingTimeInterval(-10 * 3600)
        try pool.write { db in
            for id in [Int64(3), 4] { try TestDatabase.insertMainChat(db, id: id, createdAt: old.timeIntervalSince1970 - 60) }
        }
        vm.list.store.apply(.snapshot(ChatList(conversations: [
            ChatList.Conversation(id: 3, title: "Running", updatedAt: old, state: .answering),
            ChatList.Conversation(id: 4, title: "Idle", updatedAt: old, state: .read)
        ])))
        vm.enterTab(rememberedConversationID: 4, lastViewedAt: old, now: Date())
        XCTAssertTrue(vm.isOnLanding, "an idle chat outside the window gives the landing")
        vm.enterTab(rememberedConversationID: 3, lastViewedAt: old, now: Date())
        XCTAssertEqual(vm.conversationID, 3)
        XCTAssertFalse(vm.isOnLanding)
    }

    /// The catalog lists a provider the registry has no LLM row for yet; a
    /// later registry answer that adds it puts it in the menu, with no new
    /// catalog read (#2850).
    func testTheMenuFollowsARegistryReplace() throws {
        let savedRegistry = AgentRegistry.shared.snapshot
        let savedProviders = AIModelCatalog.shared.providers
        defer {
            AgentRegistry.shared.replace(savedRegistry)
            AIModelCatalog.shared.replaceProviders(savedProviders)
        }
        let json = Data(#"""
            {"id": "sample-agent", "display_name": "Sample", "kind": "cli", "default_light": "s",
             "default_strong": "s", "live_models": false, "resolved_light": "s", "resolved_strong": "s"}
            """#.utf8)
        let sample = try JSONDecoder().decode(AIModelCatalog.Provider.self, from: json)
        AIModelCatalog.shared.replaceProviders(ProviderCatalogFixture.providers() + [sample])
        AgentRegistry.shared.replace(AgentRegistry.bundled)
        let menu = ChatViewModel(client: client, dbPool: pool, provider: .claude)
        defer { menu.conversation.stop() }
        XCTAssertFalse(menu.routing.catalog?.providers.map(\.id).contains("sample-agent") ?? true)

        AgentRegistry.shared.replace(.bundled(adding: "sample-agent", displayName: "Sample"))
        XCTAssertEqual(menu.routing.catalog?.providers.last?.id, "sample-agent")
    }

    /// The feed answers with the hit it was built for: one chosen since then stays.
    func testANewerHitOutlastsAnOlderOnesCallbacks() throws {
        let bench = try ChatPlaceBench(pool: pool)
        defer { bench.close() }
        vm.select(conversationID: 3)
        vm.conversation.stop()
        vm.conversation.store.apply(.snapshot(Self.long(3, 1...5)))
        func context() throws -> ChatFeedContext {
            let view = ChatThreadView(chatVM: vm, ownerName: "Sam").environment(bench.appState)
            return try view.inspect().find(ChatUI.ChatFeedView.self).actualView().context
        }
        vm.conversation.focusMessageID = 2
        let older = try context()
        vm.conversation.focusMessageID = 4
        older.onFocusApplied?()
        older.onFocusAbandoned?()
        XCTAssertEqual(vm.conversation.focusMessageID, 4)
        try context().onFocusApplied?()
        XCTAssertNil(vm.conversation.focusMessageID, "its own callback clears it")
    }

    /// The thread view shows a wanted message once and forgets it: the chat's next opening goes to its reading place.
    /// The message is a hit in a chat opened for it, "Review actions", then a hit of the open chat that lies before
    /// its loaded messages.
    func testASearchHitIsClearedOnceShown() async throws {
        client.answer = { op in
            guard case .page = op else { return nil }
            return .applied(.page(ChatPage(messages: Self.paragraphs(1...40))))
        }
        let bench = try ChatPlaceBench(pool: pool)
        defer { bench.close() }
        let conv = try await storedChat(messages: 90)
        vm.open(Self.hit(75, in: conv))
        vm.conversation.stop()
        vm.conversation.store.apply(.snapshot(Self.long(conv, 41...90, hasMore: true)))
        let screen = await bench.open(ChatThreadView(chatVM: vm, ownerName: "Sam"))
        XCTAssertNotNil(try screen.texts[75], "the hit is in view")
        XCTAssertNil(vm.conversation.focusMessageID, "the hit is shown")

        await vm.reviewActions(messageID: 61)
        XCTAssertEqual(vm.conversation.focusMessageID, 61)
        await bench.settle()
        XCTAssertNotNil(try screen.texts[61], "the reviewed reply is in view")
        XCTAssertNil(vm.conversation.focusMessageID, "the reply is shown")
        XCTAssertFalse(pages().contains(conv), "both were loaded")

        vm.open(Self.hit(21, in: conv))
        await bench.settle()
        XCTAssertTrue(pages().contains(conv), "the hit is further back")
        XCTAssertNotNil(try screen.texts[21], "the earlier hit is in view")
        XCTAssertNil(vm.conversation.focusMessageID, "the earlier hit is shown")
    }

    /// A message that is not in the chat any more: it is given up, and the chat opens as if nothing was asked for.
    func testASearchHitGivenUpIsCleared() async throws {
        for isReview in [false, true] {
            let bench = try ChatPlaceBench(pool: pool)
            defer { bench.close() }
            let conv = try await storedChat(messages: 90)
            if isReview {
                vm.select(conversationID: conv)
                await vm.reviewActions(messageID: 75)
            } else {
                vm.open(Self.hit(75, in: conv))
            }
            vm.conversation.stop()
            XCTAssertEqual(vm.conversation.focusMessageID, 75)
            let screen = await bench.open(ChatThreadView(chatVM: vm, ownerName: "Sam"))
            XCTAssertEqual(vm.conversation.focusMessageID, 75, "nothing is loaded yet")
            vm.conversation.store.apply(.snapshot(Self.long(conv, 41...90, without: 75)))
            await bench.settle()
            XCTAssertNil(vm.conversation.focusMessageID, "review \(isReview)")
            XCTAssertEqual(try screen.offset, 0, accuracy: 1, "review \(isReview)")
            XCTAssertNotNil(try screen.texts[90], "review \(isReview)")
        }
    }

    /// A chat whose stored messages have the ids 1 to `count`, each of a turn.
    private func storedChat(messages count: Int) async throws -> Int64 {
        try await pool.write { d in
            try d.execute(sql: "DELETE FROM chat_messages")
            let conv = try TestDatabase.insertChatConversation(d, title: "Plan")
            for n in 1...count {
                let id = try TestDatabase.insertChatMessage(d, conversationID: conv, role: "assistant", text: "a", turnID: "turn-\(n)")
                try d.execute(sql: "UPDATE chat_messages SET id = ? WHERE id = ?", arguments: [-n, id])
            }
            try d.execute(sql: "UPDATE chat_messages SET id = -id")
            return conv
        }
    }

    private func pages() -> [Int64] {
        client.ops.compactMap { op in
            guard case let .page(conversationID, _) = op else { return nil }
            return conversationID
        }
    }

    private static func hit(_ id: Int64, in conversationID: Int64) -> ChatSearch.Hit {
        ChatSearch.Hit(conversationID: conversationID, title: "Plan", snippet: "x", messageID: id, date: Date())
    }

    private static func long(
        _ conversationID: Int64,
        _ ids: ClosedRange<Int>,
        without gone: Int64? = nil,
        hasMore: Bool = false
    ) -> ChatFeed {
        ChatFeed(conversation: ChatFeed.Conversation(id: conversationID, title: "Plan"),
                 messages: paragraphs(ids).filter { $0.id != gone }, hasMore: hasMore)
    }

    /// Answers of a few lines each, so a page is taller than the view.
    nonisolated private static func paragraphs(_ ids: ClosedRange<Int>) -> [ChatFeed.Message] {
        ids.map { id in
            ChatFeed.Message(id: Int64(id), role: "assistant",
                             text: "Message \(id). " + String(repeating: "A sentence of the conversation. ", count: 8),
                             createdAt: Date(timeIntervalSince1970: 1_800_000_000 + Double(id)))
        }
    }
}

/// The Mac's behaviours kept through the move (T8 review I1, I3, I4).
@MainActor
final class ChatViewModelKeptBehaviourTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var client: RecordingChatClient!
    private var vm: ChatViewModel!
    private var suite: String!

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        client = RecordingChatClient()
        client.answer = { op in
            switch op {
            case .new: .applied(.conversation(id: 9))
            case .turn: .applied(.turn(ChatTurnStarted(userMessageID: 1, assistantMessageID: 2, turnID: "t1")))
            default: nil
            }
        }
        // The rows of the chats the engine's `.new` answers with.
        try pool.write { db in
            for id in [Int64(9), 10] { try TestDatabase.insertMainChat(db, id: id, createdAt: Self.madeAt) }
        }
        suite = "ChatViewModelKeptBehaviourTests.\(UUID().uuidString)"
        vm = ChatViewModel(client: client, dbPool: pool, provider: .claude, defaults: try XCTUnwrap(UserDefaults(suiteName: suite)))
    }

    override func tearDown() {
        vm.conversation.stop()
        UserDefaults().removePersistentDomain(forName: suite)
        TestDatabase.cleanup(path: path)
    }

    private static let madeAt = Date().timeIntervalSince1970 - 3600

    private static let isDiscard: @Sendable (ChatOperation) -> Bool = { op in
        if case .manage(_, .discard, _, _) = op { return true }
        return false
    }

    private func discards() -> [Int64] {
        client.ops.compactMap { op in
            guard case let .manage(id, .discard, _, _) = op else { return nil }
            return id
        }
    }

    private func warms() -> [Int64] {
        client.ops.compactMap { op in
            guard case let .warm(id, _) = op else { return nil }
            return id
        }
    }

    /// I1: a connector call of a chat that is not on screen is still held while its turn runs (the list names it),
    /// so the Inbox strip keeps Approve on; another turn's call is not.
    func testACallOfAChatNotOnScreenIsHeldWhileItsTurnRuns() throws {
        vm.select(conversationID: 1)
        vm.list.store.apply(.snapshot(ChatList(conversations: [
            ChatList.Conversation(id: 5, title: "Slack draft", updatedAt: Date(), state: .waiting, leaseOwner: "hub",
                                  turnID: "turn-7")
        ])))
        func action(_ id: Int64, turn: String) -> AgentAction {
            AgentAction(row: ["id": id, "tool": "send_slack_message", "conversation_id": 5, "turn_id": turn,
                              "status": "pending"])
        }
        let held = action(1, turn: "turn-7")
        let older = action(2, turn: "turn-6")
        XCTAssertTrue(vm.holdsSessionCall(held))
        XCTAssertFalse(vm.holdsSessionCall(older))
        let list = try XCTUnwrap(vm.list.store.list)
        XCTAssertEqual(AppState.runningTurns(in: list), [5: "turn-7"])
    }

    /// #2833 I1: each draft the one composer shows has its own key (the field's chips and undo stack follow it): a
    /// saved chat its id, the landing its own. The landing's first keystroke making its chat keeps the key (the
    /// owner is typing in the same draft); a landing after that chat is a new draft with a new key.
    func testComposerDraftKeyFollowsTheDraftOnScreen() async throws {
        let landing = vm.composerDraftKey
        vm.select(conversationID: 4)
        XCTAssertEqual(vm.composerDraftKey, "4")
        vm.select(conversationID: 5)
        XCTAssertEqual(vm.composerDraftKey, "5")
        vm.showLanding()
        XCTAssertEqual(vm.composerDraftKey, landing, "back on the landing: its draft and its chips")
        vm.composer.draft = "S"
        await vm.draftStarted()
        await vm.engineCallsSettled()
        XCTAssertEqual(vm.landingDraftID, 9)
        XCTAssertEqual(vm.composerDraftKey, landing, "the first keystroke's chat is the same draft")
        vm.select(conversationID: 4)
        XCTAssertEqual(vm.composerDraftKey, "4")
        vm.showLanding()
        XCTAssertNotEqual(vm.composerDraftKey, landing, "the landing's last draft became chat 9")
        XCTAssertNotEqual(vm.composerDraftKey, "4")
    }

    /// I4a: the landing's first keystroke makes its chat (with the pill's routing) and warms its session; leaving
    /// the landing unsent discards the draft; a sent draft is never discarded.
    func testTheLandingWarmsItsChatOnTheFirstKeystrokeAndDiscardsItIfLeft() async throws {
        vm.showLanding(inProject: 3)
        vm.routing.selectProvider("codex")
        vm.composer.draft = "S"
        await vm.draftStarted()
        await vm.engineCallsSettled()
        guard case let .new(projectID, routing)? = client.ops.first else { return XCTFail("no chat_new") }
        XCTAssertEqual(projectID, 3)
        XCTAssertEqual(routing, ChatRouting(mode: "pinned", provider: "codex", model: nil))
        XCTAssertEqual(warms(), [9])
        XCTAssertEqual(vm.landingDraftID, 9)
        XCTAssertTrue(vm.isOnLanding, "the landing stays until the first send")

        vm.select(conversationID: 4)
        await vm.engineCallsSettled()
        XCTAssertEqual(discards(), [9])
        XCTAssertEqual(warms(), [9, 4], "opening a chat warms its session too")
        XCTAssertNil(vm.landingDraftID)

        vm.showLanding()
        vm.composer.draft = "next"
        client.answer = { op in
            switch op {
            case .new: .applied(.conversation(id: 10))
            case .turn: .applied(.turn(ChatTurnStarted(userMessageID: 1, assistantMessageID: 2, turnID: "t2")))
            default: nil
            }
        }
        await vm.draftStarted()
        await vm.sendDraft()
        XCTAssertNil(vm.landingDraftID, "sent: no longer a draft")
        vm.select(conversationID: 4)
        await vm.engineCallsSettled()
        XCTAssertEqual(discards(), [9], "a sent chat is never discarded")
    }

    /// I4a: a draft abandoned by quitting is discarded at the next start (the engine deletes it only if untouched).
    func testAnAbandonedDraftIsDiscardedAtTheNextStart() async throws {
        vm.showLanding()
        await vm.draftStarted()
        await vm.engineCallsSettled()
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        let next = ChatViewModel(client: client, dbPool: pool, provider: .claude, defaults: defaults)
        next.start()
        await next.engineCallsSettled()
        XCTAssertEqual(discards(), [9])
        next.conversation.stop()
    }

    /// A landing draft is never left behind: a discard the lost connection did not deliver stays listed and goes on
    /// the next `.connected`; its id leaves the list only once the engine answered.
    func testADiscardWhileDisconnectedIsRetriedAfterTheConnect() async throws {
        vm.start()
        vm.showLanding()
        await vm.draftStarted()
        client.disconnected = true
        vm.select(conversationID: 4)
        await vm.engineCallsSettled()
        XCTAssertEqual(vm.draftsToDiscard.map(\.id), [9], "kept while the engine has not answered")
        XCTAssertEqual(discards(), [9], "tried once")

        client.disconnected = false
        client.report(.connected)
        await client.sent(2, matching: Self.isDiscard)
        // Awaits the reconnect's own pass (already under way), then finds nothing left to send.
        await vm.flushDiscards()
        XCTAssertEqual(discards(), [9, 9], "sent again on the reconnect")
        XCTAssertTrue(vm.draftsToDiscard.isEmpty, "answered: off the list")
    }

    /// A crash (or quit) leaves the landing's draft id stored: the next start discards it first, when the engine
    /// answers — also when the socket connects only after the start. A chat that got a message in the meantime is
    /// kept by the engine (`TestChatengine_DiscardDeletesOnlyAnUntouchedDraft`: one atomic DELETE … NOT EXISTS).
    func testACrashLeftoverDraftIsDiscardedAtTheNextStart() async throws {
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        vm.showLanding()
        await vm.draftStarted()
        await vm.engineCallsSettled()
        XCTAssertEqual(vm.landingDraftID, 9, "stored: the app now crashes")

        client.disconnected = true
        let next = ChatViewModel(client: client, dbPool: pool, provider: .claude, defaults: defaults)
        next.start()
        await next.engineCallsSettled()
        XCTAssertEqual(next.draftsToDiscard.map(\.id), [9], "not connected yet: kept")
        client.disconnected = false
        client.report(.connected)
        await client.sent(2, matching: Self.isDiscard)
        await next.flushDiscards()
        XCTAssertEqual(discards(), [9, 9], "tried at the start, sent again on the connect")
        XCTAssertTrue(next.draftsToDiscard.isEmpty, "answered: off the list")
        next.conversation.stop()
    }

    // MARK: Start fresh (#1478): a new database at the same path, its ids from 1 again

    /// Quits, puts a new database at the same path (the old one is set aside, as `db start-fresh` does) with an empty
    /// chat under `id`, and starts the app again.
    private func startFresh(chat id: Int64?) throws -> ChatViewModel {
        vm.conversation.stop()
        try pool.close()
        for suffix in ["", "-wal", "-shm"] where FileManager.default.fileExists(atPath: path + suffix) {
            try FileManager.default.moveItem(atPath: path + suffix, toPath: path + suffix + ".unreadable-1")
        }
        pool = try DatabasePool(path: path)
        try pool.write { db in
            try db.execute(sql: TestDatabase.schema)
            if let id { try TestDatabase.insertMainChat(db, id: id, createdAt: Date().timeIntervalSince1970) }
        }
        return try relaunch()
    }

    private func relaunch() throws -> ChatViewModel {
        vm.conversation.stop()
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        vm = ChatViewModel(client: client, dbPool: pool, provider: .claude, defaults: defaults)
        vm.start()
        return vm
    }

    private func makeLandingDraft() async {
        vm.showLanding()
        await vm.draftStarted()
        await vm.engineCallsSettled()
        XCTAssertEqual(vm.landingDraftID, 9)
    }

    func testStartFreshDiscardsNoChatForTheOldLandingDraft() async throws {
        await makeLandingDraft()
        let next = try startFresh(chat: 9)
        await next.engineCallsSettled()
        XCTAssertEqual(discards(), [], "chat 9 is another chat now")
        XCTAssertTrue(next.draftsToDiscard.isEmpty)
        let later = try relaunch()
        await later.engineCallsSettled()
        XCTAssertEqual(discards(), [], "nor at a later start")
    }

    func testStartFreshDiscardsNoChatForAnOldPendingDiscard() async throws {
        await makeLandingDraft()
        client.disconnected = true
        vm.select(conversationID: 4)
        await vm.engineCallsSettled()
        XCTAssertEqual(discards(), [9], "not delivered: kept for later")
        client.disconnected = false
        let next = try startFresh(chat: 9)
        await next.engineCallsSettled()
        XCTAssertEqual(discards(), [9], "only the one before Start fresh")
        XCTAssertTrue(next.draftsToDiscard.isEmpty)
    }

    /// A database restored from an older copy has no chat of that id yet; one made later is not the noted one.
    func testADraftTheDatabaseDoesNotHaveIsForgotten() async throws {
        await makeLandingDraft()
        let next = try startFresh(chat: nil)
        await next.engineCallsSettled()
        XCTAssertEqual(discards(), [])
        XCTAssertTrue(next.draftsToDiscard.isEmpty)
    }

    /// Ids saved by an earlier version have no creation time: nobody knows which chat they name, so none is deleted.
    func testIdsSavedByAnEarlierVersionDiscardNothing() async throws {
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defaults.set(9, forKey: "chat.landingDraft.engine.\(pool.path)")
        defaults.set([10], forKey: "chat.landingDraftsToDiscard.engine.\(pool.path)")
        let next = try relaunch()
        await next.engineCallsSettled()
        await next.flushDiscards()
        XCTAssertEqual(discards(), [])
        XCTAssertNil(defaults.object(forKey: "chat.landingDraft.engine.\(pool.path)"))
        XCTAssertNil(defaults.object(forKey: "chat.landingDraftsToDiscard.engine.\(pool.path)"))
    }

    /// While the database cannot tell, nothing is deleted and the discard waits.
    func testAnUnreadableDatabaseKeepsTheDiscardForLater() async throws {
        await makeLandingDraft()
        try await pool.write { try $0.execute(sql: "ALTER TABLE chat_conversations RENAME TO chats_away") }
        vm.select(conversationID: 4)
        await vm.engineCallsSettled()
        XCTAssertEqual(discards(), [])
        XCTAssertEqual(vm.draftsToDiscard.map(\.id), [9])
        try await pool.write { try $0.execute(sql: "ALTER TABLE chats_away RENAME TO chat_conversations") }
        await vm.flushDiscards()
        XCTAssertEqual(discards(), [9])
        XCTAssertTrue(vm.draftsToDiscard.isEmpty)
    }

    /// The landing left at once, before the draft's creation time was read: still discarded.
    func testADraftLeftAtOnceIsDiscarded() async throws {
        vm.showLanding()
        await vm.draftStarted()
        vm.select(conversationID: 4)
        await vm.engineCallsSettled()
        XCTAssertEqual(discards(), [9])
        XCTAssertTrue(vm.draftsToDiscard.isEmpty)
    }

    /// Its creation time could not be read when it was made: read again when the landing leaves it.
    func testADraftThatCouldNotBeReadIsDiscardedOnceLeft() async throws {
        try await pool.write { try $0.execute(sql: "ALTER TABLE chat_conversations RENAME TO chats_away") }
        await makeLandingDraft()
        try await pool.write { try $0.execute(sql: "ALTER TABLE chats_away RENAME TO chat_conversations") }
        vm.select(conversationID: 4)
        await vm.engineCallsSettled()
        XCTAssertEqual(discards(), [9])
    }

    /// A sent draft is saved nowhere: the next start discards nothing.
    func testASentDraftIsNotSaved() async throws {
        vm.showLanding()
        vm.composer.draft = "Hi"
        await vm.draftStarted()
        await vm.sendDraft()
        await vm.engineCallsSettled()
        let next = try relaunch()
        await next.engineCallsSettled()
        XCTAssertEqual(discards(), [])
    }

    func testStartFreshDoesNotOpenTheLastChatsNumber() async throws {
        let viewedAt = Date().addingTimeInterval(-60)
        let list = ChatListUpdate.snapshot(ChatList(conversations: [
            ChatList.Conversation(id: 9, title: "Plan", updatedAt: Date(), state: .read)
        ]))
        vm.list.store.apply(list)
        vm.enterTab(rememberedConversationID: 9, lastViewedAt: viewedAt, now: Date())
        XCTAssertEqual(vm.conversationID, 9, "the same database: the last chat goes on")

        let next = try startFresh(chat: 9)
        next.list.store.apply(list)
        next.enterTab(rememberedConversationID: 9, lastViewedAt: viewedAt, now: Date())
        XCTAssertTrue(next.isOnLanding, "chat 9 was made after the last look at the old one")
        XCTAssertNil(next.conversationID)
    }

    /// An older database put back at the path: its chat of that number was made before the last view too, so only the
    /// saved creation time tells the two apart.
    func testAnOlderDatabaseBackAtThePathDoesNotOpenTheLastChatsNumber() async throws {
        vm.list.store.apply(.snapshot(ChatList(conversations: [
            ChatList.Conversation(id: 9, title: "Plan", updatedAt: Date(), state: .read)
        ])))
        vm.enterTab(rememberedConversationID: 9, rememberedCreatedAt: Self.madeAt + 60, lastViewedAt: Date(), now: Date())
        XCTAssertTrue(vm.isOnLanding)
        vm.enterTab(rememberedConversationID: 9, rememberedCreatedAt: Self.madeAt, lastViewedAt: Date(), now: Date())
        XCTAssertEqual(vm.conversationID, 9)
        let shown = await vm.shownChat()
        XCTAssertEqual(shown, SavedChat(id: 9, createdAt: Self.madeAt), "remembered with its creation time")
    }

    /// I4c: a search hit opens its chat and brings its message into view, loading earlier pages until it is there.
    func testASearchHitScrollsToItsMessage() async throws {
        let hit = ChatSearch.Hit(conversationID: 4, title: "Plan", snippet: "x", messageID: 2, date: Date())
        vm.open(hit)
        XCTAssertEqual(vm.conversation.focusMessageID, 2)
        let late = ChatFeed.Message(id: 90, role: "assistant", text: "late", createdAt: Date())
        client.answer = { op in
            guard case .page = op else { return nil }
            return .applied(.page(ChatPage(messages: [ChatFeed.Message(id: 2, role: "user", text: "the hit", createdAt: Date())])))
        }
        vm.conversation.store.apply(.snapshot(ChatFeed(conversation: ChatFeed.Conversation(id: 4, title: "Plan"),
                                                       messages: [late], hasMore: true)))
        // What the thread view runs whenever the loaded messages change.
        await vm.conversation.followFocus()
        XCTAssertTrue(vm.messages.contains { $0.id == 2 }, "the earlier page holding the hit is loaded")
        XCTAssertEqual(vm.conversation.feedContext(composer: vm.composer, partActions: ChatPartActions()).focusMessageID, 2,
                       "the feed scrolls to it")
    }

    /// The answer to the first send of a chat the owner left: the open chat keeps its own actions.
    func testALateCreatedReplyLeavesTheOpenChatsActionsAlone() async throws {
        let (conv, mine) = try await pool.write { d -> (Int64, Int64) in
            let conv = try TestDatabase.insertChatConversation(d, title: "Plan")
            return (conv, try TestDatabase.insertAgentAction(d, conversationID: conv, turnID: "turn-1"))
        }
        let left = vm.conversation
        XCTAssertNil(left.conversationID, "the landing")
        vm.select(conversationID: conv)
        vm.actionFeed.refresh()
        XCTAssertEqual(vm.actionFeed.rows.map(\.id), [mine])

        left.adopt(conv + 100)
        vm.actionFeed.refresh()
        XCTAssertEqual(vm.actionFeed.rows.map(\.id), [mine])
        XCTAssertEqual(vm.conversationID, conv)
    }

    /// I3: "Review actions" shows the reply's turn's actions under it; a proposal of a turn with no stored message
    /// is listed as from an interrupted turn; a pending card of the running turn is the awaited one.
    func testReviewUnattachedAndAwaitedCards() async throws {
        let (conv, reply, orphan, mine) = try await pool.write { d -> (Int64, Int64, Int64, Int64) in
            let conv = try TestDatabase.insertChatConversation(d, title: "Plan")
            let reply = try TestDatabase.insertChatMessage(d, conversationID: conv, role: "assistant", text: "a",
                                                           status: "error", turnID: "turn-1")
            let mine = try TestDatabase.insertAgentAction(d, conversationID: conv, turnID: "turn-1")
            let orphan = try TestDatabase.insertAgentAction(d, conversationID: conv, turnID: "turn-gone")
            return (conv, reply, orphan, mine)
        }
        vm.select(conversationID: conv)
        vm.actionFeed.refresh()
        vm.feedChanged()
        await vm.engineCallsSettled()
        XCTAssertEqual(vm.unattachedActions.map(\.id), [orphan])

        await vm.reviewActions(messageID: reply)
        XCTAssertEqual(vm.reviewedMessageID, reply)
        XCTAssertEqual(vm.reviewedActionIDs, [mine])
        XCTAssertEqual(vm.conversation.focusMessageID, reply)

        vm.conversation.store.apply(.snapshot(ChatFeed(
            conversation: ChatFeed.Conversation(id: conv, title: "Plan", lease: ChatFeed.Lease(owner: "hub", turnID: "turn-gone")),
            messages: [])))
        let pending = try XCTUnwrap(vm.actionFeed.rows.first { $0.id == orphan })
        XCTAssertTrue(vm.isAwaited(pending), "the running turn waits on its pending card")
    }
}
