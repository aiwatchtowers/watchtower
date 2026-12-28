import XCTest
import AppKit
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The stored agent state per session id ("working", "waiting", "approval",
/// or none — a run's mark), stamped during the current run unless `stamp`
/// says otherwise; a read throws while `failing`.
private final class AgentStates: @unchecked Sendable {
    struct ReadFailed: Error {}

    private let lock = NSLock()
    private var states: [Int64: String?] = [:]
    private var backgrounds: [Int64: (count: Int, at: String)] = [:]
    private var stamp = "2999-01-01T00:00:00.000Z"
    private var failing = false
    private var lost: Set<Int64> = []

    func storeAgentState(_ id: Int64, _ state: String, at stamp: String? = nil) {
        lock.withLock {
            states[id] = state
            if let stamp { self.stamp = stamp }
        }
    }

    /// The SessionStart hook's mark of a run whose folder has the state
    /// hooks (Go `MarkTerminalAgentRun`): no state, a stamp.
    func markRun(_ id: Int64, at stamp: String? = nil) {
        lock.withLock {
            states[id] = .some(nil)
            if let stamp { self.stamp = stamp }
        }
    }

    /// The SubagentStop/Stop hooks' count of background agents (#411),
    /// reported at `at`.
    func storeBackground(_ id: Int64, count: Int, at: String) {
        lock.withLock { backgrounds[id] = (count, at) }
    }

    /// The session's plugin lost its events (Go `MarkHookPluginLost`).
    func loseEvents(_ id: Int64) { lock.withLock { _ = lost.insert(id) } }

    func failReads() { lock.withLock { failing = true } }

    func agentStateRows(_ asked: [Int64]) throws -> [SessionAgentStateRow] {
        try lock.withLock {
            if failing { throw ReadFailed() }
            return asked.compactMap { id in
                states[id].map {
                    var row = SessionAgentStateRow(id: id, projectID: nil, title: "s", agentState: $0,
                                                   agentStateAt: stamp, workbenchName: nil,
                                                   agentBackground: backgrounds[id]?.count, agentBackgroundAt: backgrounds[id]?.at)
                    if lost.contains(id) { (row.kind, row.agentWatchIssue) = ("opencode", "unreadable") }
                    return row
                }
            }
        }
    }
}

/// Hand to Session (spec 2026-10-02 §9.5): the sheet's Send types the
/// stored conversation into a running session and submits it, or starts a
/// new session with it; the session opens beside the editor.
@MainActor
final class CodeHandoffCenterTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var defaults: UserDefaults!
    private var folder: URL!
    private var processes: [FakeTerminalSession] = []
    private var terminals: TerminalCenter!
    private var stored = AgentStates()
    /// Runs inside the paste→Return pause.
    private var duringPause: (@MainActor () async -> Void)?
    /// Runs inside every state read.
    private var duringRead: (@MainActor () -> Void)?
    /// The center holds its view model weakly: kept for a test's length.
    private var keptModel: WorkbenchesViewModel?
    private var agentStates: SessionAgentStateCenter!
    private var beeps = 0

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "CodeHandoffCenterTests-\(UUID().uuidString)"))
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt handoff \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        processes = []
        beeps = 0
        stored = AgentStates()
        duringPause = nil
        duringRead = nil
        keptModel = nil
        terminals = TerminalCenter(
            makeProcess: { [weak self] in
                let process = FakeTerminalSession(pid: 0)
                // The session host's pause (`FakeHostDelivery`).
                process.host.pause = { [weak self] _ in await self?.duringPause?() }
                self?.processes.append(process)
                return process
            },
            signaller: ProcessGroupSignaller(signal: { _, _ in }, isAlive: { _ in false }, sleep: { _ in })
        )
        terminals.shell = { "/bin/zsh" }
        terminals.transcriptExists = { _ in false }
        let stored = stored
        agentStates = SessionAgentStateCenter(
            dbPool: pool, terminalCenter: terminals, notifier: RecordingSessionNotifier()
        ) { [weak self] ids in
            await self?.runDuringRead()
            return try stored.agentStateRows(ids)
        }
    }

    override func tearDown() {
        try? FileManager.default.removeItem(at: folder)
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    private func makeHandoffFixture() async throws -> (CodeHandoffCenter, WorkbenchesViewModel, Workbench) {
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults,
                                      terminalCenter: terminals, agentStates: agentStates)
        vm.titleService = { _ in .init(title: "", written: false) }
        let dir = folder.appendingPathComponent("acme").path
        try FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        let project = try await pool.write { db -> Workbench in
            let id = try TestDatabase.insertWorkbench(db, name: "acme", folder: dir)
            return try XCTUnwrap(try WorkbenchQueries.fetch(db, id: id))
        }
        await vm.reload()
        let handoff = CodeHandoffCenter { [weak self] in self?.beeps += 1 }
        handoff.workbenches = vm
        handoff.terminalCenter = terminals
        handoff.dbPool = pool
        return (handoff, vm, project)
    }

    /// A code question with one answer, and one reply still streaming.
    private func storedQuestion(_ project: Workbench) async throws -> CodeQuestionRef {
        let origin = CodeQuestionOrigin(path: "Sources/App.swift", line: 12, selection: nil)
        let id = try await CodeQuestionSurface.createConversation(
            workbenchID: project.id, origin: origin, choice: .init(provider: .claude, model: ""), dbPool: pool)
        let now = Date().timeIntervalSince1970
        try await pool.write { db in
            let first = try ChatMessageQueries.beginEmbeddedTurn(db, conversationID: id, ownerText: "Why save twice?",
                                                                 turnID: "t1", provider: "claude", now: now)
            try ChatMessageQueries.finalizeEmbedded(db, messageID: first.assistantID, text: "See Sources/Store.swift:40.",
                                                    status: "complete", errorCode: nil, errorMessage: nil)
            _ = try ChatMessageQueries.beginEmbeddedTurn(db, conversationID: id, ownerText: "And then?", turnID: "t2",
                                                         provider: "claude", now: now + 1)
        }
        return CodeQuestionRef(project: project, root: project.mainCodeRoot, conversationID: id, origin: origin)
    }

    /// The Files pane alone on the page.
    private var filesAlone: WorkspaceLayout {
        var layout = WorkspaceLayout.default
        layout.primary = .files
        return layout
    }

    private func runningSession(_ vm: WorkbenchesViewModel, _ project: Workbench) async throws -> TerminalSession {
        await vm.newSession(projectID: project.id)
        return try XCTUnwrap(vm.terminalSessions[project.id]?.first)
    }

    func testTheRequestIsBuiltFromTheStoredMessagesLeavingTheStreamingReplyOut() async throws {
        let (handoff, _, project) = try await makeHandoffFixture()
        await handoff.handConversation(try await storedQuestion(project))
        let text = try XCTUnwrap(handoff.requests[project.id]?.text)
        XCTAssertTrue(text.hasPrefix(HandoffText.header + "\nAsked at Sources/App.swift:12"))
        XCTAssertTrue(text.contains("Question: Why save twice?\n\nAnswer:\nSee Sources/Store.swift:40."))
        XCTAssertTrue(text.hasSuffix("Question: And then?\n\nReferences: Sources/App.swift:12, Sources/Store.swift:40"),
                      text)
    }

    private func bracketedPasteBytes(_ text: String) -> [UInt8] {
        [0x1B, 0x5B, 0x32, 0x30, 0x30, 0x7E] + Array(text.utf8) + [0x1B, 0x5B, 0x32, 0x30, 0x31, 0x7E]
    }

    /// A session waiting for the owner at its prompt: pasted once, then
    /// Return; the sheet closes and the session opens beside the editor.
    func testARunningSessionGetsThePasteThenReturnAndOpensBesideTheEditor() async throws {
        let (handoff, vm, project) = try await makeHandoffFixture()
        let session = try await runningSession(vm, project)
        stored.storeAgentState(session.id, "waiting")
        await agentStates.poll()
        vm.setLayout(filesAlone, projectID: project.id)
        await handoff.handConversation(try await storedQuestion(project))
        let text = try XCTUnwrap(handoff.requests[project.id]?.text)
        XCTAssertEqual(handoff.defaultTarget(workbenchID: project.id), .session(session.id))

        let sent = await handoff.send(to: .session(session.id), workbenchID: project.id)

        XCTAssertTrue(sent)
        XCTAssertNil(handoff.requests[project.id], "the sheet closes")
        XCTAssertEqual(processes[0].inputs, [bracketedPasteBytes(text), [0x0D]], "one paste, then one Return")
        var expected = filesAlone
        expected.openBeside(.session(session.id), keeping: .files)
        XCTAssertEqual(vm.layout(projectID: project.id), expected)
        XCTAssertEqual(vm.layout(projectID: project.id).visiblePanes, [.files, .session(session.id)], "beside the editor")
    }

    /// #411 (spec §5.4): Agents working is a turn end — the agent sits at
    /// its prompt while its background agents run — so a hand-off into it
    /// is pasted and submitted exactly as into a stopped session.
    func testAHandOffIntoABackgroundSessionIsAtThePrompt() async throws {
        let (handoff, vm, project) = try await makeHandoffFixture()
        let session = try await runningSession(vm, project)
        stored.storeAgentState(session.id, "waiting")
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        stored.storeBackground(session.id, count: 2, at: formatter.string(from: Date().addingTimeInterval(-1)))
        await agentStates.poll()
        XCTAssertEqual(vm.sessionState(session).kind, .background)
        vm.setLayout(filesAlone, projectID: project.id)
        await handoff.handConversation(try await storedQuestion(project))
        let text = try XCTUnwrap(handoff.requests[project.id]?.text)
        XCTAssertEqual(handoff.defaultTarget(workbenchID: project.id), .session(session.id))

        let sent = await handoff.send(to: .session(session.id), workbenchID: project.id)

        XCTAssertTrue(sent)
        XCTAssertNil(handoff.requests[project.id], "the sheet closes")
        XCTAssertEqual(processes[0].inputs, [bracketedPasteBytes(text), [0x0D]], "one paste, then one Return")
        XCTAssertFalse(terminals.pasteHints.contains(session.id), "no press Return hint")
        var expected = filesAlone
        expected.openBeside(.session(session.id), keeping: .files)
        XCTAssertEqual(vm.layout(projectID: project.id), expected)
    }

    /// Ruling R52: a working session (or one with no reported state) gets
    /// the paste and no Return; the pane says to press Return.
    func testAWorkingSessionGetsThePasteButNoReturn() async throws {
        let (handoff, vm, project) = try await makeHandoffFixture()
        let session = try await runningSession(vm, project)
        stored.storeAgentState(session.id, "working")
        await agentStates.poll()
        handoff.handQuery("why", project: project, origin: CodeQuestionOrigin(path: "", line: 0, selection: nil))
        let text = try XCTUnwrap(handoff.requests[project.id]?.text)

        let sent = await handoff.send(to: .session(session.id), workbenchID: project.id)

        XCTAssertTrue(sent)
        XCTAssertEqual(processes[0].inputs, [bracketedPasteBytes(text)], "no 0x0D into a working session")
        XCTAssertTrue(terminals.pasteHints.contains(session.id))
        XCTAssertFalse(terminals.sharedPrompts.contains(session.id), "the prompt held nothing else")
        XCTAssertNil(handoff.requests[project.id])
    }

    /// Ruling R52: a permission prompt that appears during the pause stops
    /// the Return.
    func testAStateThatTurnsToApprovalDuringThePauseGetsNoReturn() async throws {
        let (handoff, vm, project) = try await makeHandoffFixture()
        let session = try await runningSession(vm, project)
        stored.storeAgentState(session.id, "waiting")
        await agentStates.poll()
        handoff.handQuery("why", project: project, origin: CodeQuestionOrigin(path: "", line: 0, selection: nil))
        let text = try XCTUnwrap(handoff.requests[project.id]?.text)
        duringPause = { [self] in
            stored.storeAgentState(session.id, "approval")
            await agentStates.poll()
        }

        await handoff.send(to: .session(session.id), workbenchID: project.id)

        XCTAssertEqual(processes[0].inputs, [bracketedPasteBytes(text)], "no 0x0D once it asks for approval")
        XCTAssertTrue(terminals.pasteHints.contains(session.id))
    }

    /// Lost events: a permission prompt may be up unseen, so the session is
    /// not the default and gets no paste; lost during the pause, no Return.
    func testASessionWithLostEventsGetsNoPasteAndNoReturn() async throws {
        let (handoff, vm, project) = try await makeHandoffFixture()
        let session = try await runningSession(vm, project)
        stored.storeAgentState(session.id, "waiting")
        await agentStates.poll()
        handoff.handQuery("why", project: project, origin: CodeQuestionOrigin(path: "", line: 0, selection: nil))
        let text = try XCTUnwrap(handoff.requests[project.id]?.text)
        duringPause = { [self] in stored.loseEvents(session.id) }

        await handoff.send(to: .session(session.id), workbenchID: project.id)
        XCTAssertEqual(processes[0].inputs, [bracketedPasteBytes(text)], "no 0x0D once the events are lost")

        handoff.handQuery("why", project: project, origin: CodeQuestionOrigin(path: "", line: 0, selection: nil))
        XCTAssertNotEqual(handoff.defaultTarget(workbenchID: project.id), .session(session.id))
        let sent = await handoff.send(to: .session(session.id), workbenchID: project.id)

        XCTAssertFalse(sent)
        XCTAssertEqual(processes[0].inputs.count, 1, "nothing pasted")
        XCTAssertEqual(handoff.errors[project.id]?.hasPrefix("Watchtower lost that agent's events"), true)
    }

    /// The state is polled again after the pause: a permission prompt the
    /// hook stored during it stops the Return although no 1 s poll ran.
    func testTheStateIsRefreshedAfterThePause() async throws {
        let (handoff, vm, project) = try await makeHandoffFixture()
        let session = try await runningSession(vm, project)
        stored.storeAgentState(session.id, "waiting")
        await agentStates.poll()
        handoff.handQuery("why", project: project, origin: CodeQuestionOrigin(path: "", line: 0, selection: nil))
        let text = try XCTUnwrap(handoff.requests[project.id]?.text)
        duringPause = { [self] in stored.storeAgentState(session.id, "approval") }

        await handoff.send(to: .session(session.id), workbenchID: project.id)

        XCTAssertEqual(processes[0].inputs, [bracketedPasteBytes(text)], "the refreshed state stops the Return")
        XCTAssertEqual(vm.sessionState(session), .live(.needsApproval))
    }

    /// PROJ-12: a state read that fails after the pause vouches for
    /// nothing — the last good `waiting` is not trusted, no Return.
    func testAFailedStateReadAfterThePauseStopsTheReturn() async throws {
        let (handoff, vm, project) = try await makeHandoffFixture()
        let session = try await runningSession(vm, project)
        stored.storeAgentState(session.id, "waiting")
        await agentStates.poll()
        handoff.handQuery("why", project: project, origin: CodeQuestionOrigin(path: "", line: 0, selection: nil))
        let text = try XCTUnwrap(handoff.requests[project.id]?.text)
        duringPause = { [self] in stored.failReads() }

        await handoff.send(to: .session(session.id), workbenchID: project.id)

        XCTAssertEqual(processes[0].inputs, [bracketedPasteBytes(text)], "no 0x0D on a stale state")
        XCTAssertEqual(vm.sessionState(session), .live(.stopped), "the last good read still shows")
    }

    // MARK: - An ask's answer through the real state center (PROJ-12)

    /// An open question ask filed from `session`, its draft picked.
    private func answerableAsk(_ vm: WorkbenchesViewModel, _ project: Workbench, _ session: TerminalSession) async throws -> OwnerAsk {
        let payload = #"{"questions":[{"id":"a","question":"Flag?","options":[{"label":"Yes"},{"label":"No"}]}]}"#
        let askID = try await pool.write { db in
            try TestDatabase.insertOwnerAsk(db, projectID: project.id, sessionID: session.id, payload: payload)
        }
        await vm.asks.load(projectID: project.id)
        vm.asks.drafts.update(askID) { $0.picks["a"] = .init(labels: ["Yes"]) }
        return try XCTUnwrap(vm.asks.openAsks[project.id]?.first { $0.id == askID })
    }

    /// The wiring submits an answer into a session whose hooks reported
    /// `waiting` this run.
    func testAnAnswerIntoASessionWaitingThisRunIsSubmitted() async throws {
        let (_, vm, project) = try await makeHandoffFixture()
        let session = try await runningSession(vm, project)
        stored.storeAgentState(session.id, "waiting")
        await agentStates.poll()

        let delivery = await vm.asks.answer(try await answerableAsk(vm, project, session))

        XCTAssertEqual(delivery, .submitted)
        XCTAssertEqual(processes[0].inputs.last, [0x0D])
    }

    /// PROJ-12 (amended 2026-10-07, board #396): only the session's hooks
    /// writing during its current run — a state or the run's mark — vouch
    /// that no permission prompt is on screen. Without the state hooks
    /// nothing of this run is stamped (no row, or a row cleared with no
    /// stamp), and an earlier run's state or mark, or a value this build
    /// does not know, vouch for nothing: the line is only pasted and the
    /// bar asks for Return.
    func testProj12_WithoutTheStateHooksAnAnswerIsOnlyPasted() async throws {
        let (_, vm, project) = try await makeHandoffFixture()
        let session = try await runningSession(vm, project)
        let earlier = "2000-01-01T00:00:00.000Z"
        let cases: [(String, () -> Void)] = [
            ("no state row", {}),
            ("an earlier run's state", { [stored] in stored.storeAgentState(session.id, "waiting", at: earlier) }),
            ("an earlier run's mark", { [stored] in stored.markRun(session.id, at: earlier) }),
            ("an unknown state this run", { [stored] in
                stored.storeAgentState(session.id, "idle", at: "2999-01-01T00:00:00.000Z")
            })
        ]
        for (name, store) in cases {
            store()
            await agentStates.poll()
            let before = processes[0].inputs.count

            let delivery = await vm.asks.answer(try await answerableAsk(vm, project, session))

            XCTAssertEqual(delivery, .typed, name)
            XCTAssertEqual(processes[0].inputs.count, before + 1, "\(name): the paste only")
            XCTAssertFalse(processes[0].inputs.contains([0x0D]), name)
            XCTAssertEqual(terminals.answerHints[session.id], .typed, "\(name): the bar asks for Return")
            processes[0].ownerReturn()
        }
    }

    /// PROJ-12 (amended 2026-10-07, board #396): a session just launched or
    /// resumed holds only its run's mark — its hooks ran, its agent has not
    /// started a turn, so no permission prompt can be up. The answer is
    /// submitted with no "press Return" bar; an earlier run's state left
    /// over a relaunch vouches for nothing until the new run's mark lands.
    func testProj12_AFreshOrResumedRunWithTheStateHooksGetsTheReturn() async throws {
        let (_, vm, project) = try await makeHandoffFixture()
        let session = try await runningSession(vm, project)
        stored.markRun(session.id)
        await agentStates.poll()

        let fresh = await vm.asks.answer(try await answerableAsk(vm, project, session))

        XCTAssertEqual(fresh, .submitted)
        XCTAssertEqual(processes[0].inputs.last, [0x0D])
        XCTAssertNil(terminals.answerHints[session.id], "no press Return bar")

        processes[0].exit(0)
        stored.storeAgentState(session.id, "waiting", at: "2000-01-01T00:00:00.000Z")
        XCTAssertNotNil(terminals.start(session, fresh: false))
        await agentStates.poll()
        let beforeTheMark = await vm.asks.answer(try await answerableAsk(vm, project, session))
        XCTAssertEqual(beforeTheMark, .typed, "the previous run's waiting vouches for nothing")
        processes[0].ownerReturn()

        stored.markRun(session.id, at: "2999-01-01T00:00:00.000Z")
        await agentStates.poll()
        let resumed = await vm.asks.answer(try await answerableAsk(vm, project, session))

        XCTAssertEqual(resumed, .submitted)
        XCTAssertEqual(processes.count, 1, "the relaunch reused the process")
        XCTAssertEqual(processes[0].inputs.last, [0x0D])
        XCTAssertNil(terminals.answerHints[session.id])
    }

    /// PROJ-12 (amended 2026-10-07, board #396): a compaction — a manual
    /// /compact or the one Claude Code runs by itself while idle — continues
    /// the run and leaves the stored state as it was (the Go half,
    /// `TestProj12_CompactWhileIdleKeepsTheRunsState`); its SessionStart may
    /// move the row to a new conversation id. Read through the real query
    /// of the stored rows: a fresh run's mark, then a turn's `waiting`,
    /// each across such a move, still gets the answer its Return.
    func testProj12_ACompactWhileIdleKeepsTheReturn() async throws {
        agentStates = SessionAgentStateCenter(
            dbPool: pool, terminalCenter: terminals, notifier: RecordingSessionNotifier()
        )
        let (_, vm, project) = try await makeHandoffFixture()
        let session = try await runningSession(vm, project)
        for (state, stamp) in [(nil, "2999-01-01T00:00:00.000Z"), ("waiting", "2999-01-01T00:00:01.000Z")] as [(String?, String)] {
            try await pool.write { db in
                try db.execute(sql: "UPDATE terminal_sessions SET agent_state = ?, agent_state_at = ? WHERE id = ?",
                               arguments: [state, stamp, session.id])
            }
            await agentStates.poll()
            XCTAssertTrue(agentStates.statuses[session.id]?.hooksReported == true, "\(state ?? "mark"): before")
            try await pool.write { db in
                try db.execute(sql: "UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?",
                               arguments: [UUID().uuidString.lowercased(), session.id])
            }
            await vm.reload()
            await agentStates.poll()
            let before = processes[0].inputs.count

            let delivery = await vm.asks.answer(try await answerableAsk(vm, project, session))

            XCTAssertEqual(delivery, .submitted, state ?? "mark")
            XCTAssertEqual(processes[0].inputs.count, before + 2, "the paste, then Return")
            XCTAssertEqual(processes[0].inputs.last, [0x0D])
            XCTAssertNil(terminals.answerHints[session.id])
        }
    }

    /// A state read that fails after the answer's pause leaves the line
    /// typed: no Return on the last good read.
    func testAFailedStateReadAfterTheAnswersPauseLeavesTheLineTyped() async throws {
        let (_, vm, project) = try await makeHandoffFixture()
        let session = try await runningSession(vm, project)
        stored.storeAgentState(session.id, "waiting")
        await agentStates.poll()
        let ask = try await answerableAsk(vm, project, session)
        duringPause = { [self] in stored.failReads() }

        let delivery = await vm.asks.answer(ask)

        XCTAssertEqual(delivery, .typed)
        XCTAssertEqual(processes[0].inputs.count, 1)
        XCTAssertFalse(processes[0].inputs.contains([0x0D]))
    }

    // MARK: - A hand-off beside an answer not sent (board #380)

    /// An answer left typed (no Return: no hook state this run) is still in
    /// the prompt: a hand-off into that session, now idle at its prompt,
    /// is only pasted — its Return would send the answer with it — and the
    /// pane says the Return sends both.
    func testAHandOffIntoAPromptHoldingAnAnswerLeftTypedIsOnlyPasted() async throws {
        let (handoff, vm, project) = try await makeHandoffFixture()
        let session = try await runningSession(vm, project)
        stored.storeAgentState(session.id, "waiting", at: "2000-01-01T00:00:00.000Z")
        await agentStates.poll()
        let delivery = await vm.asks.answer(try await answerableAsk(vm, project, session))
        XCTAssertEqual(delivery, .typed)
        stored.storeAgentState(session.id, "waiting", at: "2999-01-01T00:00:00.000Z")
        await agentStates.poll()
        XCTAssertTrue(vm.isSessionAtPrompt(session), "otherwise the hand-off would submit")
        handoff.handQuery("why", project: project, origin: CodeQuestionOrigin(path: "", line: 0, selection: nil))
        let text = try XCTUnwrap(handoff.requests[project.id]?.text)

        let sent = await handoff.send(to: .session(session.id), workbenchID: project.id)

        XCTAssertTrue(sent)
        XCTAssertEqual(processes[0].inputs.count, 2)
        XCTAssertEqual(processes[0].inputs.last, bracketedPasteBytes(text))
        XCTAssertFalse(processes[0].inputs.contains([0x0D]), "no Return over the answer")
        XCTAssertTrue(terminals.pasteHints.contains(session.id))
        XCTAssertTrue(terminals.sharedPrompts.contains(session.id), "the pane says both go on Return")

        processes[0].ownerReturn()
        XCTAssertFalse(terminals.sharedPrompts.contains(session.id), "the owner's Return sent them")
    }

    /// A hand-off sent while an answer waits out its pause before its
    /// Return: neither Return goes, the two lines wait for the owner's.
    func testAHandOffDuringAnAnswersPauseLeavesBothUnsubmitted() async throws {
        let (handoff, vm, project) = try await makeHandoffFixture()
        let session = try await runningSession(vm, project)
        stored.storeAgentState(session.id, "waiting")
        await agentStates.poll()
        let ask = try await answerableAsk(vm, project, session)
        handoff.handQuery("why", project: project, origin: CodeQuestionOrigin(path: "", line: 0, selection: nil))
        let text = try XCTUnwrap(handoff.requests[project.id]?.text)
        var handedOff = false
        duringPause = { [self] in
            duringPause = nil
            handedOff = await handoff.send(to: .session(session.id), workbenchID: project.id)
        }

        let delivery = await vm.asks.answer(ask)

        XCTAssertTrue(handedOff)
        XCTAssertEqual(delivery, .typed)
        XCTAssertEqual(processes[0].inputs.count, 2)
        XCTAssertEqual(processes[0].inputs.last, bracketedPasteBytes(text))
        XCTAssertFalse(processes[0].inputs.contains([0x0D]), "no Return over the other line")
        XCTAssertEqual(terminals.answerHints[session.id], .typed)
        XCTAssertTrue(terminals.sharedPrompts.contains(session.id), "the typed bar says both go on Return")
    }

    /// The reverse: an answer delivered while a hand-off waits out its
    /// pause is only pasted, and the hand-off's Return does not go either.
    func testAnAnswerDuringAHandOffsPauseLeavesBothUnsubmitted() async throws {
        let (handoff, vm, project) = try await makeHandoffFixture()
        let session = try await runningSession(vm, project)
        stored.storeAgentState(session.id, "waiting")
        await agentStates.poll()
        let ask = try await answerableAsk(vm, project, session)
        handoff.handQuery("why", project: project, origin: CodeQuestionOrigin(path: "", line: 0, selection: nil))
        let text = try XCTUnwrap(handoff.requests[project.id]?.text)
        var answered: OwnerAsksViewModel.Delivery?
        duringPause = { [self] in
            duringPause = nil
            answered = await vm.asks.answer(ask)
        }

        let sent = await handoff.send(to: .session(session.id), workbenchID: project.id)

        XCTAssertTrue(sent)
        XCTAssertEqual(answered, .typed)
        XCTAssertEqual(processes[0].inputs.count, 2)
        XCTAssertEqual(processes[0].inputs.first, bracketedPasteBytes(text))
        XCTAssertFalse(processes[0].inputs.contains([0x0D]), "no Return over the other line")
        XCTAssertEqual(terminals.answerHints[session.id], .typed)
        XCTAssertTrue(terminals.sharedPrompts.contains(session.id), "the typed bar says both go on Return")
    }

    /// Ruling R54(d): Cancel during the pause stops the queued Return and
    /// opens nothing.
    func testCancelDuringThePauseStopsTheReturn() async throws {
        let (handoff, vm, project) = try await makeHandoffFixture()
        let session = try await runningSession(vm, project)
        stored.storeAgentState(session.id, "waiting")
        await agentStates.poll()
        vm.setLayout(filesAlone, projectID: project.id)
        handoff.handQuery("why", project: project, origin: CodeQuestionOrigin(path: "", line: 0, selection: nil))
        let text = try XCTUnwrap(handoff.requests[project.id]?.text)
        duringPause = { handoff.cancel(workbenchID: project.id) }

        let sent = await handoff.send(to: .session(session.id), workbenchID: project.id)

        XCTAssertFalse(sent)
        XCTAssertEqual(processes[0].inputs, [bracketedPasteBytes(text)], "no 0x0D after Cancel")
        XCTAssertEqual(vm.layout(projectID: project.id), filesAlone, "the session is not opened")
    }

    /// New session: started with the text as its first prompt, never on
    /// the shell command line, beside the editor.
    func testANewSessionStartsWithTheTextAsItsFirstPrompt() async throws {
        let (handoff, vm, project) = try await makeHandoffFixture()
        vm.setLayout(filesAlone, projectID: project.id)
        handoff.handQuery("why save", project: project, origin: CodeQuestionOrigin(path: "src/save.swift", line: 7, selection: nil))
        let text = try XCTUnwrap(handoff.requests[project.id]?.text)
        XCTAssertEqual(handoff.defaultTarget(workbenchID: project.id), .newSession(.claude), "no session runs")

        let sent = await handoff.send(to: .newSession(.claude), workbenchID: project.id)

        XCTAssertTrue(sent)
        await handoff.newSessionStart?.value
        let launch = try XCTUnwrap(processes.first?.launches.first)
        XCTAssertEqual(launch.environment.last, "\(TerminalLaunch.firstPromptEnv)=\(text)")
        XCTAssertFalse(launch.args.joined().contains("why save"))
        let row = try XCTUnwrap(vm.terminalSessions[project.id]?.first)
        var expected = filesAlone
        expected.openBeside(.session(row.id), keeping: .files)
        XCTAssertEqual(vm.layout(projectID: project.id), expected)
        XCTAssertEqual(vm.layout(projectID: project.id).visiblePanes, [.files, .session(row.id)], "beside the editor")
        XCTAssertTrue(processes[0].inputs.isEmpty, "nothing is typed into a new session")
    }

    /// A new session of an agent no registry row has (an unknown configured
    /// default) is refused by name: the sheet stays with the refusal, the
    /// request is not closed as sent, nothing starts (spec P1, #2850).
    func testANewSessionOfAnUnknownAgentKeepsTheSheetWithTheRefusal() async throws {
        let (handoff, vm, project) = try await makeHandoffFixture()
        handoff.handQuery("why", project: project, origin: CodeQuestionOrigin(path: "", line: 0, selection: nil))
        let unknown = AgentKind(registryID: "sample-agent")

        let sent = await handoff.send(to: .newSession(unknown), workbenchID: project.id)

        XCTAssertFalse(sent)
        XCTAssertNil(handoff.newSessionStart, "nothing starts")
        XCTAssertNotNil(handoff.requests[project.id], "the sheet stays")
        XCTAssertEqual(handoff.errors[project.id], AgentChoicePresentation.unknownDefaultAgentRefusal(unknown))
        XCTAssertTrue(processes.isEmpty)
        XCTAssertTrue(vm.terminalSessions[project.id]?.isEmpty ?? true, "no session row")
    }

    /// A pending or unknown default has no row in the sheet: the sheet opens
    /// with its refusal and Send off, preselects no other agent, and lets the
    /// owner's own pick through (#3578).
    func testADefaultAgentTheSheetDoesNotListIsRefusedUntilTheOwnerPicks() async throws {
        let saved = AgentRegistry.shared.snapshot
        defer { AgentRegistry.shared.replace(saved) }
        AgentRegistry.shared.replace(.bundled(adding: "sample-agent", displayName: "Sample", launchPending: "not built yet"))
        let (handoff, vm, project) = try await makeHandoffFixture()
        let unknown = AgentKind(registryID: "no-such-agent")
        let cases: [(AgentKind, String)] = [
            (AgentKind(registryID: "sample-agent"), "Sample sessions are not available yet in this version: not built yet"),
            (unknown, AgentChoicePresentation.unknownDefaultAgentRefusal(unknown))
        ]
        for (agent, refusal) in cases {
            vm.readDefaultAgent = { agent }
            await vm.reload()
            handoff.handQuery("why", project: project, origin: CodeQuestionOrigin(path: "", line: 0, selection: nil))
            let preselected = handoff.defaultTarget(workbenchID: project.id)
            XCTAssertEqual(preselected, .newSession(agent), "never another agent")
            XCTAssertEqual(handoff.unlistedRefusal(preselected, workbenchID: project.id), refusal)
            XCTAssertNil(handoff.unlistedRefusal(.newSession(.codex), workbenchID: project.id), "the owner's pick")
        }
        // A session that ended while it was picked has no row either.
        XCTAssertEqual(handoff.unlistedRefusal(.session(999), workbenchID: project.id),
                       "That session is no longer running. Pick another or start a new one.")
        // A running session is listed, whatever the default is.
        await vm.newSession(projectID: project.id, agent: .claude)
        let running = try XCTUnwrap(vm.terminalSessions[project.id]?.first)
        XCTAssertNil(handoff.unlistedRefusal(.session(running.id), workbenchID: project.id))
    }

    /// A start the organization's policy refuses (#608) keeps the sheet with
    /// the policy's refusal: the request closes only when the start produced
    /// a session (#2850).
    func testANewSessionThePolicyRefusesKeepsTheSheetWithTheRefusal() async throws {
        let (handoff, vm, project) = try await makeHandoffFixture()
        let policy = ManagedPolicy.normalize(["AllowedAIProviders": ["claude"]])
        let refusal = try XCTUnwrap(ConnectionTest.policyRefusal(provider: "codex", policy: policy),
                                    "the fixture policy refuses codex")
        vm.managedPolicy = { policy }
        handoff.handQuery("why", project: project, origin: CodeQuestionOrigin(path: "", line: 0, selection: nil))

        let sent = await handoff.send(to: .newSession(.codex), workbenchID: project.id)

        XCTAssertFalse(sent)
        XCTAssertNil(handoff.newSessionStart, "nothing starts")
        XCTAssertNotNil(handoff.requests[project.id], "the sheet stays")
        XCTAssertEqual(handoff.errors[project.id], refusal)
        XCTAssertTrue(processes.isEmpty)
        XCTAssertTrue(vm.terminalSessions[project.id]?.isEmpty ?? true, "no session row")
    }

    /// An accepted new session closes the sheet at once: the start (up to
    /// Go's whole start wait) runs after it, never behind a modal sheet; its
    /// later failures show in the session's own pane (#2850).
    func testAnAcceptedNewSessionClosesTheSheetBeforeTheStartCompletes() async throws {
        let (handoff, vm, project) = try await makeHandoffFixture()
        vm.setLayout(filesAlone, projectID: project.id)
        handoff.handQuery("why", project: project, origin: CodeQuestionOrigin(path: "", line: 0, selection: nil))
        // Another start of this workbench holds the placement lock: the
        // start can write and list its row, then waits on the lock and
        // launches nothing until the test releases it.
        let held = await PlacementLock.acquire(
            path: GoSessionStartContract.lockPath(databasePath: pool.path, workbenchID: project.id), waitingUpTo: .zero)
        let lock = try XCTUnwrap(held)
        let sent = SentFlag()

        let sending = Task { sent.value = await handoff.send(to: .newSession(.claude), workbenchID: project.id) }
        // The start has gone as far as the held lock lets it: its row is
        // listed and still preparing (the step before the lock). A Send that
        // awaited the start would still be running here — no time wait.
        // A refused Send ends the wait too, and fails below, never hangs.
        await untilObserved {
            (vm.terminalSessions[project.id]?.count == 1 && !vm.preparingSessions.isEmpty)
                || handoff.errors[project.id] != nil
        }
        let returnedFirst = sent.value
        let launchedUnderLock = !processes.isEmpty
        lock.release()
        await sending.value

        XCTAssertTrue(returnedFirst, "Send returned true before the start reached the lock")
        XCTAssertFalse(launchedUnderLock, "the held lock keeps the start from launching")
        XCTAssertNil(handoff.requests[project.id], "the sheet closed")
        XCTAssertNil(handoff.errors[project.id])
        let start = try XCTUnwrap(handoff.newSessionStart)
        await start.value
        XCTAssertEqual(processes.count, 1, "one start")
        XCTAssertEqual(vm.terminalSessions[project.id]?.count, 1, "one session row")
    }

    /// Send takes its switch ticket before the sheet closes: a session the
    /// owner selects after Send, before the start ran, stays on screen —
    /// the last action wins (#2850).
    func testASelectionAfterSendWinsOverTheNewSession() async throws {
        let (handoff, vm, project) = try await makeHandoffFixture()
        let other = try await runningSession(vm, project)
        vm.setLayout(filesAlone, projectID: project.id)
        handoff.handQuery("why", project: project, origin: CodeQuestionOrigin(path: "", line: 0, selection: nil))

        let sent = await handoff.send(to: .newSession(.claude), workbenchID: project.id)
        // Its ticket is taken before its first await, before the start runs.
        await vm.open(other)
        let start = try XCTUnwrap(handoff.newSessionStart)
        await start.value

        XCTAssertTrue(sent)
        let new = try XCTUnwrap(vm.terminalSessions[project.id]?.first { $0.id != other.id }, "the start ran")
        let visible = vm.layout(projectID: project.id).visiblePanes
        XCTAssertTrue(visible.contains(.session(other.id)), "the later selection stays: \(visible)")
        XCTAssertFalse(visible.contains(.session(new.id)), "the earlier Send does not take the screen: \(visible)")
    }

    /// A session waiting on a permission prompt is never sent a Return —
    /// it would answer the prompt.
    func testASessionWaitingForApprovalIsRefused() async throws {
        let (handoff, vm, project) = try await makeHandoffFixture()
        let session = try await runningSession(vm, project)
        stored.storeAgentState(session.id, "approval")
        await agentStates.poll()
        handoff.handQuery("why", project: project, origin: CodeQuestionOrigin(path: "", line: 0, selection: nil))
        XCTAssertEqual(handoff.choices(workbenchID: project.id).map(\.isWaitingForApproval), [true])
        XCTAssertEqual(handoff.defaultTarget(workbenchID: project.id), .newSession(.claude))

        let sent = await handoff.send(to: .session(session.id), workbenchID: project.id)

        XCTAssertFalse(sent)
        XCTAssertTrue(processes[0].inputs.isEmpty)
        XCTAssertNotNil(handoff.requests[project.id], "the sheet stays")
        XCTAssertEqual(handoff.errors[project.id],
                       "That session is waiting for a permission answer. Answer it in the terminal first.")
    }

    private func runDuringRead() { duringRead?() }

    /// An idle session as the last poll saw it, and a request for it.
    private func handedAfterAPoll() async throws -> (CodeHandoffCenter, Workbench, TerminalSession) {
        let (handoff, vm, project) = try await makeHandoffFixture()
        keptModel = vm
        let session = try await runningSession(vm, project)
        stored.storeAgentState(session.id, "waiting")
        await agentStates.poll()
        handoff.handQuery("why", project: project, origin: CodeQuestionOrigin(path: "", line: 0, selection: nil))
        return (handoff, project, session)
    }

    private func assertNothingSent(
        _ handoff: CodeHandoffCenter, _ project: Workbench, _ session: TerminalSession, error: String, line: UInt = #line
    ) async {
        let sent = await handoff.send(to: .session(session.id), workbenchID: project.id)
        XCTAssertFalse(sent, line: line)
        XCTAssertTrue(processes.allSatisfy { $0.inputs.isEmpty }, "nothing pasted", line: line)
        XCTAssertNotNil(handoff.requests[project.id], "the sheet stays", line: line)
        XCTAssertEqual(handoff.errors[project.id], error, line: line)
    }

    /// The states are read at Send, not taken from the last poll.
    func testEventsLostSinceTheLastPollGetNoPaste() async throws {
        let (handoff, project, session) = try await handedAfterAPoll()
        stored.loseEvents(session.id)

        await assertNothingSent(handoff, project, session, error: "Watchtower lost that agent's events, so a permission prompt "
            + "may be open. Start the session again, or pick another.")
    }

    func testAnApprovalSinceTheLastPollGetsNoPaste() async throws {
        let (handoff, project, session) = try await handedAfterAPoll()
        stored.storeAgentState(session.id, "approval")

        await assertNothingSent(handoff, project, session,
                                error: "That session is waiting for a permission answer. Answer it in the terminal first.")
    }

    func testAFailedStateReadBeforeThePasteGetsNoPaste() async throws {
        let (handoff, project, session) = try await handedAfterAPoll()
        stored.failReads()

        await assertNothingSent(handoff, project, session,
                                error: "Watchtower could not read that session's state, so nothing was sent. Try again.")
    }

    /// The text was meant for the run Send was pressed for, not the next one.
    func testARelaunchDuringTheStateReadGetsNoPaste() async throws {
        let (handoff, project, session) = try await handedAfterAPoll()
        duringRead = { [weak self] in
            self?.duringRead = nil
            self?.processes[0].exit(0)
            self?.terminals.start(session, fresh: false)
        }

        await assertNothingSent(handoff, project, session,
                                error: "That session is no longer running. Pick another or start a new one.")
        XCTAssertTrue(terminals.liveIDs.contains(session.id), "the next run is up")
    }

    /// Cancel during the read: nothing pasted, and no error for a closed sheet.
    func testCancelDuringTheStateReadStopsThePaste() async throws {
        let (handoff, project, session) = try await handedAfterAPoll()
        var cancelled = false
        duringRead = {
            handoff.cancel(workbenchID: project.id)
            cancelled = true
        }

        let sent = await handoff.send(to: .session(session.id), workbenchID: project.id)

        XCTAssertTrue(cancelled, "Send read the states")
        XCTAssertFalse(sent)
        XCTAssertTrue(processes[0].inputs.isEmpty)
        XCTAssertNil(handoff.errors[project.id])
    }

    func testASessionThatEndedKeepsTheSheetWithAnError() async throws {
        let (handoff, vm, project) = try await makeHandoffFixture()
        let session = try await runningSession(vm, project)
        handoff.handQuery("why", project: project, origin: CodeQuestionOrigin(path: "", line: 0, selection: nil))
        processes[0].exit(0)

        let sent = await handoff.send(to: .session(session.id), workbenchID: project.id)

        XCTAssertFalse(sent)
        XCTAssertTrue(processes[0].inputs.isEmpty)
        XCTAssertEqual(handoff.errors[project.id], "That session is no longer running. Pick another or start a new one.")
    }

    func testNothingToHandBeepsAndOpensNoSheet() async throws {
        let (handoff, _, project) = try await makeHandoffFixture()
        let empty = try await CodeQuestionSurface.createConversation(
            workbenchID: project.id, origin: CodeQuestionOrigin(path: "a.go", line: 1, selection: nil),
            choice: .init(provider: .claude, model: ""), dbPool: pool)
        await handoff.handConversation(CodeQuestionRef(
            project: project, root: project.mainCodeRoot, conversationID: empty, origin: CodeQuestionOrigin(path: "a.go", line: 1, selection: nil)))
        handoff.handQuery("   ", project: project, origin: CodeQuestionOrigin(path: "", line: 0, selection: nil))
        XCTAssertNil(handoff.requests[project.id])
        XCTAssertEqual(beeps, 2)
    }

    func testCancelClosesTheSheet() async throws {
        let (handoff, _, project) = try await makeHandoffFixture()
        handoff.handQuery("why", project: project, origin: CodeQuestionOrigin(path: "", line: 0, selection: nil))
        handoff.cancel(workbenchID: project.id)
        XCTAssertNil(handoff.requests[project.id])
        let sent = await handoff.send(to: .newSession(.claude), workbenchID: project.id)
        XCTAssertFalse(sent)
        XCTAssertTrue(processes.isEmpty)
    }

    // MARK: - Both agents (board #399)

    /// The sheet lists the running sessions of both agents and a new session
    /// of each; a new Codex session gets the text as its first prompt, and
    /// with Codex the default a new session is Codex's.
    func testHandToSessionListsBothAgents() async throws {
        let (handoff, vm, project) = try await makeHandoffFixture()
        terminals.agentLaunchArgs = { _, _, _ in AgentLaunchArgs(binary: "/Users/example/bin/codex", pathPrepend: "", args: []) }
        await vm.newSession(projectID: project.id, agent: .claude)
        await vm.newSession(projectID: project.id, agent: .codex)
        let kinds = handoff.choices(workbenchID: project.id).map(\.session.kind)
        XCTAssertEqual(Set(kinds), [.claude, .codex], "both agents' running sessions are offered")
        XCTAssertEqual(handoff.newSessionChoices(workbenchID: project.id).map(\.title),
                       ["New Claude Code session", "New Codex session", "New OpenCode session",
                        "New Antigravity session", "New Copilot session"])

        vm.readDefaultAgent = { .codex }
        await vm.reload()
        handoff.handQuery("why", project: project, origin: CodeQuestionOrigin(path: "", line: 0, selection: nil))
        let sent = await handoff.send(to: .newSession(.codex), workbenchID: project.id)
        XCTAssertTrue(sent)
        await handoff.newSessionStart?.value
        let rows = try await pool.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: project.id) }
        XCTAssertEqual(rows.filter { $0.kind == .codex }.count, 2, "the hand-off started a Codex session")
    }

    /// A workbench whose status says Codex is missing offers its new session
    /// disabled.
    func testHandToSessionDisablesAMissingAgent() async throws {
        let runner = FakeCLIRunner(stdout: Data(
            #"{"skill":"unchanged","hook":true,"mcp":true,"codex":{"found":false,"skill":false,"hooks_trusted":null,"imported_duplicates":false}}"#
                .utf8))
        let (handoff, _, project) = try await makeHandoffFixture()
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: runner), defaults: defaults)
        handoff.workbenches = vm
        await vm.refreshInstallStatus(projectID: project.id)
        let choices = handoff.newSessionChoices(workbenchID: project.id)
        XCTAssertEqual(choices.map(\.title), [
            "New Claude Code session", "New Codex session (not installed)", "New OpenCode session (not installed)",
            "New Antigravity session (not installed)", "New Copilot session (not installed)"
        ])
        XCTAssertEqual(choices.map(\.isAvailable), [true, false, false, false, false],
                       "a CLI whose status does not name an agent cannot start it")
        XCTAssertEqual(handoff.defaultTarget(workbenchID: project.id), .newSession(.claude))
    }

    /// The status the CLI really prints (Go's golden, and its row for an
    /// agent that is not installed) decides Copilot's entry in the three
    /// places that start a session: the New session menus, Work on It's menu
    /// and Hand to session.
    func testTheCLIsStatusDecidesCopilotInEveryMenu() async throws {
        let (handoff, _, project) = try await makeHandoffFixture()
        let targetID = try await pool.write { db -> Int64 in
            let id = try TestDatabase.insertTarget(db)
            try db.execute(sql: "UPDATE targets SET project_id = ? WHERE id = ?", arguments: [project.id, id])
            return id
        }
        let fetched = try await pool.read { try TargetQueries.fetchByID($0, id: Int(targetID)) }
        let target = try XCTUnwrap(fetched)
        for found in [true, false] {
            let runner = FakeCLIRunner(stdout: try Self.goStatus(copilotFound: found))
            let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: runner), defaults: defaults)
            handoff.workbenches = vm
            await vm.refreshInstallStatus(projectID: project.id)
            let status = try XCTUnwrap(vm.installStatus[project.id])
            XCTAssertEqual(status.agents.map(\.id), ["claude", "codex", "opencode", "agy", "copilot"])
            XCTAssertFalse(status.needsRepair, "a missing Copilot asks for no Repair")

            let expected: [AgentKind: Bool] = [.claude: true, .codex: true, .opencode: true, .agy: true, .copilot: found]
            let menu = AgentChoicePresentation.newSessionAgentChoices { vm.agentAvailable($0, projectID: project.id) }
            XCTAssertEqual(availability(menu), expected, "New session")
            XCTAssertEqual(availability(handoff.newSessionChoices(workbenchID: project.id)), expected, "Hand to session")

            let others = WorkOnTargetButton.otherAgents(target, vm: vm)
            XCTAssertEqual(availability(others), expected.filter { $0.key != vm.defaultAgent }, "Work on It")
            XCTAssertEqual(others.first { $0.agent == .copilot }?.hint == nil, found, "a missing agent says why")
        }
    }

    private func availability(_ choices: [AgentChoice]) -> [AgentKind: Bool] {
        Dictionary(uniqueKeysWithValues: choices.map { ($0.agent, $0.isAvailable) })
    }

    /// `integrate status --json` from Go's golden; not found is the row
    /// `statusParts` (`cmd/integrate_workbench.go`) gives without a binary.
    private static func goStatus(copilotFound: Bool) throws -> Data {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // CodeNav
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("cmd/testdata/integrate_status_codex.golden.json")
        let data = try Data(contentsOf: url)
        guard !copilotFound else { return data }
        var object = try XCTUnwrap(try JSONSerialization.jsonObject(with: data) as? [String: Any])
        var agents = try XCTUnwrap(object["agents"] as? [[String: Any]])
        let index = try XCTUnwrap(agents.firstIndex { $0["id"] as? String == "copilot" })
        agents[index]["found"] = false
        agents[index]["state"] = "absent"
        object["agents"] = agents
        return try JSONSerialization.data(withJSONObject: object)
    }
}

/// Whether a Send returned true, read while its task may still run.
@MainActor
private final class SentFlag {
    var value = false
}
