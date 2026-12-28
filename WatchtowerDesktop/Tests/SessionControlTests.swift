import Foundation
import GRDB
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerSync
import WatchtowerTestSupport

/// `SessionControl`: the Mac-side gates a line, an Esc and a permission
/// answer pass, shared by the phone's handlers and the Workchat composer
/// (#711). No device grants here: those stay the phone's.
@MainActor
final class SessionControlTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var folder: URL!
    private var processes: [FakeTerminalSession] = []
    private var center: TerminalCenter!
    private var delivery: SessionLineDelivery!
    private var statuses: [Int64: SessionAgentStatus] = [:]
    private var clock: LinkTestClock!
    private var workbenchID: Int64 = 0

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt control \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        processes = []
        statuses = [:]
        clock = LinkTestClock(Date())
        center = TerminalCenter(
            makeProcess: { [weak self] in
                let process = FakeTerminalSession()
                self?.processes.append(process)
                return process
            },
            signaller: ProcessGroupSignaller(signal: { _, _ in }, isAlive: { _ in false }, sleep: { _ in })
        )
        center.shell = { "/bin/zsh" }
        center.copyToClipboard = { _ in }
        center.transcriptExists = { _ in true }
        delivery = SessionLineDelivery(terminalCenter: center)
        delivery.refreshStates = { true }
        let deliveryClock = try XCTUnwrap(clock)
        delivery.now = { deliveryClock.now }
        delivery.needsApproval = { [weak self] in self?.statuses[$0]?.state.kind == .needsApproval }
        delivery.hasHookState = { _ in true }
    }

    override func tearDown() {
        try? FileManager.default.removeItem(at: folder)
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    // MARK: - Harness

    private var typed: [[UInt8]] { processes.flatMap(\.inputs) }

    private func makeControl() throws -> SessionControl {
        let clock = try XCTUnwrap(clock)
        return SessionControl(
            dbPool: pool, terminalCenter: center, lineDelivery: delivery,
            status: { [weak self] in self?.statuses[$0] },
            now: { clock.now }
        )
    }

    private func liveSession(subfolder: String? = nil, kind: TerminalSession.Kind = .claude) async throws -> Int64 {
        let acme = subfolder.map { folder.appendingPathComponent($0).path } ?? folder.path
        try FileManager.default.createDirectory(atPath: acme, withIntermediateDirectories: true)
        let session = try await pool.write { db -> TerminalSession in
            let project = try TestDatabase.insertWorkbench(db, folder: acme)
            return try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: kind, title: "Ship it", folderPath: acme,
                agentSessionID: kind == .claude ? UUID().uuidString.lowercased() : nil
            ))
        }
        workbenchID = try XCTUnwrap(session.projectID)
        center.start(session, fresh: true,
                     launchArgs: kind == .codex ? AgentLaunchArgs(binary: "/Users/example/bin/codex", pathPrepend: "", args: []) : nil)
        XCTAssertTrue(center.liveIDs.contains(session.id))
        return session.id
    }

    private func setState(
        _ sessionID: Int64,
        _ kind: SessionSwitcherPresentation.State.Kind,
        at: String? = "2026-10-12T10:00:00.000Z",
        terminalDialog: Bool = false
    ) {
        statuses[sessionID] = SessionAgentStatus(
            sessionID: sessionID, workbenchID: workbenchID, workbenchName: "acme", title: "Ship it",
            state: .init(kind: kind, live: true), at: at, terminalDialog: terminalDialog
        )
    }

    @discardableResult
    private func request(
        _ sessionID: Int64,
        status: String = "pending",
        tool: String = "Bash",
        summary: String = "make test"
    ) async throws -> Int64 {
        let workbench = workbenchID
        let created = SessionAgentStatus.formatStamp(clock.now.addingTimeInterval(-5))
        return try await pool.write { db in
            try db.execute(
                sql: """
                    INSERT INTO permission_requests
                        (terminal_session_id, workbench_id, tool_name, summary, summary_clipped, status, created_at)
                    VALUES (?, ?, ?, ?, 0, ?, ?)
                    """,
                arguments: [sessionID, workbench, tool, summary, status, created]
            )
            return db.lastInsertedRowID
        }
    }

    private func row(_ id: Int64) throws -> Row? {
        try pool.read { try Row.fetchOne($0, sql: "SELECT * FROM permission_requests WHERE id = ?", arguments: [id]) }
    }

    // MARK: - Line check

    func testLineCheckGoWhenIdleAndPromptEmpty() async throws {
        let session = try await liveSession()
        setState(session, .stopped)

        XCTAssertEqual(try makeControl().lineCheck(session), .go)
    }

    func testLineHoldsNeedsApproval() async throws {
        let session = try await liveSession()
        setState(session, .needsApproval)

        XCTAssertEqual(try makeControl().lineCheck(session), .hold(.needsApproval))
    }

    /// Lost events hold every line and the Esc, whatever kind the row reads:
    /// a permission prompt may be up unseen.
    func testLostEventsHoldBothLineChecksAndTheEsc() async throws {
        let session = try await liveSession()
        for kind in [SessionSwitcherPresentation.State.Kind.working, .stopped, .waitingOnAsk] {
            statuses[session] = SessionAgentStatus(
                sessionID: session, workbenchID: workbenchID, workbenchName: "acme", title: "Ship it",
                state: .init(kind: kind, live: true, eventsLost: true), at: "2026-10-12T10:00:00.000Z"
            )
            let control = try makeControl()

            XCTAssertEqual(control.lineCheck(session), .hold(.eventsLost), "\(kind)")
            XCTAssertEqual(control.workchatLineCheck(session), .hold(.eventsLost), "\(kind)")
            let interrupted = try await control.interrupt(session)
            XCTAssertEqual(interrupted, .eventsLost, "\(kind)")
        }
        XCTAssertTrue(typed.isEmpty, "no Esc into a prompt nobody sees")
    }

    func testLineHoldsAgentBusyWhenWorking() async throws {
        let session = try await liveSession()
        setState(session, .working)

        XCTAssertEqual(try makeControl().lineCheck(session), .hold(.agentBusy))
    }

    /// A line submitted 10 s ago, and no hook stamp newer than it: the agent
    /// is turning to it, so the next line waits.
    func testLineHoldsAgentBusyJustAfterSubmit() async throws {
        let session = try await liveSession()
        setState(session, .stopped)
        let control = try makeControl()
        let sent = await delivery.deliverLine("First", key: .input("action-1"), sessionID: session) { _ in }
        XCTAssertEqual(sent, .submitted)
        XCTAssertEqual(control.lineCheck(session), .hold(.agentBusy))

        clock.advance(10)
        XCTAssertEqual(control.lineCheck(session), .hold(.agentBusy), "within the settle, no newer hook")

        setState(session, .stopped, at: SessionAgentStatus.formatStamp(clock.now))
        XCTAssertEqual(control.lineCheck(session), .go, "a hook stamp after the submit")
    }

    func testLineHoldsPromptHasText() async throws {
        let session = try await liveSession()
        setState(session, .stopped)
        processes[0].onOwnerInput?(Array("fix the".utf8))

        XCTAssertEqual(try makeControl().lineCheck(session), .hold(.promptHasText))
    }

    func testWorkchatLineCheckGoesWhileWorking() async throws {
        let session = try await liveSession()
        setState(session, .working)

        XCTAssertEqual(try makeControl().workchatLineCheck(session), .go)
        XCTAssertTrue(try makeControl().isWorking(session))
    }

    func testWorkchatLineCheckHoldsOnApproval() async throws {
        let session = try await liveSession()
        setState(session, .needsApproval)

        XCTAssertEqual(try makeControl().workchatLineCheck(session), .hold(.needsApproval))
    }

    func testWorkchatLineCheckHoldsOnPromptText() async throws {
        let session = try await liveSession()
        setState(session, .working)
        processes[0].onOwnerInput?(Array("fix the".utf8))

        XCTAssertEqual(try makeControl().workchatLineCheck(session), .hold(.promptHasText))
    }

    func testWorkchatLineCheckHoldsJustSubmitted() async throws {
        let session = try await liveSession()
        setState(session, .working)
        let control = try makeControl()
        let sent = await delivery.deliverLine("First", key: .input("action-1"), sessionID: session) { _ in }
        XCTAssertEqual(sent, .submitted)

        XCTAssertEqual(control.workchatLineCheck(session), .hold(.agentBusy))
    }

    func testWorkchatLineCheckSessionGoneWithoutStatus() async throws {
        let session = try await liveSession()

        XCTAssertEqual(try makeControl().workchatLineCheck(session), .sessionGone)
    }

    /// The Workchat check differs from the phone's only where the agent
    /// works (Working, Agents working): every other kind, a session not
    /// live and a run with no hook state yet answer as `lineCheck` does.
    func testWorkchatLineCheckMatchesLineCheckExceptWhileWorking() async throws {
        let session = try await liveSession()
        let control = try makeControl()
        for kind in SessionSwitcherPresentation.State.Kind.allCases {
            for live in [true, false] {
                for (at, runMarked) in [("2026-10-12T10:00:00.000Z", false), (nil, false), (nil, true)] as [(String?, Bool)] {
                    statuses[session] = SessionAgentStatus(
                        sessionID: session, workbenchID: workbenchID, workbenchName: "acme", title: "Ship it",
                        state: .init(kind: kind, live: live), at: at, runMarked: runMarked
                    )
                    let label = "\(kind) live=\(live) at=\(at ?? "nil") marked=\(runMarked)"
                    let works = live && (kind == .working || kind == .background)
                    let expected = works ? .go : control.lineCheck(session)
                    XCTAssertEqual(control.workchatLineCheck(session), expected, label)
                }
            }
        }
    }

    /// #2065 §5: the "locked" report reproduced against the state machine —
    /// each state × live × a line just submitted × text in the prompt, with
    /// the answer the spec gives (Working and Agents working go like idle).
    func testWorkchatLineCheckPerState() async throws {
        let control = try makeControl()
        var sessions: [(submitted: Bool, text: Bool, id: Int64)] = []
        for (submitted, text) in [(false, false), (true, false), (false, true), (true, true)] {
            let id = try await liveSession(subfolder: "s\(submitted)-t\(text)")
            if submitted {
                setState(id, .stopped)
                let sent = await delivery.deliverLine("First", key: .input("line-\(id)"), sessionID: id) { _ in }
                XCTAssertEqual(sent, .submitted)
            }
            if text { try XCTUnwrap(processes.last).onOwnerInput?(Array("fix the".utf8)) }
            sessions.append((submitted, text, id))
        }
        // Sub-sessions working is the parent's own turn ended (PROJ-11, #2003): idle.
        let idle: Set<SessionSwitcherPresentation.State.Kind> = [
            .stopped, .finished, .waitingOnAsk, .readyToCheck, .failed, .specReview, .subSessionsWorking
        ]
        for kind in SessionSwitcherPresentation.State.Kind.allCases {
            for live in [true, false] {
                for session in sessions {
                    // The hook stamp predates the submit: the agent has not turned to the line yet.
                    statuses[session.id] = SessionAgentStatus(
                        sessionID: session.id, workbenchID: workbenchID, workbenchName: "acme", title: "Ship it",
                        state: .init(kind: kind, live: live), at: "2026-10-12T10:00:00.000Z"
                    )
                    let expected: SessionControl.LineCheck
                    if kind == .needsApproval {
                        expected = .hold(.needsApproval)
                    } else if !live || !(idle.contains(kind) || kind == .working || kind == .background) {
                        expected = .hold(.agentBusy)
                    } else if session.submitted {
                        expected = .hold(.agentBusy)
                    } else if session.text {
                        expected = .hold(.promptHasText)
                    } else {
                        expected = .go
                    }
                    XCTAssertEqual(
                        control.workchatLineCheck(session.id), expected,
                        "\(kind) live=\(live) submitted=\(session.submitted) text=\(session.text)"
                    )
                }
            }
        }
    }

    /// Agents working in the background, no line just submitted, an empty
    /// prompt: the line goes at once.
    func testBackgroundLineGoesAtOnce() async throws {
        let session = try await liveSession()
        setState(session, .background)

        XCTAssertEqual(try makeControl().workchatLineCheck(session), .go)
    }

    /// PROJ-16 guard: `lineCheck` still holds a working agent. The hub uses it
    /// no more for Claude (`workchatLineCheck`, ask #614); it stays the
    /// strict check for any kind that does not queue a mid-turn line.
    func testPhoneLineCheckStillHoldsWhileWorking() async throws {
        let session = try await liveSession()
        setState(session, .working)

        XCTAssertEqual(try makeControl().lineCheck(session), .hold(.agentBusy))
    }

    // MARK: - The Watchman courier's line (#2732 fix round 4, PROJ-16 (2))

    /// The courier's line, with the agent read from the terminal center's row alone (no workbench cache).
    private func courierLine(
        _ session: Int64,
        control: SessionControl,
        mayType: @escaping @MainActor () async -> Bool = { true },
        onHeld: @escaping (SessionLineDelivery.HeldEvent) -> Void = { _ in }
    ) async -> WatchmanJournalViewModel.CourierOutcome {
        await AppState.courierLine("Watchman decided: global", itemID: 1826, sessionID: session, delivery: delivery,
                                   control: control, center: center, mayType: mayType, onHeld: onHeld)
    }

    /// #2732 fix round R1: a permission prompt shown during the grant read (a CLI call of up to 15 s) is seen — the
    /// state is read again after the grant read, so the window left before the paste is that re-read (PROJ-12).
    func testAPromptShownDuringTheGrantReadHoldsTheCourierLine() async throws {
        let session = try await liveSession()
        setState(session, .working)
        let control = try makeControl()
        var promptShown = false
        var order: [String] = []
        delivery.refreshStates = { [weak self] in
            order.append("read")
            if promptShown { self?.setState(session, .needsApproval) }
            return true
        }

        let sent = await courierLine(session, control: control) {
            order.append("grant")
            promptShown = true
            return true
        }

        XCTAssertEqual(sent, .delivered(.held))
        XCTAssertEqual(order, ["read", "grant", "read"])
        XCTAssertTrue(typed.isEmpty, "nothing typed over a prompt shown during the grant read")
    }

    /// #2732 S2: a courier line cut off mid-way (the host's `.mayBeTyped`) is `.cutOff`, never a typed one.
    func testTheCourierLineCutOffMidWayIsNotDelivered() async throws {
        let session = try await liveSession()
        setState(session, .working)
        processes[0].host.forced = .interrupted

        let sent = await courierLine(session, control: try makeControl())

        XCTAssertEqual(sent, .cutOff)
        processes[0].host.forced = nil
        let next = await courierLine(session, control: try makeControl())
        XCTAssertNotEqual(next, .cutOff, "the mark is the last try's only")
    }

    /// PROJ-12 (#3033): the courier hears how the Return the host held for its line ended.
    func testTheCourierHearsHowItsHeldReturnEnded() async throws {
        let session = try await liveSession()
        setState(session, .working)
        delivery.hasHookState = { _ in true }
        center.toolCallOpen = { _ in true }
        var events: [SessionLineDelivery.HeldEvent] = []
        let heard: (SessionLineDelivery.HeldEvent) -> Void = { events.append($0) }

        let sent = await courierLine(session, control: try makeControl(), onHeld: heard)

        XCTAssertEqual(sent, .delivered(.returnHeld))
        XCTAssertEqual(events, [])
        processes[0].onExit?(0)
        XCTAssertEqual(events, [.tried(.noSession)])
    }

    /// The journal's own line (Correct…, Retry) cut off mid-way counts as unconfirmed, as the courier's.
    func testACutOffCorrectionLineIsUnknown() async throws {
        let session = try await liveSession()
        setState(session, .working)
        processes[0].host.forced = .interrupted

        let sent = await AppState.correctionLine("Watchman decided: global", itemID: 1826, sessionID: session,
                                                 delivery: delivery) { _ in }

        XCTAssertEqual(sent, .unknown)
    }

    /// #2811 (P1): the phone's grant is revoked while the delivery awaits the session's state: the grant is read
    /// again after that await, right before the paste, so nothing is typed and the line leaves the queue.
    func testTheCourierLineIsNotTypedWhenTheGrantIsRevokedDuringTheStateRead() async throws {
        let session = try await liveSession()
        setState(session, .stopped)
        var granted = true
        var grantReads = 0
        delivery.refreshStates = {
            granted = false
            return true
        }

        let sent = await courierLine(session, control: try makeControl()) {
            grantReads += 1
            return granted
        }

        XCTAssertEqual(sent, .delivered(.noSession))
        XCTAssertEqual(grantReads, 1, "read after the state read")
        XCTAssertTrue(typed.isEmpty, "nothing typed once the grant is gone")
        XCTAssertTrue(delivery.heldKeys(sessionID: session).isEmpty)
    }

    /// #2811 review: a line the free synchronous checks refuse (a busy agent's gate, a permission prompt) never
    /// reads the grant — the fresh check is a CLI call, made only for a line that would otherwise go.
    func testALineTheSynchronousChecksRefuseNeverReadsTheGrant() async throws {
        let session = try await liveSession(kind: .codex)
        setState(session, .working)
        var grantReads = 0

        let busy = await courierLine(session, control: try makeControl()) {
            grantReads += 1
            return true
        }
        setState(session, .needsApproval)
        let prompted = await courierLine(session, control: try makeControl()) {
            grantReads += 1
            return true
        }

        XCTAssertEqual(busy, .delivered(.held))
        XCTAssertEqual(prompted, .delivered(.held))
        XCTAssertEqual(grantReads, 0, "no grant read for a line that cannot go")
        XCTAssertTrue(typed.isEmpty)
    }

    /// The grant still held after the state read: the line goes as before.
    func testTheCourierLineGoesWhileTheGrantHolds() async throws {
        let session = try await liveSession()
        setState(session, .stopped)

        let sent = await courierLine(session, control: try makeControl()) { true }

        XCTAssertEqual(sent, .delivered(.submitted))
        XCTAssertFalse(typed.isEmpty)
    }

    /// A Codex session that works holds the courier's line, as it holds a phone's (`lineCheck`): nothing typed.
    func testTheCourierHoldsItsLineForABusyAgent() async throws {
        let session = try await liveSession(kind: .codex)
        setState(session, .working)
        let control = try makeControl()

        let sent = await courierLine(session, control: control)

        XCTAssertEqual(sent, .delivered(.held))
        XCTAssertTrue(typed.isEmpty, "nothing typed into a working Codex session")
        XCTAssertNil(delivery.submittedAt(session))
    }

    /// A line the app submitted a moment ago, and no hook since: the courier's next line waits, for Claude Code too.
    func testTheCourierHoldsItsLineJustAfterASubmit() async throws {
        let session = try await liveSession()
        setState(session, .stopped)
        let control = try makeControl()
        let first = await delivery.deliverLine("First", key: .input("action-1"), sessionID: session) { _ in }
        XCTAssertEqual(first, .submitted)
        let typedBefore = typed

        let sent = await courierLine(session, control: control)

        XCTAssertEqual(sent, .delivered(.held))
        XCTAssertEqual(typed, typedBefore, "nothing more typed")
    }

    /// Claude Code takes a line while it works (`takesLineWhileWorking`), so the courier's goes, as a phone's does.
    /// Fix round 5 (Q1): the agent comes from the terminal center's row, so a session reattached at launch whose
    /// workbench was never opened (an empty workbench cache) still gets the Workchat check.
    func testTheCourierLineGoesIntoAWorkingClaudeSession() async throws {
        let session = try await liveSession()
        setState(session, .working)

        let sent = await courierLine(session, control: try makeControl())

        XCTAssertEqual(sent, .delivered(.submitted))
        XCTAssertFalse(typed.isEmpty)
    }

    func testLineCheckSessionGoneWithoutStatus() async throws {
        let session = try await liveSession()

        XCTAssertEqual(try makeControl().lineCheck(session), .sessionGone)
    }

    // MARK: - Interrupt

    func testInterruptRefusedWithPendingRequest() async throws {
        let session = try await liveSession()
        setState(session, .working)
        try await request(session)

        let result = try await makeControl().interrupt(session)

        XCTAssertEqual(result, .awaitingApproval)
        XCTAssertTrue(typed.isEmpty, "no Esc over a prompt")
    }

    func testInterruptNotWorkingWhenIdle() async throws {
        let session = try await liveSession()
        setState(session, .stopped)

        let result = try await makeControl().interrupt(session)

        XCTAssertEqual(result, .notWorking)
        XCTAssertTrue(typed.isEmpty)
    }

    func testInterruptSends() async throws {
        let session = try await liveSession()
        setState(session, .working)

        let result = try await makeControl().interrupt(session)

        XCTAssertEqual(result, .sent)
        XCTAssertEqual(typed, [[0x1B]])
    }

    /// The states are read at Stop, not taken from the last poll: what was
    /// stored since then sends no Esc.
    func testInterruptReadsTheStateFresh() async throws {
        let session = try await liveSession()
        let newer: [(SessionSwitcherPresentation.State, SessionControl.InterruptResult)] = [
            (.init(kind: .working, live: true, eventsLost: true), .eventsLost),
            (.init(kind: .needsApproval, live: true), .awaitingApproval),
            (.init(kind: .stopped, live: true), .notWorking)
        ]
        for (state, expected) in newer {
            setState(session, .working)
            delivery.refreshStates = { [self] in
                statuses[session] = SessionAgentStatus(
                    sessionID: session, workbenchID: workbenchID, workbenchName: "acme", title: "Ship it",
                    state: state, at: "2026-10-12T10:00:00.000Z"
                )
                return true
            }

            let result = try await makeControl().interrupt(session)

            XCTAssertEqual(result, expected)
        }
        XCTAssertTrue(typed.isEmpty, "no Esc")
    }

    func testInterruptSendsNothingAfterAFailedStateRead() async throws {
        let session = try await liveSession()
        setState(session, .working)
        delivery.refreshStates = { false }

        let result = try await makeControl().interrupt(session)

        XCTAssertEqual(result, .stateReadFailed)
        XCTAssertTrue(typed.isEmpty)
    }

    /// The Esc is for the run the owner stopped, not for the next one.
    func testInterruptSendsNothingIntoARunStartedDuringTheRead() async throws {
        let session = try await liveSession()
        let stored = try await pool.read { try TerminalSessionQueries.fetch($0, id: session) }
        let row = try XCTUnwrap(stored)
        setState(session, .working)
        delivery.refreshStates = { [self] in
            processes[0].exit(0)
            center.start(row, fresh: false)
            return true
        }

        let result = try await makeControl().interrupt(session)

        XCTAssertEqual(result, .notRunning)
        XCTAssertTrue(center.liveIDs.contains(session), "the next run is up")
        XCTAssertTrue(typed.isEmpty)
    }

    // MARK: - Permission

    func testAnswerAllowUpdatesPendingRow() async throws {
        let session = try await liveSession()
        let id = try await request(session)

        let result = try await makeControl().answerPermission(requestID: id, sessionID: session, allow: true, decidedBy: "Mac")

        XCTAssertEqual(result, .applied("allowed"))
        let stored = try XCTUnwrap(row(id))
        XCTAssertEqual(stored["status"] as String, "allowed")
        XCTAssertEqual(stored["decided_by"] as String?, "Mac")
        XCTAssertEqual(stored["decided_at"] as String?, SessionAgentStatus.formatStamp(clock.now))
        XCTAssertTrue(typed.isEmpty, "an answer types nothing")
    }

    /// A path linked into `.claude` reads as a settings path once resolved
    /// (`resolvedSettingsPath`): the Workchat's Allow is refused like the
    /// phone's.
    func testAnswerAllowBlockedForSettingsPath() async throws {
        let session = try await liveSession()
        let settings = folder.appendingPathComponent(".claude", isDirectory: true)
        try FileManager.default.createDirectory(at: settings, withIntermediateDirectories: true)
        let link = folder.appendingPathComponent("linked")
        try FileManager.default.createSymbolicLink(at: link, withDestinationURL: settings)
        let id = try await request(session, tool: "Edit", summary: link.appendingPathComponent("settings.json").path)

        let result = try await makeControl().answerPermission(requestID: id, sessionID: session, allow: true, decidedBy: "Mac")

        XCTAssertEqual(result, .allowBlocked(.settingsPath))
        XCTAssertEqual(try XCTUnwrap(row(id))["status"] as String, "pending", "left for the Mac's own prompt")
        let denied = try await makeControl().answerPermission(requestID: id, sessionID: session, allow: false, decidedBy: "Mac")
        XCTAssertEqual(denied, .applied("denied"), "a deny always may")
    }

    /// A summary Go did not flag but the phone's cap cuts (more than
    /// `phoneSummaryCap` graphemes) was never seen whole on the phone: Allow
    /// is refused `clipped`; one at the cap is not. The cap is Go's
    /// `sources.PermissionMaxSummary` (pinned from Go by
    /// `TestPermissionMaxSummaryMatchesTheDesktopCap`).
    func testAnswerAllowBlockedForASummaryOverThePhoneCap() async throws {
        XCTAssertEqual(SessionControl.phoneSummaryCap, 2000)
        let session = try await liveSession()
        let thumb = "👍🏽" // one grapheme, several scalars: the cap counts graphemes
        let over = try await request(session, summary: String(repeating: thumb, count: SessionControl.phoneSummaryCap + 1))
        let atCap = try await request(session, summary: String(repeating: thumb, count: SessionControl.phoneSummaryCap))

        let refused = try await makeControl().answerPermission(requestID: over, sessionID: session, allow: true, decidedBy: "Mac")
        XCTAssertEqual(refused, .allowBlocked(.clipped))
        let allowed = try await makeControl().answerPermission(requestID: atCap, sessionID: session, allow: true, decidedBy: "Mac")
        XCTAssertEqual(allowed, .applied("allowed"))
    }

    func testAnswerNotPendingWhenAnsweredMeanwhile() async throws {
        let session = try await liveSession()
        let id = try await request(session, status: "answered_on_mac")

        let result = try await makeControl().answerPermission(requestID: id, sessionID: session, allow: true, decidedBy: "Mac")

        XCTAssertEqual(result, .notPending("answered_on_mac"))
    }

    func testPendingPermissionReturnsNewestPendingRow() async throws {
        let session = try await liveSession()
        try await request(session, summary: "older")
        let newest = try await request(session, summary: "newest")
        try await request(session, status: "denied", summary: "decided")
        let control = try makeControl()

        let prompt = try await control.pendingPermission(session)

        XCTAssertEqual(prompt, SessionControl.PermissionPrompt(id: newest, toolName: "Bash", summary: "newest", allowBlock: nil))
        let none = try await control.pendingPermission(session + 1)
        XCTAssertNil(none, "another session's rows are not its prompt")
    }

    // MARK: - Terminal dialogs (#3700)

    @discardableResult
    private func dialog(_ sessionID: Int64, age: TimeInterval) async throws -> Int64 {
        let id = try await request(sessionID, tool: "mcp__computer-use__request_access", summary: #"{"apps":["Notes"]}"#)
        let created = SessionAgentStatus.formatStamp(clock.now.addingTimeInterval(-age))
        try await pool.write { db in
            try db.execute(sql: "UPDATE permission_requests SET terminal_call_id = 'toolu_' || id, created_at = ? WHERE id = ?",
                           arguments: [created, id])
        }
        return id
    }

    /// Lines wait from the call's start, while the state still says working,
    /// and go once its request is closed.
    func testTerminalDialogHoldsLinesWhileWorking() async throws {
        let session = try await liveSession()
        let control = try makeControl()
        for kind in [SessionSwitcherPresentation.State.Kind.working, .stopped] {
            setState(session, kind, terminalDialog: true)
            XCTAssertEqual(control.workchatLineCheck(session), .hold(.needsApproval))
            XCTAssertEqual(control.lineCheck(session), .hold(.needsApproval))
        }
        setState(session, .working)
        XCTAssertEqual(control.workchatLineCheck(session), .go)
    }

    /// The card waits `terminalDialogDelay`, so a call that returns at once
    /// shows none.
    func testTerminalDialogCardWaitsTheDelay() async throws {
        let session = try await liveSession()
        let id = try await dialog(session, age: SessionControl.terminalDialogDelay - 0.5)
        let control = try makeControl()
        let early = try await control.pendingPermission(session)
        XCTAssertNil(early)

        clock.advance(0.6)
        let shown = try await control.pendingPermission(session)

        XCTAssertEqual(shown, SessionControl.PermissionPrompt(
            id: id, toolName: "mcp__computer-use__request_access", summary: #"{"apps":["Notes"]}"#,
            allowBlock: nil, answeredInTerminal: true
        ))
    }

    /// The prompt Watchtower can answer comes first, though it is the older.
    func testOrdinaryPromptComesBeforeATerminalDialog() async throws {
        let session = try await liveSession()
        let ordinary = try await request(session)
        try await dialog(session, age: 60)

        let shown = try await makeControl().pendingPermission(session)

        XCTAssertEqual(shown?.id, ordinary)
        XCTAssertEqual(shown?.answeredInTerminal, false)
    }

    func testProj21_ATerminalDialogTakesNoAnswerAndNoInterrupt() async throws {
        let session = try await liveSession()
        let id = try await dialog(session, age: 60)
        setState(session, .working, terminalDialog: true)
        let control = try makeControl()

        for allow in [true, false] {
            let answer = try await control.answerPermission(requestID: id, sessionID: session, allow: allow, decidedBy: "Mac")
            XCTAssertEqual(answer, .terminalOnly)
        }
        let stored = try XCTUnwrap(try row(id))
        XCTAssertEqual(stored["status"], "pending")
        XCTAssertNil(stored["decided_by"] as String?)
        let interrupt = try await control.interrupt(session)
        XCTAssertEqual(interrupt, .awaitingApproval, "an Esc would answer the dialog")
    }

    /// A database the daemon has not migrated yet keeps its ordinary card.
    func testPermissionReadWithoutTheTerminalCallColumn() async throws {
        let session = try await liveSession()
        let id = try await request(session)
        try await pool.write { db in
            try db.execute(sql: "DROP INDEX idx_permission_requests_terminal_call")
            try db.execute(sql: "ALTER TABLE permission_requests DROP COLUMN terminal_call_id")
        }
        let control = try makeControl()
        let shown = try await control.pendingPermission(session)
        XCTAssertEqual(shown?.id, id)
        let answer = try await control.answerPermission(requestID: id, sessionID: session, allow: false, decidedBy: "Mac")
        XCTAssertEqual(answer, .applied("denied"))
    }
}
