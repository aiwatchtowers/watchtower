import XCTest
import GRDB
import ChatWire
import WatchtowerInterface
import WatchtowerTestSupport
@testable import WatchtowerCore

/// Edit, regenerate and the version switcher in the Watchman goal chat (#3014 D7b): the turn forms go to the CLI
/// as ids (`--edit`, `--regenerate`), the edit's words on stdin; a select goes through `chat.select_branch`; every
/// other embedded chat keeps none of it.
@MainActor
final class EmbeddedChatEngineBranchTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var conversationID: Int64 = 0
    private var ai: ScriptedAIService!
    private var clock = ChatTestClock()
    /// The goal chat's tree: u1 → a1 → {u2 → a2, u2b → a2b}, the leaf on a2b.
    private var ids: [String: Int64] = [:]

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        ai = ScriptedAIService()
        clock = ChatTestClock(now: Date())
        conversationID = try pool.write { db in try TestDatabase.insertChatConversation(db, contextType: "watchman_goal") }
        let conv = conversationID
        ids = try pool.write { db -> [String: Int64] in
            func add(_ role: String, _ text: String, _ parent: Int64?) throws -> Int64 {
                try TestDatabase.insertChatMessage(db, conversationID: conv, role: role, text: text, parentID: parent)
            }
            var ids: [String: Int64] = [:]
            ids["u1"] = try add("user", "first", nil)
            ids["a1"] = try add("assistant", "first answer", ids["u1"])
            ids["u2"] = try add("user", "second", ids["a1"])
            ids["a2"] = try add("assistant", "second answer", ids["u2"])
            ids["u2b"] = try add("user", "second, edited", ids["a1"])
            ids["a2b"] = try add("assistant", "edited answer", ids["u2b"])
            try db.execute(sql: "UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?",
                           arguments: [ids["a2b"], conv])
            return ids
        }
    }

    override func tearDown() {
        TestDatabase.cleanup(path: path)
    }

    // MARK: - Helpers

    private func goalSpec(
        branches: Bool = true,
        compose: String? = "watchman_goal",
        conversation: Int64? = nil,
        willSend: @escaping @MainActor (String) -> Bool = { _ in true }
    ) -> ChatSurfaceSpec {
        let conv = conversation ?? conversationID
        return ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: "watchman_goal", contextID: "\(conv)", conversationID: conv),
            persistence: .database(conversationID: conv), toolAccess: .draftOnly, ownerInstructions: true,
            systemPrompt: { "" }, historyInPrompt: false, compose: compose, willSend: willSend,
            emptyHint: "", filesNeedText: false, quotes: true, branches: branches)
    }

    private func makeEngine(spec: ChatSurfaceSpec? = nil, gate: EmbeddedStreamGate? = nil) -> EmbeddedChatEngine {
        let gate = gate ?? EmbeddedStreamGate(limit: 3)
        let spec = spec ?? goalSpec()
        let clock = self.clock
        let store = DatabaseEmbeddedChatStore(dbPool: pool, writes: .fake(pool),
                                              conversationID: spec.key.conversationID ?? conversationID,
                                              branches: spec.branches)
        return EmbeddedChatEngine(spec: spec, store: store, aiService: ai, gate: gate,
                                  draftMirror: nil) { clock.now }
    }

    private func id(_ name: String) -> Int64 { ids[name] ?? -1 }

    private func waitIdle(_ engine: EmbeddedChatEngine) async -> Bool {
        await waitForCondition { !engine.isStreaming }
    }

    // MARK: - The tree read

    func testTheGoalChatReadsItsActivePathWithVersions() throws {
        let engine = makeEngine()
        engine.refresh()
        XCTAssertEqual(engine.messages.map(\.id), [id("u1"), id("a1"), id("u2b"), id("a2b")])
        let edited = try XCTUnwrap(engine.messages.first { $0.id == id("u2b") })
        XCTAssertEqual(edited.siblingIndex, 2)
        XCTAssertEqual(edited.siblingCount, 2)
        XCTAssertEqual(edited.siblingIDs, [id("u2"), id("u2b")])
        let feed = EmbeddedChatFeedAdapter.messages(rows: engine.messages, live: nil)
        XCTAssertEqual(feed[2].siblings, ChatFeed.Siblings(index: 2, count: 2, ids: [id("u2"), id("u2b")]))
        XCTAssertEqual(feed[0].siblings, ChatFeed.Siblings(), "a row with no other version draws no switcher")
    }

    /// An older binary's unlinked rows (no parent, newer than every linked row) read as chained under the leaf,
    /// as Go's path rule reads them, with no switcher of their own.
    func testAnUnlinkedTailFollowsTheLeaf() throws {
        let conv = conversationID
        let tail = try pool.write { db in
            try TestDatabase.insertChatMessage(db, conversationID: conv, role: "user", text: "old binary", parentID: nil)
        }
        let engine = makeEngine()
        engine.refresh()
        XCTAssertEqual(engine.messages.map(\.id), [id("u1"), id("a1"), id("u2b"), id("a2b"), tail])
        XCTAssertEqual(engine.messages.last?.siblingIDs, [])
    }

    /// Every other embedded chat keeps its flat read and no edit: the store reads no tree, Edit does nothing.
    func testAChatWithoutBranchesKeepsItsFlatRead() throws {
        XCTAssertFalse(goalSpec(branches: true, compose: nil).branches, "branches need a composing chat")
        let flat = makeEngine(spec: goalSpec(branches: false))
        flat.refresh()
        XCTAssertTrue(flat.messages.allSatisfy { $0.siblingIDs.isEmpty })
        XCTAssertNil(try DatabaseEmbeddedChatStore(dbPool: pool, conversationID: conversationID).loadBranchThread())
        flat.beginEditing(messageID: id("u2b"))
        XCTAssertNil(flat.editing)
        XCTAssertEqual(flat.draft, "")
        flat.regenerate(replyID: id("a2b"))
        XCTAssertTrue(ai.calls.isEmpty)
    }

    // MARK: - Edit

    func testEditRunsTheEditForm() async throws {
        let engine = makeEngine()
        engine.refresh()
        engine.draft = "half typed"
        engine.beginEditing(messageID: id("u2b"))
        XCTAssertEqual(engine.editing, id("u2b"))
        XCTAssertEqual(engine.draft, "second, edited")
        engine.draft = "second, edited again"
        XCTAssertTrue(engine.sendDraft())
        await engine.finished()
        let persist = try XCTUnwrap(ai.calls.last?.persist)
        XCTAssertEqual(persist.edit, id("u2b"))
        XCTAssertNil(persist.regenerate)
        XCTAssertEqual(persist.ownerText, "second, edited again")
        let argv = WatchtowerAIService.persistArgs(persist)
        let edit = try XCTUnwrap(argv.firstIndex(of: "--edit"))
        XCTAssertEqual(argv[edit + 1], String(id("u2b")))
        XCTAssertFalse(argv.contains("--regenerate"))
        XCTAssertFalse(argv.contains("second, edited again"), "the edit's words travel on stdin (CHAT-04)")
        XCTAssertNil(engine.editing, "a started edit ends the edit mode")
        XCTAssertEqual(engine.draft, "half typed", "the draft typed before the edit comes back")
        ai.finish()
        let idle = await waitIdle(engine)
        XCTAssertTrue(idle)
    }

    func testCancelRestoresTheDraft() {
        let engine = makeEngine()
        engine.refresh()
        engine.draft = "half typed"
        engine.beginEditing(messageID: id("u2b"))
        engine.beginEditing(messageID: id("u1"))
        XCTAssertEqual(engine.draft, "first", "a second Edit swaps the text, the saved draft stays")
        engine.cancelEditing()
        XCTAssertNil(engine.editing)
        XCTAssertEqual(engine.draft, "half typed")
        engine.beginEditing(messageID: id("a2b"))
        XCTAssertNil(engine.editing, "a reply is not edited")
    }

    /// The follow-up's quotes wait with its text while an edit is open (#3014 final review): the edit never carries
    /// them, Cancel brings them back, and so does the edit's start, ahead of a quote picked during the edit and not
    /// sent with it.
    func testTheFollowUpsQuotesWaitWithItsText() async throws {
        let engine = makeEngine()
        engine.refresh()
        engine.draft = "half typed"
        engine.addQuote("passage one")
        let followUp = engine.quotes
        engine.beginEditing(messageID: id("u2b"))
        XCTAssertTrue(engine.quotes.isEmpty, "the edit starts with no quotes")
        engine.cancelEditing()
        XCTAssertEqual(engine.quotes, followUp, "Cancel brings them back")
        XCTAssertEqual(engine.draft, "half typed")

        engine.beginEditing(messageID: id("u2b"))
        engine.addQuote("passage two")
        XCTAssertTrue(engine.sendDraft())
        await engine.finished()
        let persist = try XCTUnwrap(ai.calls.last?.persist)
        XCTAssertEqual(persist.edit, id("u2b"))
        XCTAssertTrue(persist.ownerText?.contains("passage two") == true, "a quote picked in the edit goes with it")
        XCTAssertFalse(persist.ownerText?.contains("passage one") == true, "the follow-up's quote does not")
        XCTAssertEqual(engine.quotes, followUp, "the started edit gives the follow-up its quotes back")
        XCTAssertEqual(engine.draft, "half typed")
        ai.finish()
        let idle = await waitIdle(engine)
        XCTAssertTrue(idle)
    }

    /// An edit refused off the path becomes a new message: its quote stays, the follow-up's comes back after it.
    func testAStaleEditGivesTheFollowUpsQuotesBack() async throws {
        let engine = makeEngine()
        engine.refresh()
        engine.addQuote("passage one")
        let followUp = engine.quotes
        engine.beginEditing(messageID: id("u2b"))
        engine.addQuote("passage two")
        let picked = engine.quotes
        ai.persistStartSessionError = ChatSessionError(turnID: nil, code: .internalError, message: "stale",
                                                       retryable: false, reason: "stale_retry")
        XCTAssertTrue(engine.sendDraft())
        await engine.finished()
        XCTAssertNil(engine.editing)
        XCTAssertEqual(engine.quotes, picked + followUp)
    }

    /// A question card's answer mid-edit is a new message, not the edit.
    func testOnlyTheDraftCarriesTheEdit() async throws {
        let engine = makeEngine()
        engine.refresh()
        engine.beginEditing(messageID: id("u2b"))
        XCTAssertTrue(engine.send("Yes"))
        await engine.finished()
        XCTAssertNil(try XCTUnwrap(ai.calls.last?.persist).edit)
        XCTAssertEqual(engine.editing, id("u2b"), "the edit waits in the composer")
        ai.finish()
        let idle = await waitIdle(engine)
        XCTAssertTrue(idle)
    }

    /// The edited message left the active path meanwhile (the phone picked another version): the CLI refuses with
    /// `stale_retry`, nothing is written, the edit's words stay in the composer as a new message's, the chat is read
    /// again, and the reason shows.
    func testStaleRetryKeepsTheEditText() async throws {
        let engine = makeEngine()
        engine.refresh()
        var outcomes: [EmbeddedChatEngine.TurnOutcome] = []
        engine.onTurnFinished = { outcomes.append($0) }
        engine.draft = "half typed"
        engine.beginEditing(messageID: id("u2b"))
        engine.draft = "my new words"
        ai.persistStartSessionError = ChatSessionError(turnID: nil, code: .internalError, message: "stale",
                                                       retryable: false, reason: "stale_retry")
        XCTAssertTrue(engine.sendDraft())
        await engine.finished()
        XCTAssertEqual(ai.calls.last?.persist?.edit, id("u2b"))
        XCTAssertNil(engine.editing)
        XCTAssertEqual(engine.draft, "my new words\nhalf typed")
        XCTAssertEqual(engine.bannerError, EmbeddedChatEngine.editOffThePath)
        XCTAssertEqual(outcomes, [.notStarted(message: EmbeddedChatEngine.editOffThePath)])
        XCTAssertEqual(engine.messages.map(\.id), [id("u1"), id("a1"), id("u2b"), id("a2b")])
    }

    // MARK: - Regenerate

    func testRegenerateRunsTheRegenerateForm() async throws {
        let engine = makeEngine()
        engine.refresh()
        engine.regenerate(replyID: id("a2b"))
        await engine.finished()
        let persist = try XCTUnwrap(ai.calls.last?.persist)
        XCTAssertEqual(persist.regenerate, id("a2b"))
        XCTAssertNil(persist.edit)
        XCTAssertNil(persist.ownerText, "a regenerate writes no owner row")
        let argv = WatchtowerAIService.persistArgs(persist)
        let regenerate = try XCTUnwrap(argv.firstIndex(of: "--regenerate"))
        XCTAssertEqual(argv[regenerate + 1], String(id("a2b")))
        let compose = try XCTUnwrap(argv.firstIndex(of: "--compose"))
        XCTAssertEqual(argv[compose + 1], "watchman_goal")
        ai.finish()
        let idle = await waitIdle(engine)
        XCTAssertTrue(idle)
    }

    func testRegenerateOffThePathShowsWhy() async throws {
        let engine = makeEngine()
        engine.refresh()
        ai.persistStartSessionError = ChatSessionError(turnID: nil, code: .internalError, message: "stale",
                                                       retryable: false, reason: "stale_retry")
        engine.regenerate(replyID: id("a2b"))
        await engine.finished()
        XCTAssertEqual(engine.bannerError, EmbeddedChatEngine.regenerateOffThePath)
        XCTAssertEqual(engine.draft, "")
        XCTAssertFalse(engine.isBusy)
    }

    /// A turn starting or running here refuses Edit and Regenerate (the row hides them too).
    func testABusyChatRefusesEditAndRegenerate() async throws {
        let engine = makeEngine()
        engine.refresh()
        ai.holdPersistStart()
        XCTAssertTrue(engine.send("hello"))
        XCTAssertTrue(engine.isBusy)
        engine.beginEditing(messageID: id("u2b"))
        XCTAssertNil(engine.editing)
        engine.regenerate(replyID: id("a2b"))
        await engine.selectBranch(messageID: id("u2"))
        ai.releasePersistStart()
        await engine.finished()
        XCTAssertEqual(ai.calls.count, 1)
        XCTAssertNil(ai.calls[0].persist?.regenerate)
        let leaf = try await pool.read { [conversationID] db in
            try Int64.fetchOne(db, sql: "SELECT active_leaf_message_id FROM chat_conversations WHERE id = ?",
                               arguments: [conversationID])
        }
        XCTAssertEqual(leaf, id("a2b"), "no select while a turn runs here")
        ai.finish()
        let idle = await waitIdle(engine)
        XCTAssertTrue(idle)
    }

    // MARK: - Select

    func testSelectBranchCallsTheTowerAndReloads() async throws {
        let engine = makeEngine()
        engine.refresh()
        await engine.selectBranch(messageID: id("u2"))
        XCTAssertEqual(engine.messages.map(\.id), [id("u1"), id("a1"), id("u2"), id("a2")])
        XCTAssertEqual(engine.messages[2].siblingIndex, 1)
        XCTAssertNil(engine.bannerError)
    }

    /// A version deleted meanwhile: the daemon refuses and the banner names it; the chat shown stays.
    func testSelectBranchRefusalShowsOnTheBanner() async throws {
        let engine = makeEngine()
        engine.refresh()
        await engine.selectBranch(messageID: 999_999)
        XCTAssertEqual(engine.bannerError, "Couldn't show that version: This message no longer exists.")
        XCTAssertEqual(engine.messages.map(\.id), [id("u1"), id("a1"), id("u2b"), id("a2b")])
    }

    /// The phone selected another version since this Mac read the chat: the Mac's select is the later commit and
    /// wins; the read after it shows the Mac's choice.
    func testTheLaterSelectWins() async throws {
        let engine = makeEngine()
        engine.refresh()
        let conv = conversationID
        let phoneLeaf = id("a2")
        try await pool.write { db in
            try db.execute(sql: "UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?",
                           arguments: [phoneLeaf, conv])
        }
        await engine.selectBranch(messageID: id("u2b"))
        XCTAssertEqual(engine.messages.map(\.id), [id("u1"), id("a1"), id("u2b"), id("a2b")])
    }
}

// MARK: - Fix round 1 (#3014 D7b)

extension EmbeddedChatEngineBranchTests {
    private func fail(_ name: String, leaf: String) async throws {
        let conv = conversationID
        let reply = id(name), leafID = id(leaf)
        try await pool.write { db in
            try db.execute(sql: "UPDATE chat_messages SET status = 'error', error_code = 'rate_limit' WHERE id = ?",
                           arguments: [reply])
            try db.execute(sql: "UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?",
                           arguments: [leafID, conv])
        }
    }

    private func attachFile(to message: Int64) async throws {
        let conv = conversationID
        try await pool.write { db in
            try db.execute(sql: """
                INSERT INTO chat_attachments (conversation_id, message_id, name, mime, size, path, sha256, created_at)
                VALUES (?, ?, 'plan.png', 'image/png', 2048, 'f', 'x', 0)
                """, arguments: [conv, message])
        }
    }

    /// A failed reply on an older version shown is not the chat's newest: the CLI would refuse its Retry
    /// (`--expect-reply` reads the whole chat), so none is offered. The chat's newest failed reply has one.
    func testOnlyTheChatsNewestFailedReplyOffersRetry() async throws {
        try await fail("a2", leaf: "a2")
        let older = makeEngine()
        older.refresh()
        XCTAssertEqual(older.messages.last?.id, id("a2"), "the older version is shown")
        XCTAssertFalse(older.canRetry, "a newer reply sits on another version")
        older.offerRetryOfStoredReply(hiddenPrompt: "")
        XCTAssertFalse(older.canRetry)

        try await fail("a2b", leaf: "a2b")
        let newest = makeEngine()
        newest.refresh()
        XCTAssertTrue(newest.canRetry)
    }

    /// A Retry the CLI still refuses as stale (a newer reply landed on another version meanwhile) says why.
    func testAStaleRetryShowsWhy() async throws {
        try await fail("a2b", leaf: "a2b")
        let engine = makeEngine()
        engine.refresh()
        XCTAssertTrue(engine.canRetry)
        ai.persistStartSessionError = ChatSessionError(turnID: nil, code: .internalError, message: "stale",
                                                       retryable: false, reason: "stale_retry")
        engine.retry()
        await engine.finished()
        XCTAssertEqual(ai.calls.last?.persist?.expectReply, id("a2b"))
        XCTAssertEqual(engine.bannerError, EmbeddedChatErrorClassifier.staleRetrySentence)
    }

    /// An edit of a message with files may drop its words: Send is on, the edit goes with blank text and no
    /// `--attachment` (the CLI sends the message's files again). A message with no files still needs words.
    func testABlankEditOfAMessageWithFilesSends() async throws {
        try await attachFile(to: id("u2b"))
        let engine = makeEngine()
        engine.refresh()
        engine.beginEditing(messageID: id("u1"))
        engine.draft = " "
        XCTAssertFalse(engine.editKeepsFiles)
        XCTAssertFalse(engine.sendDraft(), "no words and no files: nothing to send")
        engine.beginEditing(messageID: id("u2b"))
        engine.draft = ""
        XCTAssertTrue(engine.editKeepsFiles)
        XCTAssertTrue(engine.sendDraft())
        await engine.finished()
        let persist = try XCTUnwrap(ai.calls.last?.persist)
        XCTAssertEqual(persist.edit, id("u2b"))
        XCTAssertEqual(persist.ownerText, "")
        XCTAssertEqual(persist.attachmentIDs, [])
        XCTAssertFalse(WatchtowerAIService.persistArgs(persist).contains("--attachment"))
        ai.finish()
        let idle = await waitIdle(engine)
        XCTAssertTrue(idle)
    }

    /// A regenerate runs the surface's check first, as a send does (the Watchman chat refreshes its tool access
    /// there); a refusal sends nothing.
    func testRegenerateRunsTheSurfacesCheck() async throws {
        var checked: [String] = []
        var allow = false
        let engine = makeEngine(spec: goalSpec { checked.append($0); return allow })
        engine.refresh()
        engine.regenerate(replyID: id("a2b"))
        await engine.finished()
        XCTAssertEqual(checked, ["second, edited"])
        XCTAssertTrue(ai.calls.isEmpty)
        allow = true
        engine.regenerate(replyID: id("a2b"))
        await engine.finished()
        XCTAssertEqual(ai.calls.last?.persist?.regenerate, id("a2b"))
        ai.finish()
        let idle = await waitIdle(engine)
        XCTAssertTrue(idle)
    }

    /// A failed regenerate of a message of files only offers a Retry that runs: it resends those files.
    func testRetryAfterAFailedRegenerateOfFilesOnlyRuns() async throws {
        let owner = id("u2b")
        try await pool.write { db in
            try db.execute(sql: "UPDATE chat_messages SET text = '' WHERE id = ?", arguments: [owner])
        }
        try await attachFile(to: owner)
        let engine = makeEngine()
        engine.refresh()
        engine.regenerate(replyID: id("a2b"))
        await engine.finished()
        XCTAssertEqual(ai.calls.count, 1)
        ai.finish(throwing: WatchtowerAIError.exitCode(1, "boom"))
        let idle = await waitIdle(engine)
        XCTAssertTrue(idle)
        XCTAssertTrue(engine.canRetry)
        engine.retry()
        await engine.started()
        XCTAssertEqual(ai.calls.count, 2, "the Retry runs")
        XCTAssertNil(ai.calls.last?.persist?.ownerText)
        ai.finish()
        let done = await waitIdle(engine)
        XCTAssertTrue(done)
    }

    /// Esc or Cancel while the edit waits in the queue withdraws it with the edit mode; the draft typed before
    /// comes back and the slot is given up.
    func testCancelWithdrawsAQueuedEdit() async throws {
        let gate = EmbeddedStreamGate(limit: 1)
        let other = try await pool.write { db in try TestDatabase.insertChatConversation(db, contextType: "watchman_goal") }
        let busy = makeEngine(spec: goalSpec(conversation: other), gate: gate)
        XCTAssertTrue(busy.send("busy"))
        await busy.started()
        let engine = makeEngine(gate: gate)
        engine.refresh()
        engine.draft = "half typed"
        engine.beginEditing(messageID: id("u2b"))
        engine.draft = "edited words"
        XCTAssertTrue(engine.sendDraft())
        await engine.finished()
        XCTAssertTrue(engine.isQueued)
        engine.cancelEditing()
        XCTAssertFalse(engine.isQueued)
        XCTAssertNil(engine.editing)
        XCTAssertEqual(engine.draft, "half typed")
        XCTAssertEqual(gate.waiting, 0)
        XCTAssertEqual(ai.calls.count, 1, "only the other chat's turn ran")
        ai.finish()
        let idle = await waitIdle(busy)
        XCTAssertTrue(idle)
    }

    /// A proposal of a turn whose reply sits on a version not shown is no unattached card under the newest reply;
    /// one of a turn with no row yet still is.
    func testAProposalOfAnotherVersionStaysWithIt() async throws {
        let conv = conversationID
        let older = id("a2")
        let actions = try await pool.write { db -> [AgentAction] in
            try db.execute(sql: "UPDATE chat_messages SET turn_id = 'turn-old' WHERE id = ?", arguments: [older])
            _ = try TestDatabase.insertAgentAction(db, conversationID: conv, turnID: "turn-old")
            _ = try TestDatabase.insertAgentAction(db, conversationID: conv, turnID: "turn-unwritten")
            return try AgentAction.fetchAll(db, sql: "SELECT * FROM agent_actions ORDER BY id")
        }
        let engine = makeEngine()
        engine.refresh()
        XCTAssertFalse(engine.messages.contains { $0.id == older })
        XCTAssertTrue(engine.chatTurnIDs.contains("turn-old"))
        let loose = AgentActionFeed.unattached(rows: actions, messageTurnIDs: engine.chatTurnIDs)
        XCTAssertEqual(loose.map(\.turnID), ["turn-unwritten"])
    }

    /// A failed reply on an older version shown has no Retry (it is not the chat's newest) but Regenerate runs it
    /// again as a new version.
    func testAFailedOlderReplyOffersRegenerateNotRetry() async throws {
        try await fail("a2", leaf: "a2")
        let engine = makeEngine()
        engine.refresh()
        XCTAssertFalse(engine.canRetry)
        engine.regenerate(replyID: id("a2"))
        await engine.finished()
        XCTAssertEqual(ai.calls.last?.persist?.regenerate, id("a2"))
        ai.finish()
        let idle = await waitIdle(engine)
        XCTAssertTrue(idle)
    }

    /// A failed reply the quota stopped is never rerun (provider-fallback's no-replay contract): no Retry, and a
    /// Regenerate of it sends nothing.
    func testAQuotaStoppedReplyIsNeverRerun() async throws {
        let reply = id("a2b")
        try await pool.write { db in
            try db.execute(sql: "UPDATE chat_messages SET status = 'error', error_code = 'quota_exhausted' WHERE id = ?",
                           arguments: [reply])
        }
        let engine = makeEngine()
        engine.refresh()
        XCTAssertFalse(engine.canRetry)
        engine.offerRetryOfStoredReply(hiddenPrompt: "")
        XCTAssertFalse(engine.canRetry)
        engine.regenerate(replyID: reply)
        await engine.finished()
        XCTAssertTrue(ai.calls.isEmpty, "no turn for a quota-stopped reply")
        XCTAssertFalse(engine.isStreaming)
    }
}
