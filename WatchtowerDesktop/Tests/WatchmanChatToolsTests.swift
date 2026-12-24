import ChatUI
import GRDB
@testable import WatchtowerDesktop
import SwiftUI
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport
import XCTest

/// The goal chat's tool gate on the Mac (#3014 D-M4, controller ruling): as the hub does for the phone
/// (`--tools chat --surface watchman`), every Mac turn mounts the chat's tools whatever the pick, and never names a
/// provider or a model on argv (CHAT-04): `ai query` reads the pick from the chat's row and decides from it.
@MainActor
final class WatchmanChatToolsTests: XCTestCase {
    private var dbManager: DatabaseManager!
    private var dbPath: String!

    override func setUp() async throws {
        try await super.setUp()
        (dbManager, dbPath) = try TestDatabase.createDatabaseManager()
        try await pool.write { db in
            try db.execute(sql: """
                INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at)
                VALUES (1, 'Ship the cache layer', 'watchman_goal', '4', '2026-12-10T08:00:00Z', '2026-12-10T08:00:00Z')
                """)
        }
    }

    override func tearDown() async throws {
        ProviderCatalogFixture.seedShared()
        TestDatabase.cleanup(path: dbPath)
        try await super.tearDown()
    }

    private var pool: DatabasePool { dbManager.dbPool }

    private func center(_ ai: ScriptedAIService) -> EmbeddedChatCenter {
        let pool = self.pool
        return EmbeddedChatCenter(idleTTL: 300, clock: Date.init) { spec, gate in
            makeSurfaceEngine(spec, dbPool: pool, ai: ai, gate: gate)
        }
    }

    private func chat(_ ai: ScriptedAIService, writes: ChatWrites? = nil) -> WatchmanChat {
        WatchmanChat(targetID: 4, conversationID: 1, dbPool: pool, center: center(ai), writes: writes ?? .fake(pool),
                     decide: { _, _ in nil }, lockHeld: { _ in false })
    }

    private func start(
        _ chat: WatchmanChat,
        _ ai: ScriptedAIService,
        _ text: String,
        file: StaticString = #filePath,
        line: UInt = #line
    ) async throws -> ScriptedAIService.Call {
        let calls = ai.calls.count
        // A refused send fails here rather than waiting for a call that never comes.
        let sent = chat.engine.send(text)
        try XCTUnwrap(sent ? true : nil, "send refused: busy \(chat.engine.isBusy), held \(chat.engine.spec.holdsTurns())",
                      file: file, line: line)
        await chat.engine.started()
        await ai.untilCalls(calls + 1)
        return try XCTUnwrap(ai.calls.last)
    }

    /// A goal chat whose center shares `gate` (one slot: a second chat's turn waits for it).
    private func gatedChat(
        _ ai: ScriptedAIService,
        gate: EmbeddedStreamGate,
        writes: ChatWrites
    ) -> (WatchmanChat, other: WatchmanChat) {
        let pool = self.pool
        let center = EmbeddedChatCenter(gate: gate, idleTTL: 300, clock: Date.init) { spec, gate in
            makeSurfaceEngine(spec, dbPool: pool, ai: ai, gate: gate)
        }
        let chat = WatchmanChat(targetID: 4, conversationID: 1, dbPool: pool, center: center, writes: writes,
                                decide: { _, _ in nil }, lockHeld: { _ in false })
        let other = WatchmanChat(targetID: 5, conversationID: 2, dbPool: pool, center: center, writes: .fake(pool),
                                 decide: { _, _ in nil }, lockHeld: { _ in false })
        return (chat, other)
    }

    /// Conversation 2: target 5's goal chat, the one that takes the slot.
    private func insertOtherGoal() async throws {
        try await pool.write { db in
            try db.execute(sql: """
                INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at)
                VALUES (2, 'Other goal', 'watchman_goal', '5', '2026-12-10T08:00:00Z', '2026-12-10T08:00:00Z')
                """)
        }
    }

    private func feed(_ chat: WatchmanChat) -> EmbeddedChatFeed<EmptyView> {
        EmbeddedChatFeed(engine: chat.engine, density: .compact, accessory: { _ in EmptyView() }, openArtifact: { _ in })
    }

    private func finish(_ chat: WatchmanChat, _ ai: ScriptedAIService) async {
        ai.emit(.text("ok"), .turnComplete("ok"), .done)
        ai.finish()
        _ = await eventually { !chat.engine.isStreaming }
        await chat.engine.finished()
    }

    private func assertToolsAndNoPick(
        _ call: ScriptedAIService.Call,
        _ label: String,
        file: StaticString = #filePath,
        line: UInt = #line
    ) throws {
        let mode = try XCTUnwrap(call.toolMode, "\(label): the chat's tools are mounted", file: file, line: line)
        XCTAssertEqual(mode.surface, WatchmanChatSurface.surface, label, file: file, line: line)
        XCTAssertEqual(mode.conversationID, 1, label, file: file, line: line)
        XCTAssertNil(call.provider, "\(label): Go reads the pick from the row", file: file, line: line)
        XCTAssertNil(call.model, "\(label): Go reads the pick from the row", file: file, line: line)
        let args = WatchtowerAIService.buildArgs(dbPath: call.dbPath, model: call.model, provider: call.provider,
                                                 toolMode: call.toolMode, ownerInstructions: call.ownerInstructions,
                                                 purpose: call.purpose)
        let tools = try XCTUnwrap(args.firstIndex(of: "--tools"), label, file: file, line: line)
        XCTAssertEqual(args[tools + 1], "chat", label, file: file, line: line)
        XCTAssertFalse(args.contains("--provider"), label, file: file, line: line)
        XCTAssertFalse(args.contains("--model"), label, file: file, line: line)
    }

    /// Auto, a pinned pick, and a catalog that knows no CLI provider (the old gate failed closed there): every turn
    /// mounts `--tools chat` and carries no provider or model.
    func testGoalChatAlwaysMountsChatTools() async throws {
        AIModelCatalog.shared.replaceProviders([])
        let ai = ScriptedAIService()
        let chat = chat(ai)
        XCTAssertEqual(chat.engine.spec.toolAccess, .actions(surface: WatchmanChatSurface.surface))

        try assertToolsAndNoPick(try await start(chat, ai, "How is the goal going?"), "Auto")
        await finish(chat, ai)

        await chat.modelPick.pick(.init(label: "", pick: .provider("codex")))
        XCTAssertNil(chat.modelPick.error)
        try assertToolsAndNoPick(try await start(chat, ai, "And now?"), "pinned codex")
        await finish(chat, ai)
    }

    /// A pick made while a turn runs is stored at once and leaves the running turn as it started; the turn after it
    /// reads the new pick in Go (the Mac still names none).
    func testAPickDuringATurnIsStoredForTheNextTurn() async throws {
        ProviderCatalogFixture.seedShared()
        let ai = ScriptedAIService()
        let chat = chat(ai)
        let running = try await start(chat, ai, "How is the goal going?")
        XCTAssertTrue(chat.engine.isStreaming)
        await chat.modelPick.pick(.init(label: "", pick: .provider("claude")))
        XCTAssertEqual(chat.modelPick.label, "Claude")
        let stored = try await pool.read { try String.fetchOne($0, sql: "SELECT provider FROM chat_conversations WHERE id = 1") }
        XCTAssertEqual(stored, "claude", "stored while the turn runs")
        XCTAssertEqual(ai.calls.count, 1, "the running turn is not restarted")
        try assertToolsAndNoPick(running, "running")
        await finish(chat, ai)
        try assertToolsAndNoPick(try await start(chat, ai, "And now?"), "next")
        await finish(chat, ai)
    }

    /// The composer's attachment controls follow the provider the turn runs on (the pill's offered pick, else the
    /// configured one), never the app-wide one alone: configured Codex refuses PDFs, a chat pinned to Claude takes them.
    func testAttachmentControlsFollowThePick() async throws {
        ProviderCatalogFixture.seedShared()
        let (writes, _) = FakeChatTower.writes(pool)
        let configured: @MainActor () -> String = { "codex" }
        let pill = WatchmanModelPill(conversationID: 1, dbPool: pool, writes: writes,
                                     catalog: AIModelCatalog(providers: ProviderCatalogFixture.providers()),
                                     configured: configured)
        let engine = center(ScriptedAIService())
            .engine(for: WatchmanChatSurface.spec(target: 4, conversationID: 1, pick: pill))
        XCTAssertEqual(engine.nextTurnProvider, "codex")
        XCTAssertNotNil(AIModelCatalog.shared.capabilities(for: engine.nextTurnProvider).pdfUnavailableReason)

        await pill.pick(.init(label: "", pick: .provider("claude")))
        XCTAssertEqual(engine.nextTurnProvider, "claude")
        XCTAssertNil(AIModelCatalog.shared.capabilities(for: engine.nextTurnProvider).pdfUnavailableReason)
    }

    /// While a pick is being stored no turn starts, so none runs on the old pick: Send and Regenerate start nothing,
    /// a follow-up waits in its queue and goes out once the write settles; Send works again after.
    func testNoTurnStartsWhileAPickIsBeingStored() async throws {
        ProviderCatalogFixture.seedShared()
        let ai = ScriptedAIService()
        let (writes, tower) = FakeChatTower.writes(pool)
        let chat = chat(ai, writes: writes)
        _ = try await start(chat, ai, "How is the goal going?")
        await finish(chat, ai)
        let reply = try XCTUnwrap(chat.engine.newestReply?.id)

        let held = TowerHold(tower)
        let picking = Task { await chat.modelPick.pick(.init(label: "", pick: .provider("codex"))) }
        _ = await eventually { chat.modelPick.storing }
        XCTAssertTrue(chat.engine.spec.holdsTurns())
        // Read before anything queues, so a busy engine cannot stand in for the hold.
        XCTAssertFalse(chat.engine.isBusy)
        let context = feed(chat).context(follows: false)
        XCTAssertFalse(context.isTurnRunning, "nothing runs: no reply shows Thinking…")
        XCTAssertTrue(context.holdsTurns)
        XCTAssertTrue(context.locksControls, "no question card, Edit or Regenerate while held")
        XCTAssertFalse(chat.engine.send("And now?"))
        chat.engine.regenerate(replyID: reply)
        chat.engine.sendFollowUp(prompt: "The change was approved.")
        XCTAssertTrue(chat.engine.isQueued, "the follow-up waits for the hold")
        XCTAssertEqual(ai.calls.count, 1, "nothing started on the old pick")

        held.release()
        await picking.value
        XCTAssertFalse(chat.engine.spec.holdsTurns())
        await chat.engine.started()
        await ai.untilCalls(2)
        try assertToolsAndNoPick(try XCTUnwrap(ai.calls.last), "the held follow-up")
        let stored = try await pool.read { try String.fetchOne($0, sql: "SELECT provider FROM chat_conversations WHERE id = 1") }
        XCTAssertEqual(stored, "codex", "stored before the held turn started")
        await finish(chat, ai)
        try assertToolsAndNoPick(try await start(chat, ai, "And now?"), "after the pick")
        await finish(chat, ai)
    }

    /// A failed turn keeps its follow-ups for Retry: a pick settling afterwards starts nothing (only a turn the hold
    /// itself held goes out on release), and Retry carries them.
    func testAPickAfterAFailedTurnStartsNothingUntilRetry() async throws {
        ProviderCatalogFixture.seedShared()
        let ai = ScriptedAIService()
        let (writes, tower) = FakeChatTower.writes(pool)
        let chat = chat(ai, writes: writes)
        _ = try await start(chat, ai, "How is the goal going?")
        ai.finish(throwing: WatchtowerAIError.exitCode(1, "claude crashed"))
        _ = await eventually { chat.engine.canRetry }
        await chat.engine.finished()
        chat.engine.sendFollowUp(prompt: "The change was approved.")
        let reply = try XCTUnwrap(chat.engine.newestReply?.id)

        let held = TowerHold(tower)
        defer { held.release() }
        let picking = Task { await chat.modelPick.pick(.init(label: "", pick: .provider("codex"))) }
        _ = await eventually { chat.modelPick.storing }
        // The reply still reads as failed ("Not saved", not "Stopped"); only its Retry control is off.
        XCTAssertTrue(EmbeddedChatFeed<EmptyView>.offersRetry(engine: chat.engine, messageID: reply, lastAssistantID: reply))
        XCTAssertFalse(EmbeddedChatFeed<EmptyView>.retryEnabled(engine: chat.engine, messageID: reply,
                                                                lastAssistantID: reply))
        XCTAssertEqual(feed(chat).context(follows: false).partActions.canRetry?(reply), false)
        chat.engine.retry()
        XCTAssertFalse(chat.engine.isBusy, "Retry is refused while held")

        held.release()
        await picking.value
        XCTAssertNil(chat.modelPick.error)
        XCTAssertFalse(chat.engine.isBusy, "the pick started no turn")
        XCTAssertEqual(ai.calls.count, 1)
        XCTAssertTrue(EmbeddedChatFeed<EmptyView>.retryEnabled(engine: chat.engine, messageID: reply, lastAssistantID: reply))

        chat.engine.retry()
        await chat.engine.started()
        await ai.untilCalls(2)
        XCTAssertEqual(ai.calls.count, 2, "Retry starts the turn")
        await finish(chat, ai)
    }

    /// A pick the tower refuses still ends the hold: the held follow-up runs, on the old pick, and the line says why.
    func testAFailedPickReleasesTheHeldFollowUp() async throws {
        ProviderCatalogFixture.seedShared()
        let ai = ScriptedAIService()
        let tower = RefusedPickTower(FakeChatTower(db: pool))
        let chat = chat(ai, writes: ChatWrites(tower: tower))
        _ = try await start(chat, ai, "How is the goal going?")
        await finish(chat, ai)

        let picking = Task { await chat.modelPick.pick(.init(label: "", pick: .provider("codex"))) }
        defer { tower.open() }
        _ = await eventually { chat.modelPick.storing }
        XCTAssertFalse(chat.engine.isBusy)
        XCTAssertTrue(feed(chat).context(follows: false).locksControls)
        chat.engine.sendFollowUp(prompt: "The change was approved.")
        XCTAssertEqual(ai.calls.count, 1)

        tower.open()
        await picking.value
        XCTAssertNotNil(chat.modelPick.error)
        XCTAssertEqual(chat.modelPick.label, WatchmanModelPill.autoLabel, "the old pick stays")
        XCTAssertFalse(chat.engine.spec.holdsTurns())
        await chat.engine.started()
        await ai.untilCalls(2)
        let stored = try await pool.read { try String.fetchOne($0, sql: "SELECT provider FROM chat_conversations WHERE id = 1") }
        XCTAssertNil(stored, "the held turn ran on the old pick")
        // The held turn fails: its Retry is live, the failed pick holds nothing any more.
        ai.finish(throwing: WatchtowerAIError.exitCode(1, "claude crashed"))
        _ = await eventually { chat.engine.canRetry }
        await chat.engine.finished()
        let reply = try XCTUnwrap(chat.engine.newestReply?.id)
        XCTAssertTrue(EmbeddedChatFeed<EmptyView>.retryEnabled(engine: chat.engine, messageID: reply, lastAssistantID: reply))
        XCTAssertFalse(feed(chat).context(follows: false).locksControls)
    }

    /// A turn already waiting for a stream slot when the pick began does not start when the slot frees: it stays
    /// queued, its text kept, and starts once the pick is stored.
    func testATurnWaitingForASlotWaitsForThePick() async throws {
        ProviderCatalogFixture.seedShared()
        try await insertOtherGoal()
        let ai = ScriptedAIService()
        let (writes, tower) = FakeChatTower.writes(pool)
        let (chat, other) = gatedChat(ai, gate: EmbeddedStreamGate(limit: 1), writes: writes)
        _ = try await start(other, ai, "Busy elsewhere")
        XCTAssertTrue(chat.engine.send("Queued for a slot"))
        XCTAssertTrue(chat.engine.isQueued)

        let held = TowerHold(tower)
        let picking = Task { await chat.modelPick.pick(.init(label: "", pick: .provider("codex"))) }
        _ = await eventually { chat.modelPick.storing }
        ai.emit(.text("ok"), .turnComplete("ok"), .done, call: 0)
        ai.finish(call: 0)
        _ = await eventually { !other.engine.isBusy }
        await other.engine.finished()
        XCTAssertTrue(chat.engine.isQueued, "the freed slot did not start it")
        XCTAssertEqual(ai.calls.count, 1)

        held.release()
        await picking.value
        await chat.engine.started()
        await ai.untilCalls(2)
        XCTAssertEqual(ai.calls.last?.prompt.contains("Queued for a slot"), true)
        let stored = try await pool.read { try String.fetchOne($0, sql: "SELECT provider FROM chat_conversations WHERE id = 1") }
        XCTAssertEqual(stored, "codex", "stored before the queued turn started")
        await finish(chat, ai)
    }

    /// Stop on a follow-up parked by the hold (it started while the pick was stored): nothing stays parked, the
    /// release starts nothing, the follow-up goes back to its queue (no owner text to return) and the next owner turn
    /// carries it; no stream slot was taken.
    func testStopOnATurnParkedWhileHeldLeavesNothingParked() async throws {
        ProviderCatalogFixture.seedShared()
        try await insertOtherGoal()
        let ai = ScriptedAIService()
        let gate = EmbeddedStreamGate(limit: 1)
        let (writes, tower) = FakeChatTower.writes(pool)
        let (chat, _) = gatedChat(ai, gate: gate, writes: writes)
        _ = try await start(chat, ai, "How is the goal going?")
        await finish(chat, ai)

        let held = TowerHold(tower)
        defer { held.release() }
        let picking = Task { await chat.modelPick.pick(.init(label: "", pick: .provider("codex"))) }
        _ = await eventually { chat.modelPick.storing }
        chat.engine.sendFollowUp(prompt: "The change was approved.")
        XCTAssertTrue(chat.engine.isQueued)
        chat.engine.stop()
        XCTAssertFalse(chat.engine.isQueued)
        XCTAssertEqual(chat.engine.draft, "", "a follow-up has no owner text for the composer")
        XCTAssertTrue(chat.engine.hasPendingWork, "the follow-up is back in its queue")
        XCTAssertTrue(gate.active.isEmpty)
        XCTAssertEqual(gate.waiting, 0)

        held.release()
        await picking.value
        XCTAssertFalse(chat.engine.isBusy, "the release found nothing parked")
        XCTAssertEqual(ai.calls.count, 1)
        let call = try await start(chat, ai, "And now?")
        XCTAssertTrue(call.prompt.contains("The change was approved."), "the next owner turn carries the follow-up")
        await finish(chat, ai)
        XCTAssertTrue(gate.active.isEmpty)
    }

    /// Cancel on an owner turn that was granted a stream slot while the hold was on: its text goes back to the
    /// composer, nothing stays parked, the release starts nothing and the slot it gave back is free.
    func testCancelOnATurnGrantedASlotWhileHeldFreesTheSlot() async throws {
        ProviderCatalogFixture.seedShared()
        try await insertOtherGoal()
        let ai = ScriptedAIService()
        let gate = EmbeddedStreamGate(limit: 1)
        let (writes, tower) = FakeChatTower.writes(pool)
        let (chat, other) = gatedChat(ai, gate: gate, writes: writes)
        _ = try await start(other, ai, "Busy elsewhere")
        XCTAssertTrue(chat.engine.send("Queued for a slot"))

        let held = TowerHold(tower)
        defer { held.release() }
        let picking = Task { await chat.modelPick.pick(.init(label: "", pick: .provider("codex"))) }
        _ = await eventually { chat.modelPick.storing }
        ai.emit(.text("ok"), .turnComplete("ok"), .done, call: 0)
        ai.finish(call: 0)
        _ = await eventually { !other.engine.isBusy }
        await other.engine.finished()
        XCTAssertTrue(chat.engine.isQueued, "granted while held: parked, the slot given back")
        chat.engine.cancelQueued()
        XCTAssertFalse(chat.engine.isQueued)
        XCTAssertEqual(chat.engine.draft, "Queued for a slot", "the text is back in the composer")
        XCTAssertTrue(gate.active.isEmpty, "no slot leaked")
        XCTAssertEqual(gate.waiting, 0)

        held.release()
        await picking.value
        XCTAssertFalse(chat.engine.isBusy, "the release found nothing parked")
        XCTAssertEqual(ai.calls.count, 1)
        _ = try await start(chat, ai, "Now with the slot")
        await finish(chat, ai)
    }

    /// The goal closed and reopened while a pick is stored: the rebuilt chat gets the engine's pill back, so its
    /// turns stay held and a second pick does not overlap the first.
    func testAReopenedGoalKeepsThePendingPick() async throws {
        ProviderCatalogFixture.seedShared()
        let ai = ScriptedAIService()
        let center = center(ai)
        let (writes, tower) = FakeChatTower.writes(pool)
        func open() -> WatchmanChat {
            WatchmanChat(targetID: 4, conversationID: 1, dbPool: pool, center: center, writes: writes,
                         decide: { _, _ in nil }, lockHeld: { _ in false })
        }
        var first: WatchmanChat? = open()
        first?.appeared()
        let held = TowerHold(tower)
        // A failed check below returns; the held write must not keep the pick (and the suite) waiting.
        defer { held.release() }
        let pill = try XCTUnwrap(first?.modelPick)
        let picking = Task { await pill.pick(.init(label: "", pick: .provider("codex"))) }
        _ = await eventually { pill.storing }
        first?.disappeared()
        first = nil

        let reopened = open()
        reopened.appeared()
        guard reopened.modelPick === pill else {
            XCTFail("the reopened chat lost the engine's pill: a second pick would wait on the held one")
            return
        }
        XCTAssertTrue(reopened.engine.spec.holdsTurns())
        XCTAssertFalse(reopened.engine.send("On the old pick?"))
        await reopened.modelPick.pick(.init(label: "", pick: .provider("claude")))

        held.release()
        await picking.value
        // The chat's writes go out one by one, so the held write may not have reached the tower before the release.
        XCTAssertEqual(tower.calls(.chatSetModel).count, 1, "no second pick overlaps")
        XCTAssertEqual(reopened.modelPick.pick.provider, "codex")
        try assertToolsAndNoPick(try await start(reopened, ai, "And now?"), "after the reopen")
        await finish(reopened, ai)
        reopened.disappeared()
    }

    /// A chat pinned to a provider shows that provider's attachment controls even while a reply routed elsewhere
    /// still runs: the next turn runs on the pin.
    func testAPinnedPickOutranksTheRunningRoute() async throws {
        ProviderCatalogFixture.seedShared()
        let ai = ScriptedAIService()
        let chat = chat(ai)
        _ = try await start(chat, ai, "How is the goal going?")
        ai.emit(.routing(provider: "claude", model: "claude-opus", metadata: nil))
        _ = await eventually { chat.engine.routedProvider == "claude" }
        XCTAssertEqual(chat.engine.nextTurnProvider, "claude", "Auto follows the route")

        await chat.modelPick.pick(.init(label: "", pick: .provider("codex")))
        XCTAssertEqual(chat.engine.nextTurnProvider, "codex")
        XCTAssertNotNil(AIModelCatalog.shared.capabilities(for: chat.engine.nextTurnProvider).pdfUnavailableReason)
        await finish(chat, ai)
    }
}

/// Holds `chat.set_model` until `open()`, then refuses it; every other command goes to the fake tower.
private final class RefusedPickTower: TowerSending, @unchecked Sendable {
    private let inner: FakeChatTower
    private let lock = NSLock()
    private var opened = false
    private var waiters: [CheckedContinuation<Void, Never>] = []

    init(_ inner: FakeChatTower) {
        self.inner = inner
    }

    func open() {
        let waiting = lock.withLock { () -> [CheckedContinuation<Void, Never>] in
            opened = true
            defer { waiters = [] }
            return waiters
        }
        waiting.forEach { $0.resume() }
    }

    func act<Resp: Decodable & Sendable, Params: Encodable & Sendable>(
        _ command: TowerCommand,
        key: String,
        params: (String) -> Params
    ) async -> TowerActOutcome<Resp> {
        guard command == .chatSetModel else { return await inner.act(command, key: key, params: params) }
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            let now = lock.withLock { () -> Bool in
                guard !opened else { return true }
                waiters.append(continuation)
                return false
            }
            if now { continuation.resume() }
        }
        return .refused(WatchtowerInterface.Refusal(code: .unsupported, sentence: "The tower is busy."))
    }
}
