import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The Inbox Tune chat's automatic title and its no-tools line, carried over
/// from the retired Analytics tuning chat's tests (#1135): the first owner
/// message titles the conversation once — also when the panel went away
/// mid-turn — and a later turn never overwrites it (`chat.set_title` has no
/// `if_empty`, so `setTitleIfEmpty` reads the title first).
@MainActor
final class InboxTuningTitleTests: XCTestCase {
    private var dbManager: DatabaseManager!
    private var dbPath: String!
    private var chats: [InboxTuningChat] = []

    override func setUp() async throws {
        try await super.setUp()
        ProviderCatalogFixture.seedShared()
        (dbManager, dbPath) = try TestDatabase.createDatabaseManager()
    }

    override func tearDown() async throws {
        chats.forEach { $0.close() }
        chats = []
        ProviderCatalogFixture.seedShared()
        TestDatabase.cleanup(path: dbPath)
        try await super.tearDown()
    }

    private var pool: DatabasePool { dbManager.dbPool }

    private func chat(_ ai: ScriptedAIService) async throws -> InboxTuningChat {
        let pool = self.pool
        let center = EmbeddedChatCenter(idleTTL: 300, clock: Date.init) { spec, gate in
            makeSurfaceEngine(spec, dbPool: pool, ai: ai, gate: gate)
        }
        let writes = ChatWrites.fake(pool)
        let conversation = try await InboxTuningChatSurface.latestOrNewConversation(
            dbPool: pool, writes: writes, folderID: 1)
        let chat = InboxTuningChat(folderID: 1, conversation: conversation, dbPool: pool, writes: writes,
                                   center: center, decideTools: { true }, now: Date.init)
        chats.append(chat)
        return chat
    }

    /// One owner turn answered with "ok".
    private func turn(_ chat: InboxTuningChat, _ ai: ScriptedAIService, _ text: String) async throws {
        let calls = ai.calls.count
        XCTAssertTrue(chat.engine.send(text))
        await chat.engine.finished()
        let started = await eventually { ai.calls.count == calls + 1 }
        XCTAssertTrue(started)
        ai.emit(.text("ok"), .turnComplete("ok"), .done)
        ai.finish()
        let done = await eventually { !chat.engine.isStreaming }
        XCTAssertTrue(done)
        await chat.engine.finished()
    }

    private func title(_ conversationID: Int64) throws -> String? {
        try pool.read { db in
            try String.fetchOne(db, sql: "SELECT title FROM chat_conversations WHERE id = ?",
                                arguments: [conversationID])
        }
    }

    /// The first owner message, cut at 60 characters, titles the conversation;
    /// a second turn leaves that title as it is.
    func testTitleFromFirstOwnerMessage() async throws {
        let ai = ScriptedAIService()
        let chat = try await chat(ai)
        let first = String(repeating: "Make the morning brief quieter please ", count: 3)
        // 60 characters, the cut's trailing space trimmed.
        let expected = String(first.prefix(60)).trimmingCharacters(in: .whitespaces)
        try await turn(chat, ai, first)
        let titled = await eventually { (try? self.title(chat.conversationID)) == expected }
        XCTAssertTrue(titled)

        try await turn(chat, ai, "Something else entirely")
        await chat.refreshCards()
        XCTAssertEqual(try title(chat.conversationID), expected)
    }

    /// The engine outlives the panel: a turn that ends after the panel closed
    /// still titles its conversation.
    func testTitleWrittenWhenThePanelWentMidTurn() async throws {
        let ai = ScriptedAIService()
        var panel: InboxTuningChat? = try await chat(ai)
        let engine = try XCTUnwrap(panel?.engine)
        let conv = try XCTUnwrap(panel?.conversationID)
        XCTAssertTrue(engine.send("Why is the mail roundup so loud?"))
        await engine.finished()
        let started = await eventually { ai.calls.count == 1 }
        XCTAssertTrue(started)
        panel?.close()
        chats.removeAll()
        panel = nil
        XCTAssertNil(panel)
        ai.emit(.text("ok"), .turnComplete("ok"), .done)
        ai.finish()
        _ = await eventually { !engine.isStreaming }
        await engine.finished()
        let titled = await eventually { (try? self.title(conv)) == "Why is the mail roundup so loud?" }
        XCTAssertTrue(titled)
    }

    /// `setTitleIfEmpty` reads the title before it writes: a conversation
    /// that already has one keeps it, an untitled one gets the first line.
    func testSetTitleIfEmptyNeverOverwrites() async throws {
        let writes = ChatWrites.fake(pool)
        let titled = try await InboxTuningChatSurface.newConversation(writes: writes, folderID: 1)
        let untitled = try await InboxTuningChatSurface.newConversation(writes: writes, folderID: 1)
        try await pool.write { db in
            try db.execute(sql: "UPDATE chat_conversations SET title = 'Kept' WHERE id = ?", arguments: [titled])
            for conv in [titled, untitled] {
                try db.execute(sql: """
                    INSERT INTO chat_messages (conversation_id, role, text, created_at)
                    VALUES (?, 'user', 'First line', 1)
                    """, arguments: [conv])
            }
        }
        for conv in [titled, untitled] {
            try await InboxTuningChatSurface.setTitleIfEmpty(dbPool: pool, writes: writes, conversationID: conv)
        }
        XCTAssertEqual(try title(titled), "Kept")
        XCTAssertEqual(try title(untitled), "First line")
    }

    /// The no-tools line names the provider, or the catalog's read failure
    /// when that is why.
    func testUnavailableHelpWithAFailingCatalog() async {
        XCTAssertEqual(InboxTuningChatSurface.unavailableHelp(),
                       "Tuning tools need Claude or Codex — pick one in Settings → System → AI")
        let failing = AIModelCatalog { nil }
        await failing.loadRetrying(retryDelays: []) { _ in }
        XCTAssertEqual(InboxTuningChatSurface.unavailableHelp(catalog: failing), AIModelCatalog.unreadNotice)
    }
}
