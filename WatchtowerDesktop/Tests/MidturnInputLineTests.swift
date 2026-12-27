import Foundation
import GRDB
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The composer's and the courier's line into an agent with no mid-turn input (`AgentSessionCaps.midturnInput`:
/// GitHub Copilot), as Go's `sessionline.GateWith` and `MayReturn` decide it: a run's mark alone is no idle prompt,
/// and a Return never follows into a turn or a dialog that began after the paste. Claude Code and Codex keep their rules.
@MainActor
final class MidturnInputLineTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var folder: URL!
    private var process: FakeTerminalSession!
    private var center: TerminalCenter!
    private var delivery: SessionLineDelivery!
    private var status: SessionAgentStatus?
    private var clock: LinkTestClock!
    /// Runs in the pause between the paste and the Return.
    private var duringPause: (() -> Void)?

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt midturn \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        resetRun()
        let clock = LinkTestClock(Date())
        self.clock = clock
        center = TerminalCenter(
            makeProcess: { [weak self] in self?.process },
            signaller: ProcessGroupSignaller(signal: { _, _ in }, isAlive: { _ in false }, sleep: { _ in })
        )
        center.shell = { "/bin/zsh" }
        center.copyToClipboard = { _ in }
        center.transcriptExists = { _ in true }
        delivery = SessionLineDelivery(terminalCenter: center)
        delivery.now = { clock.now }
        delivery.needsApproval = { [weak self] _ in self?.status?.state.kind == .needsApproval }
        delivery.hasHookState = { [weak self] _ in self?.status?.hooksReported == true }
        // The first read comes before the paste; one after the paste sees what the pause brought.
        delivery.refreshStates = { [weak self] in
            if let self, !self.process.inputs.isEmpty {
                duringPause?()
                duringPause = nil
            }
            return true
        }
    }

    override func tearDown() {
        try? FileManager.default.removeItem(at: folder)
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    // MARK: - Harness

    /// The next session's process, with nothing typed yet.
    private func resetRun() {
        process = FakeTerminalSession()
        status = nil
        duringPause = nil
    }

    private static let copilot = TerminalSession.Kind(rawValue: "copilot")
    private static let hosts = [true, false]

    private var returns: Int { process.inputs.filter { $0 == [0x0D] }.count }
    private func pastes(of text: String) -> Int {
        process.inputs.filter { String(bytes: $0, encoding: .utf8)?.contains(text) == true }.count
    }

    private func control() -> SessionControl {
        SessionControl(dbPool: pool, terminalCenter: center, lineDelivery: delivery,
                       status: { [weak self] _ in self?.status }, now: { [clock] in clock?.now ?? Date() })
    }

    private func start(_ kind: TerminalSession.Kind) async throws -> Int64 {
        let acme = folder.appendingPathComponent(UUID().uuidString).path
        try FileManager.default.createDirectory(atPath: acme, withIntermediateDirectories: true)
        let session = try await pool.write { db in
            try TerminalSessionQueries.create(db, .init(
                projectID: TestDatabase.insertWorkbench(db, folder: acme), kind: kind, title: "Ship it",
                folderPath: acme, agentSessionID: UUID().uuidString.lowercased()
            ))
        }
        center.start(session, fresh: true, launchArgs: kind == .claude
            ? nil : AgentLaunchArgs(binary: "/Users/example/bin/\(kind.rawValue)", pathPrepend: "", args: []))
        XCTAssertTrue(center.liveIDs.contains(session.id))
        return session.id
    }

    private func set(_ kind: SessionSwitcherPresentation.State.Kind, hook: Bool = true, mark: Bool = false, live: Bool = true) {
        status = SessionAgentStatus(
            sessionID: 1, workbenchID: 1, workbenchName: "acme", title: "Ship it", state: .init(kind: kind, live: live),
            at: hook ? SessionAgentStatus.formatStamp(clock.now) : nil, runMarked: mark
        )
    }

    private func model(_ session: Int64, _ kind: TerminalSession.Kind) -> WorkchatModel {
        WorkchatModel(sessionID: session, control: control(), lineDelivery: delivery, kind: { kind },
                      now: { [clock] in clock?.now ?? Date() })
    }

    private func caption(_ model: WorkchatModel, working: Bool = false) -> String? {
        model.outgoing.first.flatMap {
            WorkchatOutgoing.caption(state: $0.state, working: working, holdsUntilIdle: model.holdsUntilIdle,
                                     holdReason: $0.holdReason)
        }
    }

    // MARK: - Before the paste

    /// Go's `TestGate_CopilotOnlyAfterATurnEnded`, row for row.
    func testACopilotLineGoesOnlyOnceATurnEnded() async throws {
        let session = try await start(Self.copilot)
        let control = control()

        set(.running, hook: false)
        XCTAssertEqual(control.lineCheck(session), .hold(.noTurnYet), "started, no prompt yet")
        set(.running, hook: false, mark: true)
        XCTAssertEqual(control.lineCheck(session), .hold(.agentBusy), "the mark: a turn is starting")
        set(.working)
        XCTAssertEqual(control.lineCheck(session), .hold(.agentBusy))
        set(.needsApproval)
        XCTAssertEqual(control.lineCheck(session), .hold(.needsApproval))
        set(.stopped)
        XCTAssertEqual(control.lineCheck(session), .go)
        status = nil
        XCTAssertEqual(control.lineCheck(session), .sessionGone)
    }

    /// The rule is the capability's, not the agent's name.
    func testTheMarkRuleGoesByTheCapability() async throws {
        let session = try await start(Self.copilot)
        let claude = AgentSessionCaps.of(.claude)
        let control = SessionControl(dbPool: pool, terminalCenter: center, lineDelivery: delivery,
                                     status: { [weak self] _ in self?.status }, caps: { _ in claude })

        set(.running, hook: false, mark: true)
        XCTAssertEqual(control.lineCheck(session), .go)
        set(.working)
        XCTAssertTrue(control.mayReturn(session))
    }

    /// Claude Code and Codex: a marked run takes the line, a Return follows it into a turn, and a run with no hook
    /// state holds the line as before.
    func testClaudeAndCodexKeepTheMarkAndTheReturn() async throws {
        for kind in [TerminalSession.Kind.claude, .codex] {
            resetRun()
            let session = try await start(kind)
            let control = control()
            set(.running, hook: false, mark: true)
            XCTAssertEqual(control.lineCheck(session), .go, kind.rawValue)
            XCTAssertEqual(control.workchatLineCheck(session), .go, kind.rawValue)
            set(.running, hook: false)
            XCTAssertEqual(control.lineCheck(session), .hold(.agentBusy), kind.rawValue)

            set(.stopped)
            duringPause = { [weak self] in self?.set(.working) }
            let model = model(session, kind)
            model.draft = "Line for \(kind.rawValue)"
            await model.send()
            XCTAssertEqual(model.outgoing.first?.state, .sent, kind.rawValue)
            XCTAssertEqual(returns, 1, kind.rawValue)
        }
    }

    // MARK: - The composer

    /// A fresh Copilot session: the composer takes the line, says why it waits and what to do, and sends it once,
    /// when the turn the owner started in the terminal ended.
    func testAFreshCopilotSessionSaysHowTheFirstLineGoes() async throws {
        let session = try await start(Self.copilot)
        set(.running, hook: false)
        let model = model(session, Self.copilot)
        model.draft = "Then run the linter"

        await model.send()

        XCTAssertEqual(model.outgoing.first?.state, .queued)
        XCTAssertEqual(caption(model), "Waiting: sends after a turn ends. Start one in the terminal")

        set(.running, hook: false, mark: true)
        await delivery.deliverHeld()
        XCTAssertEqual(model.outgoing.first?.holdReason, .agentBusy)
        set(.working)
        await delivery.deliverHeld()
        XCTAssertEqual(caption(model, working: true), "Queued · sends when the agent stops")
        XCTAssertTrue(process.inputs.isEmpty, "nothing typed before the turn's end")

        set(.stopped)
        await delivery.deliverHeld()
        await delivery.deliverHeld()
        XCTAssertEqual(model.outgoing.first?.state, .sent)
        XCTAssertEqual(pastes(of: "Then run the linter"), 1)
        XCTAssertEqual(returns, 1)
    }

    /// The session's status as the app reads it: its row, so also after an app restart.
    private func readStatus(_ session: Int64) async throws -> SessionAgentStatus? {
        let rows = try await pool.read { try TerminalSessionQueries.fetchAgentStates($0, liveIDs: [session]) }
        return SessionAgentStatus.resolve(rows, liveIDs: [session], startedAt: [session: clock.now], now: clock.now)[session]
    }

    /// Copilot's hooks did not go in, so nothing ever reports: the bubble says that instead of a promise, also after a
    /// turn in the terminal and with the state read from the row alone. Nothing is typed; Cancel gives the text back.
    func testALineToASessionWithoutHooksSaysTheyAreMissing() async throws {
        let session = try await start(Self.copilot)
        try await HookNotice.record(
            "Watchtower's Copilot hooks are not installed, so the board will not follow this session: x. "
                + "Watchtower tries again at the next start.",
            row: session, agent: "Copilot", in: pool
        )
        status = try await readStatus(session)
        XCTAssertEqual(control().lineCheck(session), .hold(.hooksMissing))
        let model = model(session, Self.copilot)
        model.draft = "Then run the linter"
        await model.send()
        await delivery.deliverHeld()

        XCTAssertEqual(model.outgoing.first?.state, .queued)
        XCTAssertEqual(caption(model), "Cannot send: the agent's hooks are missing, so Watchtower cannot see when it is free. "
            + "Type in the terminal")
        XCTAssertTrue(process.inputs.isEmpty)

        model.cancel(try XCTUnwrap(model.outgoing.first?.id))
        XCTAssertTrue(model.outgoing.isEmpty)
        XCTAssertEqual(model.draft, "Then run the linter")
    }

    /// The hooks went in, whatever else the start notice says: the first turn is what the line waits for. So does a
    /// session whose next launch put the hooks in.
    func testALineToASessionWithHooksWaitsForItsFirstTurn() async throws {
        let session = try await start(Self.copilot)
        status = try await readStatus(session)
        XCTAssertEqual(control().lineCheck(session), .hold(.noTurnYet), "no notice")

        let doubt = "Watchtower could not check for an earlier Copilot conversation of this session: x. A new conversation starts."
        let missing = "Watchtower's Copilot hooks are not installed, so the board will not follow this session: x. "
            + "Watchtower tries again at the next start."
        for sentence in [doubt, missing, nil] {
            try await HookNotice.record(sentence, row: session, agent: "Copilot", in: pool)
            status = try await readStatus(session)
            XCTAssertEqual(control().lineCheck(session), .hold(sentence == missing ? .hooksMissing : .noTurnYet), sentence ?? "none")
        }
    }

    /// The owner changes their mind: Cancel gives the text back.
    func testAFreshCopilotSessionsLineCanBeCancelled() async throws {
        let session = try await start(Self.copilot)
        set(.running, hook: false)
        let model = model(session, Self.copilot)
        model.draft = "Then run the linter"
        await model.send()

        model.cancel(try XCTUnwrap(model.outgoing.first?.id))

        XCTAssertTrue(model.outgoing.isEmpty)
        XCTAssertEqual(model.draft, "Then run the linter")
    }

    /// The session closes while its line waits: not sent, the text is back.
    func testACopilotSessionClosedWhileTheLineWaitsGivesTheTextBack() async throws {
        let session = try await start(Self.copilot)
        set(.running, hook: false, mark: true)
        let model = model(session, Self.copilot)
        model.draft = "Then run the linter"
        await model.send()
        XCTAssertEqual(model.outgoing.first?.state, .queued)

        process.exit(0)
        await delivery.deliverHeld()

        XCTAssertEqual(model.outgoing.first?.state, .notSent)
        XCTAssertEqual(model.draft, "Then run the linter")
        XCTAssertTrue(process.inputs.isEmpty)
    }

    // MARK: - Between the paste and the Return

    /// A turn or a dialog that begins after the paste withholds the Return, under a v2 and a v1-only host: the bubble
    /// asks for it, the line is not sent and is never pasted again.
    func testATurnOrADialogDuringThePasteWithholdsTheReturn() async throws {
        let cases: [(String, SessionSwitcherPresentation.State.Kind, hook: Bool)] = [
            ("a turn", .working, true), ("a dialog", .needsApproval, true), ("a new run's mark", .running, false)
        ]
        for hostDelivers in Self.hosts {
            for (name, kind, hook) in cases {
                resetRun()
                let label = "\(name), v2 host \(hostDelivers)"
                process.hostDelivers = hostDelivers
                let session = try await start(Self.copilot)
                set(.stopped)
                duringPause = { [weak self] in self?.set(kind, hook: hook, mark: !hook) }
                let model = model(session, Self.copilot)
                model.draft = "Then run the linter"

                await model.send()

                XCTAssertNil(duringPause, "the pause was reached: \(label)")
                XCTAssertEqual(model.outgoing.first?.state, .typed, label)
                XCTAssertEqual(caption(model), "Typed into the terminal, not sent: press Return there ·", label)
                XCTAssertNil(delivery.submittedAt(session), label)
                set(.stopped)
                await delivery.deliverHeld()
                XCTAssertEqual(pastes(of: "Then run the linter"), 1, label)
                XCTAssertEqual(returns, 0, label)
            }
        }
    }

    /// A line held first keeps the Return rule on its later try.
    func testAHeldLineKeepsTheReturnRule() async throws {
        let session = try await start(Self.copilot)
        set(.working)
        let model = model(session, Self.copilot)
        model.draft = "Then run the linter"
        await model.send()
        XCTAssertEqual(model.outgoing.first?.state, .queued)

        set(.stopped)
        duringPause = { [weak self] in self?.set(.working) }
        await delivery.deliverHeld()

        XCTAssertEqual(model.outgoing.first?.state, .typed)
        XCTAssertEqual(returns, 0)
    }

    /// The session closes in the pause: no Return, the line is not reported sent.
    func testACopilotSessionClosedDuringThePasteSendsNoReturn() async throws {
        for hostDelivers in Self.hosts {
            resetRun()
            process.hostDelivers = hostDelivers
            let session = try await start(Self.copilot)
            set(.stopped)
            // The states read after the exit: the session is listed, not live.
            duringPause = { [weak self] in
                self?.process.exit(0)
                self?.set(.notStarted, hook: false, live: false)
            }
            let model = model(session, Self.copilot)
            model.draft = "Then run the linter"

            await model.send()

            XCTAssertNotEqual(model.outgoing.first?.state, .sent, "v2 host \(hostDelivers)")
            XCTAssertNil(delivery.submittedAt(session))
            XCTAssertEqual(returns, 0, "v2 host \(hostDelivers)")
        }
    }

    // MARK: - The courier

    /// The Watchman courier's line (a phone's line the Mac types) follows both rules.
    func testTheCourierFollowsBothRules() async throws {
        let session = try await start(Self.copilot)
        let control = control()
        func send() async -> WatchmanJournalViewModel.CourierOutcome {
            await AppState.courierLine("Watchman decided: global", itemID: 7, sessionID: session, delivery: delivery,
                                       control: control, center: center, mayType: { true }, onHeld: { _ in })
        }
        set(.running, hook: false, mark: true)
        let marked = await send()
        XCTAssertEqual(marked, .delivered(.held))
        XCTAssertTrue(process.inputs.isEmpty)

        set(.stopped)
        duringPause = { [weak self] in self?.set(.working) }
        let interrupted = await send()
        XCTAssertEqual(interrupted, .delivered(.typed))
        XCTAssertEqual(returns, 0)
    }
}
