import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Reattach at launch (board #496): the runs the session host still holds
/// are adopted, stopped or reported against the rows that still exist —
/// never relaunched. No real host and no real signals: the host is a fake
/// transport, the process groups a recording signaller.
@MainActor
final class TerminalCenterReattachTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var defaults: UserDefaults!
    private var transports: [FakeSessionHostTransport] = []
    /// The transports of a v1-only host's client (`testReattachOnAV1HostLeavesTheDraftInexact`).
    private var v1Transports: [FakeSessionHostTransport] = []
    private var signals: [(pid_t, Int32)] = []
    /// Pids the signaller reports alive; one in `diesOnHangup` leaves on SIGHUP.
    private var alive: Set<pid_t> = []
    private var diesOnHangup: Set<pid_t> = []
    /// Pids a SIGKILL does not take down (a run that outlives its kill).
    private var survivesKill: Set<pid_t> = []
    /// Called with every signal the center sends, after it is recorded.
    private var onSignal: ((pid_t, Int32) -> Void)?
    private var slept: Duration = .zero
    private var factoryCalls = 0
    private var exits: [(Int64, Int32?, Bool)] = []
    private var center: TerminalCenter!
    private var vm: WorkbenchesViewModel!

    override func setUp() async throws {
        try await super.setUp()
        (pool, path) = try TestDatabase.createPool()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "TerminalCenterReattachTests-\(UUID().uuidString)"))
        transports = []
        signals = []
        alive = []
        diesOnHangup = []
        survivesKill = []
        slept = .zero
        factoryCalls = 0
        exits = []
        center = TerminalCenter(
            makeProcess: { [weak self] in
                self?.factoryCalls += 1
                return FakeTerminalSession()
            },
            signaller: ProcessGroupSignaller(
                signal: { [weak self] pid, sig in
                    guard let self else { return }
                    signals.append((pid, sig))
                    if (sig == SIGKILL && !survivesKill.contains(pid)) || (sig == SIGHUP && diesOnHangup.contains(pid)) {
                        alive.remove(pid)
                    }
                    onSignal?(pid, sig)
                },
                isAlive: { [weak self] pid in self?.alive.contains(pid) ?? false },
                sleep: { [weak self] step in self?.slept += step }
            )
        )
        center.shell = { "/bin/zsh" }
        center.transcriptExists = { _ in true }
        let client = SessionHostClient(socketPath: "/tmp/wt-test.sock", cliPath: { nil }, makeTransport: { [weak self] _ in
            let transport = FakeSessionHostTransport()
            self?.transports.append(transport)
            return transport
        })
        client.signalGroup = { _, _ in XCTFail("reattach signals through the center's signaller") }
        let running = await client.ensureRunning()
        XCTAssertTrue(running)
        center.sessionHost = client
        vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults,
                                  terminalCenter: center)
        let exitHandler = center.onSessionExit
        center.onSessionExit = { [weak self] id, code, closedByApp in
            self?.exits.append((id, code, closedByApp))
            exitHandler?(id, code, closedByApp)
        }
    }

    override func tearDown() async throws {
        TestDatabase.cleanup(path: path)
        try await super.tearDown()
    }

    /// The host's control connection: the first one the client opened.
    private var control: FakeSessionHostTransport { transports[0] }

    private func sessionRow() async throws -> TerminalSession {
        let folder = FileManager.default.temporaryDirectory.path
        return try await pool.write { db in
            let projectID = try TestDatabase.insertWorkbench(db, name: "acme", folder: folder)
            return try TerminalSessionQueries.create(db, .init(
                projectID: projectID, kind: .claude, title: "s", folderPath: folder,
                agentSessionID: UUID().uuidString.lowercased()
            ))
        }
    }

    private func forgotten() throws -> [SessionHostAttachRequest] {
        try control.sent(.forget).map { try $0.decoded(SessionHostAttachRequest.self) }
    }

    private func launchesSent() -> Int {
        transports.reduce(0) { $0 + $1.sent(.launch).count }
    }

    func testProj20_ReattachAdoptsRunningSessionWithoutRelaunch() async throws {
        let row = try await sessionRow()
        let info = SessionHostSessionInfo(row: row.id, run: "run-a", pid: 5150, startedAtMs: 1_760_000_000_250,
                                          exited: false, code: nil)
        control.listed = [info]

        await vm.reattachHostedSessions()

        XCTAssertEqual(center.states[row.id], .running)
        XCTAssertEqual(center.liveIDs, [row.id])
        XCTAssertEqual(center.startedAt[row.id], Date(timeIntervalSince1970: 1_760_000_000.25),
                       "the run's start is the host's, not the adoption's")
        XCTAssertEqual(factoryCalls, 0, "adoption builds no launch process")
        let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        XCTAssertEqual(hosted.pid, 5150)
        await hosted.connecting?.value
        XCTAssertEqual(transports.count, 2, "one session connection beside the control one")
        let session = try XCTUnwrap(transports.last)
        XCTAssertEqual(session.sent.map(\.type), [.hello, .attach])
        XCTAssertEqual(try session.sent(.attach).first?.decoded(SessionHostAttachRequest.self),
                       SessionHostAttachRequest(row: row.id, run: "run-a"))
        XCTAssertEqual(launchesSent(), 0)
        XCTAssertTrue(signals.isEmpty)
        XCTAssertTrue(try forgotten().isEmpty)
        XCTAssertTrue(exits.isEmpty)

        // A second reattach (the workbench state rebuilt) finds the run held.
        await vm.reattachHostedSessions()
        XCTAssertTrue(center.process(for: row.id) === hosted)
        XCTAssertEqual(transports.count, 2, "no second attach")

        // Opening the row afterwards does not relaunch it (no `--resume`).
        await vm.open(row)
        XCTAssertEqual(factoryCalls, 0)
        XCTAssertEqual(launchesSent(), 0)
        XCTAssertTrue(center.process(for: row.id) === hosted)
        XCTAssertNil(vm.resumeStarts[row.id])
        XCTAssertEqual(center.states[row.id], .running)

        hosted.detachFromHost()
    }

    /// A7b: a run a newer version left in the shared host for a kind this
    /// build does not know is adopted (never stopped) and counts as a live
    /// agent for the branch switch's guard (PROJ-10): it may be an agent.
    func testAnAdoptedRunOfAnUnknownKindCountsAsALiveAgent() async throws {
        let folder = FileManager.default.temporaryDirectory.path
        let row = try await pool.write { db -> TerminalSession in
            let projectID = try TestDatabase.insertWorkbench(db, name: "acme", folder: folder)
            try db.execute(sql: "PRAGMA ignore_check_constraints = ON")
            try db.execute(
                sql: """
                INSERT INTO terminal_sessions (project_id, kind, title, title_source, folder_path, created_at, last_active_at)
                VALUES (?, 'gemini', 'Newer', 'auto', ?, '2026-11-08T10:00:00Z', '2026-11-08T10:00:00Z')
                """,
                arguments: [projectID, folder]
            )
            try db.execute(sql: "PRAGMA ignore_check_constraints = OFF")
            return try XCTUnwrap(TerminalSessionQueries.fetchForWorkbench(db, projectID: projectID).first)
        }
        XCTAssertEqual(row.kind, .unsupported("gemini"))
        control.listed = [SessionHostSessionInfo(row: row.id, run: "run-g", pid: 5151, startedAtMs: 1_760_000_000_000,
                                                 exited: false, code: nil)]

        await vm.reattachHostedSessions()

        XCTAssertEqual(center.states[row.id], .running, "the run is the newer version's work: never stopped")
        XCTAssertTrue(signals.isEmpty)
        XCTAssertTrue(center.hasLiveAgentSession(workbenchID: try XCTUnwrap(row.projectID), workTree: "/tmp/elsewhere"))
        let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        await hosted.connecting?.value

        // Opening the adopted row is not refused as unsupported: the held
        // run stays on screen, nothing is launched in its place. The newer
        // version's migration widened the `kind` CHECK, so the open's own
        // update of the row (`touch`) passes: the check stays off on the writer.
        try await pool.write { try $0.execute(sql: "PRAGMA ignore_check_constraints = ON") }
        await vm.open(row)
        XCTAssertNil(vm.sessionActionErrors[row.projectID], "opened, not refused")
        let shown = vm.layout(projectID: try XCTUnwrap(row.projectID)).visiblePanes
        XCTAssertTrue(shown.contains { WorkspaceLayout.sessionID(of: $0) == row.id }, "the held run is put on screen")
        XCTAssertEqual(center.states[row.id], .running)
        XCTAssertTrue(center.process(for: row.id) === hosted)
        XCTAssertEqual(factoryCalls, 0)
        XCTAssertEqual(launchesSent(), 0)
        hosted.detachFromHost()
    }

    /// The launch order: the reattach waits for the host connection begun
    /// before it, and an `activate` meanwhile waits for the reattach.
    func testStartHostReattachWaitsForTheConnection() async throws {
        let row = try await sessionRow()
        let info = SessionHostSessionInfo(row: row.id, run: "run-d", pid: 5153, startedAtMs: 1, exited: false, code: nil)
        var opened: [FakeSessionHostTransport] = []
        center.sessionHost = nil
        center.startSessionHost {
            SessionHostClient(socketPath: "/tmp/wt-test.sock", cliPath: { nil }, makeTransport: { _ in
                let transport = FakeSessionHostTransport()
                transport.listed = [info]
                opened.append(transport)
                return transport
            })
        }
        XCTAssertFalse(center.hostRunsSettled)
        vm.startHostReattach()
        await vm.open(row)
        await vm.hostReattach?.value
        XCTAssertTrue(center.hostRunsSettled, "#517: the phone's permission expiry may judge liveness now")
        XCTAssertNotNil(center.sessionHost)
        XCTAssertEqual(center.states[row.id], .running)
        let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        XCTAssertEqual(hosted.key, SessionHostAttachRequest(row: row.id, run: "run-d"), "adopted, not launched")
        XCTAssertEqual(factoryCalls, 0)
        await hosted.connecting?.value
        XCTAssertEqual(opened.reduce(0) { $0 + $1.sent(.launch).count }, 0)
        hosted.detachFromHost()
    }

    func testReattachStopsSessionWhoseRowIsGone() async throws {
        alive = [6000, 6001]
        diesOnHangup = [6001]
        control.listed = [
            SessionHostSessionInfo(row: 9001, run: "run-x", pid: 6000, startedAtMs: 1, exited: false, code: nil),
            SessionHostSessionInfo(row: 9002, run: "run-y", pid: 6001, startedAtMs: 1, exited: false, code: nil)
        ]

        await vm.reattachHostedSessions()
        await center.strayStops?.value

        let stubborn = signals.filter { $0.0 == 6000 }.map(\.1)
        XCTAssertEqual(stubborn, [SIGHUP, SIGKILL], "alive after the grace: killed")
        XCTAssertGreaterThanOrEqual(slept, TerminalCenter.killGrace)
        XCTAssertEqual(signals.filter { $0.0 == 6001 }.map(\.1), [SIGHUP], "gone on the hang-up: no kill")
        XCTAssertEqual(try forgotten().sorted { $0.row < $1.row }, [
            SessionHostAttachRequest(row: 9001, run: "run-x"),
            SessionHostAttachRequest(row: 9002, run: "run-y")
        ])
        XCTAssertTrue(center.states.isEmpty)
        XCTAssertNil(center.process(for: 9001))
        XCTAssertEqual(transports.count, 1, "nothing attached")
        XCTAssertEqual(factoryCalls, 0)
        XCTAssertTrue(exits.isEmpty)
    }

    /// Row ids are per workspace database: a run another workspace
    /// launched is never stopped, adopted, forgotten or reported here.
    func testReattachIgnoresAnotherWorkspacesRuns() async throws {
        let row = try await sessionRow()
        center.sessionHostScope = "ws-a"
        alive = [6100, 6101]
        control.listed = [
            SessionHostSessionInfo(row: 9001, run: "run-o", pid: 6100, startedAtMs: 1, exited: false, code: nil, scope: "ws-b"),
            SessionHostSessionInfo(row: row.id, run: "run-p", pid: 6101, startedAtMs: 1, exited: false, code: nil, scope: "ws-b"),
            SessionHostSessionInfo(row: row.id, run: "run-q", pid: 6102, startedAtMs: 1, exited: true, code: 0, scope: "ws-b")
        ]

        await vm.reattachHostedSessions()
        await center.strayStops?.value

        XCTAssertTrue(signals.isEmpty, "another workspace's agents are not stopped")
        XCTAssertNil(center.strayStops)
        XCTAssertNil(center.states[row.id], "a colliding row id is not adopted")
        XCTAssertNil(center.process(for: row.id))
        XCTAssertTrue(try forgotten().isEmpty)
        XCTAssertTrue(exits.isEmpty)
        XCTAssertEqual(transports.count, 1, "nothing attached")
    }

    /// #1086: the host listed one live row twice (a Restart launched a
    /// second agent beside one the pane had lost): the newest run is
    /// adopted and the older one — maybe an agent still at work — is never
    /// signalled by the reattach: it is kept as the row's other run, live,
    /// and the pane's Stop stops it alone.
    func testReattachAdoptsTheNewestOfSeveralRunsAndLeavesTheOlderRunning() async throws {
        let row = try await sessionRow()
        center.sessionHostScope = "ws-a"
        alive = [7001, 7002]
        diesOnHangup = [7001]
        control.listed = [
            SessionHostSessionInfo(row: row.id, run: "run-old", pid: 7001, startedAtMs: 1, exited: false, code: nil, scope: "ws-a"),
            SessionHostSessionInfo(row: row.id, run: "run-new", pid: 7002, startedAtMs: 2, exited: false, code: nil, scope: "ws-a")
        ]

        await vm.reattachHostedSessions()
        await center.strayStops?.value

        let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        XCTAssertEqual(hosted.key, SessionHostAttachRequest(row: row.id, run: "run-new"))
        XCTAssertEqual(center.states[row.id], .running)
        XCTAssertNil(center.strayStops, "nothing to stop")
        XCTAssertTrue(signals.isEmpty, "the older run is not signalled")
        XCTAssertTrue(try forgotten().isEmpty, "nor forgotten")
        XCTAssertEqual(center.extraHostRuns[row.id]?.map(\.run), ["run-old"])
        XCTAssertTrue(center.liveIDs.contains(row.id))
        await hosted.connecting?.value

        // The pane's Stop: the other run only, by its pid as listed now.
        let failure = await center.stopLiveHostRuns(of: row.id)
        XCTAssertNil(failure)
        XCTAssertEqual(signals.map(\.0), [7001])
        XCTAssertEqual(signals.map(\.1), [SIGHUP])
        XCTAssertEqual(try forgotten(), [SessionHostAttachRequest(row: row.id, run: "run-old")])
        XCTAssertNil(center.extraHostRuns[row.id])
        XCTAssertEqual(center.states[row.id], .running, "the shown run goes on")
        hosted.detachFromHost()
    }

    /// An old exited run beside the running one: only forgotten, never reported.
    func testExitedRunIsNotReportedBesideARunningOne() async throws {
        let row = try await sessionRow()
        control.listed = [
            SessionHostSessionInfo(row: row.id, run: "run-done", pid: 7101, startedAtMs: 1, exited: true, code: 1),
            SessionHostSessionInfo(row: row.id, run: "run-live", pid: 7102, startedAtMs: 2, exited: false, code: nil)
        ]

        await vm.reattachHostedSessions()

        XCTAssertTrue(exits.isEmpty)
        XCTAssertEqual(center.states[row.id], .running)
        let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        XCTAssertEqual(hosted.key, SessionHostAttachRequest(row: row.id, run: "run-live"))
        XCTAssertEqual(try forgotten(), [SessionHostAttachRequest(row: row.id, run: "run-done")])
        XCTAssertTrue(signals.isEmpty)
        await hosted.connecting?.value
        hosted.detachFromHost()
    }

    /// A hosted run of a row that already runs here is not the one the row
    /// shows, but may be an agent at work (#1086): never signalled by the
    /// reattach, kept as the row's other run; a close of the row stops it.
    func testHostedRunOfARowRunningHereIsLeftRunning() async throws {
        let row = try await sessionRow()
        center.start(row, fresh: false)
        let local = try XCTUnwrap(center.process(for: row.id) as? FakeTerminalSession)
        alive = [7200]
        diesOnHangup = [7200]
        control.listed = [SessionHostSessionInfo(row: row.id, run: "run-h", pid: 7200, startedAtMs: 1, exited: false, code: nil)]

        await vm.reattachHostedSessions()
        await center.strayStops?.value

        XCTAssertTrue(center.process(for: row.id) === local)
        XCTAssertEqual(center.states[row.id], .running)
        XCTAssertTrue(signals.isEmpty)
        XCTAssertTrue(try forgotten().isEmpty)
        XCTAssertEqual(transports.count, 1, "nothing attached")
        XCTAssertEqual(center.extraHostRuns[row.id]?.map(\.run), ["run-h"])

        await center.closeAll()

        XCTAssertTrue(signals.contains { $0 == (7200, SIGHUP) }, "Stop Sessions stops the other run too")
        XCTAssertEqual(try forgotten(), [SessionHostAttachRequest(row: row.id, run: "run-h")])
        XCTAssertTrue(center.extraHostRuns.isEmpty)
    }

    /// An update's quit keeps a row's other run running, like the shown one.
    func testDetachAllLeavesTheOtherRunRunning() async throws {
        let row = try await sessionRow()
        control.listed = [
            SessionHostSessionInfo(row: row.id, run: "run-old", pid: 7210, startedAtMs: 1, exited: false, code: nil),
            SessionHostSessionInfo(row: row.id, run: "run-new", pid: 7211, startedAtMs: 2, exited: false, code: nil)
        ]
        await vm.reattachHostedSessions()
        let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        await hosted.connecting?.value

        await center.detachAll()

        XCTAssertTrue(signals.isEmpty)
        XCTAssertTrue(try forgotten().isEmpty)
        XCTAssertTrue(center.extraHostRuns.isEmpty)
        XCTAssertTrue(control.sent(.stop).isEmpty)
    }

    /// Adoption replaces a row's ended local process, detaching its view.
    func testAdoptionDetachesAnEndedLocalProcess() async throws {
        let row = try await sessionRow()
        center.start(row, fresh: false)
        let local = try XCTUnwrap(center.process(for: row.id) as? FakeTerminalSession)
        local.exit(0)
        exits = []
        control.listed = [SessionHostSessionInfo(row: row.id, run: "run-l", pid: 7300, startedAtMs: 1, exited: false, code: nil)]

        await vm.reattachHostedSessions()

        XCTAssertTrue(local.detached)
        XCTAssertNil(local.onExit)
        let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        XCTAssertEqual(center.states[row.id], .running)
        await hosted.connecting?.value
        hosted.detachFromHost()
    }

    /// Spec 2026-11-24-workchat-polish "Restart": adopting a run on
    /// re-attach resets the draft mirror to an empty, exact prompt — the
    /// host's run starts its own — whatever the earlier process left.
    func testReattachResetsDraft() async throws {
        let row = try await sessionRow()
        center.start(row, fresh: false)
        let local = try XCTUnwrap(center.process(for: row.id) as? FakeTerminalSession)
        local.onOwnerInput?(Array("half".utf8))
        local.onOwnerInput?([0x1B, 0x5B, 0x44])
        XCTAssertTrue(center.promptHoldsText(row.id))
        local.exit(0)
        XCTAssertEqual(center.drafts[row.id]?.exact, false, "the exit alone leaves the mirror as it was")
        control.listed = [SessionHostSessionInfo(row: row.id, run: "run-d", pid: 7400, startedAtMs: 1, exited: false, code: nil)]

        await vm.reattachHostedSessions()

        XCTAssertNil(center.drafts[row.id])
        XCTAssertFalse(center.promptHoldsText(row.id))
        let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        await hosted.connecting?.value
        hosted.detachFromHost()
    }

    /// Final review (codex #1): a run adopted from a v1-only host may hold text typed before the restart, and the
    /// Mac types its lines there with its own Return — so the mirror is inexact until a submit. A v2 host holds a
    /// line by itself: its adopted run stays exact and empty (`testReattachResetsDraft`).
    func testReattachOnAV1HostLeavesTheDraftInexact() async throws {
        let client = SessionHostClient(socketPath: "/tmp/wt-test-v1.sock", cliPath: { nil }, makeTransport: { [weak self] _ in
            let transport = FakeSessionHostTransport()
            transport.v1Host = true
            self?.v1Transports.append(transport)
            return transport
        })
        client.signalGroup = { _, _ in XCTFail("reattach signals through the center's signaller") }
        let running = await client.ensureRunning()
        XCTAssertTrue(running)
        XCTAssertFalse(client.speaksV2)
        center.sessionHost = client
        let row = try await sessionRow()
        // The v2 hello is refused and the client connects again as v1: every connection lists the run.
        for transport in v1Transports {
            transport.listed = [SessionHostSessionInfo(row: row.id, run: "run-v1", pid: 7401, startedAtMs: 1,
                                                       exited: false, code: nil)]
        }

        await vm.reattachHostedSessions()

        XCTAssertEqual(center.drafts[row.id]?.exact, false)
        XCTAssertTrue(center.promptHoldsText(row.id), "a line of the app's waits for the owner's Return")
        // #2386 N1: the saved prompt may end in `\`, so the owner's Return may be a line break, not a submit.
        center.ownerInput(row.id, [0x0D])
        XCTAssertTrue(center.promptHoldsText(row.id), "a Return after a possible `\\` is no sure submit")
        let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        XCTAssertFalse(hosted.hostDelivers)
        await hosted.connecting?.value
        hosted.detachFromHost()
    }

    /// The v2 twin: an adopted run with no earlier process here starts exact and empty.
    func testReattachOnAV2HostKeepsTheDraftExactAndEmpty() async throws {
        let row = try await sessionRow()
        control.listed = [SessionHostSessionInfo(row: row.id, run: "run-v2", pid: 7402, startedAtMs: 1, exited: false, code: nil)]

        await vm.reattachHostedSessions()

        let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        XCTAssertTrue(hosted.hostDelivers)
        XCTAssertNil(center.drafts[row.id])
        XCTAssertFalse(center.promptHoldsText(row.id))
        await hosted.connecting?.value
        hosted.detachFromHost()
    }

    /// An adopted run replacing an earlier process gets a new view: the
    /// session's keyboard request of the earlier view is dropped, so the new
    /// one attaches plainly (#1150).
    func testAdoptionReplacingAProcessDropsItsKeyboardRequest() async throws {
        let row = try await sessionRow()
        center.start(row, fresh: false)
        let local = try XCTUnwrap(center.process(for: row.id) as? FakeTerminalSession)
        local.exit(0)
        center.requestKeyboardFocus(row.id, since: 2)
        control.listed = [SessionHostSessionInfo(row: row.id, run: "run-k", pid: 7301, startedAtMs: 1, exited: false, code: nil)]

        await vm.reattachHostedSessions()

        XCTAssertNil(center.keyboardFocusSerial(for: row.id))
        let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        await hosted.connecting?.value
        hosted.detachFromHost()
    }

    /// A run that ended while the app was away is attached, so the pane
    /// shows its last output; its exit is reported once, as a natural one,
    /// and forgotten by its session.
    func testReattachReportsExitOnceAndForgets() async throws {
        let row = try await sessionRow()
        let info = SessionHostSessionInfo(row: row.id, run: "run-b", pid: 5151, startedAtMs: 1, exited: true, code: 0)
        control.listed = [info]

        await vm.reattachHostedSessions()

        let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        await hosted.connecting?.value
        XCTAssertEqual(transports.count, 2, "the exited run is attached for its last output")
        let session = try XCTUnwrap(transports.last)
        XCTAssertEqual(try session.sent(.attach).first?.decoded(SessionHostAttachRequest.self),
                       SessionHostAttachRequest(row: row.id, run: "run-b"))
        XCTAssertTrue(try forgotten().isEmpty, "the session forgets it after the exit")
        session.push(.json(.attached, info))
        session.push(SessionHostFrame(type: .output, payload: Array("last words".utf8)))
        session.push(.json(.exit, SessionHostExit(code: 0)))
        let view = try XCTUnwrap(hosted.view as? PalettedTerminalView)
        XCTAssertEqual(view.rowText(0), "last words")

        XCTAssertEqual(exits.count, 1)
        XCTAssertEqual(exits.first?.0, row.id)
        XCTAssertEqual(exits.first?.1, 0)
        XCTAssertEqual(exits.first?.2, false, "an exit while the app was away is a natural exit")
        XCTAssertEqual(center.states[row.id], .exited(0))
        await control.untilSent(.forget)
        XCTAssertEqual(try forgotten(), [SessionHostAttachRequest(row: row.id, run: "run-b")])
        XCTAssertTrue(signals.isEmpty)
        XCTAssertEqual(factoryCalls, 0)
        XCTAssertEqual(launchesSent(), 0)

        control.listed = []
        await vm.reattachHostedSessions()
        XCTAssertEqual(exits.count, 1, "reported once")
        XCTAssertEqual(try forgotten().count, 1)
    }

    /// The host refuses a forget while it has not reaped a killed child
    /// yet: the stray's forget is asked once more.
    func testStrayForgetIsRetriedOnceWhenRefused() async throws {
        alive = [6200]
        diesOnHangup = [6200]
        control.refusedForgets = 1
        control.listed = [SessionHostSessionInfo(row: 9003, run: "run-z", pid: 6200, startedAtMs: 1, exited: false, code: nil)]

        await vm.reattachHostedSessions()
        await center.strayStops?.value

        XCTAssertEqual(try forgotten(), [
            SessionHostAttachRequest(row: 9003, run: "run-z"),
            SessionHostAttachRequest(row: 9003, run: "run-z")
        ])
        XCTAssertEqual(control.refusedForgets, 0)
    }

    func testReattachIgnoresListFailure() async throws {
        let row = try await sessionRow()
        control.listed = [SessionHostSessionInfo(row: row.id, run: "run-c", pid: 5152, startedAtMs: 1, exited: false, code: nil)]
        control.autoReply = false

        let reattach = Task { await vm.reattachHostedSessions() }
        await control.untilSent(.list)
        XCTAssertEqual(control.sent(.list).count, 1)
        control.push(.json(.error, SessionHostErrorMessage(message: "boom")))
        await reattach.value

        XCTAssertNil(center.states[row.id], "the row reads as stopped")
        XCTAssertNil(center.process(for: row.id))
        XCTAssertTrue(center.liveIDs.isEmpty)
        XCTAssertTrue(signals.isEmpty)
        XCTAssertTrue(control.sent(.forget).isEmpty)
        XCTAssertEqual(transports.count, 1)
        XCTAssertEqual(factoryCalls, 0)
    }

    // MARK: #1086 — a lost connection is not an exit, Restart attaches

    /// A row whose last run reads as ended here (the pane lost it).
    private func endedRow() async throws -> TerminalSession {
        let row = try await sessionRow()
        center.start(row, fresh: false)
        try XCTUnwrap(center.process(for: row.id) as? FakeTerminalSession).exit(nil)
        XCTAssertEqual(center.states[row.id], .exited(nil))
        XCTAssertEqual(factoryCalls, 1)
        return row
    }

    /// Restart while the host still runs the row's agent attaches to it:
    /// no launch, no `--resume`, no second agent on the transcript.
    func testRestartAttachesToALiveRunInsteadOfLaunching() async throws {
        let row = try await endedRow()
        control.listed = [
            SessionHostSessionInfo(row: row.id, run: "run-old", pid: 7400, startedAtMs: 1, exited: false, code: nil),
            SessionHostSessionInfo(row: row.id, run: "run-live", pid: 7401, startedAtMs: 2, exited: false, code: nil),
            SessionHostSessionInfo(row: row.id, run: "run-done", pid: 7402, startedAtMs: 3, exited: true, code: 0),
            SessionHostSessionInfo(row: row.id, run: "run-other", pid: 7403, startedAtMs: 4, exited: false, code: nil,
                                   scope: "another-workspace")
        ]

        await vm.open(row, placement: .inPlace)

        XCTAssertEqual(factoryCalls, 1, "no launch process")
        let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        XCTAssertEqual(hosted.key, SessionHostAttachRequest(row: row.id, run: "run-live"))
        XCTAssertEqual(center.states[row.id], .running)
        await hosted.connecting?.value
        XCTAssertEqual(launchesSent(), 0)
        XCTAssertNil(vm.resumeStarts[row.id])
        XCTAssertTrue(signals.isEmpty)
        hosted.detachFromHost()
    }

    /// The pane lost a run whose Return the host holds and reads it as ended;
    /// taking the same run over again brings the hold and its bar back, as the
    /// host still presses that Return. Another run holds nothing.
    func testAdoptingTheSameRunKeepsItsHeldReturn() async throws {
        let row = try await sessionRow()
        func info(_ run: String) -> SessionHostSessionInfo {
            SessionHostSessionInfo(row: row.id, run: run, pid: 7500, startedAtMs: 1, exited: false, code: nil)
        }
        func event(_ kind: SessionHostDeliveryEvent.Kind, held: Bool = false) -> SessionHostDeliveryEvent {
            SessionHostDeliveryEvent(row: row.id, run: "run-h", kind: kind, id: "l1", endsInBackslash: false, returnHeld: held)
        }
        var ends: [TerminalCenter.HeldReturnEnd] = []
        center.onHeldReturnEnded = { ends.append($1) }
        center.adopt(row, info: info("run-h"))
        let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        hosted.onDeliveryEvent?(event(.leftTyped, held: true))
        XCTAssertEqual(center.heldReturns[row.id], "l1")

        hosted.onHostLinkChange?(.reconnecting)
        hosted.onHostLinkChange?(.connected)
        hosted.onExit?(nil)
        XCTAssertNil(center.heldReturns[row.id])
        center.adopt(row, info: info("run-h"))

        XCTAssertEqual(center.heldReturns[row.id], "l1")
        XCTAssertTrue(center.pasteHints.contains(row.id), "its bar says it goes by itself")
        hosted.onDeliveryEvent?(event(.submitted))
        XCTAssertNil(center.heldReturns[row.id])
        XCTAssertFalse(center.pasteHints.contains(row.id))
        XCTAssertEqual(ends, [.unknown, .submitted], "the host may have pressed it while the pane was away")

        hosted.onDeliveryEvent?(event(.leftTyped, held: true))
        hosted.onExit?(nil)
        center.adopt(row, info: info("run-other"))
        XCTAssertNil(center.heldReturns[row.id])
        XCTAssertFalse(center.pasteHints.contains(row.id))
        hosted.detachFromHost()
    }

    /// PROJ-12 (#3033): only a pane that saw its run end may say the held Return was not sent. One that lets go of a
    /// run the host keeps (Keep Sessions and Quit, an update) leaves the end unknown: the host may still press it.
    func testOnlyARunSeenToEndSaysItsHeldReturnWasNotSent() async throws {
        let row = try await sessionRow()
        var ends: [TerminalCenter.HeldReturnEnd] = []
        center.onHeldReturnEnded = { ends.append($1) }
        func hold(_ run: String) throws -> HostedTerminalSession {
            center.adopt(row, info: SessionHostSessionInfo(row: row.id, run: run, pid: 7500, startedAtMs: 1, exited: false,
                                                           code: nil))
            let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
            hosted.onDeliveryEvent?(SessionHostDeliveryEvent(row: row.id, run: run, kind: .leftTyped, id: "l1",
                                                             endsInBackslash: false, returnHeld: true))
            XCTAssertEqual(center.heldReturns[row.id], "l1")
            return hosted
        }

        try hold("run-seen").onExit?(0)
        XCTAssertEqual(ends, [.sessionEnded], "the pane saw all of it")

        _ = try hold("run-kept")
        await center.detachAll()
        XCTAssertEqual(ends, [.sessionEnded, .unknown], "the host keeps the run and its Return")
        XCTAssertNil(center.heldReturns[row.id])
        XCTAssertTrue(signals.isEmpty)

        // The owner's own Return may have sent the line or answered the call's prompt: unsure, though the end was seen.
        // A key first: an adopted run's prompt may end in `\`, which makes a bare Return a line break.
        _ = try hold("run-owner")
        center.ownerInput(row.id, [0x61])
        center.ownerInput(row.id, [0x0D])
        let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        hosted.onExit?(nil)
        XCTAssertEqual(ends, [.sessionEnded, .unknown, .unknown])

        // The same run is back and its host gives the Return up: the owner's Return still counts.
        center.adopt(row, info: SessionHostSessionInfo(row: row.id, run: "run-owner", pid: 7500, startedAtMs: 1, exited: false,
                                                       code: nil))
        XCTAssertEqual(center.heldReturns[row.id], "l1")
        hosted.onDeliveryEvent?(SessionHostDeliveryEvent(row: row.id, run: "run-owner", kind: .leftTyped, id: "l1",
                                                         endsInBackslash: false))
        XCTAssertEqual(ends, [.sessionEnded, .unknown, .unknown, .unknown])
        XCTAssertFalse(center.pasteHints.contains(row.id), "no bar asks for a Return")
        hosted.detachFromHost()
    }

    /// Restart with no live run of the row in the host launches as before.
    func testRestartWithoutALiveRunLaunches() async throws {
        let row = try await endedRow()
        control.listed = [SessionHostSessionInfo(row: row.id, run: "run-done", pid: 7410, startedAtMs: 1, exited: true, code: 0)]

        await vm.open(row, placement: .inPlace)

        let local = try XCTUnwrap(center.process(for: row.id) as? FakeTerminalSession)
        XCTAssertEqual(local.launches.count, 2, "relaunched")
        XCTAssertEqual(center.states[row.id], .running)
        XCTAssertEqual(control.sent(.list).count, 1, "the host was asked first")
    }

    /// A host that cannot say whether the row still runs gets no launch:
    /// the error is shown and nothing starts beside a live agent.
    func testRestartWhenTheHostCannotListLaunchesNothing() async throws {
        let row = try await endedRow()
        control.failedLists = 1

        await vm.open(row, placement: .inPlace)

        XCTAssertEqual(factoryCalls, 1, "nothing launched")
        XCTAssertEqual(center.states[row.id], .exited(nil))
        let error = try XCTUnwrap(vm.sessionActionErrors[row.projectID])
        XCTAssertTrue(error.contains("Could not ask the session host"), error)
    }

    /// A lost connection of an adopted run shows as disconnected on a
    /// running row — never an exit — and the owner's Reconnect reattaches.
    func testADisconnectedRunStaysRunningAndReconnects() async throws {
        let row = try await sessionRow()
        let info = SessionHostSessionInfo(row: row.id, run: "run-r", pid: 7500, startedAtMs: 1, exited: false, code: nil)
        control.listed = [info]
        await vm.reattachHostedSessions()
        let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        HostedSessionTestClock().drive(hosted)
        await hosted.connecting?.value
        try XCTUnwrap(transports.last).push(.json(.attached, info))
        XCTAssertNil(center.hostLinks[row.id])

        control.failedLists = 1000
        try XCTUnwrap(transports.last).hangUp()
        await hosted.settled()

        XCTAssertEqual(center.states[row.id], .running, "the host may still run it")
        XCTAssertEqual(center.hostLinks[row.id], .lost(SessionHostError.host("list failed").localizedDescription))
        XCTAssertTrue(exits.isEmpty)

        control.failedLists = 0
        center.reconnect(sessionID: row.id)
        XCTAssertEqual(center.hostLinks[row.id], .reconnecting)
        await hosted.settled()
        try XCTUnwrap(transports.last).push(.json(.attached, info))
        XCTAssertNil(center.hostLinks[row.id])
        XCTAssertTrue(exits.isEmpty)
        XCTAssertEqual(launchesSent(), 0)
        hosted.detachFromHost()
    }

    // MARK: #1086 round 1 — closing a disconnected run, other runs, gates

    /// A run adopted and attached (launch 1), driven by a test clock.
    private func attachedRun(_ row: TerminalSession, run: String = "run-r", pid: Int = 7600) async throws
        -> (HostedTerminalSession, SessionHostSessionInfo) {
        let info = SessionHostSessionInfo(row: row.id, run: run, pid: pid, startedAtMs: 1, exited: false, code: nil, launch: 1)
        control.listed = [info]
        await vm.reattachHostedSessions()
        let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        HostedSessionTestClock().drive(hosted)
        await hosted.connecting?.value
        try XCTUnwrap(transports.last).push(.json(.attached, info))
        return (hosted, info)
    }

    /// Closing a session that lost its host connection stops the run with
    /// the host's Stop (its run and launch), ends the reconnects and
    /// forgets the run; no stale pid is signalled.
    func testClosingADisconnectedRunStopsItThroughTheHostAndForgetsIt() async throws {
        let row = try await sessionRow()
        let (hosted, info) = try await attachedRun(row)
        control.failedLists = 1000
        try XCTUnwrap(transports.last).hangUp()
        await hosted.settled()
        XCTAssertNotNil(center.hostLinks[row.id])

        control.failedLists = 0
        control.listed = [SessionHostSessionInfo(row: row.id, run: info.run, pid: info.pid, startedAtMs: 1, exited: true, code: nil)]
        await center.close(sessionID: row.id)
        await hosted.settled()
        let lists = control.sent(.list).count
        for _ in 0..<50 { await Task.yield() }

        XCTAssertEqual(try control.sent(.stop).map { try $0.decoded(SessionHostStopRequest.self) },
                       [SessionHostStopRequest(row: row.id, run: info.run, launch: 1)])
        XCTAssertEqual(control.sent(.list).count, lists, "no reconnect after the close")
        XCTAssertNil(center.hostLinks[row.id])
        XCTAssertNil(center.states[row.id])
        XCTAssertTrue(signals.isEmpty, "the host stopped it: no signal from here")
        XCTAssertTrue(try forgotten().contains(SessionHostAttachRequest(row: row.id, run: info.run)))
        XCTAssertTrue(exits.allSatisfy { $0.2 }, "the owner's close is never a natural exit")
    }

    /// Stop Sessions while a run reconnects: the host's Stop goes out, so
    /// even when the run could not be forgotten, the next launch's reattach
    /// reads its exit as the owner's (`requested`), not a natural one.
    func testClosingAllDuringAReconnectIsNeverANaturalExitLater() async throws {
        let row = try await sessionRow()
        let (hosted, info) = try await attachedRun(row)
        hosted.reconnectSleep = { _ in try? await Task.sleep(for: .seconds(3600)) }
        control.failedLists = 1000
        let lists = control.sent(.list).count
        try XCTUnwrap(transports.last).hangUp()
        await control.untilSent(.list, count: lists + 1)
        XCTAssertEqual(center.hostLinks[row.id], .reconnecting)

        await center.closeAll()
        await hosted.settled()

        XCTAssertEqual(control.sent(.stop).count, 1)
        XCTAssertTrue(signals.isEmpty, "the host cannot vouch for the pid: nothing signalled")
        XCTAssertNil(center.hostLinks[row.id])
        XCTAssertTrue(exits.isEmpty)

        // The next launch: the host still holds the stopped run's record.
        control.failedLists = 0
        let ended = SessionHostSessionInfo(row: row.id, run: info.run, pid: info.pid, startedAtMs: 1, exited: true, code: 0)
        control.listed = [ended]
        await vm.reattachHostedSessions()
        let next = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        XCTAssertFalse(next === hosted)
        await next.connecting?.value
        let session = try XCTUnwrap(transports.last)
        session.push(.json(.attached, ended))
        session.push(.json(.exit, SessionHostExit(code: 0, requested: true)))
        XCTAssertEqual(exits.count, 1)
        XCTAssertEqual(exits.first?.2, true, "a stopped run's exit is the owner's: no PROJ-18 cleanup")
    }

    /// An exit the host reports during an outage ends the disconnected
    /// state with the run.
    func testAnExitDuringAnOutageClearsTheDisconnectedBar() async throws {
        let row = try await sessionRow()
        let (hosted, info) = try await attachedRun(row)
        control.failedLists = 2
        control.listed = [SessionHostSessionInfo(row: row.id, run: info.run, pid: info.pid, startedAtMs: 1, exited: true, code: 3)]
        try XCTUnwrap(transports.last).hangUp()
        XCTAssertEqual(center.hostLinks[row.id], .reconnecting)
        await hosted.settled()

        XCTAssertEqual(center.states[row.id], .exited(3))
        XCTAssertNil(center.hostLinks[row.id])
        XCTAssertEqual(exits.map(\.1), [3])
    }

    /// An open that adopted a live run is over at once: the run ends while it
    /// still waits for the previous session's title, and the next open launches.
    func testAnOpenThatAdoptedARunIsNotJoinedOnceItEnded() async throws {
        let row = try await endedRow()
        let previous = try await pool.write { db in
            try TerminalSessionQueries.create(db, .init(
                projectID: row.projectID, kind: .claude, title: "p", folderPath: row.folderPath,
                agentSessionID: UUID().uuidString.lowercased()
            ))
        }
        center.start(previous, fresh: true)
        center.focus(previous.id)
        control.listed = [SessionHostSessionInfo(row: row.id, run: "run-live", pid: 7700, startedAtMs: 1, exited: false, code: nil)]
        let title = PauseOnce()
        vm.titleService = { row in
            if row.id == previous.id { await title.pass() }
            return .init(title: "", written: false)
        }
        let vm = try XCTUnwrap(vm)

        async let first: Void = vm.open(row)
        await title.reached()
        let adopted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        await adopted.connecting?.value
        control.listed = []
        let session = try XCTUnwrap(transports.last)
        let info = SessionHostSessionInfo(row: row.id, run: "run-live", pid: 7700, startedAtMs: 1, exited: true, code: 0)
        session.push(.json(.attached, info))
        session.push(.json(.exit, SessionHostExit(code: 0, requested: false)))
        XCTAssertEqual(center.states[row.id], .exited(0))
        let turns = OpenTurns(center)
        await vm.open(row)

        guard case .launches? = turns.taken.last else { return XCTFail("joined an open that is over") }
        XCTAssertEqual(center.states[row.id], .running)
        title.open()
        await first
    }

    /// An open taken over by Start fresh while the host lists the row's run
    /// does not adopt it.
    func testAStoppedOpenAdoptsNothing() async throws {
        let row = try await sessionRow()
        let turn = center.takeOpen(row.id, ticket: nil)
        control.listed = [SessionHostSessionInfo(row: row.id, run: "run-live", pid: 7700, startedAtMs: 1, exited: false, code: nil)]
        await center.close(sessionID: row.id)

        let answer = await center.adoptLiveHostRun(row, turn: turn)

        XCTAssertEqual(answer, .none)
        XCTAssertNil(center.process(for: row.id))
        XCTAssertNil(center.states[row.id])
    }

    /// The same from the press of Start fresh, before it closed anything.
    func testAnOpenOverAtStartFreshAdoptsNothing() async throws {
        let row = try await sessionRow()
        let turn = center.takeOpen(row.id, ticket: nil)
        control.listed = [SessionHostSessionInfo(row: row.id, run: "run-live", pid: 7700, startedAtMs: 1, exited: false, code: nil)]
        _ = center.beginFreshStart(row.id)

        let answer = await center.adoptLiveHostRun(row, turn: turn)

        XCTAssertEqual(answer, .none)
        XCTAssertFalse(center.isLaunching(row.id))
        XCTAssertNil(center.process(for: row.id))
    }

    /// Start fresh never runs beside a live run of the row the host holds:
    /// it is stopped first.
    func testStartFreshStopsALiveHostRunFirst() async throws {
        let row = try await endedRow()
        alive = [7700]
        diesOnHangup = [7700]
        control.listed = [SessionHostSessionInfo(row: row.id, run: "run-live", pid: 7700, startedAtMs: 1, exited: false, code: nil)]

        await vm.startFresh(row, placement: .inPlace)

        XCTAssertEqual(signals.map(\.0), [7700])
        XCTAssertEqual(signals.map(\.1), [SIGHUP])
        XCTAssertEqual(try forgotten(), [SessionHostAttachRequest(row: row.id, run: "run-live")])
        let local = try XCTUnwrap(center.process(for: row.id) as? FakeTerminalSession)
        XCTAssertEqual(local.launches.count, 1, "launched fresh after the stop")
        XCTAssertEqual(center.states[row.id], .running)
    }

    /// Start fresh with a host that cannot list starts nothing.
    func testStartFreshWhenTheHostCannotListStartsNothing() async throws {
        let row = try await endedRow()
        control.failedLists = 1

        await vm.startFresh(row, placement: .inPlace)

        XCTAssertNil(center.process(for: row.id), "the old process was closed and none launched")
        XCTAssertTrue(signals.isEmpty)
        let error = try XCTUnwrap(vm.sessionActionErrors[row.projectID])
        XCTAssertTrue(error.contains("so nothing was started"), error)
    }

    /// A client whose host does not answer (even one only slow) is no
    /// answer: nothing launches. With no client at all there is nothing to
    /// ask and the launch may go ahead.
    func testAHostThatDoesNotAnswerIsUnknownButNoClientIsNone() async throws {
        let row = try await sessionRow()
        let quiet = TerminalCenter(makeProcess: { FakeTerminalSession() }, signaller: ProcessGroupSignaller(
            signal: { _, _ in XCTFail("nothing is signalled") }, isAlive: { _ in false }, sleep: { _ in }
        ))
        let none = await quiet.adoptLiveHostRun(row)
        XCTAssertEqual(none, .none, "no client: nothing to ask")

        await quiet.connectSessionHost {
            SessionHostClient(socketPath: "/tmp/wt-test.sock", cliPath: { nil }, makeTransport: { _ in
                let transport = FakeSessionHostTransport()
                transport.openError = CocoaError(.fileNoSuchFile)
                return transport
            })
        }
        let unknown = await quiet.adoptLiveHostRun(row)
        XCTAssertEqual(unknown, .unknown(HostedTerminalSession.hostNotRunningReason))
    }

    /// A background open (the phone's open_existing) whose host cannot say
    /// whether the row runs fails, though the row still reads as before.
    func testABackgroundOpenThatCannotAskTheHostFails() async throws {
        let folder = FileManager.default.temporaryDirectory.path
        let (row, target) = try await pool.write { db -> (TerminalSession, Int64) in
            let projectID = try TestDatabase.insertWorkbench(db, name: "acme", folder: folder)
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: projectID, text: "Ship it")
            let row = try TerminalSessionQueries.create(db, .init(
                projectID: projectID, kind: .claude, title: "s", targetID: target, folderPath: folder,
                agentSessionID: UUID().uuidString.lowercased()
            ))
            return (row, target)
        }
        center.start(row, fresh: false)
        try XCTUnwrap(center.process(for: row.id) as? FakeTerminalSession).exit(0)
        control.failedLists = 1

        do {
            _ = try await vm.startForTarget(targetID: target, prompt: nil, mode: .openExisting, placement: .background)
            XCTFail("expected a failure")
        } catch let error as WorkbenchesViewModel.TargetStartError {
            guard case let .failed(message) = error else { return XCTFail("\(error)") }
            XCTAssertTrue(message.contains("Could not ask the session host"), message)
        }
        XCTAssertEqual(center.states[row.id], .exited(0))
    }

    /// Watchman's Start the agent again on an ended session (#1397): a host
    /// that cannot say whether it runs started nobody, and the reason comes
    /// back. The owner's own click on the row, once it runs, is a start too.
    func testAReopenTheHostRefusedIsNoStart() async throws {
        let row = try await endedRow()
        let target = try await pool.write { db in
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: try XCTUnwrap(row.projectID), text: "Ship it")
            try TestDatabase.setSessionTarget(db, session: row.id, target: target)
            return target
        }
        let stored = try await pool.read { try TerminalSessionQueries.fetch($0, id: row.id) }
        let session = try XCTUnwrap(stored)
        var working: [Int64] = []
        vm.onWorkStarted = { working.append($0) }
        control.failedLists = 1

        let reason = await vm.tryWorkOn(targetID: target, targetText: nil, projectID: row.projectID)
        XCTAssertTrue(reason?.contains("so nothing was started") == true, reason ?? "nil")
        useEarlierHost { $0.listed = [Self.earlierRun(row.id)] }
        let earlier = await vm.tryWorkOn(targetID: target, targetText: nil, projectID: row.projectID)
        XCTAssertTrue(earlier?.contains("still runs in an earlier session host") == true, earlier ?? "nil")
        useEarlierHost { $0.listed = [] }
        XCTAssertEqual(working, [])

        await vm.open(session, placement: .inPlace)
        XCTAssertEqual(center.states[row.id], .running)
        XCTAssertEqual(working, [target])
        try XCTUnwrap(center.process(for: row.id) as? FakeTerminalSession).exit(0)
        await vm.startFresh(session, placement: .inPlace)
        XCTAssertEqual(working, [target, target], "Start fresh")
    }

    /// A run the host still holds is adopted, not launched: its agent works; an ended one only shows its output.
    func testAnAdoptedRunIsAStartOnlyWhileItLives() async throws {
        let row = try await sessionRow()
        let host = try XCTUnwrap(center.sessionHost)
        var running: [Int64] = []
        for (exited, seen) in [(true, []), (false, [row.id])] {
            control.listed = [SessionHostSessionInfo(row: row.id, run: "run", pid: 7300, startedAtMs: 1, exited: exited, code: nil)]
            let center = TerminalCenter { FakeTerminalSession() }
            center.onRowRunning = { running.append($0.id) }
            await center.connectSessionHost { host }
            center.adopt(row, info: control.listed[0])
            XCTAssertEqual(running, seen)
            let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
            await hosted.connecting?.value
            hosted.detachFromHost()
        }
    }

    /// The adoption's focus goes only to the latest switch: a switch begun
    /// while the host was asked keeps the focus.
    func testARestartAdoptionFocusesOnlyTheLatestSwitch() async throws {
        let row = try await endedRow()
        let projectID = try XCTUnwrap(row.projectID)
        control.listed = [SessionHostSessionInfo(row: row.id, run: "run-live", pid: 7800, startedAtMs: 1, exited: false, code: nil)]
        control.autoReply = false
        let opening = Task { await vm.open(row, placement: .inPlace) }
        await control.untilSent(.list)
        XCTAssertEqual(control.sent(.list).count, 1)
        let focusedBefore = center.focusOrder
        _ = vm.beginSwitch(projectID: projectID)
        control.push(.json(.listed, SessionHostListResponse(sessions: control.listed)))
        await opening.value

        XCTAssertEqual(center.states[row.id], .running, "adopted")
        XCTAssertEqual(center.focusOrder, focusedBefore, "a later switch decides the focus")
        let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        await hosted.connecting?.value
        hosted.detachFromHost()
    }

    // MARK: #1086 round 2

    /// A row with two live runs in the host: the newest shown, the older
    /// one the row's other run.
    private func rowWithAnotherRun() async throws -> TerminalSession {
        let row = try await sessionRow()
        alive = [7901, 7902]
        diesOnHangup = [7902]
        control.listed = [
            SessionHostSessionInfo(row: row.id, run: "run-old", pid: 7901, startedAtMs: 1, exited: false, code: nil),
            SessionHostSessionInfo(row: row.id, run: "run-new", pid: 7902, startedAtMs: 2, exited: false, code: nil)
        ]
        await vm.reattachHostedSessions()
        let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        await hosted.connecting?.value
        XCTAssertEqual(center.extraHostRuns[row.id]?.map(\.run), ["run-old"])
        return row
    }

    /// A close whose stop of the row's other run cannot ask the host keeps
    /// tracking that run: still live, its bar still shown, nothing lost.
    func testACloseThatCannotStopTheOtherRunKeepsIt() async throws {
        let row = try await rowWithAnotherRun()
        control.failedLists = 5

        await center.close(sessionID: row.id)

        XCTAssertNil(center.process(for: row.id))
        XCTAssertFalse(signals.contains { $0.0 == 7901 }, "unconfirmed: not signalled")
        XCTAssertEqual(center.extraHostRuns[row.id]?.map(\.run), ["run-old"], "still tracked")
        XCTAssertTrue(center.liveIDs.contains(row.id), "still live: no cleanup beside it")

        // A later close, with the host back, stops it.
        control.failedLists = 0
        await center.close(sessionID: row.id)
        XCTAssertTrue(signals.contains { $0 == (7901, SIGHUP) })
        XCTAssertNil(center.extraHostRuns[row.id])
    }

    /// The pane's Stop keeps the other run tracked until its kill is done,
    /// so a quit meanwhile still waits for it.
    func testTheOtherRunStaysTrackedUntilItsStopIsDone() async throws {
        let row = try await rowWithAnotherRun()
        var trackedAtKill: [String]?
        onSignal = { [weak self] pid, sig in
            guard pid == 7901, sig == SIGKILL, let self else { return }
            trackedAtKill = center.extraHostRuns[row.id]?.map(\.run)
        }

        let failure = await center.stopLiveHostRuns(of: row.id)

        XCTAssertNil(failure)
        XCTAssertEqual(signals.filter { $0.0 == 7901 }.map(\.1), [SIGHUP, SIGKILL])
        XCTAssertEqual(trackedAtKill, ["run-old"], "tracked through the grace and the kill")
        XCTAssertNil(center.extraHostRuns[row.id], "dropped once the stop is done")
        XCTAssertEqual(try forgotten(), [SessionHostAttachRequest(row: row.id, run: "run-old")])
    }

    /// A stop cancelled while the host lists (Start fresh's retry under Keep
    /// Sessions and Quit) signals nothing and keeps the run tracked.
    func testACancelledStopSignalsNothing() async throws {
        let row = try await rowWithAnotherRun()
        control.autoReply = false
        let lists = control.sent(.list).count
        let stopping = Task { await center.stopLiveHostRuns(of: row.id) }
        await control.untilSent(.list, count: lists + 1)
        stopping.cancel()
        control.push(.json(.listed, SessionHostListResponse(sessions: control.listed)))

        let failure = await stopping.value

        XCTAssertEqual(failure, TerminalCenter.stopCancelledReason)
        XCTAssertTrue(signals.isEmpty, "a cancelled stop signals no run")
        XCTAssertTrue(try forgotten().isEmpty)
        XCTAssertEqual(center.extraHostRuns[row.id]?.map(\.run), ["run-old"], "still tracked")
    }

    /// Fix round 5, item 2: a cancel that lands after the host listed, before
    /// a run's own stop signals it, leaves that run alone: no hang-up, no
    /// forget.
    func testAStopCancelledBeforeItsHangUpSignalsNothing() async throws {
        let row = try await rowWithAnotherRun()
        let info = try XCTUnwrap(center.extraHostRuns[row.id]?.first)
        let host = try XCTUnwrap(center.sessionHost)
        let stop = Task { await center.stopStray(info, host: host) }
        stop.cancel()

        let stopped = await stop.value

        XCTAssertFalse(stopped)
        XCTAssertTrue(signals.isEmpty, "cancelled before the hang-up: no signal")
        XCTAssertTrue(try forgotten().isEmpty)
    }

    /// Fix round 5, item 2: a cancel during the hang-up's grace never
    /// escalates to a kill (PROJ-20: a Keep Sessions quit leaves live runs
    /// alone); the run stays tracked and the stop reports the cancel.
    func testAStopCancelledDuringTheGraceNeverKills() async throws {
        let row = try await rowWithAnotherRun()
        var stopping: Task<String?, Never>?
        onSignal = { _, sig in if sig == SIGHUP { stopping?.cancel() } }
        stopping = Task { await center.stopLiveHostRuns(of: row.id) }

        let failure = await stopping?.value

        XCTAssertEqual(failure, TerminalCenter.stopCancelledReason)
        XCTAssertEqual(signals.map(\.0), [7901])
        XCTAssertEqual(signals.map(\.1), [SIGHUP], "no SIGKILL after the cancel")
        XCTAssertTrue(try forgotten().isEmpty, "a live run is not forgotten")
        XCTAssertEqual(center.extraHostRuns[row.id]?.map(\.run), ["run-old"], "still tracked: still live")
    }

    /// Start fresh's hooks (#2965): the winner's hook wrote the replaced id
    /// back, the retry's reclaim puts Start fresh's id on the row, and the
    /// undo then returns the replaced conversation, its run mark included.
    func testStartFreshReclaimTakesTheRowBackFromTheWinner() async throws {
        let row = try await sessionRow()
        let old = try XCTUnwrap(row.agentSessionID)
        let turns = #"{"since":"2026-12-01T10:00:00Z"}"#
        try await pool.write { db in
            try db.execute(sql: """
                UPDATE terminal_sessions SET agent_transcript_path = '/tmp/acme/old.jsonl', agent_turns = ? WHERE id = ?
                """, arguments: [turns, row.id])
        }
        let replaced = try await pool.read { db in try XCTUnwrap(TerminalSessionQueries.fetch(db, id: row.id)) }
        let launchGen = try await pool.write { db in
            try TerminalSessionQueries.replaceAgentSessionID(db, id: row.id, uuid: "fresh-id")
            return try XCTUnwrap(TerminalSessionQueries.touch(db, id: row.id))
        }
        let hooks = WorkbenchesViewModel.freshStartHooks(
            pool, replaced: replaced, replacedTurns: turns, replacedMark: "2026-12-01T10:00:01.000Z",
            replacedPrompt: "Work.", fresh: "fresh-id", launchGen: launchGen
        )
        try await pool.write { db in
            // The winning wake's resume hook stores the replaced id again.
            try db.execute(sql: """
                UPDATE terminal_sessions SET agent_session_id = ?, agent_transcript_path = '/tmp/acme/old.jsonl' WHERE id = ?
                """, arguments: [old, row.id])
        }

        let reclaimed = try await hooks.reclaim()

        XCTAssertTrue(reclaimed)
        var stored = try await pool.read { db in try XCTUnwrap(TerminalSessionQueries.fetch(db, id: row.id)) }
        XCTAssertEqual(stored.agentSessionID, "fresh-id", "the retry's --session-id is the row's")
        XCTAssertNil(stored.transcriptPath)

        try await hooks.undo()
        stored = try await pool.read { db in try XCTUnwrap(TerminalSessionQueries.fetch(db, id: row.id)) }
        XCTAssertEqual(stored.agentSessionID, old)
        XCTAssertEqual(stored.transcriptPath, "/tmp/acme/old.jsonl")
        let restoredTurns = try await pool.read { db in try TerminalSessionQueries.agentTurns(db, id: row.id) }
        XCTAssertEqual(restoredTurns, turns, "the undo keeps the run mark")
        let restoredMark = try await pool.read { db in try TerminalSessionQueries.hookPluginMark(db, id: row.id) }
        XCTAssertEqual(restoredMark, "2026-12-01T10:00:01.000Z", "and the plugin's mark")
        let restoredPrompt = try await pool.read { db in try HeldPromptQueries.held(db, id: row.id) }
        XCTAssertEqual(restoredPrompt, "Work.", "and the unsent first prompt")
    }

    /// codex r2-1 (#2965): the reclaim is the retry's own relaunch: it bumps
    /// the launch generation and hands it to the pending undo. The retry
    /// then fails before a child starts, and the undo still restores.
    func testAnUndoAfterTheRetrysReclaimRestores() async throws {
        let row = try await endedRow()
        let old = try XCTUnwrap(row.agentSessionID)
        let hooks = try await startFreshHooks(row, fresh: "fresh-id")
        let before = try await launchGen(of: row.id)
        try await pool.write { db in
            try db.execute(sql: "UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?", arguments: [old, row.id])
        }

        let reclaimed = try await hooks.reclaim()
        XCTAssertTrue(reclaimed)
        let after = try await launchGen(of: row.id)
        XCTAssertEqual(after, before + 1, "the reclaim is a launch")
        try await hooks.undo() // the retry failed before a child started

        let stored = try await pool.read { db in try TerminalSessionQueries.fetch(db, id: row.id)?.agentSessionID }
        XCTAssertEqual(stored, old)
    }

    /// A launch by anyone else after the retry's reclaim still refuses the
    /// undo: only the reclaim's own generation is handed over.
    func testALaunchAfterTheReclaimRefusesTheUndo() async throws {
        let row = try await endedRow()
        let old = try XCTUnwrap(row.agentSessionID)
        let hooks = try await startFreshHooks(row, fresh: "fresh-id")
        try await pool.write { db in
            try db.execute(sql: "UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?", arguments: [old, row.id])
        }
        let reclaimed = try await hooks.reclaim()
        XCTAssertTrue(reclaimed)
        try await pool.write { db in _ = try TerminalSessionQueries.touch(db, id: row.id) } // Go's reopen, say

        try await hooks.undo()

        let stored = try await pool.read { db in try TerminalSessionQueries.fetch(db, id: row.id)?.agentSessionID }
        XCTAssertEqual(stored, "fresh-id", "the other launch decides the id")
    }

    /// Round 4 (#2965): a launch by anyone else between Start fresh and the
    /// retry's reclaim — the Desktop's reopen, or Go's (the same bump) —
    /// owns the row: the reclaim is refused, the undo restores nothing and
    /// the row keeps what the newer launch launched.
    func testADesktopReopenBeforeTheReclaimRefusesItAndTheUndo() async throws {
        try await assertALaunchBeforeTheReclaimRefusesItAndTheUndo(desktop: true)
    }

    func testAGoReopenBeforeTheReclaimRefusesItAndTheUndo() async throws {
        try await assertALaunchBeforeTheReclaimRefusesItAndTheUndo(desktop: false)
    }

    private func assertALaunchBeforeTheReclaimRefusesItAndTheUndo(desktop: Bool) async throws {
        let row = try await endedRow()
        let fresh = UUID().uuidString.lowercased()
        let hooks = try await startFreshHooks(row, fresh: fresh)
        if desktop {
            await vm.open(row)
        } else {
            try await pool.write { db in _ = try TerminalSessionQueries.touch(db, id: row.id) } // Go's reopen
        }
        let before = try await launchGen(of: row.id)

        let reclaimed = try await hooks.reclaim()
        try await hooks.undo()

        XCTAssertFalse(reclaimed, "desktop: \(desktop)")
        let after = try await launchGen(of: row.id)
        XCTAssertEqual(after, before, "a refused reclaim bumps nothing (desktop: \(desktop))")
        let stored = try await pool.read { db in try TerminalSessionQueries.fetch(db, id: row.id)?.agentSessionID }
        XCTAssertEqual(stored, fresh, "the newer launch keeps the row (desktop: \(desktop))")
    }

    /// Round 5 (#2965): an open of a row whose pane this Desktop holds live
    /// — Start fresh's retry waiting on the winner's stop — only focuses it:
    /// `last_active_at` moves, the generation does not, so the retry still
    /// owns the row, its reclaim succeeds (the retry launches) with the
    /// generation it hands the undo, and the undo still restores.
    func testAFocusOnlyOpenKeepsTheRetrysGeneration() async throws {
        let row = try await sessionRow()
        center.start(row, fresh: false) // the pane, live while the retry waits
        XCTAssertEqual(center.states[row.id], .running)
        let old = try XCTUnwrap(row.agentSessionID)
        let hooks = try await startFreshHooks(row, fresh: "fresh-id")
        let started = try await launchGen(of: row.id)
        try await pool.write { db in
            // The winner's hook stores the replaced id; the clock is set back to see the focus's touch.
            try db.execute(sql: """
                UPDATE terminal_sessions SET agent_session_id = ?, last_active_at = '2000-01-01T00:00:00Z' WHERE id = ?
                """, arguments: [old, row.id])
        }

        await vm.open(row, placement: .inPlace)
        _ = try await vm.resume(row, placement: .inPlace)

        XCTAssertEqual(factoryCalls, 1, "focused, not launched")
        let focused = try await launchGen(of: row.id)
        XCTAssertEqual(focused, started, "a focus is not a launch")
        let active = try await pool.read { db in
            try String.fetchOne(db, sql: "SELECT last_active_at FROM terminal_sessions WHERE id = ?", arguments: [row.id])
        }
        XCTAssertNotEqual(active, "2000-01-01T00:00:00Z", "the focus still marks the row active")
        let owns = try await hooks.stillOwns()
        XCTAssertTrue(owns)
        let reclaimed = try await hooks.reclaim()
        XCTAssertTrue(reclaimed, "the retry still takes the row back and launches")
        let reclaimedGen = try await launchGen(of: row.id)
        XCTAssertEqual(reclaimedGen, started + 1, "the reclaim's own generation")

        try await hooks.undo()
        let stored = try await pool.read { db in try TerminalSessionQueries.fetch(db, id: row.id)?.agentSessionID }
        XCTAssertEqual(stored, old, "the undo still holds its token")
    }

    /// Round 5 (#2965): `stillOwns` holds only until anyone else launches
    /// the row (Go's reopen here): from then on the run the host refused
    /// Start fresh for may be that newer launch's.
    func testStillOwnsEndsWithANewerLaunch() async throws {
        let row = try await endedRow()
        let hooks = try await startFreshHooks(row, fresh: "fresh-id")
        var owns = try await hooks.stillOwns()
        XCTAssertTrue(owns)
        try await pool.write { db in _ = try TerminalSessionQueries.touch(db, id: row.id) } // Go's reopen
        owns = try await hooks.stillOwns()
        XCTAssertFalse(owns)
    }

    /// Round 5 (#2965): Start fresh's retry stops only the run the host's
    /// refusal named; the row's other live run is left running and tracked.
    func testAStopOfOneNamedRunLeavesTheOthers() async throws {
        let row = try await endedRow()
        alive = [7710, 7711]
        diesOnHangup = [7710, 7711]
        control.listed = [
            SessionHostSessionInfo(row: row.id, run: "run-named", pid: 7710, startedAtMs: 1, exited: false, code: nil),
            SessionHostSessionInfo(row: row.id, run: "run-newer", pid: 7711, startedAtMs: 2, exited: false, code: nil)
        ]

        let failure = await center.stopLiveHostRuns(of: row.id, only: "run-named")

        XCTAssertNil(failure)
        XCTAssertEqual(signals.map(\.0), [7710])
        XCTAssertEqual(try forgotten(), [SessionHostAttachRequest(row: row.id, run: "run-named")])
        XCTAssertEqual(center.extraHostRuns[row.id]?.map(\.run), ["run-newer"], "still live, still tracked")
    }

    private func launchGen(of id: Int64) async throws -> Int64 {
        try await pool.read { db in
            try XCTUnwrap(Int64.fetchOne(db, sql: "SELECT launch_gen FROM terminal_sessions WHERE id = ?", arguments: [id]))
        }
    }

    /// Start fresh on `row` as its write does it (#2965): Start fresh's id
    /// and touch, and the hooks built from the replaced row.
    private func startFreshHooks(_ row: TerminalSession, fresh: String) async throws -> TerminalCenter.FreshStartHooks {
        let replaced = try await pool.read { db in try XCTUnwrap(TerminalSessionQueries.fetch(db, id: row.id)) }
        let launchGen = try await pool.write { db in
            try TerminalSessionQueries.replaceAgentSessionID(db, id: row.id, uuid: fresh)
            return try XCTUnwrap(TerminalSessionQueries.touch(db, id: row.id))
        }
        return WorkbenchesViewModel.freshStartHooks(
            pool, replaced: replaced, replacedTurns: nil, fresh: fresh, launchGen: launchGen
        )
    }

    /// A pane closed with Start fresh's undo pending and reopened before the
    /// undo ran: the late undo leaves the row on the id the reopen launched.
    func testALateStartFreshUndoAfterAReopenLeavesTheRow() async throws {
        let row = try await endedRow()
        let fresh = UUID().uuidString.lowercased()
        let hooks = try await startFreshHooks(row, fresh: fresh)

        await vm.open(row)
        let local = try XCTUnwrap(center.process(for: row.id) as? FakeTerminalSession)
        XCTAssertEqual(local.launches.count, 2, "the reopen launched")
        try await hooks.undo()

        let stored = try await pool.read { db in try TerminalSessionQueries.fetch(db, id: row.id)?.agentSessionID }
        XCTAssertEqual(stored, fresh, "the reopen's launch decides the id")
    }

    /// With no reopen the undo restores the replaced conversation once; a
    /// second call finds nothing to undo.
    func testAStartFreshUndoWithNoReopenRestoresOnce() async throws {
        let row = try await endedRow()
        let old = try XCTUnwrap(row.agentSessionID)
        let hooks = try await startFreshHooks(row, fresh: UUID().uuidString.lowercased())

        try await hooks.undo()
        var stored = try await pool.read { db in try TerminalSessionQueries.fetch(db, id: row.id)?.agentSessionID }
        XCTAssertEqual(stored, old)
        try await pool.write { db in
            try db.execute(sql: "UPDATE terminal_sessions SET agent_session_id = 'hook-id' WHERE id = ?", arguments: [row.id])
        }
        try await hooks.undo()
        stored = try await pool.read { db in try TerminalSessionQueries.fetch(db, id: row.id)?.agentSessionID }
        XCTAssertEqual(stored, "hook-id", "undone once")
    }

    /// A relaunch focuses only the latest switch, asked after the host's
    /// (delayed) answer: a switch begun meanwhile keeps the focus.
    func testARelaunchFocusesOnlyTheLatestSwitch() async throws {
        let row = try await endedRow()
        let projectID = try XCTUnwrap(row.projectID)
        control.autoReply = false
        let opening = Task { await vm.open(row, placement: .inPlace) }
        await control.untilSent(.list)
        XCTAssertEqual(control.sent(.list).count, 1)
        let focusedBefore = center.focusOrder
        _ = vm.beginSwitch(projectID: projectID)
        control.push(.json(.listed, SessionHostListResponse(sessions: [])))
        await opening.value

        let local = try XCTUnwrap(center.process(for: row.id) as? FakeTerminalSession)
        XCTAssertEqual(local.launches.count, 2, "relaunched")
        XCTAssertEqual(center.focusOrder, focusedBefore, "a later switch decides the focus")
    }

    // MARK: #1086 round 3

    /// A session closed while its other run could not be stopped stays
    /// known: its workbench's delete still reaches that run, and the
    /// live-agent check counts it until it is stopped.
    func testAFailedCloseKeepsTheRowForTheWorkbenchDeleteAndTheLiveChecks() async throws {
        let row = try await rowWithAnotherRun()
        let projectID = try XCTUnwrap(row.projectID)
        control.failedLists = 5
        await center.close(sessionID: row.id)
        XCTAssertEqual(center.extraHostRuns[row.id]?.map(\.run), ["run-old"])

        XCTAssertEqual(center.sessionIDs(ofWorkbench: projectID), [row.id], "the workbench still holds it")
        XCTAssertTrue(center.liveAgentIDs.contains(row.id))
        XCTAssertTrue(center.hasLiveAgentSession(workbenchID: projectID, workTree: row.folderPath))

        // The workbench delete: closeAll over its sessions.
        control.failedLists = 0
        let ids = center.sessionIDs(ofWorkbench: projectID)
        await center.closeAll { ids.contains($0) }
        XCTAssertTrue(signals.contains { $0 == (7901, SIGHUP) }, "the delete stops the other run")
        XCTAssertNil(center.extraHostRuns[row.id])
        XCTAssertTrue(center.sessionIDs(ofWorkbench: projectID).isEmpty, "let go of once stopped")
        XCTAssertFalse(center.liveAgentIDs.contains(row.id))
    }

    /// Start fresh tracks the live runs it stops until their kill is done,
    /// so a quit during the grace still waits for them.
    func testStartFreshTracksTheRunsItStopsUntilTheyAreDone() async throws {
        let row = try await endedRow()
        alive = [7950]
        control.listed = [SessionHostSessionInfo(row: row.id, run: "run-live", pid: 7950, startedAtMs: 1, exited: false, code: nil)]
        let projectID = try XCTUnwrap(row.projectID)
        var trackedAtKill: [String]?
        var knownAtKill = false
        onSignal = { [weak self] pid, sig in
            guard pid == 7950, sig == SIGKILL, let self else { return }
            trackedAtKill = center.extraHostRuns[row.id]?.map(\.run)
            knownAtKill = center.sessionIDs(ofWorkbench: projectID).contains(row.id)
                && center.liveAgentIDs.contains(row.id)
        }

        await vm.startFresh(row, placement: .inPlace)

        XCTAssertEqual(trackedAtKill, ["run-live"])
        XCTAssertTrue(knownAtKill, "the row stays known to its workbench and the live checks while its run stops")
        XCTAssertNil(center.extraHostRuns[row.id])
        XCTAssertEqual(center.states[row.id], .running, "launched fresh after the stop")
    }

    /// A row whose only live run is its other run (its close could not stop
    /// it) still counts for the quit: a plain quit offers Keep Sessions.
    func testAnOtherRunAloneCountsForTheQuit() async throws {
        let row = try await rowWithAnotherRun()
        control.failedLists = 5
        await center.close(sessionID: row.id)
        XCTAssertNil(center.process(for: row.id))

        XCTAssertEqual(center.liveHostedCount, 1)
        let plan = TrayAppDelegate.quitPlan(
            forUpdate: false, quitReason: nil, recording: false, askDrafts: 0, liveSessions: center.liveHostedCount
        )
        XCTAssertFalse(plan.keepsSessions)
        let prompt = try XCTUnwrap(plan.prompt, "a plain quit asks about the live session")
        XCTAssertNotNil(prompt.keepSessionsTitle, "Keep Sessions and Quit is offered: \(prompt.buttons)")
    }

    // MARK: Earlier session hosts (#3134, owner ask #2687)

    private static let earlierSocket = "/tmp/wt-earlier.sock"
    private var earlierTransports: [FakeSessionHostTransport] = []

    /// An earlier session host at `earlierSocket` that listens; `configure`
    /// sets up each connection to it.
    private func useEarlierHost(_ configure: @escaping (FakeSessionHostTransport) -> Void) {
        center.sessionHostScope = "ws-a"
        center.legacySessionHosts = [
            SessionHostClient(socketPath: Self.earlierSocket, cliPath: { nil }, makeTransport: { [weak self] _ in
                let transport = FakeSessionHostTransport()
                configure(transport)
                self?.earlierTransports.append(transport)
                return transport
            })
        ]
        center.legacyHostListens = { _ in true }
    }

    private static func earlierRun(_ row: Int64, pid: Int = 7900, exited: Bool = false, scope: String = "ws-a") -> SessionHostSessionInfo {
        SessionHostSessionInfo(row: row, run: "run-earlier", pid: pid, startedAtMs: 1, exited: exited, code: exited ? 0 : nil,
                               scope: scope)
    }

    /// A live run of the row in an earlier session host refuses the
    /// relaunch: nothing launches beside it, nothing is adopted or
    /// signalled, and the refusal names the socket.
    func testARunInAnEarlierHostRefusesTheRelaunch() async throws {
        let row = try await endedRow()
        useEarlierHost { $0.listed = [Self.earlierRun(row.id)] }

        await vm.open(row, placement: .inPlace)

        XCTAssertEqual(factoryCalls, 1, "nothing launched")
        XCTAssertEqual(center.states[row.id], .exited(nil))
        XCTAssertEqual(launchesSent(), 0)
        XCTAssertEqual(control.sent(.list).count, 1, "the app's host was asked first")
        XCTAssertEqual(earlierTransports.first?.sent(.list).count, 1, "then the earlier host")
        XCTAssertEqual(vm.sessionActionErrors[row.projectID],
                       "This session still runs in an earlier session host (/tmp/wt-earlier.sock); stop it there or Start fresh.")
        XCTAssertTrue(signals.isEmpty)
        XCTAssertTrue(center.earlierHostRows.contains(row.id), "the pane offers the Stop of that run")
    }

    /// The pane's Stop on a refused row stops the earlier host's run and
    /// drops the row's bar; the next open launches.
    func testThePanesStopEndsTheEarlierRunAndItsBar() async throws {
        let row = try await endedRow()
        alive = [7900]
        diesOnHangup = [7900]
        useEarlierHost {
            $0.listed = [Self.earlierRun(row.id)]
            $0.forgetDropsListed = true
        }
        await vm.open(row, placement: .inPlace)
        XCTAssertTrue(center.earlierHostRows.contains(row.id))

        let reason = await center.stopLiveHostRuns(of: row.id)

        XCTAssertNil(reason)
        XCTAssertEqual(signals.map(\.0), [7900])
        XCTAssertFalse(center.earlierHostRows.contains(row.id), "the bar is gone")
    }

    /// A cancel during an earlier run's hang-up grace (Keep Sessions and
    /// Quit) never kills it, keeps its bar and reports the cancel, not a
    /// survivor.
    func testAStopCancelledDuringAnEarlierRunsGraceReportsTheCancel() async throws {
        let row = try await endedRow()
        alive = [7900]
        useEarlierHost { $0.listed = [Self.earlierRun(row.id)] }
        await vm.open(row, placement: .inPlace)
        var stopping: Task<String?, Never>?
        onSignal = { _, sig in if sig == SIGHUP { stopping?.cancel() } }
        stopping = Task { await center.stopLiveHostRuns(of: row.id) }

        let failure = await stopping?.value

        XCTAssertEqual(failure, TerminalCenter.stopCancelledReason)
        XCTAssertEqual(signals.map(\.1), [SIGHUP], "no SIGKILL after the cancel")
        XCTAssertTrue(center.earlierHostRows.contains(row.id), "the bar stays: the run is still live")
    }

    /// A row with runs in both hosts: one stop ends both, alongside, and
    /// clears both the tracked run and the earlier host's bar.
    func testAStopEndsTheRunsInBothHosts() async throws {
        let row = try await endedRow()
        alive = [7900, 7710]
        diesOnHangup = [7710] // the earlier run waits out its grace
        useEarlierHost {
            $0.listed = [Self.earlierRun(row.id)]
            $0.forgetDropsListed = true
        }
        await vm.open(row, placement: .inPlace)
        XCTAssertTrue(center.earlierHostRows.contains(row.id))
        control.listed = [SessionHostSessionInfo(row: row.id, run: "run-primary", pid: 7710, startedAtMs: 2,
                                                 exited: false, code: nil, scope: "ws-a")]
        var trackedDuringTheEarlierStop: [String]?
        var primaryStoppedBeforeTheEarlierKill = false
        onSignal = { [weak self] pid, sig in
            guard let self, pid == 7900 else { return }
            if sig == SIGHUP { trackedDuringTheEarlierStop = center.extraHostRuns[row.id]?.map(\.run) }
            if sig == SIGKILL { primaryStoppedBeforeTheEarlierKill = signals.contains { $0 == (7710, SIGHUP) } }
        }

        let failure = await center.stopLiveHostRuns(of: row.id)

        XCTAssertNil(failure)
        XCTAssertEqual(trackedDuringTheEarlierStop, ["run-primary"], "the primary run is tracked while the earlier one stops")
        XCTAssertTrue(primaryStoppedBeforeTheEarlierKill, "the stops run alongside, not one after the other")
        XCTAssertEqual(Set(signals.map(\.0)), [7900, 7710], "both runs stopped")
        XCTAssertNil(center.extraHostRuns[row.id], "the primary run is no longer tracked")
        XCTAssertFalse(center.earlierHostRows.contains(row.id), "the bar is gone")
    }

    /// Start fresh's retry of one named run (`only:`) leaves the earlier host
    /// alone: not asked, not signalled, its bar kept.
    func testAStopOfOneNamedRunLeavesTheEarlierHostAlone() async throws {
        let row = try await endedRow()
        alive = [7900, 7710]
        diesOnHangup = [7900, 7710]
        useEarlierHost { $0.listed = [Self.earlierRun(row.id)] }
        await vm.open(row, placement: .inPlace)
        let earlierLists = earlierTransports.reduce(0) { $0 + $1.sent(.list).count }
        control.listed = [SessionHostSessionInfo(row: row.id, run: "run-named", pid: 7710, startedAtMs: 2,
                                                 exited: false, code: nil, scope: "ws-a")]

        let failure = await center.stopLiveHostRuns(of: row.id, only: "run-named")

        XCTAssertNil(failure)
        XCTAssertEqual(signals.map(\.0), [7710], "only the named run")
        XCTAssertEqual(earlierTransports.reduce(0) { $0 + $1.sent(.list).count }, earlierLists, "the earlier host is not asked")
        XCTAssertTrue(center.earlierHostRows.contains(row.id), "its bar stays")
    }

    /// A stop that did not take (the earlier host still lists the run live
    /// afterwards) keeps the bar and says so.
    func testAnEarlierRunStillListedAfterTheStopKeepsTheBar() async throws {
        let row = try await endedRow()
        alive = [7900]
        diesOnHangup = [7900]
        useEarlierHost { $0.listed = [Self.earlierRun(row.id)] }
        await vm.open(row, placement: .inPlace)

        let reason = await center.stopLiveHostRuns(of: row.id)

        XCTAssertNotNil(reason)
        XCTAssertTrue(center.earlierHostRows.contains(row.id), "the bar stays")
    }

    /// No earlier host socket (nothing listens there): nothing is asked
    /// and the relaunch goes ahead as before.
    func testWithoutAnEarlierHostTheRelaunchIsUnchanged() async throws {
        let row = try await endedRow()
        useEarlierHost { $0.listed = [Self.earlierRun(row.id)] }
        center.legacyHostListens = { _ in false }

        await vm.open(row, placement: .inPlace)

        let local = try XCTUnwrap(center.process(for: row.id) as? FakeTerminalSession)
        XCTAssertEqual(local.launches.count, 2, "relaunched")
        XCTAssertTrue(earlierTransports.isEmpty, "the earlier socket was never dialled")
        XCTAssertNil(vm.sessionActionErrors[row.projectID])
    }

    /// An exited run of the row, or another workspace's live run, in the
    /// earlier host blocks nothing.
    func testAnEarlierHostsEndedOrOtherWorkspaceRunsDoNotBlock() async throws {
        let row = try await endedRow()
        useEarlierHost {
            $0.listed = [Self.earlierRun(row.id, exited: true), Self.earlierRun(row.id, pid: 7901, scope: "ws-b")]
        }

        await vm.open(row, placement: .inPlace)

        let local = try XCTUnwrap(center.process(for: row.id) as? FakeTerminalSession)
        XCTAssertEqual(local.launches.count, 2, "relaunched")
    }

    /// An earlier host that listens but does not answer (hung, or refusing
    /// the connection): nothing launches, and the reason names its socket.
    func testAnEarlierHostThatDoesNotAnswerLaunchesNothing() async throws {
        let row = try await endedRow()
        useEarlierHost { $0.openError = CocoaError(.fileReadUnknown) }

        await vm.open(row, placement: .inPlace)

        XCTAssertEqual(factoryCalls, 1, "nothing launched")
        XCTAssertEqual(center.states[row.id], .exited(nil))
        let error = try XCTUnwrap(vm.sessionActionErrors[row.projectID])
        XCTAssertTrue(error.contains("Could not ask the session host"), error)
        XCTAssertTrue(error.contains(Self.earlierSocket), error)
    }

    /// The delete-mark requeue's check (`hasLiveHostRuns`) counts a live run
    /// in an earlier host, and an earlier host that does not answer, as the
    /// row still running: its cleanup waits (#3134).
    func testHasLiveHostRunsCountsAnEarlierHost() async throws {
        let row = try await endedRow()
        let live1 = await center.hasLiveHostRuns(of: row.id)
        XCTAssertFalse(live1, "no run anywhere")
        useEarlierHost { $0.listed = [Self.earlierRun(row.id)] }
        let live2 = await center.hasLiveHostRuns(of: row.id)
        XCTAssertTrue(live2, "a live run in the earlier host")
        useEarlierHost { $0.listed = [Self.earlierRun(row.id, exited: true)] }
        let live3 = await center.hasLiveHostRuns(of: row.id)
        XCTAssertFalse(live3, "an exited earlier run is no run")
        useEarlierHost { $0.openError = CocoaError(.fileReadUnknown) }
        let live4 = await center.hasLiveHostRuns(of: row.id)
        XCTAssertTrue(live4, "an earlier host that does not answer")
    }

    /// An earlier host that went away while asked (it stops listening, its
    /// socket file gone or stale) is no host: the relaunch goes ahead.
    func testAnEarlierHostGoneWhileAskedIsNoHost() async throws {
        let row = try await endedRow()
        useEarlierHost { $0.openError = CocoaError(.fileNoSuchFile) }
        var probes = 0
        center.legacyHostListens = { _ in
            probes += 1
            return probes == 1
        }

        await vm.open(row, placement: .inPlace)

        let local = try XCTUnwrap(center.process(for: row.id) as? FakeTerminalSession)
        XCTAssertEqual(local.launches.count, 2, "relaunched")
        XCTAssertEqual(probes, 2, "asked again once the connection failed")
    }

    /// Start fresh stops the row's run in the earlier host too — hang-up
    /// by its pid, then forgotten there — and launches fresh.
    func testStartFreshStopsTheRunInTheEarlierHost() async throws {
        let row = try await endedRow()
        alive = [7900]
        diesOnHangup = [7900]
        useEarlierHost {
            $0.listed = [Self.earlierRun(row.id)]
            $0.forgetDropsListed = true
        }

        await vm.startFresh(row, placement: .inPlace)

        XCTAssertEqual(signals.map(\.0), [7900])
        XCTAssertEqual(signals.map(\.1), [SIGHUP])
        let forgot = try XCTUnwrap(earlierTransports.first).sent(.forget).map { try $0.decoded(SessionHostAttachRequest.self) }
        XCTAssertEqual(forgot, [SessionHostAttachRequest(row: row.id, run: "run-earlier")])
        XCTAssertTrue(try forgotten().isEmpty, "nothing forgotten in the app's host")
        let local = try XCTUnwrap(center.process(for: row.id) as? FakeTerminalSession)
        XCTAssertEqual(local.launches.count, 1, "launched fresh after the stop")
        XCTAssertEqual(center.states[row.id], .running)
    }

    /// Start fresh with an earlier host that does not answer stops nothing
    /// — not even the run in the app's host — and starts nothing.
    func testStartFreshWithAnEarlierHostThatDoesNotAnswerStartsNothing() async throws {
        let row = try await endedRow()
        alive = [7700]
        control.listed = [SessionHostSessionInfo(row: row.id, run: "run-live", pid: 7700, startedAtMs: 1, exited: false, code: nil)]
        useEarlierHost { $0.openError = CocoaError(.fileReadUnknown) }

        await vm.startFresh(row, placement: .inPlace)

        XCTAssertTrue(signals.isEmpty, "nothing stopped")
        XCTAssertEqual(factoryCalls, 1, "none launched")
        XCTAssertNotEqual(center.states[row.id], .running)
        let error = try XCTUnwrap(vm.sessionActionErrors[row.projectID])
        XCTAssertTrue(error.contains("so nothing was started"), error)
        XCTAssertTrue(error.contains(Self.earlierSocket), error)
    }

    /// Start fresh on a row that shows its run, with an earlier host that
    /// does not answer: the shown run is not closed (asked before the
    /// close), nothing starts.
    func testStartFreshWithAnEarlierHostThatDoesNotAnswerKeepsTheShownRun() async throws {
        let row = try await sessionRow()
        center.start(row, fresh: false)
        let shown = try XCTUnwrap(center.process(for: row.id) as? FakeTerminalSession)
        useEarlierHost { $0.openError = CocoaError(.fileReadUnknown) }

        await vm.startFresh(row, placement: .inPlace)

        XCTAssertTrue(center.process(for: row.id) === shown, "the shown run stays")
        XCTAssertEqual(center.states[row.id], .running)
        XCTAssertFalse(shown.exitRequested)
        XCTAssertEqual(shown.launches.count, 1, "nothing launched fresh")
        let error = try XCTUnwrap(vm.sessionActionErrors[row.projectID])
        XCTAssertTrue(error.contains(Self.earlierSocket), error)
    }

    // MARK: Agent bus #2965 — the delete commit stops a run it did not start

    private func isMarked(_ id: Int64) throws -> Bool {
        try pool.read { db in
            try String.fetchOne(db, sql: "SELECT delete_requested_at FROM terminal_sessions WHERE id = ?",
                                arguments: [id]) != nil
        }
    }

    /// A woken agent (a run the Desktop did not start, so the delete's own
    /// close never saw it) lives under a row in the Undo window. The commit
    /// marks the row, then stops that run, and only then queues the cleanup:
    /// once marked no new wake gets in, so nothing runs beside the cleanup.
    func testProj17_TheCommitStopsARunItDidNotStartBeforeTheCleanup() async throws {
        let row = try await sessionRow()
        let workbenchID = try XCTUnwrap(row.projectID)
        alive = [7301]
        diesOnHangup = [7301]
        control.listed = [
            SessionHostSessionInfo(row: row.id, run: "wake-run", pid: 7301, startedAtMs: 1, exited: false, code: nil)
        ]
        // The queue's worker stays idle, so the queued cleanup can be seen.
        vm.autoCleanupStopped = true
        var seenAtStop: (marked: Bool, queued: Bool)?
        onSignal = { [weak self] pid, sig in
            guard let self, pid == 7301, sig == SIGHUP else { return }
            seenAtStop = ((try? isMarked(row.id)) ?? false, vm.autoCleanupTitles[row.id] != nil)
        }

        await vm.commitPendingDeletes([.init(sessionID: row.id, workbenchID: workbenchID, title: "s")])

        let atStop = try XCTUnwrap(seenAtStop, "the run is hung up")
        XCTAssertTrue(atStop.marked, "the mark is written before the stop")
        XCTAssertFalse(atStop.queued, "the cleanup is queued only after the stop")
        XCTAssertEqual(try forgotten(), [SessionHostAttachRequest(row: row.id, run: "wake-run")])
        XCTAssertEqual(vm.autoCleanupQueue[workbenchID], [row.id], "queued once the run is gone")
    }

    /// The same order at quit: the batch is marked, then its rows' host runs
    /// are stopped inside the quit's wait — the quit's own `closeAll` walks
    /// only the runs the Desktop knows.
    func testProj17_TheQuitCommitStopsARunItDidNotStartAfterTheMark() async throws {
        let row = try await sessionRow()
        let workbenchID = try XCTUnwrap(row.projectID)
        alive = [7302]
        diesOnHangup = [7302]
        control.listed = [
            SessionHostSessionInfo(row: row.id, run: "wake-run", pid: 7302, startedAtMs: 1, exited: false, code: nil)
        ]
        vm.pendingDeletes.enqueueSessionDelete(.init(sessionID: row.id, workbenchID: workbenchID, title: "s"), now: Date())
        var markedAtStops: [Bool] = []
        onSignal = { [weak self] pid, sig in
            guard let self, pid == 7302, sig == SIGHUP else { return }
            markedAtStops.append((try? isMarked(row.id)) ?? false)
        }

        let finished = await vm.commitPendingDeletesForQuit()

        XCTAssertTrue(finished)
        XCTAssertEqual(markedAtStops, [true], "stopped once, and only after the mark")
        XCTAssertEqual(try forgotten(), [SessionHostAttachRequest(row: row.id, run: "wake-run")])
        XCTAssertNil(vm.autoCleanupQueue[workbenchID], "no cleanup starts at quit; the next launch runs it")
    }

    /// A host that cannot be asked: the row stays marked and hidden, and its
    /// cleanup waits for the next launch rather than running beside a run
    /// that may still be live.
    func testProj17_ACommitWhoseStopFailsQueuesNoCleanup() async throws {
        let row = try await sessionRow()
        let workbenchID = try XCTUnwrap(row.projectID)
        control.failedLists = 1
        vm.autoCleanupStopped = true

        await vm.commitPendingDeletes([.init(sessionID: row.id, workbenchID: workbenchID, title: "s")])

        XCTAssertTrue(try isMarked(row.id))
        XCTAssertNil(vm.autoCleanupQueue[workbenchID])
    }

    /// Round 3 (#2965): a run still alive after its hang-up, kill and reap
    /// polls is not a stopped run. It is not forgotten, stays tracked, and
    /// the commit queues no cleanup beside it; the row stays marked.
    func testProj17_ARunThatOutlivesItsKillIsAFailedStop() async throws {
        let row = try await sessionRow()
        let workbenchID = try XCTUnwrap(row.projectID)
        alive = [7303]
        survivesKill = [7303]
        control.listed = [
            SessionHostSessionInfo(row: row.id, run: "wake-run", pid: 7303, startedAtMs: 1, exited: false, code: nil)
        ]
        vm.autoCleanupStopped = true

        await vm.commitPendingDeletes([.init(sessionID: row.id, workbenchID: workbenchID, title: "s")])

        XCTAssertEqual(signals.map(\.1), [SIGHUP, SIGKILL])
        XCTAssertTrue(try forgotten().isEmpty, "a live run is not forgotten")
        XCTAssertEqual(center.extraHostRuns[row.id]?.map(\.run), ["wake-run"], "still tracked: still live")
        XCTAssertTrue(try isMarked(row.id))
        XCTAssertNil(vm.autoCleanupQueue[workbenchID], "no cleanup beside a live run")
    }

    func testProj17_ASecondDeleteDuringTheCommitsStopDoesNotCancelIt() async throws {
        try await assertTheCommitsStopSurvives { await self.vm.delete($0) }
        await vm.undoPendingDeletes() // the second delete's window, never waited out
    }

    func testProj17_AnUndoDuringTheCommitsStopDoesNotCancelIt() async throws {
        try await assertTheCommitsStopSurvives { _ in await self.vm.undoPendingDeletes() }
    }

    /// Round 3 (#2965): the window's timer commits the batch; while the
    /// commit's stop waits for the host's list, a window action (`action`:
    /// the next delete re-arms the timer, an Undo) cancels
    /// `deleteCommitTask`. The stop is not cancelled with it: the run is
    /// hung up and forgotten, and the row's cleanup is queued.
    private func assertTheCommitsStopSurvives(
        _ action: (TerminalSession) async -> Void, file: StaticString = #filePath, line: UInt = #line
    ) async throws {
        let row = try await sessionRow()
        let workbenchID = try XCTUnwrap(row.projectID)
        let second = try await pool.write { db in
            try TerminalSessionQueries.create(db, .init(
                projectID: workbenchID, kind: .claude, title: "s2", folderPath: row.folderPath,
                agentSessionID: UUID().uuidString.lowercased()
            ))
        }
        alive = [7304]
        diesOnHangup = [7304]
        control.listed = [
            SessionHostSessionInfo(row: row.id, run: "wake-run", pid: 7304, startedAtMs: 1, exited: false, code: nil)
        ]
        vm.autoCleanupStopped = true
        let gate = DeleteWindowGate()
        vm.deleteSleep = { _ in await gate.sleep() }
        await vm.delete(row)
        let commit = try XCTUnwrap(vm.deleteCommitTask, file: file, line: line)
        let lists = control.sent(.list).count
        control.autoReply = false

        await gate.open()
        await control.untilSent(.list, count: lists + 1)
        await action(second)
        control.autoReply = true
        control.push(.json(.listed, SessionHostListResponse(sessions: control.listed)))
        await commit.value

        XCTAssertTrue(try isMarked(row.id), file: file, line: line)
        XCTAssertEqual(signals.map(\.0), [7304], "hung up", file: file, line: line)
        XCTAssertEqual(try forgotten(), [SessionHostAttachRequest(row: row.id, run: "wake-run")], file: file, line: line)
        XCTAssertEqual(vm.autoCleanupQueue[workbenchID], [row.id], "queued once the run is gone", file: file, line: line)
    }

    /// Round 3 (#2965): the hub reconnect's re-queue asks the session host
    /// about a marked row this Desktop does not see running (a commit whose
    /// stop could not reach the host): one it still runs is left marked and
    /// not queued, signalled by nobody; one it does not run is queued.
    func testProj17_TheReconnectRequeueLeavesARowTheHostStillRuns() async throws {
        let row = try await sessionRow()
        let workbenchID = try XCTUnwrap(row.projectID)
        try await markDeleted(row.id)
        control.listed = [
            SessionHostSessionInfo(row: row.id, run: "wake-run", pid: 7305, startedAtMs: 1, exited: false, code: nil)
        ]
        vm.autoCleanupStopped = true

        await vm.requeueDeletingRows(checkingHost: true)

        XCTAssertNil(vm.autoCleanupQueue[workbenchID], "not queued beside a live run")
        XCTAssertTrue(signals.isEmpty)
        XCTAssertTrue(try isMarked(row.id))
        XCTAssertNil(vm.requeuedMarks[row.id], "the mark is remembered only with the queueing (round 4)")

        control.listed = []
        await vm.requeueDeletingRows(checkingHost: true)

        XCTAssertEqual(vm.autoCleanupQueue[workbenchID], [row.id], "queued once the host runs nothing")
        XCTAssertEqual(vm.requeuedMarks[row.id], "2026-12-15T00:00:00Z")
    }

    private func markDeleted(_ id: Int64) async throws {
        try await pool.write { db in
            try db.execute(sql: "UPDATE terminal_sessions SET delete_requested_at = '2026-12-15T00:00:00Z' WHERE id = ?",
                           arguments: [id])
        }
    }
}

/// The Undo window's sleep for `assertTheCommitsStopSurvives`: the first
/// window waits until `open`; a later one lasts until it is cancelled.
private actor DeleteWindowGate {
    private var calls = 0
    private var opened = false
    private var release: CheckedContinuation<Void, Never>?

    func sleep() async {
        calls += 1
        guard calls == 1 else {
            try? await Task.sleep(for: .seconds(3600)) // cancelled by the test's Undo, never waited out
            return
        }
        if opened { return }
        await withCheckedContinuation { release = $0 }
    }

    func open() {
        opened = true
        release?.resume()
        release = nil
    }
}
