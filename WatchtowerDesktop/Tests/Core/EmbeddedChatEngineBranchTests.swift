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

    private func goalSpec(branches: Bool = true, compose: String? = "watchman_goal") -> ChatSurfaceSpec {
        ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: "watchman_goal", contextID: "1", conversationID: conversationID),
            persistence: .database(conversationID: conversationID), toolAccess: .draftOnly, ownerInstructions: true,
            systemPrompt: { "" }, historyInPrompt: false, compose: compose, emptyHint: "", quotes: true,
            branches: branches)
    }

    private func makeEngine(spec: ChatSurfaceSpec? = nil) -> EmbeddedChatEngine {
        let spec = spec ?? goalSpec()
        let clock = self.clock
        let store = DatabaseEmbeddedChatStore(dbPool: pool, writes: .fake(pool), conversationID: conversationID,
                                              branches: spec.branches)
        return EmbeddedChatEngine(spec: spec, store: store, aiService: ai, gate: EmbeddedStreamGate(limit: 3),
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
