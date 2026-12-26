import XCTest
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The Tune panel on Go's composed turns (spec 2026-11-28, "Phone Tune over
/// the hub", Task 20b): the turn's prompt is built by `ai query --compose`,
/// a turn another process runs (the phone's, through the hub) shows while it
/// streams, the turn lock decides Retry, and the remember marks come from
/// what the composed child recorded. Sample data only.
extension InboxTuningPanelTests {
    /// Remember's CLI: the Tune chat never calls `remember` (the composed
    /// child writes the line), and Undo's `forget` is recorded.
    final class RecordingRememberCLI: RememberCLI, @unchecked Sendable {
        private let lock = NSLock()
        private var _remembered: [String] = []
        private var _forgotten: [Int64] = []
        var remembered: [String] { lock.withLock { _remembered } }
        var forgotten: [Int64] { lock.withLock { _forgotten } }

        func remember(text: String, conversationID: Int64, messageID: Int64) async throws -> InstructionRememberResult {
            lock.withLock { _remembered.append(text) }
            throw OwnerInstructionsError(message: "the Tune chat must not remember from Swift", code: "internal")
        }

        func forget(lineID: Int64) async throws -> Bool {
            lock.withLock { _forgotten.append(lineID) }
            return true
        }
    }

    /// One owner turn answered with "ok".
    func turn(_ chat: InboxTuningChat, _ ai: ScriptedAIService, _ text: String) async throws {
        let calls = ai.calls.count
        XCTAssertTrue(chat.engine.send(text))
        await chat.engine.finished()
        await ai.untilCalls(calls + 1)
        ai.emit(.text("ok"), .turnComplete("ok"), .done)
        ai.finish()
        _ = await eventually { !chat.engine.isStreaming }
        await chat.engine.finished()
    }

    /// Another process's writes (the hub's composed child), on a connection
    /// of its own to the same file.
    func otherProcess(_ write: (Database) throws -> Void) throws {
        var config = Configuration()
        config.busyMode = .timeout(30)
        let queue = try DatabaseQueue(path: dbPath, configuration: config)
        try queue.write(write)
        try queue.close()
    }

    /// The phone's turn: its owner row and its reply (`partial` while it
    /// streams). Returns the owner row's id.
    @discardableResult
    func phoneTurn(
        _ conv: Int64, ask: String, reply: String, status: String = "partial", turnID: String = "hub-1"
    ) throws -> Int64 {
        var ownerID: Int64 = 0
        try otherProcess { db in
            ownerID = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "user", text: ask,
                                                         turnID: turnID)
            _ = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "assistant", text: reply,
                                                   status: status, turnID: turnID)
        }
        return ownerID
    }

    /// The `inbox.watch` push of another process's commit: a table-less
    /// change re-reads the feed, which bumps `feedRevision`.
    func watchEvent(_ vm: ActionStripViewModel) {
        vm.receiveTowerFeed(InboxListFeeds.feed(cards: []))
    }

    func nextMessageID() throws -> Int64 {
        try pool.read { db in try Int64.fetchOne(db, sql: "SELECT COALESCE(MAX(id), 0) + 1 FROM chat_messages") ?? 1 }
    }

    /// What the composed child writes before `started` for a remember line.
    nonisolated static func recordOutcome(_ db: Database, messageID: Int64, conv: Int64, outcome: String, line: String? = nil)
        throws -> Int64? {
        var lineID: Int64?
        if let line {
            try db.execute(sql: """
                INSERT INTO instruction_chat_lines (line, conversation_id, message_id, added_at)
                VALUES (?, ?, ?, '2026-10-07T10:00:00Z')
                """, arguments: [line, conv, messageID])
            lineID = db.lastInsertedRowID
        }
        try db.execute(sql: """
            INSERT INTO instruction_chat_outcomes (message_id, conversation_id, outcome, line_id, added_at)
            VALUES (?, ?, ?, ?, '2026-10-07T10:00:00Z')
            """, arguments: [messageID, conv, outcome, lineID])
        return lineID
    }

    // MARK: - Composed turns

    func testTurnArgsComposeInGo() async throws {
        let ai = ScriptedAIService()
        let chat = try await chat(ai)
        try await turn(chat, ai, "Make the brief quieter")
        try await turn(chat, ai, "And the mail roundup?")
        let call = try XCTUnwrap(ai.calls.last)
        XCTAssertEqual(call.prompt, "And the mail roundup?", "the text only: Go adds the outcomes, folder and replay")
        XCTAssertEqual(call.systemPrompt ?? "", "", "Go builds the system prompt")
        XCTAssertTrue(call.ownerInstructions)
        XCTAssertEqual(call.purpose, "inbox_tune.chat", "its own Usage line")
        let persist = try XCTUnwrap(call.persist)
        XCTAssertEqual(persist.compose, "inbox_tuning")
        XCTAssertEqual(persist.ownerText, "And the mail roundup?")

        let args = WatchtowerAIService.buildArgs(dbPath: call.dbPath, model: call.model, provider: call.provider,
                                                 toolMode: call.toolMode, ownerInstructions: call.ownerInstructions,
                                                 purpose: call.purpose) + WatchtowerAIService.persistArgs(persist)
        let compose = try XCTUnwrap(args.firstIndex(of: "--compose"))
        XCTAssertEqual(args[compose + 1], "inbox_tuning")
        XCTAssertTrue(args.contains("--owner-instructions"))
        XCTAssertTrue(args.contains("--persist"))
        let stdin = WatchtowerAIService.stdinPayload(prompt: call.prompt, systemPrompt: call.systemPrompt,
                                                     ownerText: persist.ownerText)
        let object = try XCTUnwrap(JSONSerialization.jsonObject(with: stdin) as? [String: String])
        XCTAssertNil(object["system_prompt"], "no system prompt on stdin: the CLI refuses one under --compose")
        XCTAssertEqual(object["prompt"], "And the mail roundup?")
    }

    func testRetryComposesWithTheRetriedText() async throws {
        let ai = ScriptedAIService()
        let chat = try await chat(ai)
        XCTAssertTrue(chat.engine.send("Make the brief quieter"))
        await chat.engine.finished()
        await ai.untilCalls(1)
        ai.emit(.failure(ChatSessionError(turnID: nil, code: .rateLimit, message: "slow down", retryable: true)))
        ai.finish()
        _ = await eventually { !chat.engine.isStreaming }
        await chat.engine.finished()
        XCTAssertTrue(chat.engine.canRetry)
        chat.engine.retry()
        await chat.engine.started()
        let call = try XCTUnwrap(ai.calls.last)
        XCTAssertEqual(ai.calls.count, 2)
        XCTAssertEqual(call.prompt, "Make the brief quieter", "the retried message is the turn's text")
        XCTAssertNil(call.persist?.ownerText, "a Retry writes no owner row")
        XCTAssertEqual(call.persist?.compose, "inbox_tuning")
    }

    // MARK: - A turn another process runs

    func testPhoneTurnShowsWhileStreaming() async throws {
        let vm = inbox()
        let chat = try await chat(feed: vm)
        let lock = try TestTurnLock(dbPath: dbPath, conversationID: chat.conversationID)
        try phoneTurn(chat.conversationID, ask: "Why so many cards?", reply: "Reading the Inbox")
        watchEvent(vm)
        let shown = await eventually { chat.engine.messages.last?.message.text == "Reading the Inbox" }
        XCTAssertTrue(shown)
        XCTAssertTrue(chat.foreignTurn)
        XCTAssertTrue(chat.engine.turnHeldElsewhere)
        let view = panel(chat, vm: vm)
        XCTAssertNoThrow(try view.inspect().find(text: InboxTuningTexts.answeringFromIPhone))
        XCTAssertThrowsError(try view.inspect().find(text: "Stopped"), "a still-streaming row is never called stopped")

        try otherProcess { db in
            try db.execute(sql: "UPDATE chat_messages SET text = 'Done', status = 'complete' WHERE turn_id = 'hub-1' AND role = 'assistant'")
        }
        lock.release()
        watchEvent(vm)
        let ended = await eventually { !chat.foreignTurn && chat.engine.messages.last?.message.text == "Done" }
        XCTAssertTrue(ended)
        XCTAssertThrowsError(try panel(chat, vm: vm).inspect().find(text: InboxTuningTexts.answeringFromIPhone))
    }

    /// A phone turn that started and finished between two watch events (the
    /// lock free at both): the bump still re-reads, steps included.
    func testCoalescedForeignTurnStillRefreshes() async throws {
        let vm = inbox()
        let chat = try await chat(feed: vm)
        let conv = chat.conversationID
        try otherProcess { db in
            _ = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "user", text: "Why?", turnID: "hub-1")
            let reply = try TestDatabase.insertChatMessage(db, conversationID: conv, role: "assistant", text: "Because",
                                                           turnID: "hub-1")
            try ChatStepQueries.upsertStart(db, messageID: reply, seq: 0, toolID: "s1", name: "inbox_overview",
                                            argsJSON: "{}", startedAt: 1)
            try ChatStepQueries.finish(db, messageID: reply, toolID: "s1", ok: true, summary: "read",
                                       sourcesJSON: "[]", endedAt: 2)
        }
        watchEvent(vm)
        let shown = await eventually { chat.engine.messages.last?.steps.count == 1 }
        XCTAssertTrue(shown)
        XCTAssertEqual(chat.engine.messages.last?.message.text, "Because")
        XCTAssertFalse(chat.foreignTurn, "the lock was free: nothing runs")
    }

    /// The 15 s backstop runs only while a foreign turn shows: it covers a
    /// child killed with `kill -9`, whose death commits nothing.
    func testBackstopOnlyWhileAForeignTurnShows() async throws {
        let vm = inbox()
        let sleeps = HandOpenedSleeps()
        let chat = try await chat(feed: vm, backstop: sleeps)
        watchEvent(vm)
        _ = await eventually { chat.readsDone >= 2 }
        XCTAssertFalse(chat.backstopRunning)
        XCTAssertEqual(sleeps.callCount, 0, "no foreign turn: no backstop")

        let lock = try TestTurnLock(dbPath: dbPath, conversationID: chat.conversationID)
        try phoneTurn(chat.conversationID, ask: "Why?", reply: "Half")
        watchEvent(vm)
        await sleeps.untilCalled(1)
        XCTAssertTrue(chat.foreignTurn)
        XCTAssertTrue(chat.backstopRunning)

        // The child dies without a word: no commit, no watch event. The tick finds the lock free.
        lock.release()
        sleeps.open()
        let cleared = await eventually { !chat.foreignTurn && !chat.backstopRunning }
        XCTAssertTrue(cleared)
        XCTAssertEqual(sleeps.callCount, 1, "the backstop stops with the foreign turn")
        XCTAssertNoThrow(try panel(chat, vm: vm).inspect().find(text: "Stopped"), "a partial row with no holder stopped")
    }

    func testNoRetryWhileAnotherProcessHoldsTheTurn() async throws {
        let vm = inbox()
        let ai = ScriptedAIService()
        let chat = try await chat(ai, feed: vm)
        XCTAssertTrue(chat.engine.send("Make the brief quieter"))
        await chat.engine.finished()
        await ai.untilCalls(1)
        ai.emit(.failure(ChatSessionError(turnID: nil, code: .rateLimit, message: "slow down", retryable: true)))
        ai.finish()
        _ = await eventually { !chat.engine.isStreaming }
        await chat.engine.finished()
        XCTAssertTrue(chat.engine.canRetry)

        let lock = try TestTurnLock(dbPath: dbPath, conversationID: chat.conversationID)
        try phoneTurn(chat.conversationID, ask: "From the phone", reply: "Half")
        watchEvent(vm)
        let held = await eventually { chat.engine.turnHeldElsewhere }
        XCTAssertTrue(held)
        let last = try XCTUnwrap(chat.engine.messages.last)
        let offers = EmbeddedChatFeed<EmptyView>.offersRetry(engine: chat.engine, messageID: last.id,
                                                             lastAssistantID: last.id)
        XCTAssertFalse(offers)
        chat.engine.offerRetryOfStoredReply(hiddenPrompt: "")
        chat.engine.retry()
        await chat.engine.finished()
        XCTAssertEqual(ai.calls.count, 1, "no Retry while another process holds the turn")
        XCTAssertThrowsError(try panel(chat, vm: vm).inspect().find(button: "Retry"))
        lock.release()
    }

    // MARK: - Busy

    func testBusySendKeepsTheText() async throws {
        let ai = ScriptedAIService()
        ai.persistStartSessionError = ChatSessionError(turnID: nil, code: .internalError, message: "busy",
                                                       retryable: true, reason: "conversation_busy")
        let chat = try await chat(ai)
        chat.engine.draft = "Make the brief quieter"
        XCTAssertTrue(chat.engine.sendDraft())
        await chat.engine.finished()
        XCTAssertEqual(chat.engine.draft, "Make the brief quieter")
        let status = try XCTUnwrap(EmbeddedChatComposer.status(of: chat.engine))
        guard case let .error(text) = status else { return XCTFail("an error status, got \(status)") }
        XCTAssertEqual(text, "A reply is already running in this chat. Wait for it or stop it.")
        let rows = try await pool.read { db in
            try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM chat_messages") ?? -1
        }
        XCTAssertEqual(rows, 0, "a refused send writes nothing")
    }

    func testBusyReasonOnTheStartPathIsClassified() async throws {
        let busy = ChatSessionError(turnID: nil, code: .internalError, message: "busy", retryable: true,
                                    reason: "conversation_busy")
        let failure = EmbeddedChatErrorClassifier.classify(busy)
        XCTAssertEqual(failure.message, EmbeddedChatErrorClassifier.busySentence)
        XCTAssertTrue(failure.retryable)

        let ai = ScriptedAIService()
        ai.persistStartSessionError = busy
        let chat = try await chat(ai)
        var outcomes: [EmbeddedChatEngine.TurnOutcome] = []
        let previous = chat.engine.onTurnFinished
        chat.engine.onTurnFinished = { outcome in
            outcomes.append(outcome)
            previous?(outcome)
        }
        XCTAssertTrue(chat.engine.send("Make the brief quieter"))
        await chat.engine.finished()
        XCTAssertEqual(outcomes, [.notStarted(message: EmbeddedChatErrorClassifier.busySentence)])
        XCTAssertEqual(chat.engine.bannerError, EmbeddedChatErrorClassifier.busySentence)
    }

    func testOtherStartFailureIsUnchanged() async throws {
        let ai = ScriptedAIService()
        ai.persistStartSessionError = ChatSessionError(turnID: nil, code: .internalError, message: "database is locked",
                                                       retryable: false)
        let chat = try await chat(ai)
        chat.engine.draft = "Make the brief quieter"
        XCTAssertTrue(chat.engine.sendDraft())
        await chat.engine.finished()
        XCTAssertEqual(chat.engine.draft, "Make the brief quieter")
        XCTAssertEqual(chat.engine.bannerError, "Couldn't send: database is locked")
    }

    // MARK: - Remember marks

    func testRememberUndoAfterAMacSend() async throws {
        let ai = ScriptedAIService()
        let cli = RecordingRememberCLI()
        let remember = RememberCenter(cli: cli, dbPool: pool)
        let chat = try await chat(ai, remember: remember)
        let conv = chat.conversationID
        let ownerID = try nextMessageID()
        ai.holdPersistStart()
        XCTAssertTrue(chat.engine.send("remember: keep cards short"))
        // The composed child records the line and its outcome before `started`.
        let lineID = try await pool.write { db in
            try Self.recordOutcome(db, messageID: ownerID, conv: conv, outcome: "added", line: "keep cards short")
        }
        ai.releasePersistStart()
        await chat.engine.started()
        XCTAssertEqual(chat.engine.messages.first { $0.message.isUser }?.id, ownerID)
        XCTAssertEqual(remember.mark(for: ownerID), .remembered(lineID: try XCTUnwrap(lineID)), "Undo at once")
        await remember.undo(messageID: ownerID)
        XCTAssertEqual(cli.forgotten, [lineID])
        XCTAssertEqual(remember.mark(for: ownerID), .undone)
        await remember.waitForIdle()
        XCTAssertTrue(cli.remembered.isEmpty, "the line is written once, by the composed child")
    }

    func testRememberFullStoreLabel() async throws {
        let ai = ScriptedAIService()
        let remember = RememberCenter(cli: RecordingRememberCLI(), dbPool: pool)
        let chat = try await chat(ai, remember: remember)
        let conv = chat.conversationID
        let ownerID = try nextMessageID()
        ai.holdPersistStart()
        XCTAssertTrue(chat.engine.send("remember: a very long rule"))
        _ = try await pool.write { db in try Self.recordOutcome(db, messageID: ownerID, conv: conv, outcome: "too_long") }
        ai.releasePersistStart()
        await chat.engine.started()
        XCTAssertEqual(remember.mark(for: ownerID), .full, "the refusal's label, never Remembering")
    }

    func testPhoneTurnRememberMarkShows() async throws {
        let vm = inbox()
        let remember = RememberCenter(cli: RecordingRememberCLI(), dbPool: pool)
        let chat = try await chat(feed: vm, remember: remember)
        let conv = chat.conversationID
        let added = try phoneTurn(conv, ask: "remember: answer in English", reply: "Noted", status: "complete")
        let present = try phoneTurn(conv, ask: "remember: answer in English", reply: "Noted", status: "complete",
                                    turnID: "hub-2")
        let crashed = try phoneTurn(conv, ask: "remember: be brief", reply: "Noted", status: "complete",
                                    turnID: "hub-3")
        let refused = try phoneTurn(conv, ask: "remember: someone else's words", reply: "Noted", status: "complete",
                                    turnID: "hub-4")
        var lineID: Int64?
        var crashLine: Int64 = 0
        try otherProcess { db in
            lineID = try Self.recordOutcome(db, messageID: added, conv: conv, outcome: "added", line: "answer in English")
            _ = try Self.recordOutcome(db, messageID: present, conv: conv, outcome: "already_present")
            _ = try Self.recordOutcome(db, messageID: refused, conv: conv, outcome: "not_owner_text")
            // A crash between the two writes: the ledger line, no outcome row.
            try db.execute(sql: """
                INSERT INTO instruction_chat_lines (line, conversation_id, message_id, added_at)
                VALUES ('be brief', ?, ?, '2026-10-07T10:00:00Z')
                """, arguments: [conv, crashed])
            crashLine = db.lastInsertedRowID
        }
        watchEvent(vm)
        let marked = await eventually { remember.mark(for: added) != nil }
        XCTAssertTrue(marked)
        XCTAssertEqual(remember.mark(for: added), .remembered(lineID: try XCTUnwrap(lineID)))
        XCTAssertEqual(remember.mark(for: present), .alreadyPresent)
        XCTAssertEqual(remember.mark(for: crashed), .remembered(lineID: crashLine), "the ledger line reads as added")
        XCTAssertEqual(remember.mark(for: refused), .failed(RememberCenter.notOwnerText))
    }

    /// The no-tools line: the catalog's read failure when that is why
    /// (moved from the retired title tests).
    func testUnavailableHelpWithAFailingCatalog() async {
        let read = AIModelCatalog(providers: ProviderCatalogFixture.providers())
        XCTAssertEqual(InboxTuningChatSurface.unavailableHelp(catalog: read),
                       "Tuning tools need Claude, Codex, OpenCode, Antigravity or GitHub Copilot — pick one in Settings → System → AI")
        let failing = AIModelCatalog { nil }
        await failing.loadRetrying(retryDelays: []) { _ in }
        XCTAssertEqual(InboxTuningChatSurface.unavailableHelp(catalog: failing), AIModelCatalog.unreadNotice)
    }
}
