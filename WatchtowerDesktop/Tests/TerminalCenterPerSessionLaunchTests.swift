import GRDB
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// A `launch_via_cli` agent whose session id the app chooses (GitHub Copilot
/// CLI): its row is saved first, `launch-args` is then asked for that row
/// before every start and resume, and each way the call can fail leaves a
/// row that starts again. A fake CLI answers; no agent runs.
@MainActor
final class TerminalCenterPerSessionLaunchTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var folder: URL!
    private var processes: [FakeTerminalSession] = []
    private var center: TerminalCenter!
    private var runner: FakeCLIRunner!
    private var vm: WorkbenchesViewModel!
    private let kind = TerminalSession.Kind(rawValue: "copilot")
    private let id = "00000000-0000-4000-8000-000000000031"

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt per session \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        processes = []
        try relaunchApp()
    }

    override func tearDown() {
        try? FileManager.default.removeItem(at: folder)
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    // MARK: - Helpers

    /// What the CLI answers; `neverRan` for a session the agent has not created.
    nonisolated private static func answer(notice: String? = nil, neverRan: Bool = false) -> Data {
        let said = (notice.map { #","notice":"\#($0)""# } ?? "") + (neverRan ? #","never_ran":true"# : "")
        return Data(#"{"binary":"/opt/acme/copilot","path_prepend":"","args":["--allow-tool","write"]\#(said)}"#.utf8)
    }

    /// A new center and view model over the same database: an app start.
    private func relaunchApp(_ cli: FakeCLIRunner = FakeCLIRunner(stdout: answer(neverRan: true))) throws {
        center = TerminalCenter { [weak self] in
            let process = FakeTerminalSession(pid: 0)
            self?.processes.append(process)
            return process
        }
        center.shell = { "/bin/zsh" }
        center.sessionStateExists = { _, _, _ in false } // the CLI's answer decides a resume
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "TerminalCenterPerSessionLaunchTests-\(UUID().uuidString)"))
        useCLI(cli, defaults: defaults)
    }

    /// The view model wires its CLI into the center.
    private func useCLI(_ cli: FakeCLIRunner, defaults: UserDefaults) {
        runner = cli
        vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: cli), defaults: defaults, terminalCenter: center)
        vm.titleService = { _ in .init(title: "", written: false) }
        vm.resolveAgentHome = { [folder] _ in folder?.appendingPathComponent("home") } // no login shell in tests
    }

    private func answerWith(_ cli: FakeCLIRunner) {
        runner = cli
        let next = WorkbenchCLI(runner: cli)
        center.agentLaunchArgs = { try await next.launchArgs(agent: $0, workbenchID: $1, session: $2) }
    }

    /// The saved row of a session, as `create` leaves it; `trigger` puts it
    /// under an automation run.
    private func row(id: String? = nil, trigger: String? = nil, newWorkbench: Bool = false) async throws -> TerminalSession {
        let folder = folder.path, id = id ?? self.id, kind = kind
        let saved = try await pool.write { db in
            let first = newWorkbench ? nil : try Int64.fetchOne(db, sql: "SELECT id FROM projects LIMIT 1")
            let workbench = try first
                ?? TestDatabase.insertWorkbench(db, folder: newWorkbench ? folder + "/second" : folder)
            let run = try trigger.map { try TestDatabase.insertAutomationRun(db, automationID: TestDatabase.insertAutomation(db), trigger: $0) }
            return try TerminalSessionQueries.create(db, .init(projectID: workbench, kind: kind, title: "c", folderPath: folder,
                                                               agentSessionID: id, automationRunID: run)).id
        }
        return try await stored(saved)
    }

    private func stored(_ id: Int64) async throws -> TerminalSession {
        let row = try await pool.read { try TerminalSessionQueries.fetch($0, id: id) }
        return try XCTUnwrap(row)
    }

    private var asked: [[String]] { runner.invocations.filter { $0.starts(with: ["workbench", "launch-args"]) } }
    private var launches: [TerminalLaunch] { processes.flatMap(\.launches) }
    private var lastScript: String {
        let prefix = "\(TerminalLaunch.agentCommandEnv)="
        return launches.last?.environment.first { $0.hasPrefix(prefix) }.map { String($0.dropFirst(prefix.count)) } ?? ""
    }

    private func argv(_ row: TerminalSession, _ more: String...) throws -> [String] {
        ["workbench", "launch-args", "--agent", "copilot", "--workbench", String(try XCTUnwrap(row.projectID)),
         "--session", id, "--row", String(row.id)] + more + ["--json"]
    }

    // MARK: - What the CLI is asked

    func testAnOwnersStartAndResumeAskForTheirRow() async throws {
        let row = try await row()

        let started = await center.launch(row, fresh: false)
        XCTAssertEqual(started, .newAgent(try XCTUnwrap(kind.agent), sessionID: id, prompt: nil))
        XCTAssertEqual(asked, [try argv(row)])
        XCTAssertTrue(lastScript.contains("'/opt/acme/copilot' '--session-id' '\(id)' '--allow-tool' 'write'"), lastScript)

        processes.last?.exit(0)
        answerWith(FakeCLIRunner(stdout: Self.answer()))
        await vm.open(row)
        XCTAssertEqual(asked, [try argv(row)], "a resume is resolved anew")
        XCTAssertTrue(lastScript.contains("'--resume' '\(id)'"), lastScript)
        XCTAssertEqual(center.states[row.id], .running)
    }

    /// A second open while the first one's launch is under way, before the
    /// CLI is asked and while it answers: one run, and what the CLI said of
    /// its hooks is on the row (the Workchat reads the hold reason there).
    func testASecondOpenKeepsTheRunsNotice() async throws {
        let sentence = Self.hooks("no access")
        XCTAssertTrue(HookNotice.saysHooksMissing(sentence, agent: try XCTUnwrap(kind.agent).displayName))
        for whileAnswering in [false, true] {
            processes = []
            try relaunchApp()
            let (row, vm) = (try await row(newWorkbench: whileAnswering), try XCTUnwrap(vm))
            let cli = WorkbenchCLI(runner: FakeCLIRunner(stdout: Self.answer(notice: sentence, neverRan: true)))
            var asked = 0
            center.agentLaunchArgs = {
                asked += 1
                if whileAnswering, asked == 1 { await vm.open(row) }
                return try await cli.launchArgs(agent: $0, workbenchID: $1, session: $2)
            }
            let (gate, release) = AsyncStream<Void>.makeStream()
            if !whileAnswering { vm.hostReattach = Task { for await _ in gate {} } }

            async let first: Void = open(row, in: vm)
            try await letOpensRun()
            if !whileAnswering {
                async let second: Void = open(row, in: vm)
                try await letOpensRun()
                release.finish()
                await second
            }
            await first

            let said = try await pool.read {
                try String.fetchOne($0, sql: "SELECT start_notice FROM terminal_sessions WHERE id = ?", arguments: [row.id])
            }
            XCTAssertEqual(launches.count, 1)
            XCTAssertEqual(said, sentence, "while answering: \(whileAnswering)")
        }
    }

    private func open(_ row: TerminalSession, in vm: WorkbenchesViewModel) async { await vm.open(row) }

    /// Lets the opens under way go on as far as they can: each write here is
    /// a turn for theirs.
    private func letOpensRun() async throws {
        for _ in 0..<30 { try await pool.write { try $0.execute(sql: "UPDATE projects SET name = name") } }
    }

    /// The flags and the process environment name the same run and origin.
    func testAnAutomationRunAndItsRestart() async throws {
        let row = try await row(trigger: "schedule")
        let run = try XCTUnwrap(row.automationRunID)
        let background = try argv(row, "--automation-run", String(run), "--origin", "background")

        _ = await center.launch(row, fresh: false)
        XCTAssertEqual(asked, [background])
        XCTAssertTrue(launches.last?.environment.contains { $0.hasPrefix("WATCHTOWER_AI_ORIGIN=") } == true)

        // The app is restarted; the run's session starts again as the run's.
        try relaunchApp(FakeCLIRunner(stdout: Self.answer()))
        await vm.open(try await stored(row.id))
        XCTAssertEqual(asked, [background])
        XCTAssertTrue(lastScript.contains("'--resume' '\(id)'"), lastScript)
    }

    func testARunTheOwnerTriggeredIsNotBackground() async throws {
        let row = try await row(trigger: "manual")
        _ = await center.launch(row, fresh: false)
        XCTAssertEqual(asked, [try argv(row, "--automation-run", String(try XCTUnwrap(row.automationRunID)))])
        XCTAssertFalse(launches.last?.environment.contains { $0.hasPrefix("WATCHTOWER_AI_ORIGIN=") } == true)
    }

    /// The run marker dropped before a launch, or while the CLI answers: the
    /// files and the process carry no run.
    func testADroppedRunMarkerIsAskedAgain() async throws {
        let row = try await row(trigger: "schedule")
        let marked = try argv(row, "--automation-run", String(try XCTUnwrap(row.automationRunID)), "--origin", "background")
        let center = try XCTUnwrap(center)
        runner.onRun = { _ in await center.dropAutomationRun(sessionIDs: [row.id]) }

        _ = await center.launch(row, fresh: false)

        XCTAssertEqual(asked, [marked, try argv(row)])
        XCTAssertFalse(launches.last?.environment.contains { $0.hasPrefix("WATCHTOWER_AI_ORIGIN=") } == true)
        XCTAssertEqual(processes.count, 1)
    }

    /// An id the CLI would write files under is checked before it is asked.
    func testARowWithoutAValidIDNeverAsks() async throws {
        let row = try await row(id: "../../x")
        let mode = await center.launch(row, fresh: false)
        XCTAssertNil(mode)
        XCTAssertEqual(asked, [])
        XCTAssertTrue(processes.isEmpty)
        guard case .unavailable = center.states[row.id] else { return XCTFail("\(String(describing: center.states[row.id]))") }
    }

    // MARK: - Failures

    /// Every failed call starts nothing and says why; the row stays, and the
    /// next click starts it under the same id.
    func testAFailedCallStartsNothingAndTheNextClickDoes() async throws {
        let row = try await row()
        let failures: [(FakeCLIRunner, String)] = [
            (FakeCLIRunner(error: CLIRunnerError.nonZeroExit(code: 3, stderr: #"{"error":"not found"}"#)), "not installed"),
            (FakeCLIRunner(error: CLIRunnerError.nonZeroExit(code: 2, stderr: "bad call")), "bad call"),
            (FakeCLIRunner(error: CLIRunnerError.nonZeroExit(code: -1, stderr: "timed out")), "timed out"),
            (FakeCLIRunner(stdout: Data(#"{"binary":"/opt"#.utf8)), "cannot read"),
            (FakeCLIRunner(stdout: Data()), "cannot read")
        ]
        for (cli, words) in failures {
            answerWith(cli)
            let mode = await center.launch(row, fresh: false)
            XCTAssertNil(mode, words)
            guard case let .unavailable(text) = center.states[row.id] else { return XCTFail(words) }
            XCTAssertTrue(text.contains(words), "\(words): \(text)")
            XCTAssertEqual(center.missingAgent[row.id], words == "not installed" ? kind.agent : nil, words)
        }
        XCTAssertTrue(processes.isEmpty)

        answerWith(FakeCLIRunner(stdout: Self.answer(neverRan: true)))
        let mode = await center.launch(row, fresh: false)
        XCTAssertNotNil(mode)
        XCTAssertNil(center.missingAgent[row.id])
        XCTAssertTrue(lastScript.contains("'--session-id' '\(id)'"), lastScript)
    }

    /// Two quick clicks: one call, one process.
    func testTwoQuickClicksStartOnce() async throws {
        let row = try await row()
        let center = try XCTUnwrap(center)
        let second = Expectation()
        runner.onRun = { _ in await second.set(center.launch(row, fresh: false) == nil) }

        let first = await center.launch(row, fresh: false)

        XCTAssertNotNil(first)
        let refusals = await second.values
        XCTAssertEqual(refusals, [true], "the second click is refused while the first waits")
        XCTAssertEqual(asked.count, 1)
        XCTAssertEqual(processes.count, 1)
    }

    func testACloseWhileTheCLIAnswersStartsNothing() async throws {
        let row = try await row()
        let center = try XCTUnwrap(center)
        runner.onRun = { _ in await center.close(sessionID: row.id) }
        let mode = await center.launch(row, fresh: false)
        XCTAssertNil(mode)
        XCTAssertTrue(processes.isEmpty)
        XCTAssertNil(center.states[row.id])
    }

    /// The app closed after the row was saved and before the process: the
    /// next app start finds the row and starts it under the same id.
    func testAnAppClosedHalfWayStartsTheSavedRow() async throws {
        let row = try await row()
        runner.blockUntilCancelled = true
        let half = Task { [center] in await center?.launch(row, fresh: false) }
        await runner.untilInvocations(1)
        half.cancel()
        _ = await half.value
        XCTAssertTrue(processes.isEmpty)

        try relaunchApp()
        let saved = try await stored(row.id)
        XCTAssertEqual(saved.agentSessionID, id)
        await vm.open(saved)
        XCTAssertEqual(asked, [try argv(row)])
        XCTAssertTrue(lastScript.contains("'--session-id' '\(id)'"), "no event log yet: \(lastScript)")
        XCTAssertEqual(processes.count, 1)
    }

    // MARK: - New or resumed

    /// The CLI saw no session of this id, but the row holds the transcript
    /// path its hook stored: there is something to resume (Go `Deps.resumes`).
    func testAStoredTranscriptPathResumesOverNeverRan() async throws {
        let saved = try await row()
        try await pool.write {
            try $0.execute(sql: "UPDATE terminal_sessions SET agent_transcript_path = '/acme/events.jsonl' WHERE id = ?", arguments: [saved.id])
        }
        _ = await center.launch(try await stored(saved.id), fresh: false)
        XCTAssertTrue(lastScript.contains("'--resume' '\(id)'"), lastScript)
    }

    /// A start asked for as new stays one whatever the CLI says.
    func testAFreshStartNeverResumes() async throws {
        answerWith(FakeCLIRunner(stdout: Self.answer()))
        _ = await center.launch(try await row(), fresh: true, prompt: "Go")
        XCTAssertTrue(lastScript.contains("'--session-id' '\(id)'"), lastScript)
        XCTAssertTrue(lastScript.hasSuffix(#""--interactive=$WATCHTOWER_FIRST_PROMPT""#), lastScript)
    }

    /// A run whose trigger was not read is not the owner's: the CLI is told
    /// so by the flag, which decides when it cannot read the run.
    func testAnUnreadTriggerIsBackground() async throws {
        let row = try await row(trigger: "schedule")
        var unread = row
        unread.automationRunTrigger = nil
        _ = await center.launch(unread, fresh: false)
        XCTAssertEqual(asked, [try argv(row, "--automation-run", String(try XCTUnwrap(row.automationRunID)), "--origin", "background")])
    }

    // MARK: - The notice

    private static func hooks(_ reason: String) -> String {
        "Watchtower's Copilot hooks are not installed, so the board will not follow this session: \(reason)"
            + ". Watchtower tries again at the next start."
    }

    private func setStoredNotice(_ text: String, _ id: Int64) async throws {
        try await pool.write { try $0.execute(sql: "UPDATE terminal_sessions SET start_notice = ? WHERE id = ?", arguments: [text, id]) }
    }

    private func storedNotice(_ id: Int64) async throws -> String? {
        try await pool.read { try String.fetchOne($0, sql: "SELECT start_notice FROM terminal_sessions WHERE id = ?", arguments: [id]) }
    }

    /// The row's hook sentence is the last launch's own, on the row and on
    /// screen; what a start wrote beside it stays.
    func testTheNoticeFollowsTheLastLaunch() async throws {
        let row = try await row()
        let workbench = try XCTUnwrap(row.projectID)
        try await setStoredNotice("Placed.", row.id)
        for (reason, open) in [("read-only", 1), ("disk full", 2)] {
            answerWith(FakeCLIRunner(stdout: Self.answer(notice: Self.hooks(reason))))
            await vm.open(row)
            XCTAssertEqual(launches.count, open)
            XCTAssertEqual(vm.startNotice[workbench], Self.hooks(reason))
            let held = try await storedNotice(row.id)
            XCTAssertEqual(held, "Placed. " + Self.hooks(reason))
            processes.last?.exit(0)
        }

        answerWith(FakeCLIRunner(stdout: Self.answer()))
        await vm.open(row)
        XCTAssertNil(vm.startNotice[workbench], "no older copy is kept")
        XCTAssertNil(center.launchNotice[row.id])
        let held = try await storedNotice(row.id)
        XCTAssertEqual(held, "Placed.")
    }

    private static let doubt = "Watchtower could not check for an earlier Copilot conversation of this session: "
        + "the Copilot folder /Volumes/My disk. v2/.copilot is not there. A new conversation starts."

    /// A launch that could not check for an earlier conversation, twice, then
    /// one that could: one copy on the row and on screen, then none. A pile an
    /// older build left on the row goes in one launch.
    func testTheDoubtIsSaidOnceAndGoesWithTheLaunchThatHasNone() async throws {
        let row = try await row()
        let workbench = try XCTUnwrap(row.projectID)
        try await setStoredNotice("Placed. \(Self.doubt) \(Self.doubt)", row.id)
        for _ in 1...2 {
            answerWith(FakeCLIRunner(stdout: Self.answer(notice: Self.doubt)))
            await vm.open(row)
            XCTAssertEqual(vm.startNotice[workbench], Self.doubt)
            let held = try await storedNotice(row.id)
            XCTAssertEqual(held, "Placed. " + Self.doubt)
            processes.last?.exit(0)
        }

        answerWith(FakeCLIRunner(stdout: Self.answer()))
        await vm.open(row)
        XCTAssertEqual(launches.count, 3)
        XCTAssertNil(vm.startNotice[workbench])
        let held = try await storedNotice(row.id)
        XCTAssertEqual(held, "Placed.")
    }

    /// A Go start's banner has both sentences in one line: the next launch
    /// here takes out the one that is over and says the other once.
    func testALaunchAfterAGoStartKeepsOnlyWhatItStillSays() async throws {
        let row = try await row()
        let workbench = try XCTUnwrap(row.projectID)
        let notice = "Placed. \(Self.hooks("read-only")) \(Self.doubt)"
        vm.startNotice[workbench] = notice
        vm.noteHookSentence(of: notice, row: row.id, agent: .copilot, projectID: workbench)
        answerWith(FakeCLIRunner(stdout: Self.answer(notice: Self.doubt)))
        await vm.open(row)
        XCTAssertEqual(vm.startNotice[workbench], "Placed. " + Self.doubt)
        processes.last?.exit(0)

        answerWith(FakeCLIRunner(stdout: Self.answer()))
        await vm.open(row)
        XCTAssertEqual(vm.startNotice[workbench], "Placed.")
    }

    /// Two workbenches say the same sentence: each one's banner follows its
    /// own sessions. Another session of the same workbench keeps it.
    func testAnotherWorkbenchsSentenceKeepsNoBannerHere() async throws {
        let here = try await row()
        let same = try await row(id: "00000000-0000-4000-8000-000000000032")
        let there = try await row(id: "00000000-0000-4000-8000-000000000033", newWorkbench: true)
        let (home, other) = (try XCTUnwrap(here.projectID), try XCTUnwrap(there.projectID))
        XCTAssertNotEqual(home, other)
        let said = Self.hooks("read-only")
        answerWith(FakeCLIRunner(stdout: Self.answer(notice: said)))
        for row in [here, same, there] { await vm.open(row) }
        XCTAssertEqual(vm.startNotice[other], said)

        answerWith(FakeCLIRunner(stdout: Self.answer()))
        processes[0].exit(0)
        await vm.open(here)
        XCTAssertEqual(vm.startNotice[home], said, "the other session here still says it")
        processes[1].exit(0)
        await vm.open(same)
        XCTAssertNil(vm.startNotice[home])
        XCTAssertEqual(vm.startNotice[other], said)
    }

    /// Two sessions of a workbench share one of two sentences: it is shown
    /// once, and it stays while the other session still says it.
    func testASharedSentenceIsShownOnceBesideTheOther() async throws {
        let first = try await row()
        let second = try await row(id: "00000000-0000-4000-8000-000000000032")
        let workbench = try XCTUnwrap(first.projectID)
        let hooks = Self.hooks("read-only")
        answerWith(FakeCLIRunner(stdout: Self.answer(notice: hooks)))
        await vm.open(first)
        answerWith(FakeCLIRunner(stdout: Self.answer(notice: "\(hooks) \(Self.doubt)")))
        await vm.open(second)
        XCTAssertEqual(vm.startNotice[workbench], "\(hooks) \(Self.doubt)")

        answerWith(FakeCLIRunner(stdout: Self.answer()))
        processes[1].exit(0)
        await vm.open(second)
        XCTAssertEqual(vm.startNotice[workbench], hooks)
    }

    /// Closed and started again while the CLI prepares: the older call
    /// answers last, and nothing of it is kept.
    func testACancelledLaunchThatAnswersLastKeepsTheNewerSentence() async throws {
        let row = try await row()
        let center = try XCTUnwrap(center)
        answerWith(FakeCLIRunner(stdout: Self.answer(notice: Self.hooks("read-only"))))
        let slow = try XCTUnwrap(runner)
        let newer = FakeCLIRunner(stdout: Self.answer(notice: Self.hooks("disk full")))
        slow.onRun = { @MainActor [self] _ in
            await center.close(sessionID: row.id)
            answerWith(newer)
            await vm.open(row)
        }

        let old = await center.launch(row, fresh: false)

        XCTAssertNil(old)
        XCTAssertEqual(slow.invocations.count, 1)
        XCTAssertEqual(newer.invocations.count, 1)
        XCTAssertEqual(launches.count, 1)
        XCTAssertEqual(center.states[row.id], .running)
        let held = try await storedNotice(row.id)
        XCTAssertEqual(held, Self.hooks("disk full"))
        XCTAssertEqual(center.launchNotice[row.id], Self.hooks("disk full"))
        XCTAssertEqual(vm.startNotice[try XCTUnwrap(row.projectID)], Self.hooks("disk full"))
    }

    /// The notice is recorded before the process; a write that fails is not
    /// the launch's failure, and the next launch writes the sentence.
    func testANoticeThatCannotBeWrittenDoesNotStopTheLaunch() async throws {
        let row = try await row()
        answerWith(FakeCLIRunner(stdout: Self.answer(notice: Self.hooks("read-only"), neverRan: true)))
        try await pool.write {
            try $0.execute(sql: """
            CREATE TRIGGER no_notice BEFORE UPDATE OF start_notice ON terminal_sessions BEGIN SELECT RAISE(ABORT, 'no'); END
            """)
        }
        await vm.open(row)
        XCTAssertEqual(center.states[row.id], .running)
        let missing = try await storedNotice(row.id)
        XCTAssertNil(missing)

        processes.last?.exit(0)
        try await pool.write { try $0.execute(sql: "DROP TRIGGER no_notice") }
        await vm.open(row)
        let held = try await storedNotice(row.id)
        XCTAssertEqual(held, Self.hooks("read-only"))
    }
}

private actor Expectation {
    private(set) var values: [Bool] = []
    func set(_ value: Bool) { values.append(value) }
}
