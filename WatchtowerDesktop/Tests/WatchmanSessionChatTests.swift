import ChatWire
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport
import XCTest

/// The Watchman view's chat (spec 2026-12-09-watchman-mode §4): an Approve on its cards goes to the daemon
/// (`towerDecide` → `inbox.act`), never to the `watchtower actions` child; a refusal or a daemon that is down comes back
/// as a sentence on the card, which stays pending. Watchman's notes are read back as decision lines and the report.
@MainActor
final class WatchmanSessionChatTests: XCTestCase {
    private var dbManager: DatabaseManager!
    private var dbPath: String!
    private var runner: FakeCLIRunner!
    private var decided: [(AgentActionFeed.TowerDecision, Int64)] = []
    private var answer: String?

    override func setUp() async throws {
        try await super.setUp()
        ProviderCatalogFixture.seedShared()
        (dbManager, dbPath) = try TestDatabase.createDatabaseManager()
        runner = FakeCLIRunner(stdout: Data(#"{"ok":true,"applied_ok":true,"error":""}"#.utf8))
    }

    override func tearDown() async throws {
        TestDatabase.cleanup(path: dbPath)
        try await super.tearDown()
    }

    private var pool: DatabasePool { dbManager.dbPool }

    private func chat() throws -> WatchmanChat {
        let pool = self.pool
        let runner = try XCTUnwrap(self.runner)
        try pool.write { db in
            try db.execute(sql: """
                INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at)
                VALUES (1, 'Ship the cache layer', 'watchman_goal', '4', '2026-12-10T08:00:00Z', '2026-12-10T08:00:00Z')
                """)
        }
        let center = EmbeddedChatCenter(idleTTL: 300, clock: Date.init) { spec, gate in
            let engine = makeSurfaceEngine(spec, dbPool: pool, ai: ScriptedAIService(), gate: gate)
            // The chat's own feed would run `watchtower actions …` through this runner.
            engine.attach(actionFeed: AgentActionFeed(dbPool: pool, cliRunner: runner))
            return engine
        }
        return WatchmanChat(targetID: 4, conversationID: 1, dbPool: pool, center: center, writes: .fake(pool),
                            decide: { [weak self] decision, id in
                                self?.decided.append((decision, id))
                                return self?.answer
                            },
                            lockHeld: { _ in false })
    }

    private func pending() throws -> Int64 {
        try pool.write { db in
            try TestDatabase.insertAgentAction(db, tool: "edit_goal", argsJSON: #"{"goal":"Ship it"}"#,
                                               surface: WatchmanChatSurface.surface, conversationID: 1,
                                               contextType: WatchmanChatSurface.contextType, contextID: "4")
        }
    }

    private func status(_ id: Int64) throws -> String? {
        try pool.read { try String.fetchOne($0, sql: "SELECT status FROM agent_actions WHERE id = ?", arguments: [id]) }
    }

    /// A turn sent from the Mac names itself (`--turn-origin mac`): the goal chat's session tools write only inside a
    /// turn whose origin was read.
    func testSpecComposesWithTurnOrigin() {
        let spec = WatchmanChatSurface.spec(target: 4, conversationID: 1)
        XCTAssertEqual(spec.compose, "watchman_goal")
        XCTAssertEqual(spec.composeArgs, ["--turn-origin", "mac"])
    }

    /// The goal chat is the one surface with versions; a spec that does not ask for them has none (#3014 D7b).
    func testOnlyTheGoalSpecHasVersions() {
        XCTAssertTrue(WatchmanChatSurface.spec(target: 4, conversationID: 1).branches)
        XCTAssertFalse(ChatSurfaceSpec(key: EmbeddedChatKey(contextType: "idea", contextID: "1", conversationID: 1),
                                       persistence: .database(conversationID: 1), toolAccess: .draftOnly,
                                       ownerInstructions: false, systemPrompt: { "" }, compose: "x",
                                       emptyHint: "").branches)
    }

    func testApproveGoesToTheDaemonNeverTheCLI() async throws {
        let chat = try chat()
        let id = try pending()
        let feed = try XCTUnwrap(chat.engine.actionFeed)
        await feed.approve(id, shownArgs: #"{"goal":"Ship it"}"#)
        XCTAssertEqual(decided.map(\.1), [id])
        if case .approve = decided.first?.0 {} else { XCTFail("an approve, got \(String(describing: decided.first?.0))") }
        XCTAssertTrue(runner.invocations.isEmpty, "this chat's Approve never reaches the CLI")
        await feed.reject(id)
        XCTAssertTrue(runner.invocations.isEmpty)
    }

    func testRefusedApproveShowsItsSentenceAndStaysPending() async throws {
        let chat = try chat()
        let id = try pending()
        answer = "The goal changed since this was proposed — ask again."
        let feed = try XCTUnwrap(chat.engine.actionFeed)
        await feed.approve(id, shownArgs: #"{"goal":"Ship it"}"#)
        XCTAssertEqual(feed.rowErrors[id]?.message, answer)
        XCTAssertEqual(feed.rowErrors[id]?.isApprove, true, "its Approve becomes Retry")
        XCTAssertEqual(try status(id), "pending")
        XCTAssertTrue(runner.invocations.isEmpty)
    }

    func testDaemonDownApproveFailsWithALine() async throws {
        let chat = try chat()
        let id = try pending()
        answer = "Watchtower's background service isn't running."
        let feed = try XCTUnwrap(chat.engine.actionFeed)
        await feed.approve(id, shownArgs: #"{"goal":"Ship it"}"#)
        XCTAssertNotNil(feed.rowErrors[id])
        XCTAssertFalse(feed.inFlight.contains(id))
        XCTAssertEqual(try status(id), "pending")
        XCTAssertTrue(runner.invocations.isEmpty, "no fallback to the CLI")
    }

    func testNotesReadBackAsMarks() async throws {
        let chat = try chat()
        try await pool.write { db in
            for (id, key) in [(1, "watchman:item:7"), (2, "watchman:reached:2:99"), (3, "watchman:reached:3:5")] {
                try db.execute(sql: """
                    INSERT INTO chat_messages (id, conversation_id, role, text, created_at, client_key)
                    VALUES (?, 1, 'assistant', 'note', '2026-12-10T09:00:00Z', ?)
                    """, arguments: [id, key])
            }
        }
        await chat.follow()
        XCTAssertEqual(chat.message(ofItem: 7), 1)
        XCTAssertNil(chat.message(ofItem: 8))
        XCTAssertEqual(chat.reachedMessage, 3, "only the newest report draws as the card")
    }

    /// A decision note on a version of the chat not shown has no line to scroll to: none is offered (#3014 D7b).
    func testANoteOnAnotherVersionIsNotOffered() async throws {
        let chat = try chat()
        try await pool.write { db in
            let rows: [(Int64, String, Int64?, String?)] = [
                (10, "user", nil, nil), (11, "assistant", 10, nil),
                (12, "user", 11, nil), (13, "assistant", 12, "watchman:item:7"),
                (14, "user", 11, nil), (15, "assistant", 14, "watchman:item:8")
            ]
            for (id, role, parent, key) in rows {
                try db.execute(sql: """
                    INSERT INTO chat_messages (id, conversation_id, role, text, created_at, parent_id, client_key)
                    VALUES (?, 1, ?, 'note', '2026-12-10T09:00:00Z', ?, ?)
                    """, arguments: [id, role, parent, key])
            }
            try db.execute(sql: "UPDATE chat_conversations SET active_leaf_message_id = 15 WHERE id = 1")
        }
        await chat.follow()
        XCTAssertEqual(chat.message(ofItem: 8), 15)
        XCTAssertNil(chat.message(ofItem: 7), "its line sits on the version not shown")
    }

    /// #2732 S6: two looks overlap and the older read answers last: its older notes are not shown over the newer.
    func testAnOlderNotesReadAnsweringLastIsDropped() async throws {
        let chat = try chat()
        let pool = self.pool
        let note: @Sendable (Int64, String) async throws -> Void = { id, key in
            try await pool.write { db in
                try db.execute(sql: """
                    INSERT INTO chat_messages (id, conversation_id, role, text, created_at, client_key)
                    VALUES (?, 1, 'assistant', 'note', '2026-12-10T09:00:00Z', ?)
                    """, arguments: [id, key])
            }
        }
        try await note(1, "watchman:item:7")
        chat.afterNotesRead = { [weak chat] in
            // The first look's read is done; a second look reads a newer note and shows it first.
            chat?.afterNotesRead = nil
            try? await note(2, "watchman:item:8")
            await chat?.follow()
        }
        await chat.follow()
        XCTAssertEqual(chat.message(ofItem: 7), 1)
        XCTAssertEqual(chat.message(ofItem: 8), 2, "the older read's answer did not replace the newer one")
    }

    /// #2732 fix round R1/R6: a newer look whose read fails does not hide an older look's good answer — only a newer
    /// answer already shown does.
    func testAFailedNewerNotesReadKeepsTheOlderAnswer() async throws {
        let chat = try chat()
        let pool = self.pool
        let note: @Sendable (Int64, String) async throws -> Void = { id, key in
            try await pool.write { db in
                try db.execute(sql: """
                    INSERT INTO chat_messages (id, conversation_id, role, text, created_at, client_key)
                    VALUES (?, 1, 'assistant', 'note', '2026-12-10T09:00:00Z', ?)
                    """, arguments: [id, key])
            }
        }
        try await note(1, "watchman:item:7")
        chat.afterNotesRead = { [weak chat] in
            // The first look's read is done; a second look reads a newer note, then fails.
            try? await note(2, "watchman:item:8")
            chat?.afterNotesRead = { throw CancellationError() }
            await chat?.follow()
            chat?.afterNotesRead = nil
        }
        await chat.follow()
        XCTAssertEqual(chat.message(ofItem: 7), 1, "the older read's answer is shown: nothing newer was")
        XCTAssertNil(chat.message(ofItem: 8), "the failed read's note is never shown")
    }

    /// A turn that failed stays retryable when Watchman writes a note after it: the note is no reply, as in Go's
    /// `NewestEmbeddedReply` (`--expect-reply`), so Retry and the feed's latest-reply actions stay on the failed reply.
    func testNoteAfterAFailedTurnKeepsItsRetry() async throws {
        let chat = try chat()
        let failed = try await pool.write { db -> Int64 in
            _ = try TestDatabase.insertChatMessage(db, conversationID: 1, role: "user", text: "Why park it?",
                                                   turnID: "t1", createdAt: 100)
            let reply = try TestDatabase.insertChatMessage(db, conversationID: 1, role: "assistant", text: "",
                                                           status: "error", turnID: "t1", createdAt: 101)
            try db.execute(sql: "UPDATE chat_messages SET error_code = 'rate_limit', error_message = 'slow' WHERE id = ?",
                           arguments: [reply])
            try db.execute(sql: """
                INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, client_key)
                VALUES (1, 'assistant', 'Parked: needs you', 102, '', 'watchman:item:7')
                """)
            return reply
        }
        await chat.follow()
        XCTAssertEqual(chat.engine.newestReply?.id, failed, "the note is no reply")
        XCTAssertTrue(chat.engine.canRetry, "the failed turn keeps its Retry behind the note")
    }

    /// A check-in's failed reply is retried only while it is the chat's last row: the CLI refuses the rerun once
    /// anything follows it, a Watchman note too (`checkin_stale`, #3048). The trigger is known from its own key.
    func testCheckinRetryOnlyAtTheLeaf() async throws {
        let chat = try chat()
        let (trigger, failed) = try await pool.write { db -> (Int64, Int64) in
            try db.execute(sql: """
                INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, client_key)
                VALUES (1, 'user', 'Плановая проверка', 100, 'c1', 'watchman:checkin:4:2026-12-14T10:00:00Z')
                """)
            let trigger = db.lastInsertedRowID
            let reply = try TestDatabase.insertChatMessage(db, conversationID: 1, role: "assistant", text: "",
                                                           status: "error", turnID: "c1", createdAt: 101)
            try db.execute(sql: "UPDATE chat_messages SET error_code = 'rate_limit' WHERE id = ?", arguments: [reply])
            return (trigger, reply)
        }
        await chat.follow()
        XCTAssertEqual(chat.checkinTriggers, [trigger])
        XCTAssertEqual(chat.engine.newestReply?.id, failed)
        XCTAssertTrue(chat.engine.canRetry, "the failed check-in reply is the last row")

        try await pool.write { db in
            try db.execute(sql: """
                INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, client_key)
                VALUES (1, 'assistant', 'Parked: needs you', 102, '', 'watchman:item:8')
                """)
        }
        await chat.follow()
        XCTAssertFalse(chat.engine.canRetry, "a note after it: the CLI would refuse the rerun")
    }

    /// The hand-over note is Watchman's row from its own key: the read of the notes failed, and it still has no
    /// message buttons. A reply and a decision note do not become one.
    func testPlainNoteIsKnownWhileTheNotesAreNotRead() async throws {
        let chat = try chat()
        let note = try await pool.write { db -> Int64 in
            try db.execute(sql: """
                INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, client_key)
                VALUES (1, 'assistant', '**Handed over**', 100, '', 'watchman:handover:1796895600000000000')
                """)
            let note = db.lastInsertedRowID
            try db.execute(sql: """
                INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, client_key)
                VALUES (1, 'assistant', 'Parked: needs you', 101, '', 'watchman:item:7')
                """)
            _ = try TestDatabase.insertChatMessage(db, conversationID: 1, role: "assistant", text: "Done",
                                                   turnID: "t1", createdAt: 102)
            return note
        }
        chat.afterNotesRead = { throw CancellationError() }
        await chat.follow()
        XCTAssertEqual(chat.engine.messages.count, 3)
        XCTAssertTrue(chat.marks.isEmpty, "the notes are not read")
        XCTAssertEqual(chat.rowMarks, [note: .note])
    }
}
