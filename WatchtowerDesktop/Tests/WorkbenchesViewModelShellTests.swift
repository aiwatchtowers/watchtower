import GRDB
import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Spec 2026-11-27 (workbench shell session) through the view model: a plain
/// terminal started from a workbench is a `kind = shell` row of that
/// workbench, opened in a bench folder's root, never an agent's worktree
/// (#3653), recording the bench folder it starts in. Agent starts go through
/// Go's scripted runner (as NewSessionFolderStartTests); a shell is inserted
/// and launched by the app on a fake process.
@MainActor
final class WorkbenchesViewModelShellTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var defaults: UserDefaults!
    private var root: URL!
    private var processes: [FakeTerminalSession] = []
    private var transports: [FakeSessionHostTransport] = []
    private var center: TerminalCenter!
    private var runner: ScriptedSessionStartRunner!
    private var folderStatus: FolderStatusRunner!
    private var vm: WorkbenchesViewModel!
    private var projectID: Int64 = 0
    private var home: Int64 = 0
    private var site: Int64 = 0

    override func setUp() async throws {
        try await super.setUp()
        (pool, path) = try TestDatabase.createPool()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "WorkbenchesViewModelShellTests-\(UUID().uuidString)"))
        root = FileManager.default.temporaryDirectory.appendingPathComponent("wt shell \(UUID().uuidString)", isDirectory: true)
        for name in ["acme", "site"] {
            try FileManager.default.createDirectory(at: root.appendingPathComponent(name), withIntermediateDirectories: true)
        }
        processes = []
        transports = []
        center = TerminalCenter { [weak self] in
            let process = FakeTerminalSession(pid: 0)
            self?.processes.append(process)
            return process
        }
        center.shell = { "/bin/zsh" }
        let client = SessionHostClient(socketPath: "/tmp/wt-test.sock", cliPath: { nil }, makeTransport: { [weak self] _ in
            let transport = FakeSessionHostTransport()
            self?.transports.append(transport)
            return transport
        })
        let running = await client.ensureRunning()
        XCTAssertTrue(running)
        center.sessionHost = client
        let acme = root.appendingPathComponent("acme").path
        let sitePath = root.appendingPathComponent("site").path
        (projectID, home, site) = try await pool.write { db in
            let bench = try TestDatabase.insertWorkbench(db, name: "acme", folder: acme)
            let home = try XCTUnwrap(WorkbenchFolderQueries.homeFolderID(db, workbenchID: bench))
            try db.execute(sql: """
                INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
                VALUES (?, ?, 1, 'owner', 'site')
                """, arguments: [bench, sitePath])
            return (bench, home, db.lastInsertedRowID)
        }
        folderStatus = FolderStatusRunner(workbenchID: projectID)
        runner = ScriptedSessionStartRunner(pool: pool, base: folderStatus)
        vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: runner), defaults: defaults, terminalCenter: center)
        vm.now = { Date(timeIntervalSince1970: 1_760_000_000) }
        vm.goSessionStart = GoSessionStartWait(poll: .milliseconds(1), deadline: .seconds(5)) { [weak self] _ in
            guard let self, let id = runner.startedIDs.last else { return }
            if !control.listed.contains(where: { $0.row == id }) {
                control.listed.append(SessionHostSessionInfo(row: id, run: "run-\(id)", pid: 4242,
                                                             startedAtMs: 1_760_000_000_000, exited: false, code: nil))
            }
            await Task.yield()
        }
        await vm.loadBenchFolders(projectID: projectID)
        vm.selectedWorkbenchID = projectID
    }

    override func tearDown() async throws {
        for id in center.liveIDs { (center.process(for: id) as? HostedTerminalSession)?.detachFromHost() }
        try? FileManager.default.removeItem(at: root)
        TestDatabase.cleanup(path: path)
        try await super.tearDown()
    }

    private var control: FakeSessionHostTransport { transports[0] }
    private var acme: String { root.appendingPathComponent("acme").path }
    private var sitePath: String { root.appendingPathComponent("site").path }

    private func rows() async throws -> [TerminalSession] {
        let projectID = projectID
        return try await pool.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: projectID) }
            .sorted { $0.id < $1.id }
    }

    private func shells() async throws -> [TerminalSession] { try await rows().filter { $0.kind == .shell } }

    private func firstShell() async throws -> TerminalSession {
        let all = try await shells()
        return try XCTUnwrap(all.first)
    }

    private func show(_ sessionID: Int64) {
        var layout = WorkspaceLayout.default
        layout.primary = .session(sessionID)
        vm.setLayout(layout, projectID: projectID)
    }

    /// An agent row of the bench working in `folderPath`, on screen.
    private func contextSession(folderPath: String, folderID: Int64?) async throws -> TerminalSession {
        let projectID = projectID
        let row = try await pool.write { db in
            try TerminalSessionQueries.create(db, .init(
                projectID: projectID, kind: .claude, title: "agent", folderPath: folderPath,
                agentSessionID: UUID().uuidString.lowercased(), workbenchFolderID: folderID
            ))
        }
        await vm.loadSessions(projectID: projectID)
        show(row.id)
        return row
    }

    // 1
    func testNewShellOnAOneFolderBenchIsAShellRowOfTheWorkbenchShownOnThePage() async throws {
        await vm.newShell(projectID: projectID)

        let all = try await rows()
        XCTAssertEqual(all.count, 1)
        let shell = try XCTUnwrap(all.first)
        XCTAssertEqual(shell.kind, .shell)
        XCTAssertEqual(shell.projectID, projectID)
        XCTAssertNil(shell.agentSessionID)
        XCTAssertEqual(shell.title, "zsh — acme")
        XCTAssertEqual(shell.folderPath, acme)
        XCTAssertEqual(vm.layout(projectID: projectID).visiblePanes, [.session(shell.id)])
        XCTAssertTrue(vm.sessionState(shell).live)
        XCTAssertEqual(processes.flatMap(\.launches).map(\.args), [["-l"]], "the login shell alone")
        XCTAssertTrue(runner.startedIDs.isEmpty, "a shell is not started through Go")
    }

    // 2
    /// #3653: an agent's worktree is removed after its session, so a shell
    /// never starts in one: it would hold the worktree against the cleanup.
    func testAContextSessionInItsOwnWorktreeOpensTheShellInItsBenchFolderRoot() async throws {
        let worktree = root.appendingPathComponent("site/.claude/worktrees/export", isDirectory: true)
        try FileManager.default.createDirectory(at: worktree, withIntermediateDirectories: true)
        _ = try await contextSession(folderPath: worktree.path, folderID: site)

        await vm.newShell(projectID: projectID)

        let shell = try await firstShell()
        XCTAssertEqual(shell.folderPath, sitePath, "the bench folder's root, not the agent's worktree")
        XCTAssertEqual(shell.workbenchFolderID, site, "the context session's folder")
        XCTAssertEqual(shell.title, "zsh — site")
        XCTAssertEqual(processes.flatMap(\.launches).map(\.currentDirectory), [sitePath])
    }

    // 3
    func testAnInFolderEntryRecordsThatFolderAndTheNextAgentStartsThere() async throws {
        await vm.newShell(projectID: projectID, folder: .menu(folderID: site))

        let shell = try await firstShell()
        XCTAssertEqual(shell.workbenchFolderID, site)
        XCTAssertEqual(shell.folderPath, sitePath)
        XCTAssertEqual(shell.title, "zsh — site")

        show(shell.id)
        await vm.newSessionOnPage()
        let args = try XCTUnwrap(runner.invocations.last { $0.starts(with: ["workbench", "session", "start"]) })
        XCTAssertEqual(args.firstIndex(of: "--folder").map { args[$0 + 1] }, String(site),
                       "⌘T with the shell focused starts in its folder")
    }

    // 4
    func testFromHomeTheRowStoresTheHomeFolder() async throws {
        await vm.newShell(projectID: projectID, folder: .menu(folderID: home))

        let shell = try await firstShell()
        XCTAssertEqual(shell.workbenchFolderID, home, "filled by create")
        XCTAssertEqual(shell.folderPath, acme)
    }

    // 5
    func testNewShellInAPaneReplacesThatSlot() async throws {
        var layout = WorkspaceLayout.default
        layout.primary = .board
        layout.secondary = .files
        vm.setLayout(layout, projectID: projectID)

        await vm.newShell(inPane: .files, projectID: projectID, folder: nil)

        let shell = try await firstShell()
        XCTAssertEqual(vm.layout(projectID: projectID).visiblePanes, [.board, .session(shell.id)])
    }

    // 6
    func testAPolicyForbiddingClaudeStillStartsTheShell() async throws {
        vm.managedPolicy = { ManagedPolicy.normalize(["AllowedAIProviders": ["codex"]]) }

        await vm.newShell(projectID: projectID)

        let shell = try await firstShell()
        XCTAssertTrue(vm.sessionState(shell).live)
        XCTAssertNil(vm.sessionErrors[projectID])
    }

    // 7
    func testAFailingInsertSaysSoAndLeavesNoRow() async throws {
        try await pool.write { db in
            try db.execute(sql: """
                CREATE TEMP TRIGGER refuse_session_insert BEFORE INSERT ON terminal_sessions
                BEGIN SELECT RAISE(ABORT, 'insert refused'); END
                """)
        }
        await vm.newShell(projectID: projectID)
        try await pool.write { try $0.execute(sql: "DROP TRIGGER temp.refuse_session_insert") }

        let error = try XCTUnwrap(vm.sessionErrors[projectID])
        XCTAssertTrue(error.hasPrefix("Could not create a terminal session: "), error)
        let left = try await rows()
        XCTAssertTrue(left.isEmpty)
        XCTAssertTrue(processes.isEmpty)
    }

    // 8
    func testAContextSessionDeletedBeforeTheCallLeavesTheBenchRoot() async throws {
        let worktree = root.appendingPathComponent("acme/.claude/worktrees/export", isDirectory: true)
        try FileManager.default.createDirectory(at: worktree, withIntermediateDirectories: true)
        let context = try await contextSession(folderPath: worktree.path, folderID: nil)
        await vm.delete(context)

        await vm.newShell(projectID: projectID)

        let shell = try await firstShell()
        XCTAssertEqual(shell.folderPath, acme)
        XCTAssertEqual(shell.workbenchFolderID, home)
    }

    // 9
    func testAGoneBenchFolderRootCreatesTheRowAndRefusesTheLaunch() async throws {
        try FileManager.default.removeItem(atPath: sitePath)

        await vm.newShell(projectID: projectID, folder: .menu(folderID: site))

        let shell = try await firstShell()
        XCTAssertEqual(shell.folderPath, sitePath)
        XCTAssertEqual(center.states[shell.id], .unavailable("The folder \(sitePath) no longer exists."))
        XCTAssertFalse(vm.sessionState(shell).live)
        XCTAssertTrue(processes.isEmpty)
    }

    // 10
    func testAShellThatCannotLaunchStaysNotRunningWithTheLaunchError() async throws {
        center.makeProcess = { nil }

        await vm.newShell(projectID: projectID)

        let all = try await rows()
        XCTAssertEqual(all.map(\.kind), [.shell])
        let shell = try XCTUnwrap(all.first)
        XCTAssertEqual(center.states[shell.id], .unavailable(TerminalCenter.noSessionHostReason))
        XCTAssertFalse(vm.sessionState(shell).live)
    }

    // MARK: - The context session follows focus, shells included (rules 3–4)

    /// [agent in acme | shell in site] on screen, `focused` focused.
    private func agentBesideSiteShell() async throws -> (agent: TerminalSession, shell: TerminalSession) {
        let agent = try await contextSession(folderPath: acme, folderID: nil)
        await vm.newShell(projectID: projectID, folder: .menu(folderID: site))
        let shell = try await firstShell()
        split(agent.id, shell.id)
        return (agent, shell)
    }

    private func split(_ first: Int64, _ second: Int64) {
        var layout = WorkspaceLayout.default
        layout.primary = .session(first)
        layout.secondary = .session(second)
        vm.setLayout(layout, projectID: projectID)
    }

    private func lastStartFolder() throws -> String? {
        let args = try XCTUnwrap(runner.invocations.last { $0.starts(with: ["workbench", "session", "start"]) })
        return args.firstIndex(of: "--folder").map { args[$0 + 1] }
    }

    func testAFocusedShellBesideAnAgentIsTheContextOfNewTerminal() async throws {
        let (_, shell) = try await agentBesideSiteShell()
        center.focus(shell.id)

        await vm.newShell(projectID: projectID)

        let started = try await shells()
        XCTAssertEqual(started.count, 2)
        let second = try XCTUnwrap(started.last)
        XCTAssertEqual(second.folderPath, sitePath, "the focused shell's folder, not the agent's")
        XCTAssertEqual(second.workbenchFolderID, site)
    }

    func testAFocusedShellBesideAnAgentIsTheContextOfNewSession() async throws {
        let (_, shell) = try await agentBesideSiteShell()
        center.focus(shell.id)

        await vm.newSessionOnPage()

        XCTAssertEqual(try lastStartFolder(), String(site), "⌘T with the shell focused starts in its folder")
    }

    func testAFocusedAgentBesideAShellStaysTheContext() async throws {
        let (agent, _) = try await agentBesideSiteShell()
        center.focus(agent.id)

        await vm.newShell(projectID: projectID)
        let afterAgent = try await shells()
        let second = try XCTUnwrap(afterAgent.last)
        XCTAssertEqual(second.folderPath, acme)
        XCTAssertEqual(second.workbenchFolderID, home)

        split(agent.id, second.id)
        center.focus(agent.id)
        await vm.newSessionOnPage()
        XCTAssertNil(try lastStartFolder(), "home sends no --folder")
    }

    /// [agent's Workchat | shell]: the shell clicked, then the Workchat —
    /// ⇧⌘T and ⌘T start in the agent's bench folder, not in the shell's.
    func testAWorkchatFocusedAfterAShellIsTheContext() async throws {
        let (agent, shell) = try await agentBesideSiteShell()
        var layout = WorkspaceLayout.default
        layout.primary = .sessionChat(agent.id)
        layout.secondary = .session(shell.id)
        vm.setLayout(layout, projectID: projectID)
        center.focus(shell.id)
        vm.workchatFocused(sessionID: agent.id)

        XCTAssertEqual(vm.contextSession(projectID: projectID)?.id, agent.id)
        await vm.newShell(projectID: projectID)
        let started = try await shells()
        let second = try XCTUnwrap(started.last)
        XCTAssertEqual(second.folderPath, acme, "the agent's folder, not the shell's")
        XCTAssertEqual(second.workbenchFolderID, home)

        vm.setLayout(layout, projectID: projectID)
        vm.workchatFocused(sessionID: agent.id)
        await vm.newSessionOnPage()
        XCTAssertNil(try lastStartFolder(), "home sends no --folder")
    }

    func testOfTwoShellsTheFocusedSecondIsTheContext() async throws {
        await vm.newShell(projectID: projectID, folder: .menu(folderID: home))
        await vm.newShell(projectID: projectID, folder: .menu(folderID: site))
        let pair = try await shells()
        XCTAssertEqual(pair.map(\.folderPath), [acme, sitePath])
        split(pair[0].id, pair[1].id)
        center.focus(pair[1].id)

        await vm.newShell(projectID: projectID)

        let all = try await shells()
        let third = try XCTUnwrap(all.last)
        XCTAssertEqual(third.folderPath, sitePath, "the focused second shell, not the first on screen")
        XCTAssertEqual(third.workbenchFolderID, site)
    }

    // MARK: - The shell's place (board #1189)

    /// Answers `workbench git status --folder F` as Go does for a linked
    /// worktree under `.claude/worktrees/`; every other call reads empty,
    /// as with no base runner.
    final class FolderStatusRunner: CLIRunnerProtocol, @unchecked Sendable {
        private let lock = NSLock()
        private var folders: [String] = []
        let workbenchID: Int64

        init(workbenchID: Int64) { self.workbenchID = workbenchID }

        /// The folders `--folder` reads asked for, in order.
        var folderReads: [String] { lock.withLock { folders } }

        /// Runs when `integrate status` is read (a group's Work on it reads
        /// it before its start begins).
        var onStatus: (@Sendable () async -> Void)?

        func run(args: [String]) async throws -> Data {
            if args.starts(with: ["integrate", "status"]) { await onStatus?() }
            guard let folder = args.firstIndex(of: "--folder").map({ args[$0 + 1] }) else { return Data() }
            lock.withLock { folders.append(folder) }
            let worktree = folder.contains("/.claude/worktrees/")
            let name = worktree ? (folder as NSString).lastPathComponent : ""
            return Data(#"""
                {"workbench_id":\#(workbenchID),"git":true,"branch":"wt/\#(name)","status_ok":true,
                 "folder_requested":"\#(folder)","folder_scope":"\#(worktree ? "worktree" : "main")",
                 "folder_root":"\#(worktree ? folder : "")","worktree_name":"\#(name)"}
                """#.utf8)
        }
    }

    /// The page follows the workbench's places (its git watch does), with
    /// the workbench listed for ⌘-click.
    private func followPlaces() async {
        _ = await vm.reload()
        vm.selectedWorkbenchID = projectID
        await vm.sessionPlaces.followWorkbench(projectID, folder: acme).value
    }

    /// A shell row whose start folder is a worktree (one opened there before
    /// #3653) still reads that worktree as its place.
    func testAShellRowInAWorktreeIsPlacedThereForCodeNavigation() async throws {
        let worktree = root.appendingPathComponent("acme/.claude/worktrees/export", isDirectory: true)
        try FileManager.default.createDirectory(at: worktree, withIntermediateDirectories: true)
        await followPlaces()
        let projectID = projectID
        let shell = try await pool.write { db in
            try TerminalSessionQueries.create(db, .init(
                projectID: projectID, kind: .shell, title: "zsh — export", folderPath: worktree.path, agentSessionID: nil
            ))
        }
        await vm.loadSessions(projectID: projectID)

        vm.sessionPlaces.cwdsMayHaveChanged()
        await vm.sessionPlaces.readsSettled()

        guard case let .worktree(name, placeRoot, _) = vm.sessionPlaces.currentPlace(sessionID: shell.id) else {
            return XCTFail("the shell has the worktree's place, got \(vm.sessionPlaces.currentPlace(sessionID: shell.id))")
        }
        XCTAssertEqual(name, "export")
        XCTAssertEqual(placeRoot.path, worktree.path)
        XCTAssertFalse(vm.sessionPlaces.isPlaceStale(sessionID: shell.id))
        XCTAssertEqual(vm.terminalLinkFolder(workbenchID: projectID, sessionID: shell.id), worktree.path,
                       "⌘-clicked paths resolve in the worktree, not the main checkout")
        let project = try XCTUnwrap(vm.summaries.first { $0.id == projectID }?.project)
        XCTAssertFalse(vm.codeRoot(sessionID: shell.id, project: project).isMain)
        XCTAssertEqual(folderStatus.folderReads, [worktree.path])
    }

    func testAShellInTheBenchFolderStaysOnTheMainCheckout() async throws {
        await followPlaces()

        await vm.newShell(projectID: projectID, folder: .menu(folderID: home))
        await vm.sessionPlaces.readsSettled()

        let shell = try await firstShell()
        XCTAssertEqual(shell.folderPath, acme)
        XCTAssertEqual(vm.sessionPlaces.currentPlace(sessionID: shell.id), .main)
        XCTAssertFalse(vm.sessionPlaces.isPlaceStale(sessionID: shell.id))
        XCTAssertEqual(vm.terminalLinkFolder(workbenchID: projectID, sessionID: shell.id), acme)
        XCTAssertEqual(folderStatus.folderReads, [], "the bench folder itself needs no git read")
    }

    func testAShellWhoseContextWorktreeIsGoneKeepsNoStalePlace() async throws {
        let gone = root.appendingPathComponent("acme/.claude/worktrees/export", isDirectory: true)
        _ = try await contextSession(folderPath: gone.path, folderID: nil)
        await followPlaces()

        await vm.newShell(projectID: projectID)
        await vm.sessionPlaces.readsSettled()

        let shell = try await firstShell()
        XCTAssertEqual(shell.folderPath, acme, "the bench root")
        XCTAssertEqual(vm.sessionPlaces.currentPlace(sessionID: shell.id), .main, "not the gone worktree's place")
        XCTAssertFalse(vm.sessionPlaces.isPlaceStale(sessionID: shell.id))
        XCTAssertEqual(vm.terminalLinkFolder(workbenchID: projectID, sessionID: shell.id), acme)
        XCTAssertEqual(folderStatus.folderReads, [])
    }

    /// ⇧⌘T beside a session whose folder left the bench: home, with the
    /// notice ⌘T gives.
    func testAContextSessionWhoseFolderLeftTheBenchOpensInHomeAndSaysSo() async throws {
        _ = try await contextSession(folderPath: sitePath, folderID: site)
        try await removeSite()

        await vm.newShell(projectID: projectID)

        let shell = try await firstShell()
        XCTAssertEqual(shell.folderPath, acme)
        XCTAssertEqual(shell.workbenchFolderID, home)
        XCTAssertEqual(vm.startNotice[projectID],
                       SessionStartPlacementPresentation.folderLeftTheBench(home: "acme", folder: "site"))
    }

    // MARK: - Start notices

    private func removeSite() async throws {
        let site = site
        try await pool.write { db in
            try db.execute(sql: "UPDATE workbench_folders SET removed_at = '2026-11-27T10:00:00Z' WHERE id = ?",
                           arguments: [site])
        }
        await vm.loadBenchFolders(projectID: projectID)
    }

    func testAShellInAFolderThatLeftTheBenchOpensInHomeAndSaysSo() async throws {
        try await removeSite()

        await vm.newShell(projectID: projectID, folder: .menu(folderID: site))

        let shell = try await firstShell()
        XCTAssertEqual(shell.folderPath, acme)
        XCTAssertEqual(vm.startNotice[projectID],
                       SessionStartPlacementPresentation.folderLeftTheBench(home: "acme", folder: "site"))
    }

    func testANewShellClearsAnEarlierAgentStartsNotice() async throws {
        try await removeSite()
        await vm.newSessionOnPage(folder: .menu(folderID: site))
        XCTAssertNotNil(vm.startNotice[projectID], "the agent start left its notice")

        await vm.newShell(projectID: projectID, folder: .menu(folderID: home))

        XCTAssertNil(vm.startNotice[projectID])
    }

    // MARK: - Overlapping starts and the start notice (board #1190)

    /// Holds the next `count` session list reads — the last await of a
    /// shell start and the first of a Go start before each writes its notice
    /// — until the test resumes them, in the order they were reached.
    private final class HeldReads {
        var pending = 0
        var gates: [CheckedContinuation<Void, Never>] = []
    }

    private func holdSessionReads(_ count: Int) throws -> HeldReads {
        let held = HeldReads()
        held.pending = count
        let db = try XCTUnwrap(pool)
        vm.readWorkbenchSessions = { projectID in
            if held.pending > 0 {
                held.pending -= 1
                await withCheckedContinuation { held.gates.append($0) }
            }
            return try await db.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: projectID) }
        }
        return held
    }

    private func yieldUntil(_ condition: () -> Bool, file: StaticString = #filePath, line: UInt = #line) async throws {
        let deadline = Date().addingTimeInterval(5)
        while !condition() {
            guard Date() < deadline else {
                XCTFail("condition not met within 5 s", file: file, line: line)
                throw CancellationError()
            }
            await Task.yield()
        }
    }

    /// Go's wait lists every started row (not only the last, as `setUp`'s
    /// does: an earlier start finishes after a later one here), and puts
    /// `notices` on the rows Go starts, in start order, as Go's finish does.
    private func goListsEveryStart(notices: [String?]) throws {
        let runner = try XCTUnwrap(runner)
        let pool = try XCTUnwrap(pool)
        var written: Set<Int64> = []
        vm.goSessionStart = GoSessionStartWait(poll: .milliseconds(1), deadline: .seconds(5)) { [weak self] _ in
            guard let self else { return }
            for (index, id) in runner.startedIDs.enumerated() {
                if index < notices.count, let notice = notices[index], !written.contains(id) {
                    written.insert(id)
                    try? await pool.write { db in
                        try db.execute(sql: "UPDATE terminal_sessions SET start_notice = ? WHERE id = ?",
                                       arguments: [notice, id])
                    }
                }
                if !control.listed.contains(where: { $0.row == id }) {
                    control.listed.append(SessionHostSessionInfo(row: id, run: "run-\(id)", pid: 4242,
                                                                 startedAtMs: 1_760_000_000_000, exited: false, code: nil))
                }
            }
            await Task.yield()
        }
    }

    private var leftTheBench: String { SessionStartPlacementPresentation.folderLeftTheBench(home: "acme", folder: "site") }

    func testASlowShellStartLeavesALaterStartsNotice() async throws {
        try await removeSite()
        let held = try holdSessionReads(1)
        let slow = Task { await self.vm.newShell(projectID: self.projectID, folder: .menu(folderID: self.home)) }
        try await yieldUntil { held.gates.count == 1 }

        await vm.newShell(projectID: projectID, folder: .menu(folderID: site))
        XCTAssertEqual(vm.startNotice[projectID], leftTheBench)

        held.gates[0].resume()
        await slow.value
        let opened = try await shells()
        XCTAssertEqual(opened.count, 2, "the slow start still opened its shell")
        XCTAssertEqual(vm.startNotice[projectID], leftTheBench, "the later start's notice stays")
    }

    func testOfTwoOverlappingShellStartsTheLaterOnesNoticeShows() async throws {
        try await removeSite()
        let held = try holdSessionReads(2)
        let first = Task { await self.vm.newShell(projectID: self.projectID, folder: .menu(folderID: self.home)) }
        try await yieldUntil { held.gates.count == 1 }
        let second = Task { await self.vm.newShell(projectID: self.projectID, folder: .menu(folderID: self.site)) }
        try await yieldUntil { held.gates.count == 2 }

        held.gates[0].resume()
        await first.value
        held.gates[1].resume()
        await second.value

        XCTAssertEqual(vm.startNotice[projectID], leftTheBench)
    }

    func testASlowAgentStartAddsItsLineAfterALaterStartsNotice() async throws {
        try goListsEveryStart(notices: ["Started in the folder: the first start", "Started in the folder: the second start"])
        let held = try holdSessionReads(1)
        let slow = Task { await self.vm.newSession(projectID: self.projectID, agent: .claude) }
        try await yieldUntil { held.gates.count == 1 }

        await vm.newSession(projectID: projectID, agent: .claude)
        XCTAssertEqual(vm.startNotice[projectID], "Started in the folder: the second start")

        held.gates[0].resume()
        await slow.value
        XCTAssertEqual(runner.startedIDs.count, 2)
        XCTAssertEqual(vm.startNotice[projectID],
                       "Started in the folder: the second start Started in the folder: the first start",
                       "the later start's notice stays, the slow start's line is added, never replaces it")
    }

    func testASlowAgentStartInAFolderThatLeftTheBenchStillSaysSoBesideALaterQuietShell() async throws {
        try await removeSite()
        try goListsEveryStart(notices: [])
        let held = try holdSessionReads(1)
        let slow = Task { await self.vm.newSession(projectID: self.projectID, agent: .claude, folder: .menu(folderID: self.site)) }
        try await yieldUntil { held.gates.count == 1 }

        await vm.newShell(projectID: projectID, folder: .menu(folderID: home))
        XCTAssertNil(vm.startNotice[projectID])

        held.gates[0].resume()
        await slow.value
        XCTAssertEqual(vm.startNotice[projectID], leftTheBench,
                       "the session started in home, not in site: never silently, even when a later start began")
    }

    func testASlowFallbackStartKeepsItsLineBesideALaterQuietStart() async throws {
        try goListsEveryStart(notices: ["Started in the folder: the first start", nil])
        let held = try holdSessionReads(1)
        let slow = Task { await self.vm.newSession(projectID: self.projectID, agent: .claude) }
        try await yieldUntil { held.gates.count == 1 }

        await vm.newSession(projectID: projectID, agent: .claude)
        XCTAssertNil(vm.startNotice[projectID])

        held.gates[0].resume()
        await slow.value
        XCTAssertEqual(vm.startNotice[projectID], "Started in the folder: the first start")
    }

    func testASlowQuietStartLeavesALaterStartsNotice() async throws {
        try goListsEveryStart(notices: [nil, "Started in the folder: the second start"])
        let held = try holdSessionReads(1)
        let slow = Task { await self.vm.newSession(projectID: self.projectID, agent: .claude) }
        try await yieldUntil { held.gates.count == 1 }

        await vm.newSession(projectID: projectID, agent: .claude)
        XCTAssertEqual(vm.startNotice[projectID], "Started in the folder: the second start")

        held.gates[0].resume()
        await slow.value
        XCTAssertEqual(vm.startNotice[projectID], "Started in the folder: the second start", "a quiet slow start clears nothing")
    }

    func testAnAutomationStartThatBecameLatestKeepsTheOwnersFallbackLine() async throws {
        try await removeSite()
        try goListsEveryStart(notices: [])
        let held = try holdSessionReads(1)
        let owners = Task { await self.vm.newSession(projectID: self.projectID, agent: .claude, folder: .menu(folderID: self.site)) }
        try await yieldUntil { held.gates.count == 1 }

        let projectID = projectID
        let run = try await pool.write { db in
            let automation = try TestDatabase.insertAutomation(db)
            return try TestDatabase.insertAutomationRun(db, automationID: automation)
        }
        _ = try await vm.startAutomationSession(PendingSessionRequest(
            stepID: 1, runID: run, automationID: 3, projectID: projectID, automationName: "Sweep", prompt: "sweep",
            title: "Nightly sweep", agent: .claude
        ))
        XCTAssertNil(vm.startNotice[projectID])

        held.gates[0].resume()
        await owners.value
        XCTAssertEqual(vm.startNotice[projectID], leftTheBench, "an automation start that finished first keeps the owner's later fallback line")
    }

    func testASupersededStartsLineAlreadyShownIsNotRepeated() async throws {
        try await removeSite()
        let held = try holdSessionReads(1)
        let slow = Task { await self.vm.newShell(projectID: self.projectID, folder: .menu(folderID: self.site)) }
        try await yieldUntil { held.gates.count == 1 }

        await vm.newShell(projectID: projectID, folder: .menu(folderID: site))
        held.gates[0].resume()
        await slow.value

        XCTAssertEqual(vm.startNotice[projectID], leftTheBench)
    }

    /// Two starts of the workbench: the earlier (superseded) one's ticket and the later (latest) one's.
    private func twoStarts() -> (superseded: Int, latest: Int) {
        let superseded = vm.beginStart(projectID: projectID, ticket: vm.beginSwitch(projectID: projectID))
        let latest = vm.beginStart(projectID: projectID, ticket: vm.beginSwitch(projectID: projectID))
        return (superseded, latest)
    }

    func testASupersededLineInsideALongerShownLineIsStillAdded() {
        let starts = twoStarts()
        vm.setStartNotice("Started in the folder: unborn repository.", projectID: projectID, start: starts.latest)

        vm.setStartNotice("Started in the folder: unborn", projectID: projectID, start: starts.superseded)

        XCTAssertEqual(vm.startNotice[projectID],
                       "Started in the folder: unborn repository. Started in the folder: unborn",
                       "only a whole line already shown is left out")
    }

    func testASupersededCompositeNoticeAddsOnlyItsLinesNotShown() {
        let starts = twoStarts()
        vm.setStartNotice(leftTheBench, projectID: projectID, start: starts.latest)

        vm.setStartNotice(leftTheBench, "Started in the folder: unborn", projectID: projectID, start: starts.superseded)

        XCTAssertEqual(vm.startNotice[projectID], "\(leftTheBench) Started in the folder: unborn")
    }

    func testOfTwoOverlappingAgentStartsFinishingInStartOrderBothLinesShow() async throws {
        try goListsEveryStart(notices: ["Started in the folder: the first start", "Started in the folder: the second start"])
        let held = try holdSessionReads(2)
        let first = Task { await self.vm.newSession(projectID: self.projectID, agent: .claude) }
        try await yieldUntil { held.gates.count == 1 }
        let second = Task { await self.vm.newSession(projectID: self.projectID, agent: .claude) }
        try await yieldUntil { held.gates.count == 2 }

        held.gates[0].resume()
        await first.value
        held.gates[1].resume()
        await second.value

        XCTAssertEqual(vm.startNotice[projectID],
                       "Started in the folder: the first start Started in the folder: the second start",
                       "the latest start replaces only what was shown when it began, the earlier start's line stays")
    }

    // MARK: Starts finishing in start order (the placement lock's usual order)

    /// Starts the two held starts in order, then lets them finish in that
    /// order: the earlier (superseded) one first, then the latest.
    private func finishInStartOrder(_ first: @escaping () async -> Void, _ second: @escaping () async -> Void) async throws {
        let held = try holdSessionReads(2)
        let earlier = Task { await first() }
        try await yieldUntil { held.gates.count == 1 }
        let latest = Task { await second() }
        try await yieldUntil { held.gates.count == 2 }
        held.gates[0].resume()
        await earlier.value
        held.gates[1].resume()
        await latest.value
    }

    func testASupersededFallbackLineSurvivesALatestQuietStartThatFinishesAfterIt() async throws {
        try goListsEveryStart(notices: ["Started in the folder: the first start", nil])

        try await finishInStartOrder(
            { await self.vm.newSession(projectID: self.projectID, agent: .claude) },
            { await self.vm.newSession(projectID: self.projectID, agent: .claude) }
        )

        XCTAssertEqual(runner.startedIDs.count, 2)
        XCTAssertEqual(vm.startNotice[projectID], "Started in the folder: the first start",
                       "the fallback is never silent: a quiet latest start clears only what was shown when it began")
    }

    func testASupersededAgentLineSurvivesALatestQuietShellThatFinishesAfterIt() async throws {
        try await removeSite()
        try goListsEveryStart(notices: [])

        try await finishInStartOrder(
            { await self.vm.newSession(projectID: self.projectID, agent: .claude, folder: .menu(folderID: self.site)) },
            { await self.vm.newShell(projectID: self.projectID, folder: .menu(folderID: self.home)) }
        )

        let opened = try await shells()
        XCTAssertEqual(opened.count, 1)
        XCTAssertEqual(vm.startNotice[projectID], leftTheBench)
    }

    func testASupersededLineSurvivesALatestStartWhoseMoveFailed() async throws {
        let runner = try XCTUnwrap(runner)
        let pool = try XCTUnwrap(pool)
        let sentence = GoSessionStartContract.moveFailedPrefix + "boom — the worktree /tmp/acme/.claude/worktrees/session-2"
            + " on wt/session-2 was kept."
        var written: Set<Int64> = []
        vm.goSessionStart = GoSessionStartWait(poll: .milliseconds(1), deadline: .seconds(5)) { [weak self] _ in
            guard let self else { return }
            for (index, id) in runner.startedIDs.enumerated() where !written.contains(id) {
                written.insert(id)
                if index == 0 {
                    try? await pool.write { db in
                        try db.execute(sql: "UPDATE terminal_sessions SET start_notice = ? WHERE id = ?",
                                       arguments: ["Started in the folder: the first start", id])
                    }
                    control.listed.append(SessionHostSessionInfo(row: id, run: "run-\(id)", pid: 4242,
                                                                 startedAtMs: 1_760_000_000_000, exited: false, code: nil))
                } else {
                    try? await pool.write { db in
                        try db.execute(sql: """
                            UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = '2026-11-01T10:00:00Z',
                                agent_failed_at = '2026-11-01T10:00:00Z', agent_error = ?, start_notice = ? WHERE id = ?
                            """, arguments: [String(sentence.prefix(60)), sentence, id])
                    }
                }
            }
            await Task.yield()
        }

        try await finishInStartOrder(
            { await self.vm.newSession(projectID: self.projectID, agent: .claude) },
            { await self.vm.newSession(projectID: self.projectID, agent: .claude) }
        )

        XCTAssertEqual(vm.sessionErrors[projectID], sentence, "the failed move is reported")
        XCTAssertEqual(vm.startNotice[projectID], "Started in the folder: the first start")
    }

    /// v1 limit, kept: a latest start clears the lines shown when it began,
    /// so a quiet start that began after another start finished clears it.
    func testAQuietStartThatBeganAfterAnotherFinishedClearsItsLine() async throws {
        try goListsEveryStart(notices: ["Started in the folder: the first start", nil])
        await vm.newSession(projectID: projectID, agent: .claude)
        XCTAssertEqual(vm.startNotice[projectID], "Started in the folder: the first start")

        await vm.newSession(projectID: projectID, agent: .claude)

        XCTAssertNil(vm.startNotice[projectID])
    }

    func testARefusedStartLeavesTheStartInFlightTheLatest() async throws {
        try goListsEveryStart(notices: ["Started in the folder: the first start", nil])
        await vm.newSession(projectID: projectID, agent: .claude)
        XCTAssertEqual(vm.startNotice[projectID], "Started in the folder: the first start")
        let held = try holdSessionReads(1)
        let inFlight = Task { await self.vm.newSession(projectID: self.projectID, agent: .claude) }
        try await yieldUntil { held.gates.count == 1 }

        vm.managedPolicy = { ManagedPolicy.normalize(["AllowedAIProviders": ["claude"]]) }
        await vm.newSession(projectID: projectID, agent: .codex)
        XCTAssertNotNil(vm.sessionErrors[projectID], "the codex start was refused")

        held.gates[0].resume()
        await inFlight.value
        XCTAssertNil(vm.startNotice[projectID], "the start in flight is still the latest: its quiet finish clears the notice")
    }

    func testADismissedNoticeShowsASupersededStartsLaterLine() async throws {
        try goListsEveryStart(notices: ["Started in the folder: the first start", "Started in the folder: the second start"])
        let held = try holdSessionReads(1)
        let slow = Task { await self.vm.newSession(projectID: self.projectID, agent: .claude) }
        try await yieldUntil { held.gates.count == 1 }
        await vm.newSession(projectID: projectID, agent: .claude)
        XCTAssertEqual(vm.startNotice[projectID], "Started in the folder: the second start")

        vm.startNotice[projectID] = nil // the panel's dismiss
        held.gates[0].resume()
        await slow.value

        XCTAssertEqual(vm.startNotice[projectID], "Started in the folder: the first start")
    }

    /// Holds whoever waits on it until opened.
    private final class Gate: @unchecked Sendable {
        private let lock = NSLock()
        private var waiting: CheckedContinuation<Void, Never>?
        var reached: Bool { lock.withLock { waiting != nil } }
        func wait() async { await withCheckedContinuation { gate in lock.withLock { waiting = gate } } }
        func open() { lock.withLock { waiting }?.resume() }
    }

    /// A later start suspended between its ticket and its begin (a group's
    /// Work on it reads the workbench status first): a line an earlier start
    /// shows in that gap was not shown when the later start was asked for,
    /// so its quiet finish keeps it.
    func testALineShownBetweenALaterStartsTicketAndItsBeginStays() async throws {
        try goListsEveryStart(notices: ["Started in the folder: the first start", nil])
        let group = try await pool.write { [projectID] db -> Int64 in
            let group = try TestDatabase.insertWorkbenchTarget(db, projectID: projectID, text: "Group")
            _ = try TestDatabase.insertWorkbenchTarget(db, projectID: projectID, text: "Leaf", parentID: group)
            return group
        }
        let held = try holdSessionReads(1)
        let earlier = Task { await self.vm.newSession(projectID: self.projectID, agent: .claude) }
        try await yieldUntil { held.gates.count == 1 }
        let gate = Gate()
        folderStatus.onStatus = { await gate.wait() }
        let later = Task { await self.vm.workOn(targetID: group, targetText: "Group", projectID: self.projectID) }
        try await yieldUntil { gate.reached }

        held.gates[0].resume()
        await earlier.value
        XCTAssertEqual(vm.startNotice[projectID], "Started in the folder: the first start")
        gate.open()
        await later.value

        XCTAssertEqual(runner.startedIDs.count, 2)
        XCTAssertEqual(vm.startNotice[projectID], "Started in the folder: the first start",
                       "the later start was asked for before the line showed: its quiet finish keeps it")
    }

    func testTwoIdenticalSetupLinesShowOnce() {
        let starts = twoStarts()
        let setup = "The worktree setup command did not run — run it in the terminal: make deps"
        vm.setStartNotice(setup, projectID: projectID, start: starts.superseded, appending: true)

        vm.setStartNotice(setup, projectID: projectID, start: starts.latest, appending: true)

        XCTAssertEqual(vm.startNotice[projectID], setup)
    }

    func testASingleAgentStartStillSetsItsNotice() async throws {
        try goListsEveryStart(notices: ["Started in the folder: the only start"])
        await vm.newSession(projectID: projectID, agent: .claude)
        XCTAssertEqual(vm.startNotice[projectID], "Started in the folder: the only start")
    }

    // MARK: - Rules 5 and 7 on a workbench shell row

    func testRestartAfterExitRelaunchesALoginShellInTheSameFolder() async throws {
        await vm.newShell(projectID: projectID, folder: .menu(folderID: site))
        let shell = try await firstShell()
        let first = try XCTUnwrap(processes.first)
        first.onExit?(0)
        XCTAssertFalse(vm.sessionState(shell).live)

        await vm.open(shell)

        let launches = processes.flatMap(\.launches)
        XCTAssertEqual(launches.count, 2)
        XCTAssertEqual(launches.last?.args, ["-l"], "a login shell, no agent")
        XCTAssertEqual(launches.last?.currentDirectory, sitePath)
        XCTAssertTrue(runner.startedIDs.isEmpty, "never started through Go")
    }

    func testAHostRestartRelaunchesAWorkbenchShellAsAShell() async throws {
        let projectID = projectID
        let site = site
        let sitePath = sitePath
        let shell = try await pool.write { db in
            try TerminalSessionQueries.create(db, .init(
                projectID: projectID, kind: .shell, title: "zsh — site", folderPath: sitePath,
                agentSessionID: nil, workbenchFolderID: site
            ))
        }
        await vm.loadSessions(projectID: projectID)

        let outcome = await vm.relaunchAfterHostRestart(rowID: shell.id)

        XCTAssertEqual(outcome, .launched)
        let launch = try XCTUnwrap(processes.flatMap(\.launches).last)
        XCTAssertEqual(launch.args, ["-l"])
        XCTAssertEqual(launch.currentDirectory, sitePath)
        XCTAssertTrue(runner.startedIDs.isEmpty)
    }

    func testAWorkbenchShellIsNeverOfferedForAnAITitle() async throws {
        var asked: [Int64] = []
        vm.titleService = { row in
            asked.append(row.id)
            return .init(title: "", written: false)
        }
        await vm.newShell(projectID: projectID)
        let shell = try await firstShell()
        XCTAssertTrue(vm.sessionState(shell).live)

        await vm.refreshTitles()

        XCTAssertEqual(asked, [], "a shell is named mechanically")
    }

    func testDeletingAWorkbenchShellRemovesTheRow() async throws {
        vm.deleteSleep = { _ in }
        let streamer = RepliedCleanupStreamer(replies: [.success(AutoCleanupFixture.nothing)])
        let cleanup = SessionCleanupCenter(runner: nil, streamer: streamer)
        cleanup.liveSessionIDs = { [center] in center?.liveIDs ?? [] }
        vm.sessionCleanup = cleanup
        await vm.newShell(projectID: projectID)
        let shell = try await firstShell()

        await vm.delete(shell)
        await vm.deleteCommitTask?.value
        await vm.autoCleanupIdle()

        let left = try await rows()
        XCTAssertTrue(left.isEmpty, "the row is gone")
        XCTAssertNil(vm.notFullyCleaned[shell.id], "not Not fully cleaned")
        XCTAssertNil(vm.sessionErrors[projectID])
        streamer.finishAll()
    }

    func testNewShellOnPageStartsInTheSelectedWorkbench() async throws {
        await vm.newShellOnPage()
        var started = try await shells()
        XCTAssertEqual(started.count, 1)

        vm.selectedWorkbenchID = nil
        await vm.newShellOnPage()
        started = try await shells()
        XCTAssertEqual(started.count, 1, "no workbench on the page: nothing starts")
    }

    // MARK: - Menus and ⇧⌘T (Task 3)

    /// The New session menu's entries in menu order, submenus flattened in
    /// place; `shells` collects what each New Terminal passes.
    private func menuTitles(shells: @escaping (NewSessionFolder.Context?) -> Void = { _ in }) throws -> [String] {
        try menuItems(shells: shells).inspect().findAll(ViewType.Button.self).map { try $0.labelView().text().string() }
    }

    private func menuItems(shells: @escaping (NewSessionFolder.Context?) -> Void) -> NewSessionMenuItems {
        NewSessionMenuItems(vm: vm, projectID: projectID, start: { _, _, _ in }, startShell: shells)
    }

    private var agentTitles: [String] {
        let choices = AgentChoicePresentation.newSessionAgentChoices(policy: vm.managedPolicy()) {
            vm.agentAvailable($0, projectID: projectID)
        }
        return choices.map(\.title)
    }

    func testOneFolderMenuListsNewTerminalAfterTheAgentsAndNotInThePlacementSubmenus() async throws {
        let site = site
        try await pool.write { db in
            try db.execute(sql: "UPDATE workbench_folders SET removed_at = '2026-11-27T10:00:00Z' WHERE id = ?",
                           arguments: [site])
        }
        await vm.loadBenchFolders(projectID: projectID)
        XCTAssertEqual(vm.newSessionMenu(projectID: projectID)?.otherFolders, [], "a one-folder bench")
        let agents = agentTitles
        XCTAssertFalse(agents.isEmpty)

        XCTAssertEqual(try menuTitles(), agents + ["New Terminal"] + agents + agents,
                       "agents, New Terminal, then In This Folder / In Its Own Worktree with agents only")
        let placements = try menuItems { _ in }
            .inspect()
            .findAll(ViewType.Menu.self)
            .map { try $0.labelView().text().string() }
        XCTAssertEqual(placements, ["In This Folder", "In Its Own Worktree"])

        var started: [NewSessionFolder.Context?] = []
        try menuItems { started.append($0) }.inspect().find(button: "New Terminal").tap()
        XCTAssertEqual(started.count, 1)
        XCTAssertNil(try XCTUnwrap(started.first), "the top entry: the page's context")
    }

    func testTwoFolderMenuEndsEachInFolderSubmenuWithNewTerminal() throws {
        let agents = agentTitles
        XCTAssertEqual(
            try menuTitles(),
            agents + ["New Terminal"] + agents + ["New Terminal"] + agents + agents + agents + agents,
            "top; in site; In This Folder › acme, site; In Its Own Worktree › acme, site"
        )

        var started: [NewSessionFolder.Context?] = []
        let inSite = try menuItems { started.append($0) }.inspect()
            .find(ViewType.Menu.self) { try $0.labelView().text().string() == "in site" }
        XCTAssertEqual(try inSite.findAll(ViewType.Button.self).map { try $0.labelView().text().string() },
                       agents + ["New Terminal"])
        try inSite.find(button: "New Terminal").tap()
        guard started.count == 1, case .menu(let folderID)? = started[0] else {
            return XCTFail("one start in site, got \(started)")
        }
        XCTAssertEqual(folderID, site)
    }

    func testNewTerminalCommandIsEnabledExactlyWhenNewSessionIs() async throws {
        XCTAssertFalse(WorkbenchCommands.sessionKeysEnabled(nil), "no workbench tab: both off")
        let menu = WorkbenchMenuContext(vm: vm) {}
        vm.selectedWorkbenchID = nil
        XCTAssertFalse(WorkbenchCommands.sessionKeysEnabled(menu))
        XCTAssertEqual(WorkbenchCommands.sessionKeysEnabled(menu), menu.canUseSessionKeys)

        _ = await vm.reload()
        vm.selectedWorkbenchID = projectID
        XCTAssertTrue(WorkbenchCommands.sessionKeysEnabled(menu), "a workbench page: both on")
        XCTAssertFalse(WorkbenchCommands.sessionKeysEnabled(WorkbenchMenuContext(vm: vm, paletteOpen: true) {}))
    }

    /// The strip's Watchman control and the goal-reached card's "New goal…" go by the session's kind.
    func testOnlyASessionOfAKindWatchmanTakesIsOffered() async throws {
        let saved = AgentRegistry.shared.snapshot
        defer { AgentRegistry.shared.replace(saved) }
        let opencode = TerminalSession.Kind(rawValue: "opencode")
        XCTAssertTrue(opencode.canBeHandedToWatchman, "as shipped")
        let projectID = projectID
        let folder = acme
        for (kind, offered) in [(TerminalSession.Kind.claude, true), (.codex, true), (opencode, true), (.shell, false)] {
            let row = try await pool.write { db in
                try TerminalSessionQueries.create(db, .init(
                    projectID: projectID, kind: kind, title: "row", folderPath: folder, agentSessionID: UUID().uuidString.lowercased()))
            }
            XCTAssertFalse(vm.offersWatchman(row.id, projectID: projectID), "not listed yet")
            await vm.loadSessions(projectID: projectID)
            XCTAssertEqual(vm.offersWatchman(row.id, projectID: projectID), offered, kind.rawValue)
            guard kind == opencode else { continue }
            AgentRegistry.shared.replace(.bundled(unguarded: "opencode"))
            XCTAssertFalse(vm.offersWatchman(row.id, projectID: projectID), "an agent nothing checks")
            XCTAssertTrue(TerminalSession.Kind.claude.canBeHandedToWatchman, "the others stay")
            AgentRegistry.shared.replace(saved)
        }
    }

    func testNewTerminalCommandStartsOneShellOnTheWorkbenchPage() async throws {
        let menu = WorkbenchMenuContext(vm: vm) {}
        await WorkbenchCommands.newTerminal(menu)
        let started = try await shells()
        XCTAssertEqual(started.map(\.projectID), [projectID])

        vm.selectedWorkbenchID = nil
        await WorkbenchCommands.newTerminal(menu)
        let after = try await shells()
        XCTAssertEqual(after.count, 1, "no page: nothing starts")
    }
}
