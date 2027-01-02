import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport
import XCTest

/// Messages that wait in the Tune chat while the phone's turn holds its turn lock. Sample data only.
extension InboxTuningPanelTests {
    private func press(_ text: String, in chat: InboxTuningChat) {
        chat.engine.draft = text
        XCTAssertTrue(chat.engine.sendDraft())
    }

    private var lockLost: ChatSessionError {
        ChatSessionError(turnID: nil, code: .internalError, message: "busy", retryable: true,
                         reason: "conversation_busy")
    }

    func testAMessageWaitsForThePhonesTurn() async throws {
        let ai = ScriptedAIService()
        let chat = try await chat(ai)
        let lock = try TestTurnLock(dbPath: dbPath, conversationID: chat.conversationID)
        try phoneTurn(chat.conversationID, ask: "From the phone", reply: "Half")
        chat.followTurns()
        press("From the Mac", in: chat)
        chat.followTurns()
        XCTAssertEqual(chat.engine.waiting.map(\.typed), ["From the Mac"])
        XCTAssertFalse(chat.engine.isBusy)

        lock.release()
        chat.followTurns()
        await chat.engine.started()
        XCTAssertEqual(ai.calls.map { $0.persist?.ownerText }, ["From the Mac"])
        XCTAssertEqual(chat.engine.waiting, [])
    }

    /// The lock is held and the newest reply is the Mac's own (its child is exiting, or the phone's wrote no rows yet):
    /// no phone turn is shown, and still nothing goes while the lock is held.
    func testNothingGoesWhileTheLockIsHeldBehindTheMacsOwnReply() async throws {
        let ai = ScriptedAIService()
        let chat = try await chat(ai)
        let reads = chat.readsDone
        try await turn(chat, ai, "one")
        _ = await eventually { chat.readsDone > reads }
        let lock = try TestTurnLock(dbPath: dbPath, conversationID: chat.conversationID)
        chat.engine.setTurnHeldElsewhere(true)
        press("two", in: chat)
        chat.followTurns()
        XCTAssertFalse(chat.foreignTurn)
        XCTAssertFalse(chat.engine.isBusy)
        XCTAssertEqual(chat.engine.waiting.map(\.typed), ["two"])
        XCTAssertTrue(chat.backstopRunning, "a later look sends it")

        lock.release()
        chat.followTurns()
        await chat.engine.started()
        XCTAssertEqual(ai.calls.last?.persist?.ownerText, "two")
    }

    /// The lock looked free and the turn was refused all the same: the look its end asks for starts nothing, so it does
    /// not spin; the backstop's next look sends it, with no watch event.
    func testARefusedHeadGoesAtTheNextLookOnly() async throws {
        let ai = ScriptedAIService()
        let backstop = HandOpenedSleeps()
        let chat = try await chat(ai, backstop: backstop)
        let lock = try TestTurnLock(dbPath: dbPath, conversationID: chat.conversationID)
        try phoneTurn(chat.conversationID, ask: "From the phone", reply: "Half")
        chat.followTurns()
        press("From the Mac", in: chat)
        ai.persistStartSessionError = lockLost
        let reads = chat.readsDone
        lock.release()
        await backstop.untilCalled(1)
        backstop.open()
        await ai.untilCalls(1)
        await chat.engine.finished()
        let looked = await eventually { chat.readsDone > reads }
        XCTAssertTrue(looked, "the refusal asked for a look")
        await chat.engine.finished()
        XCTAssertEqual(ai.calls.count, 1)
        XCTAssertEqual(chat.engine.waiting.map(\.typed), ["From the Mac"])
        XCTAssertNil(chat.engine.bannerError)
        XCTAssertTrue(chat.backstopRunning)

        guard chat.backstopRunning, !chat.engine.waiting.isEmpty else { return }
        ai.persistStartSessionError = nil
        backstop.open()
        await ai.untilCalls(2)
        await chat.engine.started()
        XCTAssertTrue(chat.engine.isStreaming)
        XCTAssertEqual(chat.engine.waiting, [])
    }

    /// Another panel saw the phone's turn and closed: the message queued here still gets a look, with no watch event.
    func testAMessageQueuedAfterAnotherPanelsLookIsSentByThisPanel() async throws {
        let ai = ScriptedAIService()
        let center = center(ai)
        let backstop = HandOpenedSleeps()
        let chat = try await chat(ai, center: center, backstop: backstop)
        let lock = try TestTurnLock(dbPath: dbPath, conversationID: chat.conversationID)
        try phoneTurn(chat.conversationID, ask: "From the phone", reply: "Half")
        let other = try await self.chat(ai, center: center)
        XCTAssertTrue(other.engine === chat.engine)
        XCTAssertTrue(other.foreignTurn)
        other.close()
        XCTAssertFalse(chat.backstopRunning)

        press("From the Mac", in: chat)
        XCTAssertEqual(chat.engine.waiting.map(\.typed), ["From the Mac"])
        XCTAssertTrue(chat.backstopRunning)
        guard chat.backstopRunning else { return }
        lock.release()
        await backstop.untilCalled(1)
        backstop.open()
        await ai.untilCalls(1)
        await chat.engine.started()
        XCTAssertEqual(ai.calls.map { $0.persist?.ownerText }, ["From the Mac"])
        XCTAssertEqual(chat.engine.waiting, [])
    }
}
