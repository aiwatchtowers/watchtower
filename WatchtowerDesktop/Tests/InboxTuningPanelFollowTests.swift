import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Task 20b review round 2: a queued send and a phone turn that starts,
/// a stale queued Retry, remember notices across panels and conversations,
/// and the foreign turn on a switch. Sample data only.
extension InboxTuningPanelTests {
    /// The stream gate with its only slot taken: the next turn queues.
    private func fullGate() -> (EmbeddedStreamGate, UUID) {
        let gate = EmbeddedStreamGate(limit: 1)
        let blocker = UUID()
        XCTAssertTrue(gate.tryAcquire(blocker))
        return (gate, blocker)
    }

    private func phoneError(_ conv: Int64, ask: String, turnID: String) throws {
        try otherProcess { db in
            _ = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "user", text: ask, turnID: turnID)
            let reply = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "assistant", text: "",
                                                           status: "error", turnID: turnID)
            try db.execute(sql: "UPDATE chat_messages SET error_code = 'rate_limit', error_message = 'slow' WHERE id = ?",
                           arguments: [reply])
        }
    }

    /// A Mac send queued for a slot has no child yet: a phone turn that
    /// starts meanwhile holds the lock, shows as running, and the backstop
    /// runs.
    func testQueuedSendSeesAPhoneTurnThatStarts() async throws {
        let vm = inbox()
        let (gate, blocker) = fullGate()
        let chat = try await chat(feed: vm, gate: gate)
        XCTAssertTrue(chat.engine.send("From the Mac"))
        XCTAssertTrue(chat.engine.isQueued)
        let lock = try TestTurnLock(dbPath: dbPath, conversationID: chat.conversationID)
        try phoneTurn(chat.conversationID, ask: "From the phone", reply: "Half")
        watchEvent(vm)
        _ = await eventually { chat.readsDone >= 2 }
        chat.followTurns()
        XCTAssertTrue(chat.foreignTurn, "the phone's turn holds the lock")
        XCTAssertTrue(chat.backstopRunning)
        lock.release()
        chat.engine.stop()
        gate.release(blocker)
    }

    /// A queued Retry dropped because the phone's turn landed: the chat is
    /// looked at again, and the phone's retryable error gets the Retry.
    func testDroppedStaleRetryOffersThePhonesRetryableError() async throws {
        let ai = ScriptedAIService()
        let gate = EmbeddedStreamGate(limit: 1)
        let chat = try await chat(ai, gate: gate)
        XCTAssertTrue(chat.engine.send("From the Mac"))
        await chat.engine.finished()
        await ai.untilCalls(1)
        let reads = chat.readsDone
        ai.emit(.failure(ChatSessionError(turnID: nil, code: .rateLimit, message: "slow down", retryable: true)))
        ai.finish()
        _ = await eventually { !chat.engine.isStreaming }
        await chat.engine.finished()
        // The failed turn's own re-look (the fan-out's task) is done first.
        _ = await eventually { chat.readsDone > reads }
        XCTAssertTrue(chat.engine.canRetry)

        let blocker = UUID()
        XCTAssertTrue(gate.tryAcquire(blocker))
        chat.engine.retry()
        XCTAssertTrue(chat.engine.isQueued)
        try phoneError(chat.conversationID, ask: "From the phone", turnID: "hub-1")
        gate.release(blocker)
        await chat.engine.finished()
        // The fan-out tells the panel on a task of its own: a bounded number
        // of main-actor turns, no clock (a missing re-look fails, not hangs).
        for _ in 0..<500 where !(chat.engine.canRetry && !chat.engine.isBusy) { await Task.yield() }
        XCTAssertTrue(chat.engine.canRetry)
        XCTAssertFalse(chat.engine.isBusy)
        XCTAssertEqual(ai.calls.count, 1, "the stale Retry never ran")
        chat.engine.retry()
        await chat.engine.started()
        XCTAssertEqual(ai.calls.last?.prompt, "From the phone", "the phone's message is the one retried")
    }

    /// Another panel reading the chat's marks back first never swallows the
    /// notice of a new addition the first panel has not seen yet.
    func testAnotherPanelsReadBackDoesNotSwallowANewAddition() async throws {
        let vm = inbox()
        let remember = RememberCenter(cli: RecordingRememberCLI(), dbPool: pool)
        let first = try await chat(feed: vm, remember: remember)
        let conv = first.conversationID
        let phone = try phoneTurn(conv, ask: "remember: be brief", reply: "Noted", status: "complete")
        try otherProcess { db in
            _ = try Self.recordOutcome(db, messageID: phone, conv: conv, outcome: "added", line: "be brief")
        }
        let second = try await chat(feed: vm, remember: remember)
        XCTAssertEqual(second.conversationID, conv)
        _ = await eventually { remember.mark(for: phone) != nil }
        XCTAssertEqual(remember.revision, 0, "the second panel only read it back")
        first.followTurns()
        XCTAssertEqual(remember.revision, 1, "new to the first panel: Settings reloads")
        second.followTurns()
        first.followTurns()
        XCTAssertEqual(remember.revision, 1, "announced once")
    }

    /// A new addition in a conversation shown before is announced when the
    /// panel switches back to it.
    func testSwitchingBackStillAnnouncesANewAddition() async throws {
        let remember = RememberCenter(cli: RecordingRememberCLI(), dbPool: pool)
        let chat = try await chat(remember: remember)
        let first = chat.conversationID
        await chat.startNew()
        XCTAssertNotEqual(chat.conversationID, first)
        let phone = try phoneTurn(first, ask: "remember: be brief", reply: "Noted", status: "complete")
        try otherProcess { db in
            _ = try Self.recordOutcome(db, messageID: phone, conv: first, outcome: "added", line: "be brief")
        }
        await chat.refreshCards()
        chat.switchTo(first)
        XCTAssertEqual(chat.conversationID, first)
        XCTAssertEqual(remember.mark(for: phone), .remembered(lineID: try XCTUnwrap(lineID(phone))))
        XCTAssertEqual(remember.revision, 1, "new since the panel last showed this chat")
    }

    private func lineID(_ messageID: Int64) throws -> Int64? {
        try pool.read { db in
            try Int64.fetchOne(db, sql: "SELECT id FROM instruction_chat_lines WHERE message_id = ?", arguments: [messageID])
        }
    }

    /// The holder seen in one conversation is not carried to another: B's
    /// own start holding B's lock is not "the phone" because A's was.
    func testSwitchingConversationsResetsTheForeignTurn() async throws {
        let vm = inbox()
        let ai = ScriptedAIService()
        let chat = try await chat(ai, feed: vm)
        let convA = chat.conversationID
        await chat.startNew()
        let convB = chat.conversationID
        ai.holdPersistStart()
        XCTAssertTrue(chat.engine.send("From the Mac in B"))
        XCTAssertTrue(chat.engine.isStarting)
        let lockB = try TestTurnLock(dbPath: dbPath, conversationID: convB)

        await chat.refreshCards()
        chat.switchTo(convA)
        let lockA = try TestTurnLock(dbPath: dbPath, conversationID: convA)
        try phoneTurn(convA, ask: "From the phone", reply: "Half")
        chat.followTurns()
        XCTAssertTrue(chat.foreignTurn, "A's lock is the phone's")

        chat.switchTo(convB)
        XCTAssertEqual(chat.conversationID, convB)
        XCTAssertTrue(chat.engine.isStarting)
        XCTAssertFalse(chat.foreignTurn, "B's held lock is its own starting turn, not A's holder")
        lockA.release()
        lockB.release()
        ai.releasePersistStart()
        await chat.engine.finished()
    }
}
