import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

@MainActor
final class TargetBriefCenterTests: XCTestCase {
    private func makeTarget(_ manager: DatabaseManager, text: String = "ship feature") throws -> Target {
        let id = try manager.dbPool.write { db in
            try TargetQueries.create(db, text: text,
                                     periodStart: "2026-08-01", periodEnd: "2026-08-31")
        }
        return try XCTUnwrap(manager.dbPool.read { db in try TargetQueries.fetchByID(db, id: id) })
    }

    private func makeCenter(manager: DatabaseManager, mock: MockClaudeService) -> TargetBriefCenter {
        makeCenter(manager: manager) { _ in mock }
    }

    /// Per-target services: two briefs that must be told apart need two
    /// distinct mocks — one shared mock's accumulated `prompts` cannot
    /// distinguish "A then B" from "B twice".
    private func makeCenter(
        manager: DatabaseManager,
        serviceFor: @escaping (Target) -> MockClaudeService
    ) -> TargetBriefCenter {
        makeCenter { target in self.makeChatVM(manager, target: target, service: serviceFor(target)) }
    }

    /// A center whose factory hands out VMs the test holds itself — the
    /// production factory likewise returns the container's live VM, the one
    /// the owner may already be typing into while a brief is queued.
    private func makeCenter(chatVMFor: @escaping (Target) throws -> TargetChatViewModel?) -> TargetBriefCenter {
        let center = TargetBriefCenter()
        center.makeChatVM = chatVMFor
        center.watchPause = { await Task.yield() }  // no clock in the watcher's loop
        return center
    }

    private func makeChatVM(
        _ manager: DatabaseManager, target: Target, service: any AIServiceProtocol, engines: EmbeddedChatCenter? = nil
    ) -> TargetChatViewModel? {
        guard let conversationID = try? manager.dbPool.write({ db in
            try ChatConversationQueries.create(
                db, title: "Task", contextType: "target", contextID: String(target.id)
            ).id
        }) else { return nil }
        return TargetChatViewModel(
            target: target,
            viewModel: TargetsViewModel(dbManager: manager, tower: manager.fakeTower),
            dbManager: manager,
            conversationID: conversationID,
            aiService: service,
            center: engines
        )
    }

    /// Waits until `condition` holds, re-checked once per main-actor turn
    /// (`untilTurn`): a streamed reply's text is plain (observation-ignored)
    /// state, so a turn is the event. No clock, no deadline; `label` names
    /// the wait for a reader of a hang.
    private func waitUntil(_ label: String, _ condition: @MainActor () -> Bool) async {
        await untilTurn(condition)
    }

    /// The VM a just-started brief runs on, once the center resolved it
    /// (a target's first chat tab is written on first use, board #670).
    private func startedVM(_ center: TargetBriefCenter, for targetID: Int) async throws -> TargetChatViewModel {
        await waitUntil("the brief's chat") { center.adoptVM(for: targetID) != nil }
        return try XCTUnwrap(center.adoptVM(for: targetID))
    }

    // Sync helper: inside async test methods GRDB's async read overload would
    // win inside an autoclosure; a sync func pins the sync overload.
    private func fetchTarget(_ manager: DatabaseManager, id: Int) throws -> Target? {
        try manager.dbPool.read { db in try TargetQueries.fetchByID(db, id: id) }
    }

    private func deleteTarget(_ manager: DatabaseManager, id: Int) throws {
        try manager.dbPool.write { db in try TargetQueries.delete(db, id: id) }
    }

    private func hasConversation(_ manager: DatabaseManager, targetID: Int) throws -> Bool {
        try manager.dbPool.read { db in
            try ChatConversationQueries.fetchByContext(db, type: "target", id: String(targetID)) != nil
        }
    }

    private func fetchPersistedMessages(_ manager: DatabaseManager, targetID: Int) throws -> [ChatMessageRecord] {
        try manager.dbPool.read { db in
            guard let conv = try ChatConversationQueries.fetchByContext(
                db, type: "target", id: String(targetID)
            ) else { return [] }
            return try ChatMessageQueries.fetchByConversation(db, conversationID: conv.id)
        }
    }

    /// The house "started → navigated away → came back" contract: the run
    /// lives on the center, not on any view — no view ever held the VM here,
    /// yet the run streams to completion, the message rides the VM's normal
    /// persistence path, and the center releases to idle.
    func testBriefSurvivesWithNoViewAndReleasesToIdle() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let mock = MockClaudeService(events: [.sessionID("s1"), .text("On it — decomposing."), .done])
        let center = makeCenter(manager: manager, mock: mock)

        center.startBrief(target: target, text: "Ship feature\n\nWalk the transcripts and break it down.")

        XCTAssertEqual(center.phase, .briefing(targetID: target.id))
        let chatVM = try await startedVM(center, for: target.id)
        XCTAssertEqual(chatVM.engine.ownSends, 0, "the app sends the brief, the reader pressed nothing")
        // The detail view for this target adopts the center's VM …
        XCTAssertNotNil(center.adoptVM(for: target.id))
        // … while any other target gets nil (fresh VM as today).
        XCTAssertNil(center.adoptVM(for: target.id + 999))

        await center.task?.value

        XCTAssertEqual(center.phase, .idle)
        // Released after completion — a detail view opened now rebuilds from
        // the persisted conversation instead.
        XCTAssertNil(center.adoptVM(for: target.id))

        // The composer text was sent as the first owner message through the
        // VM's normal send path, and the reply persisted alongside it.
        XCTAssertEqual(mock.prompts.count, 1)
        XCTAssertEqual(mock.prompts[0], "Ship feature\n\nWalk the transcripts and break it down.")
        let persisted = try fetchPersistedMessages(manager, targetID: target.id)
        XCTAssertEqual(persisted.filter { $0.role == "user" }.count, 1)
        XCTAssertEqual(persisted.first { $0.role == "user" }?.text,
                       "Ship feature\n\nWalk the transcripts and break it down.")
        XCTAssertEqual(persisted.filter { $0.role == "assistant" }.count, 1)
    }

    /// An adopted VM stays alive with the adopting view: adoption returns the
    /// SAME instance for repeated calls while the run is held, so a view and
    /// the center never race one conversation with two VMs.
    func testAdoptionReturnsTheSameInstanceWhileHeld() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let mock = MockClaudeService(events: [.sessionID("s1"), .text("ok"), .done])
        let center = makeCenter(manager: manager, mock: mock)

        center.startBrief(target: target, text: "brief text")
        _ = try await startedVM(center, for: target.id)
        let first = center.adoptVM(for: target.id)
        let second = center.adoptVM(for: target.id)
        XCTAssertNotNil(first)
        XCTAssertTrue(first === second)

        await center.task?.value
        // The adopted instance survives the center's release (the view holds it).
        XCTAssertNotNil(first)
        XCTAssertEqual(center.phase, .idle)
    }

    func testStreamFailureLandsInFailed() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        struct Boom: Error, LocalizedError {
            var errorDescription: String? { "CLI unavailable" }
        }
        let mock = MockClaudeService(error: Boom())
        let center = makeCenter(manager: manager, mock: mock)

        center.startBrief(target: target, text: "brief text")
        await center.task?.value

        // Failed carries the target id so the detail view can show the
        // failure banner for exactly this target; it is NOT auto-cleared.
        XCTAssertEqual(center.phase, .failed(targetID: target.id, message: "CLI unavailable"))
        XCTAssertNil(center.adoptVM(for: target.id))
        // The instruction survives as a persisted chat message (spec §7) —
        // the owner re-asks in the chat.
        let persisted = try fetchPersistedMessages(manager, targetID: target.id)
        XCTAssertEqual(persisted.filter { $0.role == "user" }.map(\.text), ["brief text"])
    }

    /// THE queue guard (owner decision 16): a second Brainstorm queues
    /// behind the first instead of superseding it. Two targets and two
    /// DISTINCT mocks — a shared mock's accumulated `prompts` could not tell
    /// "A then B" from "B twice". A streams a complete execute-mode directive
    /// and then parks on a test-controlled gate, so the assertions below see a
    /// genuinely in-flight first brief.
    func testSecondBriefQueuesBehindTheFirstAndBothComplete() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let targetA = try makeTarget(manager, text: "target A")
        let targetB = try makeTarget(manager, text: "target B")
        let execBlock = """
        Working on it.
        ```watchtower-action
        { "type": "add_sub_item", "text": "decomposed step", "mode": "execute", "reason": "directive" }
        ```
        """
        let mockA = MockClaudeService(events: [.sessionID("a1"), .text(execBlock)], thenAwaitsRelease: true)
        let mockB = MockClaudeService(events: [.sessionID("b1"), .text("B reply"), .done])
        let center = makeCenter(manager: manager) { $0.id == targetA.id ? mockA : mockB }

        center.startBrief(target: targetA, text: "brief A")
        let vmA = try await startedVM(center, for: targetA.id)
        await waitUntil("A's action block to arrive") {
            vmA.messages.last?.text.contains("watchtower-action") ?? false
        }

        center.startBrief(target: targetB, text: "brief B")

        // A keeps streaming — the whole point of the queue.
        XCTAssertTrue(vmA.isStreaming, "the second brief cancelled the first")
        XCTAssertEqual(center.phase(for: targetA.id), .briefing(targetID: targetA.id))
        XCTAssertEqual(center.phase(for: targetB.id), .queued(targetID: targetB.id))
        // … and B has NOT started: no prompt sent, no VM built, nothing
        // persisted. This is the assertion a one-target fixture cannot make.
        XCTAssertTrue(mockB.prompts.isEmpty, "B started while A was still streaming")
        XCTAssertNil(center.adoptVM(for: targetB.id))
        XCTAssertTrue(try fetchPersistedMessages(manager, targetID: targetB.id).isEmpty)

        // Release A: its execute directive must actually apply — the payload
        // the supersede destroyed.
        mockA.release()
        await waitUntil("A to finish") { center.phase(for: targetA.id) == .idle }

        let afterA = try XCTUnwrap(fetchTarget(manager, id: targetA.id))
        XCTAssertTrue(afterA.decodedSubItems.contains { $0.text == "decomposed step" },
                      "A's execute-mode directive never applied")
        XCTAssertEqual(mockA.prompts, ["brief A"])
        let persistedA = try fetchPersistedMessages(manager, targetID: targetA.id)
        XCTAssertEqual(persistedA.filter { $0.role == "user" }.map(\.text), ["brief A"])
        XCTAssertEqual(persistedA.filter { $0.role == "assistant" }.count, 1)

        // Only then does B run, exactly once.
        await mockB.untilCalls(1)
        await waitUntil("B to finish") { center.phase(for: targetB.id) == .idle }
        XCTAssertEqual(mockB.prompts, ["brief B"])
        let persistedB = try fetchPersistedMessages(manager, targetID: targetB.id)
        XCTAssertEqual(persistedB.filter { $0.role == "user" }.map(\.text), ["brief B"])
        XCTAssertEqual(persistedB.filter { $0.role == "assistant" }.count, 1)
        XCTAssertEqual(center.phase, .idle)
    }

    /// A failed brief is per target and never blocks the jobs behind it: A
    /// fails, B still runs to completion, and A's failure is still on screen
    /// afterwards (until it is dismissed).
    func testFailedBriefKeepsItsBannerAndDoesNotBlockTheQueue() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let targetA = try makeTarget(manager, text: "target A")
        let targetB = try makeTarget(manager, text: "target B")
        struct Boom: Error, LocalizedError {
            var errorDescription: String? { "CLI unavailable" }
        }
        let mockA = MockClaudeService(error: Boom())
        let mockB = MockClaudeService(events: [.sessionID("b1"), .text("B reply"), .done])
        let center = makeCenter(manager: manager) { $0.id == targetA.id ? mockA : mockB }

        center.startBrief(target: targetA, text: "brief A")
        center.startBrief(target: targetB, text: "brief B")
        XCTAssertEqual(center.phase(for: targetB.id), .queued(targetID: targetB.id))

        await waitUntil("A to fail") {
            center.phase(for: targetA.id) == .failed(targetID: targetA.id, message: "CLI unavailable")
        }
        await mockB.untilCalls(1)
        await waitUntil("B to finish") { center.phase(for: targetB.id) == .idle }

        XCTAssertEqual(mockB.prompts, ["brief B"])
        let persistedB = try fetchPersistedMessages(manager, targetID: targetB.id)
        XCTAssertEqual(persistedB.filter { $0.role == "assistant" }.count, 1)
        // A's banner is still up after B came and went.
        XCTAssertEqual(center.phase(for: targetA.id),
                       .failed(targetID: targetA.id, message: "CLI unavailable"))

        center.dismissFailure(targetID: targetA.id)
        XCTAssertEqual(center.phase(for: targetA.id), .idle)
        XCTAssertEqual(center.phase, .idle)
    }

    /// A failure is per target: B's failed brief must not reach into A's
    /// running one (the second half of the single-slot bug — a failure for
    /// another target used to cancel it). B fails for real, its chat could
    /// not be opened, before A starts.
    func testAnotherTargetsFailureLeavesTheRunningBriefAlone() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let targetA = try makeTarget(manager, text: "target A")
        let targetB = try makeTarget(manager, text: "target B")
        let mockA = MockClaudeService(events: [.sessionID("a1"), .text("working on it")],
                                      thenAwaitsRelease: true)
        let center = makeCenter { target in
            if target.id == targetB.id { throw BriefFailure(message: "Couldn't start the brief") }
            return self.makeChatVM(manager, target: target, service: mockA)
        }

        center.startBrief(target: targetB, text: "brief B")
        await center.task?.value
        center.startBrief(target: targetA, text: "brief A")
        let vmA = try await startedVM(center, for: targetA.id)
        await waitUntil("A's text to arrive") {
            vmA.messages.last?.text.contains("working on it") ?? false
        }

        XCTAssertTrue(vmA.isStreaming, "another target's failure cancelled the running brief")
        XCTAssertEqual(center.phase(for: targetA.id), .briefing(targetID: targetA.id))
        XCTAssertEqual(center.phase(for: targetB.id),
                       .failed(targetID: targetB.id, message: "Couldn't start the brief"))

        mockA.release()
        await waitUntil("A to finish") { center.phase(for: targetA.id) == .idle }
        let persistedA = try fetchPersistedMessages(manager, targetID: targetA.id)
        XCTAssertEqual(persistedA.filter { $0.role == "assistant" }.count, 1)
        // B's failure is untouched by A completing.
        XCTAssertEqual(center.phase(for: targetB.id),
                       .failed(targetID: targetB.id, message: "Couldn't start the brief"))
    }

    /// An EXPLICIT cancel (the only cancel the spec sanctions — the owner
    /// closing the chat mid-run) must produce NO writes: no auto-applied
    /// action, even for an execute block that fully streamed before the
    /// cancel, no action cards, no duplicate assistant persist and no system
    /// message. Inherited from the retired supersede test, which pinned the
    /// same absence on a cancel the center no longer performs.
    func testExplicitCancelWritesNothing() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, text: "target A")
        let execBlock = """
        Working on it.
        ```watchtower-action
        { "type": "add_sub_item", "text": "sneaky step", "mode": "execute", "reason": "directive" }
        ```
        """
        let mock = MockClaudeService(events: [.sessionID("s1"), .text(execBlock)], thenHangs: true)
        let center = makeCenter(manager: manager, mock: mock)

        center.startBrief(target: target, text: "brief A")
        let vm = try await startedVM(center, for: target.id)
        // Wait until the action block has actually arrived, so the cancel
        // below interrupts a run that HAS a parseable directive.
        await waitUntil("the action block to arrive") {
            vm.messages.last?.text.contains("watchtower-action") ?? false
        }
        XCTAssertTrue(vm.isStreaming)

        vm.cancelStream()
        await vm.engine.finished()
        XCTAssertFalse(vm.isStreaming)

        // Let the cancelled run play out to its end — the center's job task
        // (watch, settle, drain) — then assert it wrote NOTHING:
        await center.task?.value
        let after = try XCTUnwrap(fetchTarget(manager, id: target.id))
        XCTAssertFalse(after.decodedSubItems.contains { $0.text == "sneaky step" },
                       "cancelled run auto-applied an action after cancel")
        XCTAssertTrue(vm.actionCards.isEmpty, "cancelled run surfaced action cards")
        let persisted = try fetchPersistedMessages(manager, targetID: target.id)
        XCTAssertLessThanOrEqual(persisted.filter { $0.role == "assistant" }.count, 1,
                                 "partial assistant text persisted twice")
        XCTAssertFalse(persisted.contains { $0.role == "system" },
                       "cancelled run persisted a summary/failure message")

        // The center's watcher sees the stream end and releases the slot.
        await center.task?.value
        XCTAssertEqual(center.phase(for: target.id), .idle)
    }

    /// Failures are per target and stay visible until dismissed (owner
    /// decision 16, the `MeetingRecorderCenter` precedent): starting a brief
    /// for B does NOT clear A's failure banner.
    func testStartingAnotherBriefKeepsTheEarlierFailureVisible() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let targetA = try makeTarget(manager, text: "target A")
        let targetB = try makeTarget(manager, text: "target B")
        struct Boom: Error, LocalizedError {
            var errorDescription: String? { "CLI unavailable" }
        }
        let mockA = MockClaudeService(error: Boom())
        let mockB = MockClaudeService(events: [.sessionID("s2"), .text("ok"), .done])
        let center = makeCenter(manager: manager) { $0.id == targetA.id ? mockA : mockB }

        center.startBrief(target: targetA, text: "brief A")
        await waitUntil("A to fail") {
            center.phase(for: targetA.id) == .failed(targetID: targetA.id, message: "CLI unavailable")
        }

        center.startBrief(target: targetB, text: "brief B")
        XCTAssertEqual(center.phase(for: targetB.id), .briefing(targetID: targetB.id))
        // A's failure survives B's whole run — only an explicit dismissal
        // clears it.
        XCTAssertEqual(center.phase(for: targetA.id),
                       .failed(targetID: targetA.id, message: "CLI unavailable"))

        await waitUntil("B to finish") { center.phase(for: targetB.id) == .idle }
        XCTAssertEqual(center.phase(for: targetA.id),
                       .failed(targetID: targetA.id, message: "CLI unavailable"))
        // The head projection surfaces that lingering failure.
        XCTAssertEqual(center.phase, .failed(targetID: targetA.id, message: "CLI unavailable"))

        center.dismissFailure(targetID: targetA.id)
        XCTAssertEqual(center.phase, .idle)
    }

    /// Degenerate-but-valid input: no factory wired (DB never opened) fails
    /// cleanly instead of crashing or silently idling.
    func testMissingFactoryFailsCleanly() throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let center = TargetBriefCenter()

        center.startBrief(target: target, text: "brief text")

        XCTAssertEqual(center.phase, .failed(targetID: target.id, message: "Database not available"))
        XCTAssertNil(center.adoptVM(for: target.id))
    }

    /// The owner can reach a QUEUED target's live chat and start their own
    /// turn there. When the brief falls due on that busy VM, `send()` would
    /// no-op and the watcher would take the owner's run for the brief's — the
    /// brief must fail visibly instead, and never reach the model.
    func testBriefDueOnABusyChatFailsVisibly() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let targetA = try makeTarget(manager, text: "target A")
        let targetB = try makeTarget(manager, text: "target B")
        let mockA = MockClaudeService(events: [.sessionID("a1"), .text("A working")], thenAwaitsRelease: true)
        let mockB = MockClaudeService(events: [.sessionID("b1"), .text("owner reply")], thenAwaitsRelease: true)
        let vmB = try XCTUnwrap(makeChatVM(manager, target: targetB, service: mockB))
        let center = makeCenter { target in
            target.id == targetA.id ? self.makeChatVM(manager, target: target, service: mockA) : vmB
        }

        center.startBrief(target: targetA, text: "brief A")
        center.startBrief(target: targetB, text: "brief B")
        XCTAssertEqual(center.phase(for: targetB.id), .queued(targetID: targetB.id))

        // The owner, landed on B's chat, starts a turn of their own.
        vmB.inputText = "owner message"
        vmB.send()
        XCTAssertTrue(vmB.isStreaming)

        mockA.release()
        let busy = "The chat was busy when this brief was due — the brief is back in the message box; "
            + "send it from there."
        await waitUntil("B to fail on the busy chat") {
            center.phase(for: targetB.id) == .failed(targetID: targetB.id, message: busy)
        }
        // The owner's own run finishes; B's failure must outlive it.
        mockB.release()
        await waitUntil("the owner's run to end") { !vmB.isStreaming }
        XCTAssertEqual(center.phase(for: targetB.id), .failed(targetID: targetB.id, message: busy))
        XCTAssertEqual(mockB.prompts, ["owner message"])
        XCTAssertFalse(mockB.prompts.contains("brief B"), "the brief reached the model through the busy chat")
        XCTAssertEqual(vmB.inputText, "brief B", "the unsent brief must wait in the composer")
    }

    /// An unsent owner draft in a queued target's chat survives the brief:
    /// the brief is still sent exactly once, and the draft is back in the
    /// input afterwards.
    func testBriefKeepsTheOwnersUnsentDraft() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let targetA = try makeTarget(manager, text: "target A")
        let targetB = try makeTarget(manager, text: "target B")
        let mockA = MockClaudeService(events: [.sessionID("a1"), .text("A working")], thenAwaitsRelease: true)
        let mockB = MockClaudeService(events: [.sessionID("b1"), .text("B reply"), .done])
        let vmB = try XCTUnwrap(makeChatVM(manager, target: targetB, service: mockB))
        let center = makeCenter { target in
            target.id == targetA.id ? self.makeChatVM(manager, target: target, service: mockA) : vmB
        }

        center.startBrief(target: targetA, text: "brief A")
        center.startBrief(target: targetB, text: "brief B")
        vmB.inputText = "half-typed draft"

        mockA.release()
        await mockB.untilCalls(1)  // B started
        XCTAssertEqual(vmB.inputText, "half-typed draft", "the brief overwrote the owner's draft")
        await waitUntil("B to finish") { center.phase(for: targetB.id) == .idle }

        XCTAssertEqual(mockB.prompts, ["brief B"])
        let persistedB = try fetchPersistedMessages(manager, targetID: targetB.id)
        XCTAssertEqual(persistedB.filter { $0.role == "user" }.map(\.text), ["brief B"])
        XCTAssertEqual(vmB.inputText, "half-typed draft")
    }

    /// Degenerate-but-valid input: a brief `send()` refuses (blank text)
    /// must not pass for a finished one.
    func testBriefThatCannotBeSentFailsVisibly() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let mock = MockClaudeService(events: [.sessionID("s1"), .text("ok"), .done])
        let center = makeCenter(manager: manager, mock: mock)

        center.startBrief(target: target, text: "  \n ")
        await center.task?.value

        XCTAssertEqual(center.phase(for: target.id),
                       .failed(targetID: target.id, message: "The brief could not be sent — re-ask here."))
        XCTAssertTrue(mock.prompts.isEmpty)
        XCTAssertNil(center.adoptVM(for: target.id))
    }

    /// A brief whose owner row cannot be written never starts: it fails
    /// visibly and its text lands in the chat's composer after the owner's
    /// own draft, ready to re-send.
    func testABriefThatFailsToSendGoesBackIntoTheComposer() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let mock = MockClaudeService(events: [.sessionID("s1"), .text("ok"), .done])
        let chatVM = try XCTUnwrap(makeChatVM(manager, target: target, service: mock))
        let center = makeCenter { _ in chatVM }
        try await manager.dbPool.write { db in
            try db.execute(sql: """
                CREATE TRIGGER fail_owner_row BEFORE INSERT ON chat_messages
                BEGIN SELECT RAISE(ABORT, 'disk full'); END
                """)
        }
        chatVM.inputText = "half-typed draft"

        center.startBrief(target: target, text: "brief text")
        await center.task?.value

        guard case .failed(_, let message) = center.phase(for: target.id) else {
            return XCTFail("expected .failed, got \(center.phase(for: target.id))")
        }
        XCTAssertTrue(message.hasSuffix("the brief is back in the message box; send it from there."), message)
        XCTAssertTrue(mock.prompts.isEmpty)
        XCTAssertEqual(chatVM.inputText, "half-typed draft\n\nbrief text")
    }

    /// The owner explicitly cancelling the running brief frees the slot: the
    /// brief queued behind it starts and completes.
    func testExplicitCancelOfTheRunningBriefStartsTheQueuedOne() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let targetA = try makeTarget(manager, text: "target A")
        let targetB = try makeTarget(manager, text: "target B")
        let mockA = MockClaudeService(events: [.sessionID("a1"), .text("A working")], thenHangs: true)
        let mockB = MockClaudeService(events: [.sessionID("b1"), .text("B reply"), .done])
        let center = makeCenter(manager: manager) { $0.id == targetA.id ? mockA : mockB }

        center.startBrief(target: targetA, text: "brief A")
        let vmA = try await startedVM(center, for: targetA.id)
        center.startBrief(target: targetB, text: "brief B")
        await waitUntil("A's text to arrive") { vmA.messages.last?.text.contains("A working") ?? false }
        XCTAssertTrue(mockB.prompts.isEmpty)

        vmA.cancelStream()

        await mockB.untilCalls(1)
        await waitUntil("B to finish") { center.phase(for: targetB.id) == .idle }
        XCTAssertEqual(center.phase(for: targetA.id), .idle)
        XCTAssertEqual(mockB.prompts, ["brief B"])
        let persistedB = try fetchPersistedMessages(manager, targetID: targetB.id)
        XCTAssertEqual(persistedB.filter { $0.role == "assistant" }.count, 1)
        XCTAssertEqual(center.phase, .idle)
    }

    /// A cancelled completion watcher still settles its job and drains, so
    /// the queue behind it can never be stranded with the slot held — and it
    /// stops its own stream first, so "one at a time" holds: B must not start
    /// while A still streams unobserved.
    func testCancelledWatcherDoesNotStrandTheQueue() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let targetA = try makeTarget(manager, text: "target A")
        let targetB = try makeTarget(manager, text: "target B")
        let mockA = MockClaudeService(events: [.sessionID("a1"), .text("A working")], thenAwaitsRelease: true)
        let mockB = MockClaudeService(events: [.sessionID("b1"), .text("B reply"), .done])
        var vmA: TargetChatViewModel?
        var aStreamingWhenBStarted = true
        let center = makeCenter { target in
            if target.id == targetA.id { return self.makeChatVM(manager, target: target, service: mockA) }
            aStreamingWhenBStarted = vmA?.isStreaming ?? true
            return self.makeChatVM(manager, target: target, service: mockB)
        }
        defer { mockA.release() }

        center.startBrief(target: targetA, text: "brief A")
        vmA = try await startedVM(center, for: targetA.id)
        center.startBrief(target: targetB, text: "brief B")
        XCTAssertEqual(vmA?.isStreaming, true)
        let watcherA = try XCTUnwrap(center.task)
        watcherA.cancel()
        await watcherA.value

        XCTAssertEqual(vmA?.isStreaming, false, "the cancelled watcher left A streaming")
        XCTAssertFalse(aStreamingWhenBStarted, "B started while A was still streaming")
        await mockB.untilCalls(1)
        await waitUntil("B to finish") { center.phase(for: targetB.id) == .idle }
        XCTAssertEqual(mockB.prompts, ["brief B"])
    }

    /// A target deleted while its brief waits must never get the brief: no
    /// conversation is minted for the dead id and no model call is made. The
    /// row delete alone (no `drop`) must be enough — the drain re-checks.
    func testBriefForATargetDeletedWhileQueuedNeverRuns() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let targetA = try makeTarget(manager, text: "target A")
        let targetB = try makeTarget(manager, text: "target B")
        let mockA = MockClaudeService(events: [.sessionID("a1"), .text("A working")], thenAwaitsRelease: true)
        let mockB = MockClaudeService(events: [.sessionID("b1"), .text("B reply"), .done])
        let center = makeCenter(manager: manager) { $0.id == targetA.id ? mockA : mockB }
        center.targetExists = { id in (try? self.fetchTarget(manager, id: id)) != nil }

        center.startBrief(target: targetA, text: "brief A")
        center.startBrief(target: targetB, text: "brief B")
        XCTAssertEqual(center.phase(for: targetB.id), .queued(targetID: targetB.id))
        try deleteTarget(manager, id: targetB.id)

        mockA.release()
        await waitUntil("A to finish") { center.phase(for: targetA.id) == .idle }
        await waitUntil("B's job to go") { center.phase(for: targetB.id) == .idle }

        XCTAssertTrue(mockB.prompts.isEmpty, "the deleted target's brief reached the model")
        XCTAssertFalse(try hasConversation(manager, targetID: targetB.id),
                       "a conversation was minted for the deleted target")
        XCTAssertEqual(center.phase, .idle)
    }

    /// The delete paths' half: `drop(targetID:)` forgets a target's queued
    /// job (B) and a target's failed one (C), and nothing of any other
    /// target's. (One target no longer holds both: asking again replaces
    /// its own failure.)
    func testDropForgetsTheTargetsQueuedAndFailedBriefsOnly() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let targetA = try makeTarget(manager, text: "target A")
        let targetB = try makeTarget(manager, text: "target B")
        let targetC = try makeTarget(manager, text: "target C")
        let mockA = MockClaudeService(events: [.sessionID("a1"), .text("A working")], thenAwaitsRelease: true)
        let mockB = MockClaudeService(events: [.sessionID("b1"), .text("B reply"), .done])
        let center = makeCenter { target in
            if target.id == targetC.id { throw BriefFailure(message: "Couldn't start the brief") }
            return self.makeChatVM(manager, target: target, service: target.id == targetA.id ? mockA : mockB)
        }

        center.startBrief(target: targetC, text: "brief C")
        await center.task?.value
        XCTAssertEqual(center.phase(for: targetC.id),
                       .failed(targetID: targetC.id, message: "Couldn't start the brief"))
        center.startBrief(target: targetA, text: "brief A")
        center.startBrief(target: targetB, text: "brief B")
        XCTAssertEqual(center.phase(for: targetB.id), .queued(targetID: targetB.id))

        center.drop(targetID: targetB.id)
        center.drop(targetID: targetC.id)
        XCTAssertEqual(center.phase(for: targetB.id), .idle, "B's queued job survived the drop")
        XCTAssertEqual(center.phase(for: targetC.id), .idle, "C's failed job survived the drop")
        // Dropping a target whose brief is streaming leaves that run alone.
        center.drop(targetID: targetA.id)
        XCTAssertEqual(center.phase(for: targetA.id), .briefing(targetID: targetA.id))

        mockA.release()
        await waitUntil("A to finish") { center.phase(for: targetA.id) == .idle }
        XCTAssertTrue(mockB.prompts.isEmpty, "a dropped brief still ran")
        XCTAssertFalse(try hasConversation(manager, targetID: targetB.id))
        XCTAssertEqual(center.phase, .idle)
    }

    /// The brief runs on the container's LIVE VM, which may carry an error
    /// from an earlier owner turn; a brief that then succeeds must not be
    /// reported as failed with that stale message.
    func testAnEarlierFailedOwnerTurnDoesNotFailALaterBrief() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let targetA = try makeTarget(manager, text: "target A")
        let targetB = try makeTarget(manager, text: "target B")
        struct Boom: Error, LocalizedError {
            var errorDescription: String? { "owner turn failed" }
        }
        let mockA = MockClaudeService(events: [.sessionID("a1"), .text("A working")], thenAwaitsRelease: true)
        let serviceB = FailsFirstService(
            failing: MockClaudeService(error: Boom()),
            succeeding: MockClaudeService(events: [.sessionID("b1"), .text("B reply"), .done])
        )
        let vmB = try XCTUnwrap(makeChatVM(manager, target: targetB, service: serviceB))
        let center = makeCenter { target in
            target.id == targetA.id ? self.makeChatVM(manager, target: target, service: mockA) : vmB
        }

        center.startBrief(target: targetA, text: "brief A")
        center.startBrief(target: targetB, text: "brief B")
        // The owner, landed on B's chat, sends a turn of their own that fails.
        vmB.inputText = "owner message"
        vmB.send()
        await waitUntil("the owner's turn to fail") { !vmB.isStreaming && vmB.errorMessage != nil }

        mockA.release()
        await waitUntil("B's brief to finish") {
            !serviceB.succeeding.prompts.isEmpty && center.phase(for: targetB.id) != .queued(targetID: targetB.id)
                && center.phase(for: targetB.id) != .briefing(targetID: targetB.id)
        }
        // The brief replays the chat so far (no session is resumed, #604 G11).
        XCTAssertEqual(serviceB.succeeding.prompts.count, 1)
        XCTAssertTrue(serviceB.succeeding.prompts.first?.hasSuffix("brief B") == true, "\(serviceB.succeeding.prompts)")
        XCTAssertEqual(center.phase(for: targetB.id), .idle, "a stale owner-turn error failed the brief")
    }

    /// A brief streaming for target A with the owner's message waiting behind it, and B's brief queued after it.
    private func briefWithOwnerMessageWaiting(
        _ manager: DatabaseManager, service: ScriptedAIService, other: MockClaudeService
    ) async throws -> (center: TargetBriefCenter, chat: TargetChatViewModel, targetA: Target, targetB: Target) {
        let targetA = try makeTarget(manager, text: "target A")
        let targetB = try makeTarget(manager, text: "target B")
        let chat = try XCTUnwrap(makeChatVM(manager, target: targetA, service: service))
        let center = makeCenter { target in
            target.id == targetA.id ? chat : self.makeChatVM(manager, target: target, service: other)
        }
        center.startBrief(target: targetA, text: "brief A")
        await service.untilCalls(1)
        await chat.engine.started()
        center.startBrief(target: targetB, text: "brief B")
        chat.inputText = "owner message"
        chat.send()
        XCTAssertEqual(chat.engine.waiting.map(\.typed), ["owner message"])
        return (center, chat, targetA, targetB)
    }

    /// The owner's message that waited behind the brief starts in the same pass the brief ends in: the brief's job is
    /// over all the same, and the next task's brief goes.
    func testABriefSettlesWhenItsOwnTurnEndsNotTheOwnersNext() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let service = ScriptedAIService()
        let other = MockClaudeService(events: [.sessionID("b1"), .text("B reply"), .done])
        let run = try await briefWithOwnerMessageWaiting(manager, service: service, other: other)

        service.emit(.text("done"), .turnComplete("done"), .done)
        service.finish()
        await service.untilCalls(2)
        let settled = await metWithinTurns { run.center.phase(for: run.targetA.id) == .idle }
        XCTAssertTrue(settled, "the brief's job outlived the brief")
        XCTAssertTrue(run.chat.isStreaming, "the owner's own turn runs on")
        let drained = await metWithinTurns { !other.prompts.isEmpty }
        XCTAssertTrue(drained, "the next task's brief waits for the owner's turn")

        service.finish(call: 1)
        await waitUntil("the owner's turn to end") { !run.chat.isStreaming }
    }

    /// The watcher looks only after the owner's queued turn failed: the brief itself completed.
    func testTheOwnersQueuedTurnFailingDoesNotFailTheBrief() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let service = ScriptedAIService()
        let other = MockClaudeService(events: [.sessionID("b1"), .text("B reply"), .done])
        let run = try await briefWithOwnerMessageWaiting(manager, service: service, other: other)
        let pause = HeldPause()
        run.center.watchPause = { await pause.wait() }
        await waitUntil("the watcher to pause") { pause.isWaiting }

        service.emit(.text("done"), .turnComplete("done"), .done)
        service.finish()
        await service.untilCalls(2)
        await run.chat.engine.started()
        service.finish(call: 1, throwing: WatchtowerAIError.exitCode(1, "boom"))
        await waitUntil("the owner's turn to fail") { !run.chat.isStreaming }
        XCTAssertNotNil(run.chat.errorMessage)

        pause.open()
        await waitUntil("the brief to settle") { !run.center.isWorking(run.targetA.id) }
        XCTAssertEqual(run.center.phase(for: run.targetA.id), .idle, "the owner's failure failed the brief")
    }

    /// The brief ended before its watcher was cancelled: the turn that runs now is the owner's.
    func testCancellingTheWatcherAfterTheBriefEndedLeavesTheOwnersTurnAlone() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let service = ScriptedAIService()
        let other = MockClaudeService(events: [.sessionID("b1"), .text("B reply"), .done])
        let run = try await briefWithOwnerMessageWaiting(manager, service: service, other: other)
        let pause = HeldPause()
        run.center.watchPause = { await pause.wait() }
        await waitUntil("the watcher to pause") { pause.isWaiting }

        service.emit(.text("done"), .turnComplete("done"), .done)
        service.finish()
        await service.untilCalls(2)
        await run.chat.engine.started()
        let watcher = try XCTUnwrap(run.center.task)
        watcher.cancel()
        pause.open()
        await watcher.value

        XCTAssertEqual(run.center.phase(for: run.targetA.id), .idle)
        XCTAssertTrue(run.chat.isStreaming)
        XCTAssertTrue(service.emit(.text("still here"), call: 1))
        service.finish(call: 1)
        await waitUntil("the owner's turn to end") { !run.chat.isStreaming }
        let rows = try fetchPersistedMessages(manager, targetID: run.targetA.id)
        XCTAssertEqual(rows.last?.status, "complete", "the owner's turn was stopped")
    }

    /// A brief that waited for a stream slot and whose start is refused once it has one; `ownerMessage` waits behind it.
    private func refusedAfterWaitingForASlot(
        ownerMessage: String? = nil
    ) async throws -> (phase: TargetBriefCenter.Phase, field: String, error: String?, targetID: Int) {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let service = ScriptedAIService()
        let gate = EmbeddedStreamGate(limit: 1)
        let slot = UUID()
        XCTAssertTrue(gate.tryAcquire(slot))
        let engines = EmbeddedChatCenter(gate: gate) { spec, gate in
            EmbeddedChatEngine(
                spec: spec,
                store: DatabaseEmbeddedChatStore(dbPool: manager.dbPool, conversationID: spec.key.conversationID ?? 0),
                aiService: service, gate: gate)
        }
        let chat = try XCTUnwrap(makeChatVM(manager, target: target, service: service, engines: engines))
        let center = makeCenter { _ in chat }
        let pause = HeldPause()
        center.watchPause = { await pause.wait() }
        center.startBrief(target: target, text: "brief text")
        await waitUntil("the watcher to pause") { pause.isWaiting }
        XCTAssertTrue(chat.engine.isQueued)
        if let ownerMessage {
            chat.inputText = ownerMessage
            chat.send()
            XCTAssertEqual(chat.engine.waiting.map(\.typed), [ownerMessage])
        }
        chat.inputText = "half-typed draft"

        service.persistStartSessionError = ChatSessionError(turnID: nil, code: .internalError, message: "busy",
                                                            retryable: true, reason: "conversation_busy")
        gate.release(slot)
        pause.open()
        await center.task?.value
        XCTAssertEqual(service.calls.count, 1)
        return (center.phase(for: target.id), chat.inputText, chat.errorMessage, target.id)
    }

    /// The gate was full when the brief was sent: its refusal comes while the watcher runs, and is a failure still.
    func testABriefRefusedAfterWaitingForASlotFailsVisibly() async throws {
        let run = try await refusedAfterWaitingForASlot()
        let reason = try XCTUnwrap(run.error)
        XCTAssertEqual(run.phase, .failed(targetID: run.targetID, message: reason
            + " — the brief is back in the message box; send it from there."))
        XCTAssertEqual(run.field, "half-typed draft\n\nbrief text")
    }

    func testARefusedBriefGoesAfterTheOwnersWaitingMessageAndDraft() async throws {
        let run = try await refusedAfterWaitingForASlot(ownerMessage: "owner message")
        let reason = try XCTUnwrap(run.error)
        XCTAssertEqual(run.phase, .failed(targetID: run.targetID, message: reason
            + " — the brief is back in the message box; send it from there."))
        XCTAssertEqual(run.field, "owner message\nhalf-typed draft\n\nbrief text")
    }

    /// Dismissing one target's failure leaves another target's failure up.
    /// On an idle center it does nothing.
    func testDismissFailureClearsOnlyThatTarget() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let targetA = try makeTarget(manager, text: "target A")
        let targetB = try makeTarget(manager, text: "target B")
        let center = makeCenter { target in
            throw BriefFailure(message: target.id == targetA.id ? "A failed" : "B failed")
        }

        center.dismissFailure(targetID: targetA.id)  // no-op on idle
        XCTAssertEqual(center.phase, .idle)

        center.startBrief(target: targetA, text: "brief A")
        await center.task?.value
        center.startBrief(target: targetB, text: "brief B")
        await center.task?.value
        XCTAssertEqual(center.phase(for: targetA.id), .failed(targetID: targetA.id, message: "A failed"))

        center.dismissFailure(targetID: targetA.id)

        XCTAssertEqual(center.phase(for: targetA.id), .idle)
        XCTAssertEqual(center.phase(for: targetB.id), .failed(targetID: targetB.id, message: "B failed"))

        center.dismissFailure(targetID: targetB.id)
        XCTAssertEqual(center.phase, .idle)
    }

    // MARK: - Brainstorm (quiet start, part 3)

    /// D14, the center's half: a chat handed out for a retry whose Retry does
    /// not start fails the brief on its target. Nothing goes into the box
    /// (the message is in the chat already) and nothing is sent anew.
    func testARetryThatDoesNotStartFailsVisiblyAndFillsNoBox() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let next = try makeTarget(manager, text: "next target")
        let mock = MockClaudeService(events: [.sessionID("s1"), .text("ok"), .done])
        // A chat with nothing to retry: the state changed after it was chosen.
        let stale = try XCTUnwrap(makeChatVM(manager, target: target, service: mock))
        let center = makeCenter { self.makeChatVM(manager, target: $0, service: mock) }
        center.retryChat = { asked, _ in asked.id == target.id ? stale : nil }
        stale.inputText = "half-typed draft"

        center.startBrief(target: target, text: "brief text")
        center.startBrief(target: next, text: "next brief")
        await waitUntil("the queue to go on") { !mock.prompts.isEmpty && center.phase(for: next.id) == .idle }

        XCTAssertEqual(center.phase(for: target.id), .failed(
            targetID: target.id, message: "The brainstorm could not be retried. Press Brainstorm again."))
        XCTAssertEqual(stale.inputText, "half-typed draft")
        XCTAssertEqual(mock.prompts, ["next brief"])
        XCTAssertTrue(try fetchPersistedMessages(manager, targetID: target.id).isEmpty)
    }

    /// A refused brainstorm leaves the field to the owner at once, also while the chat's name is still being written.
    func testARefusedBrainstormLeavesTheFieldBeforeTheNameIsWritten() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let service = ScriptedAIService()
        service.persistStartSessionError = ChatSessionError(turnID: nil, code: .internalError, message: "busy",
                                                            retryable: true, reason: "conversation_busy")
        let chat = try XCTUnwrap(makeChatVM(manager, target: target, service: service))
        let center = makeCenter { _ in chat }
        let name = HeldPause()
        center.nameChat = { _, _ in Task { await name.wait() } }
        chat.inputText = "half-typed draft"

        center.startBrief(target: target, text: "brief text", brainstorm: true)
        await waitUntil("the refusal") { service.calls.count == 1 && name.isWaiting && !chat.isStreaming }
        let cleared = await metWithinTurns { chat.inputText == "half-typed draft" }
        XCTAssertTrue(cleared, "the field holds: \(chat.inputText)")

        name.open()
        await center.task?.value
        XCTAssertEqual(chat.inputText, "half-typed draft\n\nbrief text")
    }

    /// A chat whose one message "brief text" failed, handed out for a retry; its turns go through `gate`.
    private func chatWithAFailedBrief(
        _ manager: DatabaseManager, target: Target, service: ScriptedAIService, gate: EmbeddedStreamGate
    ) async throws -> TargetChatViewModel {
        let engines = EmbeddedChatCenter(gate: gate) { spec, gate in
            EmbeddedChatEngine(
                spec: spec,
                store: DatabaseEmbeddedChatStore(dbPool: manager.dbPool, conversationID: spec.key.conversationID ?? 0),
                aiService: service, gate: gate)
        }
        let chat = try XCTUnwrap(makeChatVM(manager, target: target, service: service, engines: engines))
        chat.inputText = "brief text"
        chat.send()
        await service.untilCalls(1)
        await chat.engine.started()
        service.finish(call: 0, throwing: WatchtowerAIError.exitCode(1, "boom"))
        await waitUntil("the first try to fail") { !chat.isStreaming }
        XCTAssertTrue(chat.engine.canRetry)
        return chat
    }

    /// The owner's message that waited behind a retried brainstorm starts in the pass the retry ends in: the job is
    /// over with the retry, as with a sent brief.
    func testARetrySettlesWhenItsOwnTurnEndsNotTheOwnersNext() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let service = ScriptedAIService()
        let chat = try await chatWithAFailedBrief(manager, target: target, service: service, gate: EmbeddedStreamGate())
        let center = makeCenter { _ in chat }
        center.retryChat = { _, _ in chat }

        center.startBrief(target: target, text: "brief text")
        await service.untilCalls(2)
        await chat.engine.started()
        chat.inputText = "owner message"
        chat.send()
        XCTAssertEqual(chat.engine.waiting.map(\.typed), ["owner message"])

        service.emit(.text("done"), .turnComplete("done"), .done, call: 1)
        service.finish(call: 1)
        await service.untilCalls(3)
        let settled = await metWithinTurns { center.phase(for: target.id) == .idle }
        XCTAssertTrue(settled, "the retry's job outlived the retry")
        XCTAssertTrue(chat.isStreaming, "the owner's own turn runs on")

        service.finish(call: 2)
        await waitUntil("the owner's turn to end") { !chat.isStreaming }
    }

    /// A retry refused once its slot came fails with the reason, and its text, which is in the chat, fills no box.
    func testARetryRefusedAfterWaitingForASlotFillsNoBox() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let service = ScriptedAIService()
        let gate = EmbeddedStreamGate(limit: 1)
        let chat = try await chatWithAFailedBrief(manager, target: target, service: service, gate: gate)
        let slot = UUID()
        XCTAssertTrue(gate.tryAcquire(slot))
        let center = makeCenter { _ in chat }
        center.retryChat = { _, _ in chat }
        let pause = HeldPause()
        center.watchPause = { await pause.wait() }
        center.startBrief(target: target, text: "brief text")
        await waitUntil("the watcher to pause") { pause.isWaiting }
        XCTAssertTrue(chat.engine.isQueued)
        chat.inputText = "half-typed draft"

        service.persistStartSessionError = ChatSessionError(turnID: nil, code: .internalError, message: "busy",
                                                            retryable: true, reason: "conversation_busy")
        gate.release(slot)
        pause.open()
        await center.task?.value

        let reason = try XCTUnwrap(chat.errorMessage)
        XCTAssertEqual(center.phase(for: target.id), .failed(targetID: target.id, message: reason))
        XCTAssertEqual(chat.inputText, "half-typed draft")
    }

    /// The brainstorm's chat tab cannot be opened: the brief fails on its own
    /// target with the reason, nothing is sent, and the queue goes on.
    func testAChatThatCannotBeOpenedFailsWithItsReason() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let targetA = try makeTarget(manager, text: "target A")
        let targetB = try makeTarget(manager, text: "target B")
        struct NoTab: Error, LocalizedError {
            var errorDescription: String? { "Failed to open a new chat: the daemon is not running" }
        }
        let mock = MockClaudeService(events: [.sessionID("s1"), .text("ok"), .done])
        let center = TargetBriefCenter()
        center.watchPause = { await Task.yield() }
        center.makeChatVM = { target in
            if target.id == targetA.id { throw NoTab() }
            return self.makeChatVM(manager, target: target, service: mock)
        }

        center.startBrief(target: targetA, text: "brief A")
        center.startBrief(target: targetB, text: "brief B")
        await waitUntil("B to finish") { center.phase(for: targetB.id) == .idle && !mock.prompts.isEmpty }

        XCTAssertEqual(center.phase(for: targetA.id), .failed(
            targetID: targetA.id, message: "Failed to open a new chat: the daemon is not running"))
        XCTAssertEqual(mock.prompts, ["brief B"])
        XCTAssertFalse(try hasConversation(manager, targetID: targetA.id))
    }

    /// Brainstorm pressed again is the owner's answer to the failure on that
    /// target: the old reason goes, another target's stays.
    func testANewBriefReplacesTheTargetsEarlierFailure() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let other = try makeTarget(manager, text: "another target")
        let mock = MockClaudeService(events: [.sessionID("s1"), .text("ok"), .done])
        var fails = true
        let center = makeCenter { asked in
            if asked.id == other.id { throw BriefFailure(message: "another target's failure") }
            if fails { throw BriefFailure(message: "an earlier failure") }
            return self.makeChatVM(manager, target: asked, service: mock)
        }
        center.startBrief(target: target, text: "brief text")
        await center.task?.value
        center.startBrief(target: other, text: "brief text")
        await center.task?.value
        XCTAssertEqual(center.phase(for: target.id), .failed(targetID: target.id, message: "an earlier failure"))
        fails = false

        center.startBrief(target: target, text: "brief text")

        XCTAssertEqual(center.phase(for: target.id), .briefing(targetID: target.id))
        await center.task?.value
        XCTAssertEqual(center.phase(for: target.id), .idle)
        XCTAssertEqual(center.phase(for: other.id),
                       .failed(targetID: other.id, message: "another target's failure"))
    }

    /// A copy of a brief that went back into a chat's box is taken out when a
    /// later brief of that target is sent — only where it stands as a whole
    /// block, the last one first (it was put at the end). The owner's own
    /// words are never cut, even when they hold the brief's words.
    func testReturnedCopyIsTakenOutOfTheBox() {
        typealias Center = TargetBriefCenter
        XCTAssertEqual(Center.withoutCopy(of: "brief", in: "brief"), "")
        XCTAssertEqual(Center.withoutCopy(of: "brief", in: "draft\n\nbrief"), "draft")
        XCTAssertEqual(Center.withoutCopy(of: "brief", in: "brief\n\nand more"), "and more")
        XCTAssertEqual(Center.withoutCopy(of: "brief", in: "before\n\nbrief\n\nafter"), "before\n\nafter")
        XCTAssertEqual(Center.withoutCopy(of: "brief", in: "  brief \n"), "", "white space around the block goes with it")
        XCTAssertEqual(Center.withoutCopy(of: "line one\nline two", in: "draft\n\nline one\nline two"), "draft")

        // Not a block of its own: the owner's sentence stays whole.
        XCTAssertEqual(Center.withoutCopy(of: "Call Bob", in: "Call Bob tomorrow about the invoice"),
                       "Call Bob tomorrow about the invoice")
        XCTAssertEqual(Center.withoutCopy(of: "Call Bob", in: "Do not Call Bob"), "Do not Call Bob")
        XCTAssertEqual(Center.withoutCopy(of: "brief text", in: "brief, edited"), "brief, edited")

        // The copy was put at the end: that one goes, not the owner's earlier line.
        XCTAssertEqual(Center.withoutCopy(of: "Call Bob", in: "Call Bob\n\nmy note\n\nCall Bob"), "Call Bob\n\nmy note")
        XCTAssertEqual(Center.withoutCopy(of: "Call Bob", in: "Call Bob tomorrow\n\nCall Bob"), "Call Bob tomorrow")

        XCTAssertEqual(Center.withoutCopy(of: "  ", in: "draft"), "draft")
    }

    /// A copy the owner sent from the box, or changed, is theirs: its record
    /// goes at once, and a later draft that happens to hold the same words is
    /// not cut by the target's next brief.
    func testACopyTheOwnerSentOrChangedCutsNoLaterDraft() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        for sends in [true, false] {
            let target = try makeTarget(manager, text: sends ? "sent" : "changed")
            let mock = MockClaudeService(events: [.sessionID("s1"), .text("ok"), .done])
            let chatVM = try XCTUnwrap(makeChatVM(manager, target: target, service: mock))
            let center = makeCenter { _ in chatVM }
            try await manager.dbPool.write { db in
                try db.execute(sql: """
                    CREATE TRIGGER fail_owner_row BEFORE INSERT ON chat_messages
                    BEGIN SELECT RAISE(ABORT, 'disk full'); END
                    """)
            }
            center.startBrief(target: target, text: "Call Bob")
            await center.task?.value
            try await manager.dbPool.write { db in try db.execute(sql: "DROP TRIGGER fail_owner_row") }
            XCTAssertEqual(chatVM.inputText, "Call Bob")

            if sends {
                chatVM.send()
                await chatVM.engine.started()
                await waitUntil("the owner's own reply") { !chatVM.isStreaming }
                XCTAssertEqual(mock.prompts.count, 1, "the owner sent the copy themselves")
            } else {
                chatVM.inputText = "Call Bobby"
            }
            // The center sees the box change on the main actor's next turn.
            await Task.yield()

            // A new draft with the same words as a block of its own.
            chatVM.inputText = "Things for Friday\n\nCall Bob"
            center.startBrief(target: target, text: "Second brief")
            await center.task?.value

            XCTAssertEqual(chatVM.inputText, "Things for Friday\n\nCall Bob", "the owner's draft is whole")
            XCTAssertEqual(center.phase(for: target.id), .idle)
        }
    }

    /// One copy per target: a brief that goes back into the box takes the
    /// earlier one's place there instead of standing beside it.
    func testASecondReturnedBriefReplacesTheFirstCopy() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let mock = MockClaudeService(events: [.sessionID("s1"), .text("ok"), .done])
        let chatVM = try XCTUnwrap(makeChatVM(manager, target: target, service: mock))
        let center = makeCenter { _ in chatVM }
        try await manager.dbPool.write { db in
            try db.execute(sql: """
                CREATE TRIGGER fail_owner_row BEFORE INSERT ON chat_messages
                BEGIN SELECT RAISE(ABORT, 'disk full'); END
                """)
        }
        chatVM.inputText = "half-typed draft"

        center.startBrief(target: target, text: "first brief")
        await center.task?.value
        XCTAssertEqual(chatVM.inputText, "half-typed draft\n\nfirst brief")
        center.startBrief(target: target, text: "second brief")
        await center.task?.value

        XCTAssertEqual(chatVM.inputText, "half-typed draft\n\nsecond brief")
        XCTAssertTrue(mock.prompts.isEmpty)
    }
}

/// The watcher's pause, held until the test opens it.
@MainActor
private final class HeldPause {
    private var opened = false
    private var waiter: CheckedContinuation<Void, Never>?
    var isWaiting: Bool { waiter != nil }

    func wait() async {
        guard !opened else { return await Task.yield() }
        await withCheckedContinuation { waiter = $0 }
    }

    func open() {
        opened = true
        waiter?.resume()
        waiter = nil
    }
}

/// Fails the first stream (an owner turn) and serves every later one from a
/// second mock — the "earlier error on the live VM" fixture.
private final class FailsFirstService: AIServiceProtocol, @unchecked Sendable {
    let failing: MockClaudeService
    let succeeding: MockClaudeService
    private let lock = NSLock()
    private var calls = 0

    func withPrompt(elsewhere _: String) -> any AIServiceProtocol { self }

    init(failing: MockClaudeService, succeeding: MockClaudeService) {
        self.failing = failing
        self.succeeding = succeeding
    }

    func stream(
        prompt: String,
        systemPrompt: String?,
        sessionID: String?,
        dbPath: String?,
        model: String?,
        provider: String?,
        toolMode: ChatToolMode?
    ) -> AsyncThrowingStream<StreamEvent, Error> {
        let first: Bool = lock.withLock {
            calls += 1
            return calls == 1
        }
        return (first ? failing : succeeding).stream(
            prompt: prompt, systemPrompt: systemPrompt, sessionID: sessionID, dbPath: dbPath,
            model: model, provider: provider, toolMode: toolMode
        )
    }

    /// A database chat's turn (`ai query --persist`): the scripted events
    /// with the run's writes (`FakeEmbeddedPersist.wrap`).
    func stream( // swiftlint:disable:this function_parameter_count
        prompt: String,
        systemPrompt: String?,
        dbPath: String?,
        model: String?,
        provider: String?,
        toolMode: ChatToolMode?,
        readFolder: String?,
        ownerInstructions: Bool,
        purpose: String?,
        readFolderAskID: Int64?,
        readFolderRoundID: Int64?,
        persist: ChatQueryPersist
    ) -> AsyncThrowingStream<StreamEvent, Error> {
        FakeEmbeddedPersist.wrap({ [self] in
            stream(prompt: prompt, systemPrompt: systemPrompt, sessionID: nil, dbPath: dbPath, model: model,
                   provider: provider, toolMode: toolMode, readFolder: readFolder, ownerInstructions: ownerInstructions,
                   purpose: purpose, readFolderAskID: readFolderAskID, readFolderRoundID: readFolderRoundID)
        }, dbPath: dbPath, persist: persist, provider: provider)
    }
}

/// A real reason a brief cannot start: its chat could not be opened.
private struct BriefFailure: LocalizedError {
    let message: String
    var errorDescription: String? { message }
}
