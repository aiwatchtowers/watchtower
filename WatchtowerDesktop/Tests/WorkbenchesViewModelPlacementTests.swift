import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Where a new workbench agent session starts (spec
/// 2026-10-14-session-worktrees-design.md §4, §7): the main folder, or its
/// own worktree made through `workbench worktree create`.
@MainActor
final class WorkbenchesViewModelPlacementTests: XCTestCase {
    /// `workbench git status` answers a git repository; `worktree create`
    /// answers `createReply` (by default a worktree at `worktree`).
    final class PlacementRunner: CLIRunnerProtocol, @unchecked Sendable {
        private let lock = NSLock()
        private var recorded: [[String]] = []
        private let workbenchID: Int64
        private let worktree: String
        private var reply: String?

        init(workbenchID: Int64, worktree: String) {
            self.workbenchID = workbenchID
            self.worktree = worktree
        }

        var calls: [[String]] { lock.withLock { recorded } }

        /// The `--name` of every `worktree create`, in order.
        var createdNames: [String] {
            calls.filter { $0.starts(with: ["workbench", "worktree", "create"]) }
                .compactMap { args in args.firstIndex(of: "--name").map { args[$0 + 1] } }
        }

        func setCreateReply(_ json: String) { lock.withLock { reply = json } }

        /// The `worktree ensure` answer; nil = a created worktree at `worktree`.
        func setEnsureReply(_ json: String) { lock.withLock { ensureReply = json } }
        private var ensureReply: String?
        /// Runs when `worktree create` is called.
        var onCreate: (@Sendable () async -> Void)?
        /// Runs when `worktree ensure` is called (the CLI re-adds the directory).
        var onEnsure: (@Sendable () async -> Void)?

        var ensureCalls: [[String]] { calls.filter { $0.starts(with: ["workbench", "worktree", "ensure"]) } }

        /// The `git status --folder` answer for a placed row's existing
        /// worktree; nil = a worktree on `wt/session-2`.
        func setFolderStatusReply(_ json: String) { lock.withLock { folderStatusReply = json } }
        private var folderStatusReply: String?
        var folderStatusCalls: [[String]] {
            calls.filter { $0.starts(with: ["workbench", "git", "status"]) && $0.contains("--folder") }
        }

        func run(args: [String]) async throws -> Data {
            let custom: String? = lock.withLock {
                recorded.append(args)
                return reply
            }
            if args.starts(with: ["workbench", "worktree", "ensure"]) {
                let custom = lock.withLock { ensureReply }
                await onEnsure?()
                return Data((custom ?? #"""
                    {"workbench_id":\#(workbenchID),"created":true,"path":"\#(worktree)","cwd":"\#(worktree)",
                     "branch":"wt/x","base":"a1b2c3d4e5f6","base_branch":"main","base_dirty":false,
                     "included":[],"include_warnings":[]}
                    """#).utf8)
            }
            if args.starts(with: ["workbench", "worktree", "create"]) {
                await onCreate?()
                let name = args.firstIndex(of: "--name").map { args[$0 + 1] } ?? "x"
                return Data((custom ?? #"""
                    {"workbench_id":\#(workbenchID),"created":true,"path":"\#(worktree)","cwd":"\#(worktree)",
                     "branch":"wt/\#(name)","base":"a1b2c3d4e5f6","base_branch":"main","base_dirty":false,
                     "included":[],"include_warnings":[]}
                    """#).utf8)
            }
            if args.starts(with: ["workbench", "git", "status"]), args.contains("--folder") {
                let custom = lock.withLock { folderStatusReply }
                return Data((custom ?? #"""
                    {"workbench_id":\#(workbenchID),"git_available":true,"git":true,"branch":"wt/session-2",
                     "head":"a1b2c3d","status_ok":true,"status_error":"","folder_scope":"worktree",
                     "folder_root":"\#(worktree)","worktree_name":"session-2"}
                    """#).utf8)
            }
            return Data(#"""
                {"workbench_id":\#(workbenchID),"git_available":true,"git":true,"branch":"main","head":"a1b2c3d",
                 "dirty":false,"changes":0,"top_level":"/tmp/acme","git_dir":"/tmp/acme/.git",
                 "common_dir":"/tmp/acme/.git","status_ok":true,"status_error":""}
                """#.utf8)
        }
    }

    private var pool: DatabasePool!
    private var path: String!
    private var defaults: UserDefaults!
    private var root: URL!
    private var processes: [FakeTerminalSession] = []
    private var center: TerminalCenter!

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "WorkbenchesViewModelPlacementTests-\(UUID().uuidString)"))
        root = FileManager.default.temporaryDirectory.appendingPathComponent("wt placement \(UUID().uuidString)",
                                                                             isDirectory: true)
        try FileManager.default.createDirectory(at: worktreeURL, withIntermediateDirectories: true)
        processes = []
        center = TerminalCenter { [weak self] in
            let process = FakeTerminalSession(pid: 0)
            self?.processes.append(process)
            return process
        }
        center.shell = { "/bin/zsh" }
        center.transcriptExists = { _ in false }
    }

    override func tearDown() {
        try? FileManager.default.removeItem(at: root)
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    private var acme: String { root.appendingPathComponent("acme").path }
    private var worktreeURL: URL { root.appendingPathComponent("acme/.claude/worktrees/session-2", isDirectory: true) }
    private var worktree: String { worktreeURL.path }
    private var launches: [TerminalLaunch] { processes.flatMap(\.launches) }

    private func workbench(setup: String = "") async throws -> Int64 {
        let folder = acme
        return try await pool.write { db in
            let id = try TestDatabase.insertWorkbench(db, name: "acme", folder: folder)
            try db.execute(sql: "UPDATE projects SET worktree_setup = ? WHERE id = ?", arguments: [setup, id])
            return id
        }
    }

    private func makeVM(_ runner: PlacementRunner) async -> WorkbenchesViewModel {
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: runner), defaults: defaults,
                                      terminalCenter: center)
        vm.titleService = { _ in .init(title: "", written: false) }
        await vm.reload()
        return vm
    }

    /// A claude row of the workbench in `folder`, running in the center.
    @discardableResult
    private func liveRow(_ p: Int64, folder: String, branch: String? = nil) async throws -> TerminalSession {
        let row = try await pool.write { db in
            try TerminalSessionQueries.create(db, .init(
                projectID: p, kind: .claude, title: "live", folderPath: folder,
                agentSessionID: UUID().uuidString.lowercased(), worktreeBranch: branch, worktreeBase: branch.map { _ in "abc" }
            ))
        }
        center.start(row, fresh: true)
        XCTAssertTrue(center.liveAgentIDs.contains(row.id))
        return row
    }

    private func started(_ p: Int64) async throws -> [TerminalSession] {
        try await pool.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: p) }
            .filter { $0.title != "live" }
    }

    private func firstStarted(
        _ p: Int64, where match: (TerminalSession) -> Bool = { _ in true }
    ) async throws -> TerminalSession {
        let rows = try await started(p)
        return try XCTUnwrap(rows.first(where: match))
    }

    func testALoneSessionStartsInTheFolder() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let vm = await makeVM(runner)

        await vm.newSession(projectID: p)

        let row = try await firstStarted(p)
        XCTAssertEqual(row.folderPath, acme)
        XCTAssertNil(row.worktreeBranch)
        XCTAssertEqual(runner.createdNames, [])
        XCTAssertNil(vm.startNotice[p])
    }

    func testASecondSessionGetsAWorktree() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let vm = await makeVM(runner)
        try await liveRow(p, folder: acme)

        await vm.newSession(projectID: p)

        XCTAssertEqual(runner.createdNames, ["session-2"])
        let row = try await firstStarted(p)
        XCTAssertEqual(row.folderPath, worktree)
        XCTAssertEqual(row.worktreeBranch, "wt/session-2")
        XCTAssertEqual(row.worktreeBase, "a1b2c3d4e5f6")
        XCTAssertEqual(launches.last?.currentDirectory, worktree)
        XCTAssertNil(vm.startNotice[p])
    }

    /// A row of the workbench in its folder, not running here, whose live
    /// run an earlier session host holds (#3134); `answers: false` = that
    /// host listens but does not answer.
    private func earlierHostRow(_ p: Int64, vm: WorkbenchesViewModel, answers: Bool = true) async throws {
        let folder = acme
        let row = try await pool.write { db in
            try TerminalSessionQueries.create(db, .init(
                projectID: p, kind: .claude, title: "live", folderPath: folder,
                agentSessionID: UUID().uuidString.lowercased()
            ))
        }
        _ = await vm.loadSessions(projectID: p)
        center.legacySessionHosts = [
            SessionHostClient(socketPath: "/tmp/wt-earlier.sock", cliPath: { nil }, makeTransport: { _ in
                let transport = FakeSessionHostTransport()
                transport.listed = [SessionHostSessionInfo(row: row.id, run: "r", pid: 7, startedAtMs: 1, exited: false, code: nil)]
                if !answers { transport.openError = CocoaError(.fileReadUnknown) }
                return transport
            })
        ]
        center.legacyHostListens = { _ in true }
        XCTAssertFalse(center.liveAgentIDs.contains(row.id), "not running here")
    }

    /// An agent live in the folder through an earlier session host
    /// occupies it: the new session gets a worktree.
    func testARunInAnEarlierHostOccupiesTheFolder() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let vm = await makeVM(runner)
        try await earlierHostRow(p, vm: vm)

        await vm.newSession(projectID: p)

        XCTAssertEqual(runner.createdNames, ["session-2"])
        let started = try await firstStarted(p)
        XCTAssertEqual(started.folderPath, worktree)
    }

    /// An earlier session host that does not answer may hold an agent in
    /// the folder: the folder counts as taken.
    func testAnEarlierHostThatDoesNotAnswerCountsTheFolderTaken() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let vm = await makeVM(runner)
        try await earlierHostRow(p, vm: vm, answers: false)

        await vm.newSession(projectID: p)

        XCTAssertEqual(runner.createdNames.count, 1, "a worktree was made")
        let started = try await firstStarted(p)
        XCTAssertEqual(started.folderPath, worktree)
    }

    /// Without an earlier host listening, the folder stays free.
    func testWithoutAnEarlierHostTheFolderIsFree() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let vm = await makeVM(runner)
        try await earlierHostRow(p, vm: vm)
        center.legacyHostListens = { _ in false }

        await vm.newSession(projectID: p)

        XCTAssertEqual(runner.createdNames, [])
        let started = try await firstStarted(p)
        XCTAssertEqual(started.folderPath, acme)
    }

    func testAPlacedLiveSessionDoesNotOccupyTheFolder() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let vm = await makeVM(runner)
        try await liveRow(p, folder: worktree, branch: "wt/older")

        await vm.newSession(projectID: p)

        let row = try await firstStarted(p)
        XCTAssertEqual(row.folderPath, acme)
        XCTAssertNil(row.worktreeBranch)
        XCTAssertEqual(runner.createdNames, [])
    }

    func testOverrideFolderAndWorktree() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let vm = await makeVM(runner)

        await vm.newSession(projectID: p, worktree: .worktree)
        let placed = try await firstStarted(p)
        XCTAssertEqual(placed.folderPath, worktree, "a free folder, but the owner asked for a worktree")
        XCTAssertEqual(runner.createdNames.count, 1)

        try await liveRow(p, folder: acme)
        await vm.newSession(projectID: p, worktree: .folder)
        let rows = try await started(p)
        XCTAssertEqual(rows.count, 2)
        XCTAssertEqual(rows.first { $0.id != placed.id }?.folderPath, acme, "an occupied folder, but the owner asked for it")
        XCTAssertEqual(runner.createdNames.count, 1)
    }

    func testRefusedCreateFallsBackWithANote() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        runner.setCreateReply(#"{"workbench_id":1,"created":false,"refused":"unborn","refused_detail":""}"#)
        let vm = await makeVM(runner)
        try await liveRow(p, folder: acme)

        await vm.newSession(projectID: p)

        let row = try await firstStarted(p)
        XCTAssertEqual(row.folderPath, acme)
        XCTAssertNil(row.worktreeBranch)
        XCTAssertEqual(vm.startNotice[p], "Started in the folder: unborn")
    }

    func testBaseDirtyShowsTheNote() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        runner.setCreateReply(#"""
            {"workbench_id":1,"created":true,"path":"\#(worktree)","cwd":"\#(worktree)","branch":"wt/session-2",
             "base":"abc","base_dirty":true}
            """#)
        let vm = await makeVM(runner)
        try await liveRow(p, folder: acme)

        await vm.newSession(projectID: p)

        let row = try await firstStarted(p)
        XCTAssertEqual(row.folderPath, worktree)
        XCTAssertEqual(vm.startNotice[p], "The new worktree does not have the folder's uncommitted changes.")
    }

    func testAWorktreeWarningShowsTheFirstOne() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        runner.setCreateReply(#"""
            {"workbench_id":1,"created":true,"path":"\#(worktree)","cwd":"\#(worktree)","branch":"wt/session-2",
             "base":"abc","include_warnings":[".env: not copied"],"integration_error":"hooks failed"}
            """#)
        let vm = await makeVM(runner)
        try await liveRow(p, folder: acme)

        await vm.newSession(projectID: p)

        let row = try await firstStarted(p)
        XCTAssertEqual(row.folderPath, worktree)
        XCTAssertEqual(vm.startNotice[p], "Worktree: .env: not copied")
    }

    func testConcurrentStartsSecondGetsWorktree() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let vm = await makeVM(runner)

        async let first: Void = vm.newSession(projectID: p)
        async let second: Void = vm.newSession(projectID: p)
        _ = await (first, second)

        let rows = try await started(p).sorted { $0.id < $1.id }
        XCTAssertEqual(rows.count, 2)
        XCTAssertEqual(rows.map(\.folderPath), [acme, worktree], "the earlier start keeps the folder")
        XCTAssertEqual(runner.createdNames.count, 1)
    }

    func testSetupRunsOnlyOnAPlacedFirstLaunch() async throws {
        let p = try await workbench(setup: "make deps")
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let vm = await makeVM(runner)
        let setupEnv = "\(TerminalLaunch.setupCommandEnv)=make deps"

        await vm.newSession(projectID: p)
        let folderLaunch = try XCTUnwrap(launches.last)
        XCTAssertEqual(folderLaunch.currentDirectory, acme)
        XCTAssertFalse(folderLaunch.environment.contains(setupEnv))

        await vm.newSession(projectID: p)
        let placedLaunch = try XCTUnwrap(launches.last)
        XCTAssertEqual(placedLaunch.currentDirectory, worktree)
        XCTAssertTrue(placedLaunch.environment.contains(setupEnv))
        XCTAssertTrue(placedLaunch.args.last?.hasPrefix(TerminalLaunch.setupPrefix) ?? false)

        // A resume of the placed row never re-runs it.
        let placed = try await firstStarted(p) { $0.worktreeBranch != nil }
        await center.close(sessionID: placed.id)
        await vm.open(placed)
        let resumed = try XCTUnwrap(launches.last)
        XCTAssertEqual(resumed.currentDirectory, worktree)
        XCTAssertFalse(resumed.environment.contains(setupEnv))
        XCTAssertEqual(runner.createdNames.count, 1, "reopening a row never re-decides")
    }

    func testWorkOnItPassesTheTargetSlug() async throws {
        let p = try await workbench()
        let target = try await pool.write { try TestDatabase.insertWorkbenchTarget($0, projectID: p, text: "Fix the thing") }
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let vm = await makeVM(runner)
        try await liveRow(p, folder: acme)

        await vm.workOn(targetID: target, targetText: "Fix the thing")

        XCTAssertEqual(runner.createdNames, ["\(target)-fix-the-thing"])
        let row = try await firstStarted(p) { $0.targetID == target }
        XCTAssertEqual(row.folderPath, worktree)
    }

    func testAShellRowIsNeverPlaced() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let vm = await makeVM(runner)
        try await liveRow(p, folder: acme)

        await vm.newStandalone(kind: .shell, folder: URL(fileURLWithPath: acme))

        XCTAssertEqual(runner.createdNames, [])
    }

    /// A placed, stopped row whose worktree directory is `gone` or present.
    private func placedRow(_ p: Int64, gone: Bool) async throws -> TerminalSession {
        if gone { try FileManager.default.removeItem(at: worktreeURL) }
        let folder = worktree
        return try await pool.write { db in
            try TerminalSessionQueries.create(db, .init(
                projectID: p, kind: .claude, title: "placed", folderPath: folder,
                agentSessionID: UUID().uuidString.lowercased(), worktreeBranch: "wt/session-2", worktreeBase: "abc"
            ))
        }
    }

    /// `placedRow` rewritten to a kind this build does not know (a newer
    /// version's agent), as the database would hold it. The check stays off
    /// on the pool's writer: the newer version's migration widened the
    /// `kind` CHECK, so the app's own updates of the row (`touch`) pass.
    private func unsupportedPlacedRow(_ p: Int64, gone: Bool) async throws -> TerminalSession {
        let row = try await placedRow(p, gone: gone)
        return try await pool.write { db in
            try db.execute(sql: "PRAGMA ignore_check_constraints = ON")
            try db.execute(sql: "UPDATE terminal_sessions SET kind = 'gemini' WHERE id = ?", arguments: [row.id])
            return try XCTUnwrap(TerminalSessionQueries.fetch(db, id: row.id))
        }
    }

    /// A7b: a stopped session of an unknown kind whose worktree is gone is
    /// refused before anything per-kind runs — no `worktree ensure` (whose
    /// missing `--agent` would install every agent's integration), no git
    /// status, no launch — and says it is not supported.
    func testResumeOfAnUnsupportedKindWithItsWorktreeGoneRestoresNothing() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let vm = await makeVM(runner)
        let row = try await unsupportedPlacedRow(p, gone: true)
        XCTAssertEqual(row.kind, .unsupported("gemini"))

        await vm.open(row)

        XCTAssertNil(vm.sessionActionErrors[p], "a refusal, not an error")
        XCTAssertTrue(runner.ensureCalls.isEmpty, "\(runner.calls)")
        XCTAssertTrue(runner.folderStatusCalls.isEmpty)
        XCTAssertFalse(FileManager.default.fileExists(atPath: worktree), "the checkout is not recreated")
        XCTAssertEqual(center.states[row.id], .unavailable(TerminalSession.Kind.unsupportedMessage("gemini")))
        XCTAssertTrue(launches.isEmpty)

        // Start fresh takes the same refusal.
        await vm.startFresh(row)
        XCTAssertTrue(runner.ensureCalls.isEmpty)
        XCTAssertEqual(center.states[row.id], .unavailable(TerminalSession.Kind.unsupportedMessage("gemini")))
        XCTAssertTrue(launches.isEmpty)
    }

    /// A7b: with its worktree present, the unknown kind reads no git status
    /// and no ledger either.
    func testResumeOfAnUnsupportedKindWithItsWorktreePresentChecksNothing() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let vm = await makeVM(runner)
        let row = try await unsupportedPlacedRow(p, gone: false)

        await vm.open(row)

        XCTAssertTrue(runner.folderStatusCalls.isEmpty, "\(runner.calls)")
        XCTAssertTrue(runner.ensureCalls.isEmpty)
        XCTAssertEqual(center.states[row.id], .unavailable(TerminalSession.Kind.unsupportedMessage("gemini")))
        XCTAssertTrue(launches.isEmpty)
    }

    func testResumeOfACleanedUpWorktreeReAddsIt() async throws {
        let p = try await workbench(setup: "make deps")
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let vm = await makeVM(runner)
        let row = try await placedRow(p, gone: true)
        // The CLI re-adds the directory.
        let url = worktreeURL
        runner.onEnsure = { try? FileManager.default.createDirectory(at: url, withIntermediateDirectories: true) }

        await vm.open(row)

        let call = try XCTUnwrap(runner.ensureCalls.first)
        XCTAssertEqual(call.firstIndex(of: "--path").map { call[$0 + 1] }, worktree)
        XCTAssertEqual(call.firstIndex(of: "--branch").map { call[$0 + 1] }, "wt/session-2")
        XCTAssertEqual(call.firstIndex(of: "--agent").map { call[$0 + 1] }, "claude", "always the row's own agent")
        let launch = try XCTUnwrap(launches.last)
        XCTAssertEqual(launch.currentDirectory, worktree)
        XCTAssertFalse(launch.environment.contains { $0.hasPrefix(TerminalLaunch.setupCommandEnv) }, "a resume never runs the setup command")
    }

    func testResumeWithTheBranchGoneIsUnavailable() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        runner.setEnsureReply(#"""
            {"workbench_id":1,"created":false,"path":"","cwd":"","branch":"","base":"","base_branch":"",
             "base_dirty":false,"included":[],"include_warnings":[],"refused":"unknown_branch"}
            """#)
        let vm = await makeVM(runner)
        let row = try await placedRow(p, gone: true)

        await vm.open(row)

        XCTAssertEqual(
            center.states[row.id],
            .unavailable("The worktree and its branch wt/session-2 were cleaned up — start a new session.")
        )
        XCTAssertTrue(launches.isEmpty)
    }

    func testResumeOfAnExistingWorktreeCallsNothing() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let vm = await makeVM(runner)
        let row = try await placedRow(p, gone: false)

        await vm.open(row)

        XCTAssertTrue(runner.ensureCalls.isEmpty)
        XCTAssertEqual(launches.last?.currentDirectory, worktree)
    }

    func testResumeThatCannotRestoreIsUnavailable() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        runner.setEnsureReply(#"""
            {"workbench_id":1,"created":false,"path":"","cwd":"","branch":"","base":"","base_branch":"",
             "base_dirty":false,"included":[],"include_warnings":[],"refused":"path_in_use","refused_detail":"busy"}
            """#)
        let vm = await makeVM(runner)
        let row = try await placedRow(p, gone: true)

        await vm.open(row)

        XCTAssertEqual(center.states[row.id], .unavailable("The worktree \(worktree) could not be restored: busy"))
        XCTAssertTrue(launches.isEmpty)
    }

    private static let refusedEnsure = #"""
        {"workbench_id":1,"created":false,"path":"","cwd":"","branch":"","base":"","base_branch":"",
         "base_dirty":false,"included":[],"include_warnings":[],"refused":"path_in_use","refused_detail":"busy"}
        """#

    /// A worktree refusal ends the open at once: while it still waits for the
    /// previous session's title, the next open launches.
    func testAnOpenWithoutItsWorktreeIsNotJoined() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        runner.setEnsureReply(Self.refusedEnsure)
        let vm = await makeVM(runner)
        center.transcriptExists = { _ in true }
        let previous = try await liveRow(p, folder: acme)
        center.focus(previous.id)
        let row = try await placedRow(p, gone: true)
        let title = PauseOnce()
        vm.titleService = { row in
            if row.id == previous.id { await title.pass() }
            return .init(title: "", written: false)
        }

        async let first: Void = vm.open(row)
        await title.reached()
        XCTAssertEqual(center.states[row.id], .unavailable("The worktree \(worktree) could not be restored: busy"))
        try FileManager.default.createDirectory(at: worktreeURL, withIntermediateDirectories: true)
        await vm.open(row)

        XCTAssertEqual(launches.filter { $0.currentDirectory == worktree }.count, 1)
        title.open()
        await first
        XCTAssertEqual(launches.filter { $0.currentDirectory == worktree }.count, 1)
        XCTAssertEqual(center.states[row.id], .running)
    }

    /// An open that joined the refused one is told on its page; one whose row
    /// was closed meanwhile leaves neither a line nor a state behind.
    func testAWorktreeRefusalReachesAJoinedOpenAndNoClosedRow() async throws {
        let p = try await workbench()
        for closed in [false, true] {
            let runner = PlacementRunner(workbenchID: p, worktree: worktree)
            runner.setEnsureReply(Self.refusedEnsure)
            let vm = await makeVM(runner)
            let row = try await placedRow(p, gone: FileManager.default.fileExists(atPath: worktree))
            let ensure = PauseOnce()
            runner.onEnsure = { await ensure.pass() }
            let turns = OpenTurns(center)

            async let first: Void = vm.open(row)
            await ensure.reached()
            if closed { await center.close(sessionID: row.id) } else { await vm.open(row) }
            ensure.open()
            await first

            let refusal = "The worktree \(worktree) could not be restored: busy"
            XCTAssertEqual(turns.taken.count, closed ? 1 : 2)
            XCTAssertEqual(vm.sessionActionErrors[p], closed ? nil : refusal)
            XCTAssertEqual(center.states[row.id], closed ? nil : .unavailable(refusal))
            XCTAssertTrue(launches.isEmpty)
        }
    }

    func testResumeWhenEnsureFindsTheDirectoryLaunches() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        runner.setEnsureReply(#"""
            {"workbench_id":1,"created":false,"path":"","cwd":"","branch":"","base":"","base_branch":"",
             "base_dirty":false,"included":[],"include_warnings":[]}
            """#)
        let url = worktreeURL
        runner.onEnsure = { try? FileManager.default.createDirectory(at: url, withIntermediateDirectories: true) }
        let vm = await makeVM(runner)
        let row = try await placedRow(p, gone: true)

        await vm.open(row)

        XCTAssertEqual(launches.last?.currentDirectory, worktree)
        XCTAssertNotEqual(center.states[row.id].map { if case .unavailable = $0 { true } else { false } }, true)
    }

    private static let otherBranchStatus = #"""
        {"workbench_id":1,"git_available":true,"git":true,"branch":"fix/onboarding","status_ok":true,
         "folder_scope":"worktree"}
        """#
    private static let detachedStatus = #"""
        {"workbench_id":1,"git_available":true,"git":true,"branch":"","detached":true,"status_ok":true,
         "folder_scope":"worktree"}
        """#

    /// A pair the state hooks record when a session's agent works in a
    /// worktree (`terminal_session_worktrees`, migration 00111).
    private func ledger(_ sessionID: Int64, root: String, branch: String) async throws {
        try await pool.write { db in
            try db.execute(
                sql: "INSERT INTO terminal_session_worktrees (session_id, root, branch, first_at) VALUES (?, ?, ?, ?)",
                arguments: [sessionID, root, branch, "2026-11-03T10:00:00Z"]
            )
        }
    }

    /// The top as the Go hooks store it: realpath(3), so /private/var.
    private var resolvedWorktree: String { CodeRootPolicy.symlinkResolvedPath(worktreeURL) }

    private func assertRefused(_ row: TerminalSession, now: String, file: StaticString = #filePath, line: UInt = #line) {
        XCTAssertEqual(
            center.states[row.id],
            .unavailable("The worktree at \(worktree) is now on \(now), not wt/session-2 — start a new session."),
            file: file, line: line
        )
        XCTAssertTrue(launches.isEmpty, "never a launch in another session's worktree", file: file, line: line)
    }

    private func assertLaunched(_ row: TerminalSession, file: StaticString = #filePath, line: UInt = #line) async throws {
        XCTAssertEqual(launches.last?.currentDirectory, worktree, file: file, line: line)
        XCTAssertNotEqual(
            center.states[row.id].map { if case .unavailable = $0 { true } else { false } }, true, file: file, line: line
        )
        let stored = try await pool.read { try TerminalSessionQueries.fetch($0, id: row.id) }
        XCTAssertEqual(stored?.worktreeBranch, "wt/session-2", "the row's branch stays: cleanup relies on it",
                       file: file, line: line)
    }

    func testResumeOnABranchTheSessionNeverUsedIsUnavailable() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        runner.setFolderStatusReply(Self.otherBranchStatus)
        let vm = await makeVM(runner)
        let row = try await placedRow(p, gone: false)
        try await ledger(row.id, root: resolvedWorktree, branch: "wt/session-2")

        await vm.open(row)

        let call = try XCTUnwrap(runner.folderStatusCalls.first)
        XCTAssertEqual(call.firstIndex(of: "--folder").map { call[$0 + 1] }, worktree)
        assertRefused(row, now: "fix/onboarding")
        XCTAssertTrue(runner.ensureCalls.isEmpty)
    }

    func testResumeOnABranchItsOwnAgentSwitchedToLaunches() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        // The agent ran `git checkout -b` inside its own worktree.
        runner.setFolderStatusReply(Self.otherBranchStatus)
        let vm = await makeVM(runner)
        let row = try await placedRow(p, gone: false)
        try await ledger(row.id, root: resolvedWorktree, branch: "fix/onboarding")

        await vm.open(row)

        try await assertLaunched(row)
    }

    func testResumeOnABranchAnotherSessionUsedThereIsUnavailable() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        runner.setFolderStatusReply(Self.otherBranchStatus)
        let vm = await makeVM(runner)
        let row = try await placedRow(p, gone: false)
        // Another session's agent (a Delete Only'd row's worktree, or one
        // made by hand at this path) worked here on that branch.
        let other = try await placedRow(p, gone: false)
        try await ledger(other.id, root: resolvedWorktree, branch: "fix/onboarding")

        await vm.open(row)

        assertRefused(row, now: "fix/onboarding")
    }

    func testResumeOnADetachedHeadItsOwnAgentMadeLaunches() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        runner.setFolderStatusReply(Self.detachedStatus)
        let vm = await makeVM(runner)
        let row = try await placedRow(p, gone: false)
        try await ledger(row.id, root: resolvedWorktree, branch: "")

        await vm.open(row)

        try await assertLaunched(row)
    }

    func testResumeOnADetachedHeadWithoutALedgerPairIsUnavailable() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        runner.setFolderStatusReply(Self.detachedStatus)
        let vm = await makeVM(runner)
        let row = try await placedRow(p, gone: false)
        try await ledger(row.id, root: resolvedWorktree, branch: "fix/onboarding")

        await vm.open(row)

        assertRefused(row, now: "a detached HEAD")
    }

    func testResumeOnAnUnnamedBranchNeverMatchesADetachedPair() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        runner.setFolderStatusReply(#"""
            {"workbench_id":1,"git_available":true,"git":true,"branch":"","status_ok":true,
             "folder_scope":"worktree"}
            """#)
        let vm = await makeVM(runner)
        let row = try await placedRow(p, gone: false)
        try await ledger(row.id, root: resolvedWorktree, branch: "")

        await vm.open(row)

        assertRefused(row, now: "an unnamed branch")
    }

    func testResumeMatchesALedgerRootStoredSymlinkResolved() async throws {
        XCTAssertNotEqual(worktree, resolvedWorktree, "the temporary folder sits behind a symlink (/var → /private/var)")
        try await assertLaunchesWithLedgerRoot(resolvedWorktree)
    }

    func testResumeMatchesALedgerRootStoredAsGiven() async throws {
        try await assertLaunchesWithLedgerRoot(worktree)
    }

    private func assertLaunchesWithLedgerRoot(_ root: String) async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        runner.setFolderStatusReply(Self.otherBranchStatus)
        let vm = await makeVM(runner)
        let row = try await placedRow(p, gone: false)
        try await ledger(row.id, root: root, branch: "fix/onboarding")

        await vm.open(row)

        try await assertLaunched(row)
    }

    func testResumeWhenEnsureFindsTheDirectoryOnAnUnusedBranchIsUnavailable() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        runner.setEnsureReply(#"""
            {"workbench_id":1,"created":false,"path":"","cwd":"","branch":"","base":"","base_branch":"",
             "base_dirty":false,"included":[],"include_warnings":[]}
            """#)
        runner.setFolderStatusReply(Self.otherBranchStatus)
        let url = worktreeURL
        runner.onEnsure = { try? FileManager.default.createDirectory(at: url, withIntermediateDirectories: true) }
        let vm = await makeVM(runner)
        let row = try await placedRow(p, gone: true)

        await vm.open(row)

        XCTAssertEqual(runner.ensureCalls.count, 1)
        assertRefused(row, now: "fix/onboarding")
    }

    func testResumeOfAWorktreeWhoseStatusFailsIsUnavailable() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        runner.setFolderStatusReply(#"""
            {"workbench_id":1,"git_available":true,"git":true,"branch":"wt/session-2","status_ok":false,
             "status_error":"index locked","folder_scope":"worktree"}
            """#)
        let vm = await makeVM(runner)
        let row = try await placedRow(p, gone: false)

        await vm.open(row)

        XCTAssertEqual(center.states[row.id], .unavailable("The worktree at \(worktree) could not be checked: index locked"))
        XCTAssertTrue(launches.isEmpty)
    }

    func testResumeOfAWorktreeOnItsOwnBranchLaunches() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let vm = await makeVM(runner)
        let row = try await placedRow(p, gone: false)

        await vm.open(row)

        XCTAssertEqual(runner.folderStatusCalls.count, 1)
        XCTAssertEqual(launches.last?.currentDirectory, worktree)
    }

    func testAPlacedFirstLaunchThatDoesNotRunGivesTheSetupCommand() async throws {
        let p = try await workbench(setup: " make deps ")
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let missing = root.appendingPathComponent("acme/.claude/worktrees/missing").path
        runner.setCreateReply(#"""
            {"workbench_id":1,"created":true,"path":"\#(missing)","cwd":"\#(missing)","branch":"wt/missing",
             "base":"abc"}
            """#)
        let vm = await makeVM(runner)
        try await liveRow(p, folder: acme)

        await vm.newSession(projectID: p)

        let row = try await firstStarted(p)
        XCTAssertEqual(row.worktreeBranch, "wt/missing")
        XCTAssertEqual(center.states[row.id], .unavailable("The folder \(missing) no longer exists."))
        XCTAssertFalse(launches.contains { $0.currentDirectory == missing })
        XCTAssertEqual(
            vm.startNotice[p], "The worktree setup command did not run — run it in the terminal: make deps"
        )
    }

    func testAFailedMoveNamesTheKeptWorktreeAndSetsNoNotice() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        runner.setCreateReply(#"""
            {"workbench_id":1,"created":true,"path":"\#(worktree)","cwd":"\#(worktree)","branch":"wt/session-2",
             "base":"abc","base_dirty":true}
            """#)
        let vm = await makeVM(runner)
        try await liveRow(p, folder: acme)
        try await pool.write { db in
            try db.execute(sql: """
                CREATE TRIGGER fail_placed BEFORE UPDATE OF worktree_branch ON terminal_sessions
                WHEN NEW.worktree_branch IS NOT NULL BEGIN SELECT RAISE(ABORT, 'boom'); END
                """)
        }

        await vm.newSession(projectID: p)

        let rows = try await started(p)
        XCTAssertTrue(rows.isEmpty, "the folder row that could not move is deleted")
        XCTAssertTrue(launches.isEmpty == false && launches.allSatisfy { $0.currentDirectory == acme },
                      "only the live row launched")
        let error = try XCTUnwrap(vm.sessionActionErrors[p])
        XCTAssertTrue(error.hasPrefix("Could not move the session into its worktree: "), error)
        XCTAssertTrue(error.hasSuffix(" — the worktree \(worktree) on wt/session-2 was kept."), error)
        XCTAssertNil(vm.startNotice[p], "the base_dirty line is for a row that exists")
    }

    /// The new row is on screen before its worktree exists (a create takes
    /// seconds): in the folder, "Starting…", placed in the layout.
    func testAPlacedSessionIsOnScreenBeforeItsWorktreeIsMade() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let vm = await makeVM(runner)
        try await liveRow(p, folder: acme)
        vm.selectedWorkbenchID = p
        let seen = SeenDuringCreate()
        let pool = try XCTUnwrap(pool)
        runner.onCreate = {
            let rows = (try? await pool.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: p) }) ?? []
            let row = rows.first { $0.title != "live" }
            if let id = row?.id {
                _ = try? await pool.write {
                    try $0.execute(sql: "UPDATE terminal_sessions SET created_at = '2000-01-01T00:00:00Z' WHERE id = ?",
                                   arguments: [id])
                }
            }
            await MainActor.run {
                seen.row = row
                seen.preparing = row.map { vm.preparingSessions.contains($0.id) } ?? false
                seen.onScreen = row.map { vm.layout(projectID: p).visiblePanes.contains(.session($0.id)) } ?? false
            }
        }

        await vm.newSession(projectID: p)

        let during = try XCTUnwrap(seen.row, "the row exists while the worktree is made")
        XCTAssertEqual(during.folderPath, acme)
        XCTAssertNil(during.worktreeBranch)
        XCTAssertTrue(seen.preparing)
        XCTAssertTrue(seen.onScreen)
        let row = try await firstStarted(p)
        XCTAssertEqual(row.id, during.id)
        XCTAssertEqual(row.folderPath, worktree)
        XCTAssertEqual(launches.last?.currentDirectory, worktree)
        XCTAssertFalse(vm.preparingSessions.contains(row.id))
        let created = try await pool.read {
            try String.fetchOne($0, sql: "SELECT created_at FROM terminal_sessions WHERE id = ?", arguments: [row.id])
        }
        XCTAssertNotEqual(created, "2000-01-01T00:00:00Z",
                          "the move dates the row after its worktree, so it owns it by record (PROJ-18)")
    }

    /// A later start's row, inserted but not placed yet, never pushes an
    /// earlier start into a worktree (only lower ids count); an earlier
    /// one still occupies the folder for a later start.
    func testOnlyEarlierStartingRowsOccupyTheFolder() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let vm = await makeVM(runner)
        let fetched = await vm.project(id: p)
        let project = try XCTUnwrap(fetched)
        let (earlier, later) = try await pool.write { db in
            let new = TerminalSessionQueries.NewSession(
                projectID: p, kind: .claude, title: "s", folderPath: project.folderPath, agentSessionID: UUID().uuidString.lowercased()
            )
            var other = new
            other.agentSessionID = UUID().uuidString.lowercased()
            return (try TerminalSessionQueries.create(db, new), try TerminalSessionQueries.create(db, other))
        }
        vm.startingRows = [earlier.id: earlier, later.id: later]

        let first = await vm.placementForNewSession(
            project: project, choice: .auto, targetID: nil, targetText: nil, agent: .claude, rowID: earlier.id
        )
        XCTAssertEqual(first.folderPath, acme, "the later start's row does not occupy the folder for the earlier one")
        XCTAssertEqual(runner.createdNames, [])

        let second = await vm.placementForNewSession(
            project: project, choice: .auto, targetID: nil, targetText: nil, agent: .claude, rowID: later.id
        )
        XCTAssertEqual(second.folderPath, worktree)
    }

    /// The new row, read while its worktree is made.
    private func preparingRow(_ p: Int64) async throws -> TerminalSession? {
        try await pool.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: p) }.first { $0.title != "live" }
    }

    /// A click on the "Starting…" row (or the phone's open) launches
    /// nothing in the folder: its start launches it in its worktree.
    func testOpeningAPreparingRowLeavesTheLaunchToItsStart() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let vm = await makeVM(runner)
        try await liveRow(p, folder: acme)
        runner.onCreate = { [weak self] in
            guard let row = try? await self?.preparingRow(p) else { return }
            await vm.open(row)
            await vm.startFresh(row)
        }

        await vm.newSession(projectID: p)

        XCTAssertEqual(launches.count, 2, "the live row's and the new row's one launch")
        XCTAssertEqual(launches.last?.currentDirectory, worktree)
        XCTAssertNil(vm.sessionActionErrors[p])
    }

    /// Deleted while its worktree is made: never launched, nothing reported.
    func testADeleteDuringPlacementNeverLaunches() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let vm = await makeVM(runner)
        try await liveRow(p, folder: acme)
        runner.onCreate = { [weak self] in
            guard let row = try? await self?.preparingRow(p) else { return }
            await vm.delete(row)
        }

        await vm.newSession(projectID: p)

        XCTAssertEqual(launches.count, 1, "only the live row ever launched")
        XCTAssertNil(vm.sessionActionErrors[p])
        XCTAssertNil(vm.startNotice[p])
    }

    func testAFailedInsertNamesItAndClearsTheNotice() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let vm = await makeVM(runner)
        vm.startNotice[p] = "Started in the folder: an earlier start"
        try await pool.write { db in
            try db.execute(sql: """
                CREATE TRIGGER fail_insert BEFORE INSERT ON terminal_sessions
                BEGIN SELECT RAISE(ABORT, 'boom'); END
                """)
        }

        await vm.newSession(projectID: p)

        let error = try XCTUnwrap(vm.sessionActionErrors[p])
        XCTAssertTrue(error.hasPrefix("Could not create a terminal session: "), error)
        XCTAssertNil(vm.startNotice[p])
        XCTAssertEqual(runner.createdNames, [])
    }

    // MARK: - Overlapping starts and the start notice (board #1190), Swift path

    /// Holds the first session list read (a start's read right after its
    /// row goes on screen, before its placement turn) until resumed.
    private func holdFirstSessionsRead(_ vm: WorkbenchesViewModel) -> () -> CheckedContinuation<Void, Never>? {
        var gate: CheckedContinuation<Void, Never>?
        var held = false
        let db = pool
        vm.readWorkbenchSessions = { projectID in
            if !held {
                held = true
                await withCheckedContinuation { gate = $0 }
            }
            return try await db?.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: projectID) } ?? []
        }
        return { gate }
    }

    func testASlowFallbackStartKeepsItsLineBesideALaterQuietStartOnTheSwiftPath() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        runner.setCreateReply(#"{"workbench_id":1,"created":false,"refused":"unborn","refused_detail":""}"#)
        let vm = await makeVM(runner)
        let gate = holdFirstSessionsRead(vm)
        let slow = Task { await vm.newSession(projectID: p, worktree: .worktree) }
        let deadline = Date().addingTimeInterval(5)
        while gate() == nil {
            guard Date() < deadline else { return XCTFail("the slow start never reached its list read") }
            await Task.yield()
        }

        await vm.newSession(projectID: p, worktree: .folder)
        XCTAssertNil(vm.startNotice[p])

        gate()?.resume()
        await slow.value
        let rows = try await started(p)
        XCTAssertEqual(rows.count, 2)
        XCTAssertEqual(vm.startNotice[p], "Started in the folder: unborn", "the fallback is never silent")
    }

    func testASlowQuietStartLeavesALaterFallbackLineOnTheSwiftPath() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        runner.setCreateReply(#"{"workbench_id":1,"created":false,"refused":"unborn","refused_detail":""}"#)
        let vm = await makeVM(runner)
        let gate = holdFirstSessionsRead(vm)
        let slow = Task { await vm.newSession(projectID: p, worktree: .folder) }
        let deadline = Date().addingTimeInterval(5)
        while gate() == nil {
            guard Date() < deadline else { return XCTFail("the slow start never reached its list read") }
            await Task.yield()
        }

        await vm.newSession(projectID: p, worktree: .worktree)
        XCTAssertEqual(vm.startNotice[p], "Started in the folder: unborn")

        gate()?.resume()
        await slow.value
        XCTAssertEqual(vm.startNotice[p], "Started in the folder: unborn", "a quiet slow start clears nothing")
    }

    /// Holds the first two session list reads (each start's read right after
    /// its row goes on screen) until resumed, in the order they were reached.
    private final class HeldReads {
        var gates: [CheckedContinuation<Void, Never>] = []
    }

    /// Two starts held before their placement turns, then let go in start
    /// order (the placement lock's usual order): the earlier one finishes
    /// first, then the latest.
    private func finishInStartOrder(
        _ vm: WorkbenchesViewModel,
        _ first: @escaping () async -> Void,
        _ second: @escaping () async -> Void,
        between: () async throws -> Void = {}
    ) async throws {
        let held = HeldReads()
        var pending = 2
        let db = pool
        vm.readWorkbenchSessions = { projectID in
            if pending > 0 {
                pending -= 1
                await withCheckedContinuation { held.gates.append($0) }
            }
            return try await db?.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: projectID) } ?? []
        }
        func reach(_ count: Int) async throws {
            let deadline = Date().addingTimeInterval(5)
            while held.gates.count < count {
                guard Date() < deadline else {
                    XCTFail("the starts never reached their list reads")
                    throw CancellationError()
                }
                await Task.yield()
            }
        }
        let earlier = Task { await first() }
        try await reach(1)
        let latest = Task { await second() }
        try await reach(2)
        held.gates[0].resume()
        await earlier.value
        try await between()
        held.gates[1].resume()
        await latest.value
    }

    func testASupersededFallbackLineSurvivesALatestQuietStartThatFinishesAfterItOnTheSwiftPath() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        runner.setCreateReply(#"{"workbench_id":1,"created":false,"refused":"unborn","refused_detail":""}"#)
        let vm = await makeVM(runner)

        try await finishInStartOrder(
            vm,
            { await vm.newSession(projectID: p, worktree: .worktree) },
            { await vm.newSession(projectID: p, worktree: .folder) }
        )

        let rows = try await started(p)
        XCTAssertEqual(rows.count, 2)
        XCTAssertEqual(vm.startNotice[p], "Started in the folder: unborn", "the fallback is never silent")
    }

    func testASupersededFallbackLineSurvivesALatestStartWhoseMoveFailedOnTheSwiftPath() async throws {
        let p = try await workbench()
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        runner.setCreateReply(#"{"workbench_id":1,"created":false,"refused":"unborn","refused_detail":""}"#)
        let vm = await makeVM(runner)
        let worktree = worktree

        try await finishInStartOrder(
            vm,
            { await vm.newSession(projectID: p, worktree: .worktree) },
            { await vm.newSession(projectID: p, worktree: .worktree) },
            between: {
                runner.setCreateReply(#"""
                    {"workbench_id":1,"created":true,"path":"\#(worktree)","cwd":"\#(worktree)","branch":"wt/session-2",
                     "base":"abc"}
                    """#)
                try await self.pool.write { db in
                    try db.execute(sql: """
                        CREATE TRIGGER fail_placed BEFORE UPDATE OF worktree_branch ON terminal_sessions
                        WHEN NEW.worktree_branch IS NOT NULL BEGIN SELECT RAISE(ABORT, 'boom'); END
                        """)
                }
            }
        )

        let error = try XCTUnwrap(vm.sessionActionErrors[p])
        XCTAssertTrue(error.hasPrefix("Could not move the session into its worktree: "), error)
        XCTAssertEqual(vm.startNotice[p], "Started in the folder: unborn")
    }

    func testALatestStartsPlaceNoticeAndItsSetupLineBothShow() async throws {
        let p = try await workbench(setup: "make deps")
        let runner = PlacementRunner(workbenchID: p, worktree: worktree)
        let missing = root.appendingPathComponent("acme/.claude/worktrees/missing").path
        runner.setCreateReply(#"""
            {"workbench_id":1,"created":true,"path":"\#(missing)","cwd":"\#(missing)","branch":"wt/missing",
             "base":"abc","base_dirty":true}
            """#)
        let vm = await makeVM(runner)
        try await liveRow(p, folder: acme)

        await vm.newSession(projectID: p)

        XCTAssertEqual(
            vm.startNotice[p],
            "The new worktree does not have the folder's uncommitted changes."
                + " The worktree setup command did not run — run it in the terminal: make deps"
        )
    }
}

@MainActor
private final class SeenDuringCreate: @unchecked Sendable {
    var row: TerminalSession?
    var preparing = false
    var onScreen = false
}
