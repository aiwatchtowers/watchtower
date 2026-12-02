import XCTest
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Whose turn holds the Tune chat's turn lock, the Retry a freed lock
/// offers, the remember marks' notice to Settings, and the factory's
/// remember hook (Task 20b review round 1). Sample data only.
extension InboxTuningPanelTests {
    // MARK: - Whose turn holds the lock

    /// The Mac's own Stop: its child may still hold the flock while it
    /// exits. The newest reply is this engine's own, so it reads "Stopped",
    /// never "Answering from your iPhone…".
    func testOwnStopShowsStoppedWhileItsChildHoldsTheLock() async throws {
        let vm = inbox()
        let ai = ScriptedAIService()
        let chat = try await chat(ai, feed: vm)
        XCTAssertTrue(chat.engine.send("Make the brief quieter"))
        await chat.engine.finished()
        await ai.untilCalls(1)
        ai.emit(.text("Reading"))
        _ = await eventually { chat.engine.liveTurn?.fullText == "Reading" }
        let lock = try TestTurnLock(dbPath: dbPath, conversationID: chat.conversationID)
        chat.engine.stop()
        _ = await eventually { !chat.engine.isStreaming }
        await chat.engine.finished()
        watchEvent(vm)
        _ = await eventually { chat.readsDone >= 2 }
        chat.followTurns()
        XCTAssertFalse(chat.foreignTurn, "the held lock is this Mac's own turn")
        XCTAssertFalse(chat.engine.turnHeldElsewhere)
        let view = panel(chat, vm: vm)
        XCTAssertNoThrow(try view.inspect().find(text: "Stopped"))
        XCTAssertThrowsError(try view.inspect().find(text: InboxTuningTexts.answeringFromIPhone))
        lock.release()
    }

    /// A Mac send waiting to start while the phone's turn runs: the phone's
    /// reply still shows as running.
    func testMacSendStartingBehindAPhoneTurnKeepsItRunning() async throws {
        let vm = inbox()
        let ai = ScriptedAIService()
        let chat = try await chat(ai, feed: vm)
        let lock = try TestTurnLock(dbPath: dbPath, conversationID: chat.conversationID)
        try phoneTurn(chat.conversationID, ask: "From the phone", reply: "Half")
        watchEvent(vm)
        _ = await eventually { chat.foreignTurn }
        ai.holdPersistStart()
        XCTAssertTrue(chat.engine.send("And from the Mac"))
        XCTAssertTrue(chat.engine.isStarting)
        watchEvent(vm)
        _ = await eventually { chat.readsDone >= 3 }
        chat.followTurns()
        XCTAssertTrue(chat.foreignTurn, "the phone's turn still holds the lock")
        XCTAssertTrue(chat.engine.turnHeldElsewhere)
        lock.release()
        ai.releasePersistStart()
        await chat.engine.finished()
    }

    /// A send refused busy re-probes at once: the phone's turn shows as
    /// running with no watch event.
    func testBusyRefusalReprobesTheLock() async throws {
        let ai = ScriptedAIService()
        ai.persistStartSessionError = ChatSessionError(turnID: nil, code: .internalError, message: "busy",
                                                       retryable: true, reason: "conversation_busy")
        let chat = try await chat(ai)
        let lock = try TestTurnLock(dbPath: dbPath, conversationID: chat.conversationID)
        try phoneTurn(chat.conversationID, ask: "From the phone", reply: "Half")
        XCTAssertFalse(chat.foreignTurn, "no watch event yet")
        XCTAssertTrue(chat.engine.send("And from the Mac"))
        await chat.engine.finished()
        let probed = await eventually { chat.foreignTurn }
        XCTAssertTrue(probed)
        XCTAssertEqual(chat.engine.messages.last?.message.text, "Half")
        lock.release()
    }

    /// A reply streaming elsewhere is drawn as a reply being written: no
    /// question card to answer and no raw fence, and still no local Stop.
    func testHeldForeignReplyIsPendingInTheFeed() async throws {
        let vm = inbox()
        let chat = try await chat(feed: vm)
        let lock = try TestTurnLock(dbPath: dbPath, conversationID: chat.conversationID)
        try phoneTurn(chat.conversationID, ask: "Which?", reply: "Pick one\n```watchtower-question\n{\"questions\":")
        watchEvent(vm)
        _ = await eventually { chat.foreignTurn }
        let feed = EmbeddedChatFeed(engine: chat.engine, density: .compact, accessory: { _ in EmptyView() },
                                    openArtifact: { _ in })
        XCTAssertEqual(feed.messages.last?.status, EmbeddedChatFeedAdapter.pendingStatus)
        XCTAssertTrue(feed.context(follows: false).isTurnRunning, "no question card is answerable mid-turn")
        XCTAssertFalse(chat.engine.isBusy, "the Mac's Stop stays off: it is not this Mac's turn")
        lock.release()
        watchEvent(vm)
        _ = await eventually { !chat.foreignTurn }
        let after = EmbeddedChatFeed(engine: chat.engine, density: .compact, accessory: { _ in EmptyView() },
                                     openArtifact: { _ in })
        XCTAssertEqual(after.messages.last?.status, "partial")
    }

    // MARK: - Retry once the lock frees

    func testRetryOfferedForAStoredErrorWhenTheLockFrees() async throws {
        let vm = inbox()
        let ai = ScriptedAIService()
        let chat = try await chat(ai, feed: vm)
        let conv = chat.conversationID
        let lock = try TestTurnLock(dbPath: dbPath, conversationID: conv)
        try otherProcess { db in
            _ = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "user", text: "From the phone",
                                                   turnID: "hub-1")
            let reply = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "assistant", text: "",
                                                           status: "error", turnID: "hub-1")
            try db.execute(sql: "UPDATE chat_messages SET error_code = 'rate_limit', error_message = 'slow' WHERE id = ?",
                           arguments: [reply])
        }
        watchEvent(vm)
        _ = await eventually { chat.foreignTurn }
        XCTAssertFalse(chat.engine.canRetry, "no Retry while the lock is held")
        lock.release()
        watchEvent(vm)
        let offered = await eventually { chat.engine.canRetry }
        XCTAssertTrue(offered)
        chat.engine.retry()
        await chat.engine.started()
        XCTAssertEqual(ai.calls.last?.prompt, "From the phone")
        XCTAssertNil(ai.calls.last?.persist?.ownerText)
    }

    func testNoRetryOfferedForACompletedOrNonRetryableReply() async throws {
        let vm = inbox()
        let chat = try await chat(feed: vm)
        let conv = chat.conversationID
        try phoneTurn(conv, ask: "Done?", reply: "Done", status: "complete")
        watchEvent(vm)
        _ = await eventually { chat.engine.messages.count == 2 }
        chat.followTurns()
        XCTAssertFalse(chat.engine.canRetry, "a completed reply")
        try otherProcess { db in
            _ = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "user", text: "Again", turnID: "hub-2")
            let reply = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "assistant", text: "Half",
                                                           status: "partial", turnID: "hub-2")
            try db.execute(sql: "UPDATE chat_messages SET error_code = 'quota_exhausted' WHERE id = ?", arguments: [reply])
        }
        watchEvent(vm)
        _ = await eventually { chat.engine.messages.count == 4 }
        chat.followTurns()
        XCTAssertFalse(chat.engine.canRetry, "a quota stop never replays")
    }

    // MARK: - Remember marks

    /// A new addition tells an open Settings to reload its Instructions
    /// (`revision`, which `InstructionsSettingsSection` follows); marks read
    /// back for a reopened chat do not.
    func testRememberAnnouncesANewAdditionNotAHydration() async throws {
        let ai = ScriptedAIService()
        let remember = RememberCenter(cli: RecordingRememberCLI(), dbPool: pool)
        let vm = inbox()
        let writes = ChatWrites.fake(pool)
        let existing = try await InboxTuningChatSurface.latestOrNewConversation(dbPool: pool, writes: writes, folderID: 1)
        let old = try phoneTurn(existing.id, ask: "remember: answer in English", reply: "Noted", status: "complete")
        try otherProcess { db in
            _ = try Self.recordOutcome(db, messageID: old, conv: existing.id, outcome: "added", line: "answer in English")
        }
        let chat = try await chat(ai, feed: vm, remember: remember)
        _ = await eventually { remember.mark(for: old) != nil }
        XCTAssertEqual(remember.revision, 0, "a reopened chat's marks are no news")

        let conv = chat.conversationID
        let ownerID = try nextMessageID()
        ai.holdPersistStart()
        XCTAssertTrue(chat.engine.send("remember: keep cards short"))
        _ = try await pool.write { db in
            try Self.recordOutcome(db, messageID: ownerID, conv: conv, outcome: "added", line: "keep cards short")
        }
        ai.releasePersistStart()
        await chat.engine.started()
        XCTAssertEqual(remember.revision, 1, "a Mac send's new line")
        ai.emit(.text("ok"), .turnComplete("ok"), .done)
        ai.finish()
        _ = await eventually { !chat.engine.isStreaming }
        await chat.engine.finished()

        let phone = try phoneTurn(conv, ask: "remember: be brief", reply: "Noted", status: "complete", turnID: "hub-9")
        try otherProcess { db in
            _ = try Self.recordOutcome(db, messageID: phone, conv: conv, outcome: "added", line: "be brief")
        }
        watchEvent(vm)
        _ = await eventually { remember.mark(for: phone) != nil }
        XCTAssertEqual(remember.revision, 2, "the phone's new line")
    }

    /// The factory's remember hook: a composing surface only reads what its
    /// child recorded; every other surface remembers through the CLI.
    func testFactoryRemembersOnlyForSurfacesThatDoNotCompose() async throws {
        let cli = RecordingRememberCLI()
        let remember = RememberCenter(cli: cli, dbPool: pool)
        let tune = InboxTuningChatSurface.spec(contextID: "1", conversationID: 1, tools: false) {}
        XCTAssertEqual(tune.compose, "inbox_tuning", "static surface metadata, read without running runOptions")
        EmbeddedChatEngineFactory.ownerMessageHandler(spec: tune, remember: { remember }, knowledge: { nil })(
            "remember: be brief", 1, 41)
        await remember.waitForIdle()
        XCTAssertTrue(cli.remembered.isEmpty, "the composed child wrote the line")

        let other = ChatSurfaceSpec(key: EmbeddedChatKey(contextType: "idea", contextID: "1", conversationID: 2),
                                    persistence: .database(conversationID: 2), toolAccess: .draftOnly,
                                    ownerInstructions: true, systemPrompt: { "S" }, emptyHint: "")
        XCTAssertNil(other.compose)
        EmbeddedChatEngineFactory.ownerMessageHandler(spec: other, remember: { remember }, knowledge: { nil })(
            "remember: be brief", 2, 42)
        await remember.waitForIdle()
        XCTAssertEqual(cli.remembered, ["remember: be brief"])
    }
}
