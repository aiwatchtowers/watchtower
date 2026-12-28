import XCTest
import AppKit
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Spec 2026-10-12 §5, §7 (board #399): a Codex session launches from
/// `launch-args`, resumes only a stored id with a rollout, and otherwise
/// starts anew with its stored id dropped. No real `codex` runs: the
/// launch-args call and the rollout check are stubbed.
@MainActor
final class TerminalCenterStartDecisionTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var defaults: UserDefaults!
    private var folder: URL!
    private var processes: [FakeTerminalSession] = []
    private var center: TerminalCenter!
    private var rollouts: Set<String> = [] // ids with a rollout under the Codex home
    private var storedFiles: Set<String> = [] // stored rollout paths that are still files
    private var argsCalls: [Int64] = []
    private var argsResult: Result<AgentLaunchArgs, Error> = .success(TerminalCenterStartDecisionTests.codexArgs)
    private var clock = Date(timeIntervalSince1970: 1_000_000)

    nonisolated static let codexArgs = AgentLaunchArgs(
        binary: "/Users/example/bin/codex", pathPrepend: "/Users/example/bin",
        args: ["-c", "check_for_update_on_startup=false"]
    )
    private let storedID = "0199d1c2-7a3b-7c4d-8e5f-0a1b2c3d4e5f"

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "TerminalCenterStartDecisionTests-\(UUID().uuidString)"))
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt start \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        processes = []
        rollouts = []
        storedFiles = []
        argsCalls = []
        argsResult = .success(Self.codexArgs)
        center = TerminalCenter { [weak self] in
            let process = FakeTerminalSession(pid: 0)
            self?.processes.append(process)
            return process
        }
        center.shell = { "/bin/zsh" }
        center.transcriptExists = { _ in false }
        center.rolloutExists = { [weak self] id, path, home in
            guard let self else { return false }
            return path.map { self.storedFiles.contains($0) } ?? false || (home != nil && rollouts.contains(id))
        }
        stubLaunchArgs()
    }

    override func tearDown() {
        try? FileManager.default.removeItem(at: folder)
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    // MARK: - Helpers

    private func stubLaunchArgs() {
        center.agentLaunchArgs = { [weak self] _, workbenchID, _ in
            guard let self else { throw CancellationError() }
            argsCalls.append(workbenchID)
            return try argsResult.get()
        }
    }

    /// The VM sets the center's launch-args call from its CLI: the stub goes back on after.
    private func makeVM() -> WorkbenchesViewModel {
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults,
                                      terminalCenter: center)
        vm.titleService = { _ in .init(title: "", written: false) }
        vm.resolveAgentHome = { _ in URL(fileURLWithPath: "/Users/example/.codex") } // no login shell in tests
        vm.now = { [weak self] in self?.clock ?? Date() }
        stubLaunchArgs()
        return vm
    }

    private func workbench(_ name: String = "acme") async throws -> Int64 {
        let dir = folder.appendingPathComponent(name).path
        try FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        return try await pool.write { try TestDatabase.insertWorkbench($0, name: name, folder: dir) }
    }

    /// A codex row, optionally with an id (and rollout path) a SessionStart stored.
    private func codexRow(_ projectID: Int64?, id: String? = nil, transcript: String? = nil) async throws -> TerminalSession {
        let dir = folder.appendingPathComponent("acme").path
        try FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        return try await pool.write { db in
            let row = try TerminalSessionQueries.create(db, .init(projectID: projectID, kind: .codex, title: "c", folderPath: dir))
            try db.execute(sql: "UPDATE terminal_sessions SET agent_session_id = ?, agent_transcript_path = ? WHERE id = ?",
                           arguments: [id, transcript, row.id])
            return try XCTUnwrap(try TerminalSessionQueries.fetch(db, id: row.id))
        }
    }

    private func stored(_ id: Int64) async throws -> TerminalSession? {
        try await pool.read { try TerminalSessionQueries.fetch($0, id: id) }
    }

    private var launches: [TerminalLaunch] { processes.flatMap(\.launches) }

    /// The `/bin/sh` script of the last Codex launch (`TerminalLaunch.agentCommandEnv`).
    private var lastScript: String {
        let prefix = "\(TerminalLaunch.agentCommandEnv)="
        return launches.last?.environment.first { $0.hasPrefix(prefix) }.map { String($0.dropFirst(prefix.count)) } ?? ""
    }

    // MARK: - The decision

    func testCodexNullIDAlwaysNew() async throws {
        let row = try await codexRow(try await workbench())
        rollouts = [storedID]

        let mode = await center.launch(row, fresh: false)

        XCTAssertEqual(mode, .newAgent(.codex, sessionID: nil, prompt: nil))
        XCTAssertEqual(center.states[row.id], .running)
        XCTAssertEqual(argsCalls, [row.projectID])
    }

    func testCodexStoredIDWithRolloutResumes() async throws {
        let row = try await codexRow(try await workbench(), id: storedID)
        rollouts = [storedID]

        let mode = await center.launch(row, fresh: false)

        XCTAssertEqual(mode, .resumeAgent(.codex, sessionID: storedID))
        XCTAssertTrue(lastScript.hasSuffix(" resume '\(storedID)'"), lastScript)
    }

    /// A fresh start never resumes, and carries its prompt.
    func testCodexFreshStartIsNewWithItsPrompt() async throws {
        let row = try await codexRow(try await workbench(), id: storedID)
        rollouts = [storedID]

        let mode = await center.launch(row, fresh: true, prompt: "Work on target #3.")

        XCTAssertEqual(mode, .newAgent(.codex, sessionID: nil, prompt: "Work on target #3."))
        XCTAssertEqual(launches.last?.environment.last, "WATCHTOWER_FIRST_PROMPT=Work on target #3.")
    }

    /// A stored id that is not a canonical UUID never reaches the command.
    func testCodexInvalidStoredIDStartsNew() async throws {
        let bad = "x'; rm -rf ~"
        let row = try await codexRow(try await workbench(), id: bad)
        rollouts = [bad]

        let launched1 = await center.launch(row, fresh: false)
        XCTAssertEqual(launched1, .newAgent(.codex, sessionID: nil, prompt: nil))
    }

    func testCodexMissingRolloutStartsFreshAndNullsID() async throws {
        let p = try await workbench()
        let row = try await codexRow(p, id: storedID, transcript: "/Users/example/.codex/sessions/2026/10/12/rollout-x-\(storedID).jsonl")
        let vm = makeVM()

        await vm.open(row)

        XCTAssertEqual(center.states[row.id], .running)
        XCTAssertFalse(lastScript.contains(" resume "), lastScript)
        XCTAssertTrue(lastScript.hasSuffix("'check_for_update_on_startup=false'"), lastScript)
        let after = try await stored(row.id)
        XCTAssertNil(after?.agentSessionID)
        XCTAssertNil(after?.transcriptPath)
    }

    /// Spec §5/§7: the stored id is NULL before the process starts, so a
    /// SessionStart that runs at once finds a row to store its id in.
    func testCodexMissingRolloutNullsTheIDBeforeTheProcessStarts() async throws {
        let row = try await codexRow(try await workbench(), id: storedID, transcript: "/Users/example/rollout-x-\(storedID).jsonl")
        let vm = makeVM()
        var atStart: TerminalSession?
        center.makeProcess = { [weak self] in
            atStart = try? self?.pool.read { try TerminalSessionQueries.fetch($0, id: row.id) }
            let process = FakeTerminalSession(pid: 0)
            self?.processes.append(process)
            return process
        }

        await vm.open(row)

        XCTAssertEqual(center.states[row.id], .running)
        let probed = try XCTUnwrap(atStart, "the process started")
        XCTAssertNil(probed.agentSessionID)
        XCTAssertNil(probed.transcriptPath)
    }

    /// A reset that does not go in launches nothing and keeps the id: a new
    /// session under the old id would have every hook ignored.
    func testCodexResetFailureLaunchesNothing() async throws {
        let p = try await workbench()
        let row = try await codexRow(p, id: storedID)
        try await pool.write { db in
            try db.execute(sql: """
                CREATE TRIGGER no_reset BEFORE UPDATE OF agent_session_id ON terminal_sessions
                BEGIN SELECT RAISE(ABORT, 'reset refused'); END
                """)
        }
        let vm = makeVM()

        await vm.open(row)

        XCTAssertTrue(processes.isEmpty, "no process starts")
        let after = try await stored(row.id)
        XCTAssertEqual(after?.agentSessionID, storedID)
        let error = try XCTUnwrap(vm.sessionActionErrors[p])
        XCTAssertTrue(error.hasPrefix("Could not reset the Codex session"), error)
    }

    /// Before the login shell's environment is known, a relaunch whose
    /// stored rollout path is gone neither resets the stored id nor launches:
    /// a lookup in the wrong home would wipe it for good (#399 V1, F1).
    func testCodexUnresolvedHomeNeverResetsTheID() async throws {
        let p = try await workbench()
        let row = try await codexRow(p, id: storedID, transcript: "/Users/example/gone/rollout-x-\(storedID).jsonl")
        var homes: [URL] = []
        center.rolloutExists = { _, _, home in
            if let home { homes.append(home) }
            return false
        }
        let vm = makeVM()
        vm.resolveAgentHome = { _ in nil }

        await vm.open(row)

        XCTAssertTrue(homes.isEmpty, "no lookup in an unresolved home")
        XCTAssertTrue(processes.isEmpty, "no process starts")
        let after = try await stored(row.id)
        XCTAssertEqual(after?.agentSessionID, storedID)
        let error = try XCTUnwrap(vm.sessionActionErrors[p])
        XCTAssertTrue(error.hasPrefix("Could not check Codex's saved sessions"), error)
        XCTAssertTrue(error.contains("the saved session was kept"), error)
        XCTAssertTrue(error.contains("Codex's home folder is unknown"), error)
    }

    /// The reason names the agent it is about, not always Codex.
    func testAnUnresolvedHomeNamesItsAgent() {
        let agent = AgentKind(registryID: "sample-agent")
        let reason = AgentHomeUnresolved(agent: agent).localizedDescription
        XCTAssertTrue(reason.contains("so \(agent.displayName)'s home folder is unknown"), reason)
        XCTAssertFalse(reason.contains("CODEX_HOME"), reason)
    }

    /// Work on It for Watchman (#1397) says so: nobody started.
    func testAnUncheckedCodexSessionIsNoStart() async throws {
        let p = try await workbench()
        let row = try await codexRow(p, id: storedID, transcript: "/Users/example/gone/rollout-x-\(storedID).jsonl")
        let target = try await pool.write { db in
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: p, text: "Ship it")
            try TestDatabase.setSessionTarget(db, session: row.id, target: target)
            return target
        }
        center.rolloutExists = { _, _, _ in false }
        let vm = makeVM()
        vm.resolveAgentHome = { _ in nil }
        vm.onWorkStarted = { _ in XCTFail("nobody works on it") }
        let reason = await vm.tryWorkOn(targetID: target, targetText: nil, projectID: p)
        XCTAssertTrue(reason?.hasPrefix("Could not check Codex's saved sessions") == true, reason ?? "nil")
    }

    /// A stored rollout file that is still there resumes without the home:
    /// an unresolved login shell does not block it (#399 F1).
    func testCodexStoredRolloutResumesWithoutTheHome() async throws {
        let path = "/Users/example/.codex/sessions/2026/10/12/rollout-x-\(storedID).jsonl"
        let row = try await codexRow(try await workbench(), id: storedID, transcript: path)
        storedFiles = [path]
        let vm = makeVM()
        var asked = 0
        vm.resolveAgentHome = { _ in asked += 1; return nil }

        await vm.open(row)

        XCTAssertEqual(asked, 0, "the stored path needs no home")
        XCTAssertTrue(lastScript.hasSuffix(" resume '\(storedID)'"), lastScript)
        let after = try await stored(row.id)
        XCTAssertEqual(after?.agentSessionID, storedID)
    }

    /// A login shell that did not answer is asked again: the next relaunch
    /// resolves the home and resumes (#399 F1).
    func testCodexRelaunchRetriesAnUnansweredLoginShell() async throws {
        let p = try await workbench()
        let row = try await codexRow(p, id: storedID)
        rollouts = [storedID]
        let vm = makeVM()
        var answers: [URL?] = [nil, URL(fileURLWithPath: "/Users/example/codex-work")]
        vm.resolveAgentHome = { _ in answers.removeFirst() }

        await vm.open(row)
        XCTAssertTrue(processes.isEmpty, "the first relaunch waits for the shell")
        await vm.open(row)

        XCTAssertTrue(answers.isEmpty)
        XCTAssertTrue(lastScript.hasSuffix(" resume '\(storedID)'"), lastScript)
        let after = try await stored(row.id)
        XCTAssertEqual(after?.agentSessionID, storedID)
    }

    /// The lookup uses the resolved login-shell home.
    func testCodexRelaunchLooksInTheResolvedHome() async throws {
        let row = try await codexRow(try await workbench(), id: storedID)
        var homes: [String] = []
        center.rolloutExists = { _, _, home in
            guard let home else { return false }
            homes.append(home.path)
            return true
        }
        let vm = makeVM()
        vm.resolveAgentHome = { _ in URL(fileURLWithPath: "/Users/example/codex-work") }

        await vm.open(row)

        XCTAssertEqual(homes, ["/Users/example/codex-work"])
    }

    /// Codex's sessions folder that could not be listed is no "no rollout":
    /// the id stays and nothing launches.
    func testCodexUnreadableRolloutsKeepTheID() async throws {
        let p = try await workbench()
        let row = try await codexRow(p, id: storedID)
        center.rolloutExists = { _, _, _ in throw CocoaError(.fileReadNoPermission) }
        let vm = makeVM()

        await vm.open(row)

        XCTAssertTrue(processes.isEmpty, "no process starts")
        let after = try await stored(row.id)
        XCTAssertEqual(after?.agentSessionID, storedID)
        let error = try XCTUnwrap(vm.sessionActionErrors[p])
        XCTAssertTrue(error.hasPrefix("Could not check Codex's saved sessions"), error)
    }

    /// A relaunch walks Codex's rollout tree once: the view model decides
    /// and passes the answer, the center does not look again (#399 N2/N3).
    func testCodexRelaunchLooksForTheRolloutOnce() async throws {
        // Tree walks only (a home given); the title refresh of the session
        // left also looks: count per id.
        var lookups: [String] = []
        center.rolloutExists = { [weak self] id, _, home in
            guard home != nil else { return false }
            lookups.append(id)
            return self?.rollouts.contains(id) ?? false
        }
        let vm = makeVM()
        let resumed = try await codexRow(try await workbench(), id: storedID)
        rollouts = [storedID]
        await vm.open(resumed)
        XCTAssertEqual(lookups, [storedID])
        XCTAssertTrue(lastScript.hasSuffix(" resume '\(storedID)'"), lastScript)

        lookups = []
        let other = "0199d1c2-7a3b-7c4d-8e5f-0a1b2c3d4e60"
        let anew = try await codexRow(resumed.projectID, id: other)
        await vm.open(anew)
        XCTAssertEqual(lookups.filter { $0 == other }.count, 1)
        XCTAssertFalse(lastScript.contains(" resume "), lastScript)
        let after = try await stored(anew.id)
        XCTAssertNil(after?.agentSessionID)
    }

    /// A center told not to resume starts anew whatever it would find.
    func testCodexResumeDecisionPassedInWins() async throws {
        let row = try await codexRow(try await workbench(), id: storedID)
        rollouts = [storedID]
        let mode = await center.launch(row, fresh: false, resume: false)
        XCTAssertEqual(mode, .newAgent(.codex, sessionID: nil, prompt: nil))
    }

    /// A resume keeps the id; a new start of a row with nothing stored writes nothing.
    func testCodexResumeKeepsTheStoredID() async throws {
        let row = try await codexRow(try await workbench(), id: storedID)
        rollouts = [storedID]
        let vm = makeVM()

        await vm.open(row)

        let after = try await stored(row.id)
        XCTAssertEqual(after?.agentSessionID, storedID)
    }

    // MARK: - Failures

    func testCodexNotFoundShowsNoticeWithoutProcess() async throws {
        let row = try await codexRow(try await workbench())
        argsResult = .failure(WorkbenchCLIError.agentNotFound(.codex))

        let mode = await center.launch(row, fresh: true)

        XCTAssertNil(mode)
        XCTAssertTrue(processes.isEmpty, "no process starts")
        XCTAssertEqual(center.states[row.id], .unavailable(TerminalLaunch.exitMessage(code: 127, agent: .codex)))
    }

    func testOtherLaunchArgsFailureSaysSo() async throws {
        let row = try await codexRow(try await workbench())
        argsResult = .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "broken config"))

        let launched2 = await center.launch(row, fresh: true)
        XCTAssertNil(launched2)
        guard case let .unavailable(message)? = center.states[row.id] else { return XCTFail("not unavailable") }
        XCTAssertTrue(message.hasPrefix("Could not prepare the Codex launch:"), message)
        XCTAssertTrue(processes.isEmpty)
    }

    /// Codex's MCP server and hooks are a workbench's: a standalone codex
    /// row, or a center without a CLI, launches nothing.
    func testCodexWithoutWorkbenchOrCLILaunchesNothing() async throws {
        let standalone = try await codexRow(nil)
        let launched3 = await center.launch(standalone, fresh: true)
        XCTAssertNil(launched3)
        XCTAssertEqual(center.states[standalone.id], .unavailable("Codex sessions run in a workbench."))

        let row = try await codexRow(try await workbench())
        center.agentLaunchArgs = nil
        let launched4 = await center.launch(row, fresh: true)
        XCTAssertNil(launched4)
        XCTAssertTrue(argsCalls.isEmpty)
        XCTAssertTrue(processes.isEmpty)
    }

    /// A close while `launch-args` runs, or a second launch meanwhile,
    /// starts nothing more.
    func testACloseWhileWaitingStartsNothing() async throws {
        let row = try await codexRow(try await workbench())
        center.agentLaunchArgs = { [weak self] _, _, _ in
            await self?.center.close(sessionID: row.id)
            return Self.codexArgs
        }
        let launched5 = await center.launch(row, fresh: true)
        XCTAssertNil(launched5)
        XCTAssertTrue(processes.isEmpty)
        XCTAssertNil(center.states[row.id])

        var second: TerminalLaunch.Mode?? = .none
        center.agentLaunchArgs = { [weak self] _, _, _ in
            second = await self?.center.launch(row, fresh: true)
            return Self.codexArgs
        }
        let launched6 = await center.launch(row, fresh: true)
        XCTAssertNotNil(launched6)
        XCTAssertEqual(second, .some(nil), "the overlapping launch is refused")
        XCTAssertEqual(processes.count, 1)
    }

    /// A non-codex row starts at once, without asking `launch-args`.
    func testClaudeAndShellRowsSkipLaunchArgs() async throws {
        let p = try await workbench()
        let dir = folder.appendingPathComponent("acme").path
        let uuid = UUID().uuidString.lowercased()
        let (claude, shell) = try await pool.write { db in
            (try TerminalSessionQueries.create(db, .init(projectID: p, kind: .claude, title: "a", folderPath: dir, agentSessionID: uuid)),
             try TerminalSessionQueries.create(db, .init(projectID: p, kind: .shell, title: "z", folderPath: dir)))
        }
        let launched7 = await center.launch(claude, fresh: false)
        XCTAssertEqual(launched7, .newClaude(uuid: uuid, prompt: nil))
        let launched8 = await center.launch(shell, fresh: true)
        XCTAssertEqual(launched8, .shell)
        XCTAssertTrue(argsCalls.isEmpty)
        XCTAssertEqual(launches.first?.args.last, "exec claude --session-id \(uuid)")
    }

    // MARK: - Resume failures, Start fresh

    func testResumeFailureTrackingCoversCodex() async throws {
        let row = try await codexRow(try await workbench(), id: storedID)
        rollouts = [storedID]
        let vm = makeVM()

        await vm.open(row)
        clock += 1
        processes.last?.exit(1)
        XCTAssertEqual(vm.resumeFailed, [row.id])

        await vm.startFresh(row)

        XCTAssertTrue(vm.resumeFailed.isEmpty)
        let after = try await stored(row.id)
        XCTAssertNil(after?.agentSessionID, "Start fresh drops the Codex id; Codex mints the next")
        XCTAssertFalse(lastScript.contains(" resume "), lastScript)
        XCTAssertTrue(lastScript.hasSuffix("'check_for_update_on_startup=false'"), lastScript)
        XCTAssertEqual(center.states[row.id], .running)
    }

    /// A new Codex session exiting at once is no failed resume: there was
    /// nothing to resume.
    func testANewCodexSessionExitingAtOnceIsNoFailedResume() async throws {
        let row = try await codexRow(try await workbench())
        let vm = makeVM()

        await vm.open(row)
        processes.last?.exit(1)

        XCTAssertTrue(vm.resumeFailed.isEmpty)
    }

    func testReopenLabel() async throws {
        let p = try await workbench()
        let fresh = try await codexRow(p)
        let started = try await codexRow(p, id: storedID)
        XCTAssertEqual(TerminalSessionPolicy.reopenLabel(fresh), "Start")
        XCTAssertEqual(TerminalSessionPolicy.reopenLabel(started), "Resume")
        let shell = try await pool.write {
            try TerminalSessionQueries.create($0, .init(projectID: p, kind: .shell, title: "z", folderPath: "/tmp"))
        }
        XCTAssertEqual(TerminalSessionPolicy.reopenLabel(shell), "Start")
    }

    // MARK: - Navigation

    /// House rule: a Codex start the owner leaves while `launch-args` runs
    /// still lands in its own workbench, and coming back finds it running —
    /// one process, not relaunched.
    func testStartedSessionStateSurvivesNavigation() async throws {
        let a = try await workbench("a")
        let b = try await workbench("b")
        let vm = makeVM()
        await vm.reload()
        vm.selectedWorkbenchID = a
        center.agentLaunchArgs = { [weak vm] _, _, _ in
            vm?.selectedWorkbenchID = b  // the owner leaves mid-launch
            return Self.codexArgs
        }
        let fetched = try await pool.read { try WorkbenchQueries.fetch($0, id: a) }
        let project = try XCTUnwrap(fetched)

        await vm.startNewSession(project: project, title: "codex", agent: .codex, folder: .home)

        let row = try XCTUnwrap(vm.terminalSessions[a]?.first)
        XCTAssertEqual(row.kind, .codex)
        XCTAssertNil(row.agentSessionID)
        XCTAssertEqual(vm.selectedWorkbenchID, b)
        XCTAssertEqual(center.states[row.id], .running)
        XCTAssertEqual(vm.layout(projectID: a).primary, .session(row.id))

        vm.selectedWorkbenchID = a
        await vm.open(row)

        XCTAssertEqual(center.states[row.id], .running)
        XCTAssertEqual(processes.count, 1)
        XCTAssertEqual(launches.count, 1, "a running session is not relaunched")
    }

    // MARK: - An agent with files of its own

    private let preparedID = "ses_0123456789ABCDEFGHIJKLMNOP"

    private func preparedRow(id: String?) async throws -> TerminalSession {
        let p = try await workbench()
        let dir = folder.appendingPathComponent("acme").path
        return try await pool.write { db in
            try TerminalSessionQueries.create(db, .init(projectID: p, kind: .opencode, title: "o", folderPath: dir, agentSessionID: id))
        }
    }

    /// The row's own number goes to `launch-args`, and the environment it
    /// answers with (its prepared files) reaches the process as it is: in no
    /// argument and in no script. The first start and a reopen name the same
    /// session id.
    func testLaunchArgsEnvReachesThePTY() async throws {
        let row = try await preparedRow(id: preparedID)
        let env = ["AGENT_DIR=/Users/example/My 'data' $(touch x)/9", "WATCHTOWER_LAUNCH_NOTICE=One line; `rm`."]
        let args = AgentLaunchArgs(binary: "/Users/example/bin/agent", pathPrepend: "/Users/example/bin", args: ["--own"],
                                   sessionFlag: "-s", promptFlag: "-p", env: env)
        var asked: [Int64] = []
        center.agentLaunchArgs = { _, _, session in
            asked.append(session.rowID)
            return args
        }

        let mode = await center.launch(row, fresh: true, prompt: "Go")

        XCTAssertEqual(mode, .newAgent(.opencode, sessionID: preparedID, prompt: "Go"))
        let launch = try XCTUnwrap(launches.last)
        XCTAssertEqual(launch.environment.suffix(2), env[...])
        XCTAssertFalse(launch.args.joined().contains("My 'data'"))
        XCTAssertFalse(lastScript.contains("My 'data'"))
        XCTAssertTrue(lastScript.hasSuffix(#"'--own' '-s' '\#(preparedID)' '-p' "${WATCHTOWER_FIRST_PROMPT:+$WATCHTOWER_FIRST_PROMPT }""#),
                      lastScript)
        // Exports are evaluated after the login profile, so it cannot replace them.
        XCTAssertTrue(lastScript.contains(#"; eval "$WATCHTOWER_LAUNCH_EXPORTS"; "#), lastScript)
        XCTAssertTrue(lastScript.contains(" -u WATCHTOWER_LAUNCH_EXPORTS "), lastScript)

        processes.last?.onExit?(0)
        await center.launch(row, fresh: false)
        XCTAssertEqual(launches.count, 2)
        XCTAssertEqual(launches.last?.environment.suffix(2), env[...])
        XCTAssertTrue(lastScript.hasSuffix(" '-s' '\(preparedID)'"), lastScript)
        XCTAssertEqual(asked, [row.id, row.id])
    }

    /// Files that could not be prepared start no process: the pane says why,
    /// the row keeps its id, and the next open asks again.
    func testFailedPrepareStartsNothing() async throws {
        let row = try await preparedRow(id: preparedID)
        argsResult = .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "the plugin could not be made"))

        let refused = await center.launch(row, fresh: true)

        XCTAssertNil(refused)
        XCTAssertTrue(processes.isEmpty)
        guard case let .unavailable(message)? = center.states[row.id] else { return XCTFail("not unavailable") }
        XCTAssertTrue(message.hasPrefix("Could not prepare the OpenCode launch:"), message)
        let kept = try await stored(row.id)
        XCTAssertEqual(kept?.agentSessionID, preparedID)

        argsResult = .success(AgentLaunchArgs(binary: "/b", pathPrepend: "", args: [], sessionFlag: "-s", promptFlag: "-p"))
        let mode = await center.launch(row, fresh: false)
        XCTAssertEqual(mode, .newAgent(.opencode, sessionID: preparedID, prompt: nil))
    }

    /// Each agent takes its own id format only: a UUID is none of this one's,
    /// and this one's is no Claude Code id.
    func testSessionIDFormatIsTheAgentsOwn() async throws {
        let row = try await preparedRow(id: storedID)
        let refused = await center.launch(row, fresh: true)
        XCTAssertNil(refused)
        XCTAssertEqual(center.states[row.id], .unavailable("This session has no valid OpenCode session id."))

        let dir = row.folderPath
        let claude = try await pool.write { db in
            try TerminalSessionQueries.create(db, .init(projectID: row.projectID, kind: .claude, title: "a", folderPath: dir,
                                                        agentSessionID: "ses_0123456789ABCDEFGHIJKLMNOP"))
        }
        XCTAssertNil(center.start(claude, fresh: true))
        XCTAssertTrue(processes.isEmpty)
    }

    /// The app mints the id in the agent's format and stores it on the row
    /// before it asks for the launch arguments.
    func testNewSessionStoresItsIDBeforeTheLaunch() async throws {
        let p = try await workbench()
        let vm = makeVM()
        await vm.reload()
        var seen: [String?] = []
        center.agentLaunchArgs = { [pool] _, _, session in
            seen.append(try await pool?.read { try TerminalSessionQueries.fetch($0, id: session.rowID)?.agentSessionID })
            return AgentLaunchArgs(binary: "/b", pathPrepend: "", args: [], sessionFlag: "-s", promptFlag: "-p")
        }
        let fetched = try await pool.read { try WorkbenchQueries.fetch($0, id: p) }
        let project = try XCTUnwrap(fetched)

        await vm.startNewSession(project: project, title: "o", agent: .opencode, folder: .home)

        let first = try XCTUnwrap(seen.first)
        let id = try XCTUnwrap(first)
        XCTAssertTrue(AgentKind.opencode.session.isValidSessionID(id), id)
        XCTAssertTrue(lastScript.contains("'-s' '\(id)'"), lastScript)
    }

    // MARK: - The CLI call

    func testLaunchArgsCallAndExit3() async throws {
        let json = #"{"binary":"/opt/codex","path_prepend":"/opt","args":["-c","a=b"]}"#
        let runner = FakeCLIRunner(stdout: Data(json.utf8))
        let args = try await WorkbenchCLI(runner: runner).launchArgs(agent: .codex, workbenchID: 7, session: .init(rowID: 9))
        XCTAssertEqual(args, AgentLaunchArgs(binary: "/opt/codex", pathPrepend: "/opt", args: ["-c", "a=b"]))
        XCTAssertEqual(runner.invocations, [["workbench", "launch-args", "--agent", "codex", "--workbench", "7", "--row", "9", "--json"]])

        let missing = FakeCLIRunner(error: CLIRunnerError.nonZeroExit(code: 3, stderr: ""))
        do {
            _ = try await WorkbenchCLI(runner: missing).launchArgs(agent: .codex, workbenchID: 7, session: .init(rowID: 9))
            XCTFail("exit 3 must throw")
        } catch {
            XCTAssertEqual(error as? WorkbenchCLIError, .agentNotFound(.codex))
        }
        let usage = FakeCLIRunner(error: CLIRunnerError.nonZeroExit(code: 2, stderr: "usage"))
        do {
            _ = try await WorkbenchCLI(runner: usage).launchArgs(agent: .codex, workbenchID: 7, session: .init(rowID: 9))
            XCTFail("exit 2 must throw")
        } catch {
            XCTAssertNil(error as? WorkbenchCLIError, "only exit 3 is not-found")
        }
    }

    // MARK: - An agent known by its stored path alone (Antigravity)

    private func agyRow(_ project: Int64, id: String?, transcript: String?, notice: String = "") async throws -> TerminalSession {
        let dir = folder.appendingPathComponent("acme").path
        return try await pool.write { db in
            let row = try TerminalSessionQueries.create(db, .init(projectID: project, kind: .agy, title: "a", folderPath: dir))
            try db.execute(
                sql: "UPDATE terminal_sessions SET agent_session_id = ?, agent_transcript_path = ?, start_notice = ? WHERE id = ?",
                arguments: [id, transcript, notice, row.id]
            )
            return try XCTUnwrap(try TerminalSessionQueries.fetch(db, id: row.id))
        }
    }

    private func agyVM() -> WorkbenchesViewModel {
        argsResult = .success(AgentLaunchArgs(
            binary: "/opt/example/agy", pathPrepend: "", args: [], sessionFlag: "-r", promptFlag: "-i"
        ))
        let vm = makeVM()
        vm.resolveAgentHome = { _ in XCTFail("the stored path needs no home"); return nil }
        return vm
    }

    private func notice(_ id: Int64) async throws -> String? {
        try await pool.read {
            try String.fetchOne($0, sql: "SELECT COALESCE(start_notice, '') FROM terminal_sessions WHERE id = ?", arguments: [id])
        }
    }

    /// The transcript is there: the conversation resumes, and the sentence of
    /// an earlier fresh start goes.
    func testAgyRelaunchResumesByItsStoredPath() async throws {
        let p = try await workbench()
        let file = folder.appendingPathComponent("t.jsonl")
        try Data("{}".utf8).write(to: file)
        let old = HookNotice.startedFresh(.conversationGone, agent: AgentKind.agy.displayName)
        let row = try await agyRow(p, id: storedID, transcript: file.path, notice: "Placed. " + old)
        let vm = agyVM()

        await vm.open(row)

        XCTAssertTrue(lastScript.hasSuffix(" '-r' '\(storedID)'"), lastScript)
        let (after, said) = (try await stored(row.id), try await notice(row.id))
        XCTAssertEqual(after?.agentSessionID, storedID)
        XCTAssertEqual(said, "Placed.")
        XCTAssertNil(vm.startNotice[p])
    }

    /// The transcript is gone: the id goes with it, the session starts fresh
    /// without a session flag, and the notice says why.
    func testAgyRelaunchWithoutItsTranscriptStartsFresh() async throws {
        let p = try await workbench()
        let row = try await agyRow(p, id: storedID, transcript: folder.appendingPathComponent("gone.jsonl").path)
        let vm = agyVM()

        await vm.open(row)

        XCTAssertTrue(lastScript.hasSuffix(" '/opt/example/agy'"), lastScript)
        let (after, said) = (try await stored(row.id), try await notice(row.id))
        XCTAssertNil(after?.agentSessionID)
        XCTAssertNil(after?.transcriptPath)
        let sentence = HookNotice.startedFresh(.conversationGone, agent: AgentKind.agy.displayName)
        XCTAssertEqual(said, sentence)
        XCTAssertEqual(vm.startNotice[p], sentence)
    }

    /// A row whose first run ended before any hook has no id to resume.
    func testAgyRelaunchWithoutAnIDStartsFresh() async throws {
        let p = try await workbench()
        let row = try await agyRow(p, id: nil, transcript: nil)
        let vm = agyVM()

        await vm.open(row)

        XCTAssertTrue(lastScript.hasSuffix(" '/opt/example/agy'"), lastScript)
        let said = try await notice(row.id)
        XCTAssertEqual(said, HookNotice.startedFresh(.noConversation, agent: AgentKind.agy.displayName))
    }

    /// A launch that did not start says nothing of a fresh session.
    func testAgyRelaunchThatDoesNotStartLeavesNoSentence() async throws {
        let p = try await workbench()
        let row = try await agyRow(p, id: nil, transcript: nil)
        let vm = agyVM()
        argsResult = .failure(WorkbenchCLIError.refused("no"))

        await vm.open(row)

        XCTAssertTrue(processes.isEmpty)
        let said = try await notice(row.id)
        XCTAssertEqual(said, "")
        XCTAssertNil(vm.startNotice[p])
    }

    /// The conversation a relaunch by the hub gives the row while this open
    /// is still deciding.
    private let laterID = "0199d1c2-7a3b-7c4d-8e5f-0a1b2c3d4e60"

    /// Another launch of the row (the hub's): the generation bumps, and its
    /// first hook stores the conversation and says why it started.
    nonisolated private static func relaunchElsewhere(
        _ pool: DatabasePool, _ id: Int64, conversation: String?, transcript: String? = "/Users/example/later.jsonl", notice: String
    ) {
        XCTAssertNoThrow(try pool.write { db in
            try db.execute(
                sql: """
                    UPDATE terminal_sessions SET launch_gen = launch_gen + 1, agent_session_id = ?,
                    agent_transcript_path = ?, start_notice = ? WHERE id = ?
                    """,
                arguments: [conversation, transcript, notice, id]
            )
        })
    }

    /// The hub relaunches the row while the login shell answers: its
    /// conversation stays and is the one resumed.
    func testCodexRelaunchElsewhereKeepsItsConversation() async throws {
        let row = try await codexRow(try await workbench(), id: storedID, transcript: "/Users/example/gone.jsonl")
        let vm = makeVM()
        vm.resolveAgentHome = { [pool, laterID] _ in
            if let pool { Self.relaunchElsewhere(pool, row.id, conversation: laterID, notice: "") }
            return URL(fileURLWithPath: "/Users/example/.codex")
        }

        await vm.open(row)

        let after = try await stored(row.id)
        XCTAssertEqual(after?.agentSessionID, laterID)
        XCTAssertEqual(after?.transcriptPath, "/Users/example/later.jsonl")
        XCTAssertTrue(lastScript.hasSuffix(" resume '\(laterID)'"), lastScript)
    }

    /// The same for an agent known by its stored path: the later conversation
    /// is resumed, and the other launch's sentence stays, with none of ours.
    func testAgyRelaunchElsewhereKeepsItsConversation() async throws {
        let p = try await workbench()
        let row = try await agyRow(p, id: storedID, transcript: folder.appendingPathComponent("gone.jsonl").path)
        let vm = agyVM()
        let theirs = HookNotice.startedFresh(.noConversation, agent: AgentKind.agy.displayName)
        relaunchesDuringTheHostCheck(row.id, conversation: laterID, notice: theirs)

        await vm.open(row)

        let (after, said) = (try await stored(row.id), try await notice(row.id))
        XCTAssertEqual(after?.agentSessionID, laterID)
        XCTAssertEqual(after?.transcriptPath, "/Users/example/later.jsonl")
        XCTAssertTrue(lastScript.hasSuffix(" '-r' '\(laterID)'"), lastScript)
        XCTAssertEqual(said, theirs)
        XCTAssertNil(vm.startNotice[p])
    }

    /// The other launch has forgotten the conversation already and is to start
    /// a new one: nothing is launched here, and nothing said over what it wrote.
    func testAgyRelaunchElsewhereWithoutAConversationYields() async throws {
        let p = try await workbench()
        let row = try await agyRow(p, id: storedID, transcript: folder.appendingPathComponent("gone.jsonl").path)
        let vm = agyVM()
        relaunchesDuringTheHostCheck(row.id, conversation: nil, transcript: nil, notice: "Placed.")

        await vm.open(row)

        let said = try await notice(row.id)
        XCTAssertTrue(processes.isEmpty)
        XCTAssertEqual(said, "Placed.")
        XCTAssertNil(vm.startNotice[p])
    }

    /// Another launch bumped the generation and the row still names the
    /// conversation found gone: this one never resumes it. It launches
    /// nothing and says why; the next open, the newest launch, starts fresh.
    func testCodexRelaunchElsewhereNeverResumesTheConversationFoundGone() async throws {
        let p = try await workbench()
        let gone = "/Users/example/gone.jsonl"
        let row = try await codexRow(p, id: storedID, transcript: gone)
        let vm = makeVM()
        var done = false
        vm.resolveAgentHome = { [pool, storedID] _ in
            if !done, let pool { Self.relaunchElsewhere(pool, row.id, conversation: storedID, transcript: gone, notice: "") }
            done = true
            return URL(fileURLWithPath: "/Users/example/.codex")
        }

        await vm.open(row)

        XCTAssertTrue(processes.isEmpty)
        XCTAssertEqual(vm.sessionActionErrors[p], WorkbenchesViewModel.openedElsewhere)
        let kept = try await stored(row.id)
        XCTAssertEqual(kept?.agentSessionID, storedID)

        await vm.open(try XCTUnwrap(kept))

        XCTAssertEqual(launches.count, 1)
        XCTAssertFalse(lastScript.contains(storedID), lastScript)
        XCTAssertNil(vm.sessionActionErrors[p])
        let after = try await stored(row.id)
        XCTAssertNil(after?.agentSessionID)
    }

    func testAgyRelaunchElsewhereNeverResumesTheConversationFoundGone() async throws {
        let p = try await workbench()
        let gone = folder.appendingPathComponent("gone.jsonl").path
        let row = try await agyRow(p, id: storedID, transcript: gone, notice: "Placed.")
        let vm = agyVM()
        relaunchesDuringTheHostCheck(row.id, conversation: storedID, transcript: gone, notice: "Placed.")

        await vm.open(row)

        var said = try await notice(row.id)
        XCTAssertTrue(processes.isEmpty)
        XCTAssertEqual(said, "Placed.")
        XCTAssertEqual(vm.sessionActionErrors[p], WorkbenchesViewModel.openedElsewhere)

        let kept = try await stored(row.id)
        await vm.open(try XCTUnwrap(kept))

        said = try await notice(row.id)
        XCTAssertEqual(launches.count, 1)
        XCTAssertTrue(lastScript.hasSuffix(" '/opt/example/agy'"), lastScript)
        XCTAssertEqual(said, "Placed. " + HookNotice.startedFresh(.conversationGone, agent: AgentKind.agy.displayName))
    }

    /// The same conversation at another path is looked at again: there, it is resumed.
    func testAgyRelaunchElsewhereThatMovedTheTranscriptResumesIt() async throws {
        let p = try await workbench()
        let row = try await agyRow(p, id: storedID, transcript: folder.appendingPathComponent("gone.jsonl").path)
        let there = folder.appendingPathComponent("there.jsonl")
        try Data("{}".utf8).write(to: there)
        let vm = agyVM()
        relaunchesDuringTheHostCheck(row.id, conversation: storedID, transcript: there.path, notice: "Placed.")

        await vm.open(row)

        let said = try await notice(row.id)
        XCTAssertTrue(lastScript.hasSuffix(" '-r' '\(storedID)'"), lastScript)
        XCTAssertEqual(said, "Placed.")
    }

    /// Two opens at once of a row whose conversation is gone: one run, and
    /// never of that conversation.
    func testTwoOpensOfAGoneConversationStartOneFreshRun() async throws {
        let p = try await workbench()
        let codex = try await codexRow(p, id: storedID, transcript: "/Users/example/gone.jsonl")
        let vm = makeVM()

        async let first: Void = open(codex, in: vm)
        async let second: Void = open(codex, in: vm)
        _ = await (first, second)

        XCTAssertEqual(launches.count, 1)
        XCTAssertFalse(lastScript.contains(storedID), lastScript)
        XCTAssertEqual(center.states[codex.id], .running)
    }

    private func open(_ row: TerminalSession, in vm: WorkbenchesViewModel) async { await vm.open(row) }

    /// The hub launches the row while this open's launch is prepared: what
    /// that launch says stays, with none of ours beside it.
    func testAgyLaunchElsewhereDuringTheLaunchKeepsItsSentence() async throws {
        let p = try await workbench()
        let row = try await agyRow(p, id: nil, transcript: nil)
        let vm = agyVM()
        let theirs = HookNotice.startedFresh(.conversationGone, agent: AgentKind.agy.displayName)
        center.agentLaunchArgs = { [weak self, pool] _, _, _ in
            guard let self, let pool else { throw CancellationError() }
            Self.relaunchElsewhere(pool, row.id, conversation: nil, transcript: nil, notice: theirs)
            return try argsResult.get()
        }

        await vm.open(row)

        let said = try await notice(row.id)
        XCTAssertEqual(launches.count, 1)
        XCTAssertEqual(said, theirs)
    }

    // MARK: - A second open while the first one's launch is under way

    private func launchGen(_ id: Int64) async throws -> Int64? {
        try await pool.read { try Int64.fetchOne($0, sql: "SELECT launch_gen FROM terminal_sessions WHERE id = ?", arguments: [id]) }
    }

    /// The second open arrives while `launch-args` is asked: it is focused
    /// alone, with no launch of its own that the run's sentence would miss.
    func testAgyOpenDuringLaunchArgsKeepsTheSentence() async throws {
        let row = try await agyRow(try await workbench(), id: nil, transcript: nil)
        let vm = agyVM()
        let before = try await launchGen(row.id)
        var asked = 0
        center.agentLaunchArgs = { [weak self] _, _, _ in
            guard let self else { throw CancellationError() }
            asked += 1
            if asked == 1 { await vm.open(row) }
            return try argsResult.get()
        }

        await vm.open(row)

        let (said, after) = (try await notice(row.id), try await launchGen(row.id))
        XCTAssertEqual(launches.count, 1)
        XCTAssertEqual(said, HookNotice.startedFresh(.noConversation, agent: AgentKind.agy.displayName))
        XCTAssertEqual(after, before.map { $0 + 1 })
        XCTAssertEqual(center.focusOrder.last, row.id)
    }

    /// The same between the first open's write to the row and its launch.
    func testAgyOpenBeforeTheLaunchKeepsTheSentence() async throws {
        let row = try await agyRow(try await workbench(), id: nil, transcript: nil)
        let vm = agyVM()
        let before = try await launchGen(row.id)
        let turns = OpenTurns(center)
        let (gate, release) = AsyncStream<Void>.makeStream()
        vm.hostReattach = Task { for await _ in gate {} }

        async let first: Void = open(row, in: vm)
        await turns.reached(1)
        async let second: Void = open(row, in: vm)
        await turns.reached(2)
        XCTAssertEqual(turns.taken.last, .joins)
        XCTAssertTrue(argsCalls.isEmpty, "the first open is not at its launch yet")
        release.finish()
        _ = await (first, second)

        let (said, after) = (try await notice(row.id), try await launchGen(row.id))
        XCTAssertEqual(launches.count, 1)
        XCTAssertEqual(said, HookNotice.startedFresh(.noConversation, agent: AgentKind.agy.displayName))
        XCTAssertEqual(after, before.map { $0 + 1 })
        XCTAssertEqual(center.focusOrder.last, row.id)
    }

    /// Why the first open started nothing shows on the page of the second,
    /// which only joined it; a background one is told that it runs already.
    func testAJoinedOpenShowsWhyNothingStarted() async throws {
        let p = try await workbench()
        let row = try await codexRow(p, id: storedID)
        let vm = makeVM()
        var background: Error?
        var asked = 0
        vm.resolveAgentHome = { _ in
            asked += 1
            guard asked == 1 else { return nil } // an open that is not joined comes here again
            await vm.open(row)
            do { _ = try await vm.resume(row, placement: .background) } catch { background = error }
            return nil
        }

        await vm.open(row)

        XCTAssertEqual(asked, 1)
        XCTAssertTrue(processes.isEmpty)
        XCTAssertTrue(vm.sessionActionErrors[p]?.hasPrefix("Could not check Codex's saved sessions") == true,
                      vm.sessionActionErrors[p] ?? "no error")
        XCTAssertEqual(background as? WorkbenchesViewModel.TargetStartError, .inProgress)
    }

    /// An open that started nothing, refused before its launch or by
    /// `launch-args`, or whose row was gone, leaves the row openable.
    func testAFailedOpenLeavesTheRowOpenable() async throws {
        let row = try await codexRow(try await workbench(), id: storedID)
        let vm = makeVM()
        rollouts = [storedID]
        vm.resolveAgentHome = { _ in nil }
        await vm.open(row)
        vm.resolveAgentHome = { _ in URL(fileURLWithPath: "/Users/example/.codex") }
        argsResult = .failure(WorkbenchCLIError.refused("no"))
        await vm.open(row)
        XCTAssertTrue(processes.isEmpty)
        argsResult = .success(Self.codexArgs)
        try await pool.write {
            try $0.execute(sql: "CREATE TRIGGER no_touch BEFORE UPDATE OF last_active_at ON terminal_sessions BEGIN SELECT RAISE(ABORT, 'no'); END")
        }
        await vm.open(row)
        XCTAssertTrue(processes.isEmpty)
        try await pool.write { try $0.execute(sql: "DROP TRIGGER no_touch") }

        await vm.open(row)

        XCTAssertEqual(launches.count, 1)
        XCTAssertEqual(center.states[row.id], .running)
    }

    /// Stop, or Start fresh, while a launch is under way ends it: the row
    /// opens again at once, and Start fresh starts its own run.
    func testStopAndStartFreshDuringALaunchAreNotJoined() async throws {
        let p = try await workbench()
        for startFresh in [false, true] {
            processes = []
            let row = try await agyRow(p, id: nil, transcript: nil)
            let vm = agyVM()
            var asked = 0
            center.agentLaunchArgs = { [weak self] _, _, _ in
                guard let self else { throw CancellationError() }
                asked += 1
                if asked == 1, startFresh {
                    await vm.startFresh(row)
                } else if asked == 1 {
                    await center.close(sessionID: row.id)
                    await vm.open(row)
                }
                return try argsResult.get()
            }

            await vm.open(row)

            XCTAssertEqual(asked, 2)
            XCTAssertEqual(launches.count, 1)
            XCTAssertEqual(center.states[row.id], .running)
        }
    }

    /// Why nothing started shows on the joined open's page when `launch-args`
    /// refuses too, not only in the pane.
    func testAJoinedOpenShowsARefusedLaunch() async throws {
        let p = try await workbench()
        let row = try await agyRow(p, id: nil, transcript: nil)
        let vm = agyVM()
        var asked = 0
        center.agentLaunchArgs = { _, _, _ in
            asked += 1
            if asked == 1 { await vm.open(row) }
            throw WorkbenchCLIError.refused("no")
        }

        await vm.open(row)

        guard case let .unavailable(reason)? = center.states[row.id] else { return XCTFail("refused") }
        XCTAssertEqual(asked, 1)
        XCTAssertEqual(vm.sessionActionErrors[p], reason)
    }

    // MARK: - Where an open gives the row back

    /// A running Claude session the owner is in: every open of another row
    /// asks for its title last, and the first such call is held by `title`.
    private func previousSession(_ p: Int64, in vm: WorkbenchesViewModel, title: PauseOnce) async throws {
        center.transcriptExists = { _ in true }
        let previous = try await claudeRow(p)
        await vm.open(previous)
        XCTAssertEqual(center.focusOrder.last, previous.id)
        processes = []
        vm.titleService = { row in
            if row.id == previous.id { await title.pass() }
            return .init(title: "", written: false)
        }
    }

    private func claudeRow(_ p: Int64) async throws -> TerminalSession {
        let dir = folder.appendingPathComponent("acme").path
        return try await pool.write { db in
            try TerminalSessionQueries.create(db, .init(projectID: p, kind: .claude, title: "t", folderPath: dir,
                                                        agentSessionID: UUID().uuidString.lowercased()))
        }
    }

    /// An open refused by the host's gate is over at once: while it still
    /// waits for the previous session's title, the next open launches.
    func testAnOpenRefusedByTheGateIsNotJoined() async throws {
        let p = try await workbench()
        for agy in [false, true] {
            let vm = agyVM()
            let title = PauseOnce()
            try await previousSession(p, in: vm, title: title)
            let row = agy ? try await agyRow(p, id: nil, transcript: nil) : try await claudeRow(p)
            center.legacySessionHosts = [SessionHostClient(socketPath: "/tmp/wt-none.sock") { nil }]
            center.legacyHostListens = { _ in true } // it listens and never answers

            async let first: Void = open(row, in: vm)
            await title.reached()
            XCTAssertTrue(processes.isEmpty)
            XCTAssertTrue(vm.sessionActionErrors[p]?.contains("nothing was started") == true)
            center.legacyHostListens = { _ in false }
            await vm.open(row)

            XCTAssertEqual(launches.count, 1, "agy: \(agy)")
            XCTAssertEqual(center.states[row.id], .running)
            title.open()
            await first
            XCTAssertEqual(launches.count, 1)
            XCTAssertNil(vm.sessionActionErrors[p])
            await center.closeAll()
        }
    }

    /// The same for an open that yielded to another launch of the row.
    func testAnOpenThatYieldedIsNotJoined() async throws {
        let p = try await workbench()
        let vm = agyVM()
        let title = PauseOnce()
        try await previousSession(p, in: vm, title: title)
        let gone = folder.appendingPathComponent("gone.jsonl").path
        let row = try await agyRow(p, id: storedID, transcript: gone)
        relaunchesDuringTheHostCheck(row.id, conversation: storedID, transcript: gone, notice: "")

        async let first: Void = open(row, in: vm)
        await title.reached()
        XCTAssertEqual(vm.sessionActionErrors[p], WorkbenchesViewModel.openedElsewhere)
        await vm.open(row)

        XCTAssertEqual(launches.count, 1)
        title.open()
        await first
        XCTAssertEqual(launches.count, 1)
    }

    // MARK: - An open whose row was taken from it

    private enum Taker: CaseIterable { case stop, startFresh, quit }

    private func take(_ row: TerminalSession, by taker: Taker, in vm: WorkbenchesViewModel) async {
        switch taker {
        case .stop: await center.close(sessionID: row.id)
        case .startFresh: await vm.startFresh(row)
        case .quit: await center.closeAll()
        }
    }

    /// What a stopped open leaves: nothing of its own over the newer state.
    private func assertOver(_ row: TerminalSession, taker: Taker, vm: WorkbenchesViewModel, _ what: String) throws {
        let p = try XCTUnwrap(row.projectID)
        let fresh = taker == .startFresh
        XCTAssertEqual(launches.count, fresh ? 1 : 0, what)
        XCTAssertEqual(center.states[row.id], fresh ? .running : nil, what)
        XCTAssertNil(vm.sessionActionErrors[p], what)
        XCTAssertEqual(center.focusOrder.contains(row.id), fresh, what)
        XCTAssertEqual(vm.layout(projectID: p).showsSession(row.id), fresh, what)
        XCTAssertFalse(center.isLaunching(row.id), what)
    }

    /// Stop, Start fresh or a quit while an open still prepares, before
    /// `launch-args`: the open launches nothing and reports nothing.
    func testAnOpenStoppedBeforeLaunchArgsLaunchesNothing() async throws {
        let p = try await workbench()
        for taker in Taker.allCases {
            for homeFound in [true, false] {
                processes = []
                argsCalls = []
                let row = try await codexRow(p, id: storedID)
                rollouts = [storedID]
                let vm = makeVM()
                let home = PauseOnce()
                vm.resolveAgentHome = { _ in
                    await home.pass()
                    return homeFound ? URL(fileURLWithPath: "/Users/example/.codex") : nil
                }

                async let first: Void = open(row, in: vm)
                await home.reached()
                await take(row, by: taker, in: vm)
                home.open()
                await first

                let what = "\(taker), home found: \(homeFound)"
                try assertOver(row, taker: taker, vm: vm, what)
                XCTAssertEqual(argsCalls.count, taker == .startFresh ? 1 : 0, what)
            }
        }
    }

    /// A Start fresh that still asks the host has the row already: an open
    /// that finds its conversation gone resets no id and launches nothing.
    func testAnOpenOverAtStartFreshResetsNoID() async throws {
        let p = try await workbench()
        let row = try await codexRow(p, id: storedID)
        rollouts = []
        let vm = makeVM()
        let home = PauseOnce()
        vm.resolveAgentHome = { _ in
            await home.pass()
            return URL(fileURLWithPath: "/Users/example/.codex")
        }

        async let first: Void = open(row, in: vm)
        await home.reached()
        _ = center.beginFreshStart(row.id)
        home.open()
        await first

        let stored = try await pool.read { try TerminalSessionQueries.fetch($0, id: row.id) }
        XCTAssertEqual(stored?.agentSessionID, storedID)
        XCTAssertTrue(argsCalls.isEmpty)
        XCTAssertTrue(launches.isEmpty)
    }

    /// The same while `launch-args` is asked, whatever it then answers.
    func testAnOpenStoppedDuringLaunchArgsLaunchesNothing() async throws {
        let p = try await workbench()
        for taker in Taker.allCases {
            for answers in [true, false] {
                processes = []
                let row = try await agyRow(p, id: nil, transcript: nil)
                let vm = agyVM()
                let args = PauseOnce()
                var asked = 0
                center.agentLaunchArgs = { [weak self] _, _, _ in
                    guard let self else { throw CancellationError() }
                    asked += 1
                    let isFirst = asked == 1
                    await args.pass()
                    if isFirst, !answers { throw WorkbenchCLIError.refused("no") }
                    return try argsResult.get()
                }

                async let first: Void = open(row, in: vm)
                await args.reached()
                await take(row, by: taker, in: vm)
                args.open()
                await first

                try assertOver(row, taker: taker, vm: vm, "\(taker), answers: \(answers)")
            }
        }
    }

    /// A close that still waits for the process takes nothing from a Restart
    /// that came once the run had ended.
    func testAFinishingCloseLeavesANewerOpenAlone() async throws {
        let p = try await workbench()
        let row = try await codexRow(p, id: storedID)
        rollouts = [storedID]
        let vm = makeVM()
        await vm.open(row)
        let turns = OpenTurns(center)
        let home = PauseOnce()
        vm.resolveAgentHome = { _ in
            await home.pass()
            return URL(fileURLWithPath: "/Users/example/.codex")
        }
        var restart: Task<Void, Never>?
        let process = try XCTUnwrap(processes.last)
        (process.hosted, process.stopAnswer, process.exitsAfterStop) = (true, true, true)
        process.afterExit = {
            restart = Task { await vm.open(row) }
            await home.reached()
        }

        await center.close(sessionID: row.id)
        async let second: Void = open(row, in: vm)
        await turns.reached(2)
        home.open()
        await second
        await restart?.value

        XCTAssertEqual(turns.taken.last, .joins, "the Restart still holds the row")
        XCTAssertEqual(launches.count, 2)
        XCTAssertEqual(center.states[row.id], .running)
    }

    /// The same when the Restart's run is up before the close is done.
    func testAFinishingCloseLeavesANewerRunAlone() async throws {
        let row = try await claudeRow(try await workbench())
        let vm = makeVM()
        await vm.open(row)
        let process = try XCTUnwrap(processes.last)
        (process.hosted, process.stopAnswer, process.exitsAfterStop) = (true, true, true)
        process.afterExit = { await vm.open(row) }

        await center.close(sessionID: row.id)

        XCTAssertEqual(launches.count, 2)
        XCTAssertEqual(center.states[row.id], .running)
        XCTAssertTrue(center.liveIDs.contains(row.id))
    }

    /// The relaunch after the session host's restart finds the owner's own
    /// open under way: not decided yet, whatever the pane said before.
    func testARelaunchThatJoinsALaunchIsNotAFailure() async throws {
        let p = try await workbench()
        for refusedBefore in [false, true] {
            processes = []
            let row = try await codexRow(p, id: storedID)
            rollouts = [storedID]
            let vm = makeVM()
            if refusedBefore { center.refuseLaunch(row, reason: "earlier") }
            let args = PauseOnce()
            center.agentLaunchArgs = { [weak self] _, _, _ in
                await args.pass()
                guard let self else { throw CancellationError() }
                return try argsResult.get()
            }

            async let first: Void = open(row, in: vm)
            await args.reached()
            let outcome = await vm.relaunchAfterHostRestart(rowID: row.id)
            args.open()
            await first

            guard case .notYet = outcome else { return XCTFail("\(outcome)") }
            XCTAssertEqual(center.states[row.id], .running)
            XCTAssertEqual(launches.count, 1)
            let again = await vm.relaunchAfterHostRestart(rowID: row.id)
            XCTAssertEqual(again, .launched)
        }
    }

    /// The yield's line goes when the row's run comes up, and not with
    /// another row's.
    func testTheYieldLineGoesWithTheRun() async throws {
        let p = try await workbench()
        let gone = folder.appendingPathComponent("gone.jsonl").path
        let row = try await agyRow(p, id: storedID, transcript: gone)
        let other = try await agyRow(p, id: nil, transcript: nil)
        let vm = agyVM()
        relaunchesDuringTheHostCheck(row.id, conversation: storedID, transcript: gone, notice: "")
        await vm.open(row)
        XCTAssertEqual(vm.sessionActionErrors[p],
                       "This session was opened somewhere else at the same moment. If it does not appear, open it again.")

        center.onRowRunning?(other)
        XCTAssertEqual(vm.sessionActionErrors[p], WorkbenchesViewModel.openedElsewhere)
        center.onRowRunning?(row)
        XCTAssertNil(vm.sessionActionErrors[p])
    }

    /// The id went before a launch that was refused: the next open still says
    /// something true, that there is no saved conversation.
    func testAgyRetryAfterARefusedLaunchSaysWhy() async throws {
        let p = try await workbench()
        let row = try await agyRow(p, id: storedID, transcript: folder.appendingPathComponent("gone.jsonl").path)
        let vm = agyVM()
        let works = argsResult
        argsResult = .failure(WorkbenchCLIError.refused("no"))
        await vm.open(row)
        let refused = try await notice(row.id)
        XCTAssertEqual(refused, "")

        argsResult = works
        let current = try await stored(row.id)
        await vm.open(try XCTUnwrap(current))

        let said = try await notice(row.id)
        XCTAssertEqual(said, HookNotice.startedFresh(.noConversation, agent: AgentKind.agy.displayName))
    }

    /// The launch asks the earlier session hosts for the row before it looks
    /// at the conversation: the other launch happens there, once.
    private func relaunchesDuringTheHostCheck(
        _ id: Int64, conversation: String?, transcript: String? = "/Users/example/later.jsonl", notice: String
    ) {
        center.legacySessionHosts = [SessionHostClient(socketPath: "/tmp/wt-none.sock") { nil }]
        var done = false
        center.legacyHostListens = { [pool] _ in
            if !done, let pool {
                Self.relaunchElsewhere(pool, id, conversation: conversation, transcript: transcript, notice: notice)
            }
            done = true
            return false
        }
    }
}
