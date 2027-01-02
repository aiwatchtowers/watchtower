import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport
import XCTest

/// Messages that wait in the goal chat while a Watchman check or the phone's turn holds its turn lock.
@MainActor
final class WatchmanChatQueueTests: XCTestCase {
    private var dbManager: DatabaseManager!
    private var dbPath: String!
    private var ai: ScriptedAIService!
    private var held = false
    private var looks = 0

    override func setUp() async throws {
        try await super.setUp()
        (dbManager, dbPath) = try TestDatabase.createDatabaseManager()
        ai = ScriptedAIService()
        held = false
        looks = 0
        try await dbManager.dbPool.write { db in
            try db.execute(sql: """
                INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at)
                VALUES (1, 'Ship the cache layer', 'watchman_goal', '4', '2026-12-10T08:00:00Z', '2026-12-10T08:00:00Z')
                """)
        }
    }

    override func tearDown() async throws {
        TestDatabase.cleanup(path: dbPath)
        try await super.tearDown()
    }

    private func chat() -> WatchmanChat {
        let pool = dbManager.dbPool
        let ai: ScriptedAIService = ai
        let center = EmbeddedChatCenter(idleTTL: 300, clock: Date.init) { spec, gate in
            makeSurfaceEngine(spec, dbPool: pool, ai: ai, gate: gate)
        }
        let chat = WatchmanChat(targetID: 4, conversationID: 1, dbPool: pool, center: center, writes: .fake(pool),
                                decide: { _, _ in nil }, lockHeld: { [weak self] _ in self?.held == true })
        chat.afterNotesRead = { [weak self] in self?.looks += 1 }
        return chat
    }

    private func press(_ text: String, in chat: WatchmanChat) {
        chat.engine.draft = text
        XCTAssertTrue(chat.engine.sendDraft())
    }

    func testAMessageWaitsForTheCheck() async {
        let chat = chat()
        held = true
        await chat.follow()
        press("one", in: chat)
        await chat.follow()
        XCTAssertEqual(chat.engine.waiting.map(\.typed), ["one"])
        XCTAssertFalse(chat.engine.isBusy)
        held = false
        await chat.follow()
        await chat.engine.started()
        XCTAssertEqual(ai.calls.map { $0.persist?.ownerText }, ["one"])
        XCTAssertEqual(chat.engine.waiting, [])
    }

    /// The newest reply is the Mac's own and the lock is held (a check that wrote no rows yet): nothing goes.
    func testNothingGoesWhileTheLockIsHeldBehindTheMacsOwnReply() async {
        let chat = chat()
        XCTAssertTrue(chat.engine.send("one"))
        await chat.engine.started()
        ai.emit(.text("ok"), .turnComplete("ok"), .done)
        ai.finish()
        _ = await eventually { self.looks == 1 }
        held = true
        chat.engine.setTurnHeldElsewhere(true)
        press("two", in: chat)
        await chat.follow()
        XCTAssertFalse(chat.engine.turnHeldElsewhere)
        XCTAssertFalse(chat.engine.isBusy)
        XCTAssertEqual(chat.engine.waiting.map(\.typed), ["two"])
        held = false
        await chat.follow()
        await chat.engine.started()
        XCTAssertEqual(ai.calls.last?.persist?.ownerText, "two")
    }

    /// The lock looked free and the turn was refused all the same: the look its end asks for starts nothing.
    func testARefusedHeadGoesAtTheNextLookOnly() async {
        let chat = chat()
        held = true
        await chat.follow()
        press("one", in: chat)
        ai.persistStartSessionError = ChatSessionError(turnID: nil, code: .internalError, message: "busy",
                                                       retryable: true, reason: "conversation_busy")
        held = false
        await chat.follow()
        await chat.engine.finished()
        let looked = await eventually { self.looks == 3 }
        XCTAssertTrue(looked, "the refusal asked for a look")
        await chat.engine.finished()
        XCTAssertEqual(ai.calls.count, 1)
        XCTAssertEqual(chat.engine.waiting.map(\.typed), ["one"])
        XCTAssertNil(chat.engine.bannerError)

        ai.persistStartSessionError = nil
        await chat.follow()
        await chat.engine.started()
        XCTAssertEqual(ai.calls.count, 2)
        XCTAssertEqual(chat.engine.waiting, [])
    }
}
