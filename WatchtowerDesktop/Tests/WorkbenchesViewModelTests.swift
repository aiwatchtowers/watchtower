import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

@MainActor
final class WorkbenchesViewModelTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var defaults: UserDefaults!

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "WorkbenchesViewModelTests-\(UUID().uuidString)"))
    }

    override func tearDown() {
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    private func makeVM(_ runner: any CLIRunnerProtocol = FakeCLIRunner()) -> WorkbenchesViewModel {
        WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: runner), defaults: defaults)
    }

    private func createdJSON(_ id: Int64) -> Data {
        Data(#"{"id":\#(id),"folder":"/tmp/acme","name":"acme"}"#.utf8)
    }

    func testReloadBuildsSummariesAndTheBadgeCountsUnreadAgentComments() async throws {
        let p = try await pool.write { d -> Int64 in
            let p = try TestDatabase.insertWorkbench(d)
            let t = try TestDatabase.insertWorkbenchTarget(d, projectID: p)
            _ = try TestDatabase.insertWorkbenchComment(d, projectID: p, targetID: t)
            _ = try TestDatabase.insertWorkbenchComment(d, projectID: p, targetID: t, readAt: "seen")
            return p
        }
        let vm = makeVM()
        await vm.reload()
        XCTAssertEqual(vm.summaries.map(\.id), [p])
        XCTAssertEqual(vm.badgeCount, 1, "one unread agent comment; a read one does not count")
    }

    /// The header menu's "Archive Closed Targets After" (board #301): a write
    /// reloads the summaries (the menu's checkmark); a refused one says why
    /// for that workbench only and keeps the value.
    func testSetArchiveAfterDaysWritesReloadsAndReportsARefusal() async throws {
        let p = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let vm = makeVM()
        await vm.reload()
        XCTAssertEqual(vm.summaries.first?.project.archiveAfterDays, 14)

        await vm.setArchiveAfterDays(30, projectID: p)
        XCTAssertEqual(vm.summaries.first?.project.archiveAfterDays, 30)
        XCTAssertNil(vm.archiveSettingErrors[p])

        await vm.setArchiveAfterDays(400, projectID: p)
        XCTAssertNotNil(vm.archiveSettingErrors[p], "the CHECK refuses it")
        let stored = try await pool.read { try WorkbenchQueries.fetch($0, id: p)?.archiveAfterDays }
        XCTAssertEqual(stored, 30)

        await vm.setArchiveAfterDays(0, projectID: p)
        XCTAssertNil(vm.archiveSettingErrors[p], "the next write clears the error")
        XCTAssertEqual(vm.summaries.first?.project.archiveAfterDays, 0)
    }

    /// "Archive Closed Targets Now" / "Undo Archive Now" (board #415): each
    /// write reloads the summaries (the menu shows Undo while the stamp is
    /// set); a failed one says why for that workbench and skips the reload.
    func testArchiveNowAndUndoWriteTheStampReloadAndReportAFailure() async throws {
        let p = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let vm = makeVM()
        await vm.reload()
        XCTAssertNil(vm.summaries.first?.project.archivedThrough)

        await vm.archiveClosedTargetsNow(projectID: p)
        XCTAssertNil(vm.archiveSettingErrors[p])
        let stored = try await pool.read { try WorkbenchQueries.fetch($0, id: p)?.archivedThrough }
        XCTAssertNotNil(stored)
        XCTAssertEqual(vm.summaries.first?.project.archivedThrough, stored, "reloaded")

        await vm.undoArchiveNow(projectID: p)
        XCTAssertNil(vm.archiveSettingErrors[p])
        XCTAssertNil(vm.summaries.first?.project.archivedThrough)

        _ = try await pool.write { try TestDatabase.insertWorkbench($0, name: "beta", folder: "/tmp/beta") }
        await vm.archiveClosedTargetsNow(projectID: 999)
        XCTAssertEqual(vm.archiveSettingErrors[999]?.hasPrefix("Could not archive closed targets: "), true)
        XCTAssertNil(vm.archiveSettingErrors[p], "only that workbench")
        XCTAssertEqual(vm.summaries.count, 1, "a failed write skips the reload")
        await vm.undoArchiveNow(projectID: 999)
        XCTAssertEqual(vm.archiveSettingErrors[999]?.hasPrefix("Could not undo Archive Now: "), true)
        XCTAssertEqual(vm.summaries.count, 1)

        await vm.archiveClosedTargetsNow(projectID: p)
        XCTAssertEqual(vm.summaries.count, 2, "the next good write reloads")
    }

    /// Spec 2026-10-03 Part 8: the badge is open asks plus unread agent
    /// target comments, summed over the workbenches.
    func testTheBadgeCountsOpenAsksPlusUnreadAgentComments() async throws {
        let (p, other) = try await pool.write { d -> (Int64, Int64) in
            let p = try TestDatabase.insertWorkbench(d)
            let t = try TestDatabase.insertWorkbenchTarget(d, projectID: p)
            _ = try TestDatabase.insertWorkbenchComment(d, projectID: p, targetID: t)
            _ = try TestDatabase.insertOwnerAsk(d, projectID: p)
            _ = try TestDatabase.insertOwnerAsk(d, projectID: p, title: "Check the build")
            for status in ["answered", "delivered", "withdrawn"] {
                _ = try TestDatabase.insertOwnerAsk(d, projectID: p, status: status, answer: status == "withdrawn" ? "" : "{}")
            }
            let other = try TestDatabase.insertWorkbench(d, name: "beta", folder: "/tmp/beta")
            _ = try TestDatabase.insertOwnerAsk(d, projectID: other)
            return (p, other)
        }
        let vm = makeVM()
        await vm.reload()
        let summaries = Dictionary(uniqueKeysWithValues: vm.summaries.map { ($0.id, $0) })
        XCTAssertEqual(summaries[p].map(vm.badgeCount(for:)), 3, "two open asks and one unread comment; closed asks never count")
        XCTAssertEqual(summaries[other].map(vm.badgeCount(for:)), 1)
        XCTAssertEqual(vm.badgeCount, 4)
    }

    /// An ask whose session row was deleted (`session_id` set to NULL by the
    /// foreign key) is still open: it still counts.
    func testAnOpenAskWhoseSessionWasDeletedStillCounts() async throws {
        try await pool.write { d in
            let p = try TestDatabase.insertWorkbench(d)
            let s = try TerminalSessionQueries.create(d, .init(projectID: p, kind: .shell, title: "s", folderPath: "/tmp/acme")).id
            try TestDatabase.insertOwnerAsk(d, projectID: p, sessionID: s)
            try TerminalSessionQueries.delete(d, id: s)
            let orphaned = try Int.fetchOne(d, sql: "SELECT COUNT(*) FROM owner_asks WHERE session_id IS NULL")
            XCTAssertEqual(orphaned, 1, "the delete nulls the ask's session")
        }
        let vm = makeVM()
        await vm.reload()
        XCTAssertEqual(vm.badgeCount, 1)
    }

    /// The notification center's poll reloads the list, so an ask the agent
    /// files from another process lights the badge without a navigation, and
    /// the owner's answer clears it.
    func testRefreshOnPollPicksUpAnAskAndItsAnswer() async throws {
        let p = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let vm = makeVM()
        await vm.reload()
        XCTAssertEqual(vm.badgeCount, 0)

        let ask = try await pool.write { try TestDatabase.insertOwnerAsk($0, projectID: p) }
        await vm.refreshOnPoll()
        XCTAssertEqual(vm.badgeCount, 1)

        try await pool.write { try OwnerAskQueries.answer($0, askID: ask, projectID: p, with: OwnerAskAnswer()) }
        await vm.refreshOnPoll()
        XCTAssertEqual(vm.badgeCount, 0)
    }

    func testCreateRunsCreateThenInstallSelectsTheProjectAndAnnouncesIt() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let runner = ScriptedCLIRunner(results: [
            .success(createdJSON(id)),
            .success(Data("installed".utf8)),
            .success(Data(#"{"skill":"unchanged","hook":true,"mcp":true}"#.utf8))
        ])
        let vm = makeVM(runner)
        var announced: [Int64] = []
        vm.onWorkbenchCreated = { project, installed in if installed { announced.append(project.id) } }

        await vm.createWorkbench(folder: URL(fileURLWithPath: "/tmp/acme"))

        XCTAssertEqual(runner.invocations.map { Array($0.prefix(2)) }, [
            ["workbench", "create"], ["integrate", "claude-code"], ["integrate", "status"]
        ])
        XCTAssertEqual(vm.selectedWorkbenchID, id)
        guard case .session = vm.layout.primary else { return XCTFail("the setup session goes on screen") }
        XCTAssertEqual(announced, [id])
        XCTAssertNil(vm.errorMessage)
        XCTAssertEqual(vm.installStatus[id]?.needsRepair, false)
        XCTAssertFalse(vm.isCreating)
    }

    func testInstallFailureKeepsTheProjectAndPointsAtRepair() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let runner = ScriptedCLIRunner(results: [
            .success(createdJSON(id)),
            .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "claude not found")),
            .success(Data(#"{"skill":"missing","hook":false,"mcp":false}"#.utf8))
        ])
        let vm = makeVM(runner)
        var announced: [(Int64, Bool)] = []
        vm.onWorkbenchCreated = { announced.append(($0.id, $1)) }
        await vm.createWorkbench(folder: URL(fileURLWithPath: "/tmp/acme"))
        XCTAssertEqual(vm.selectedWorkbenchID, id)
        XCTAssertTrue(vm.installErrors[id]?.contains("Repair") == true)
        XCTAssertTrue(vm.installErrors[id]?.contains("claude not found") == true, "the install error is shown")
        XCTAssertNil(vm.errorMessage, "the note belongs to its project, not the list-wide line")
        XCTAssertEqual(vm.installStatus[id]?.needsRepair, true)
        XCTAssertEqual(announced.map(\.0), [id], "the baseline is still seeded")
        XCTAssertEqual(announced.map(\.1), [false], "no first-run terminal after a failed install")
    }

    /// A symlink leading outside the folder fails Repair too: the note shows
    /// the CLI's fix instead of pointing at Repair.
    func testInstallRefusedOverAnOutsideLinkShowsTheCLIFixNotRepair() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let stderr = "/tmp/acme/.claude/skills links to /tmp/elsewhere, outside the workbench folder: replace the link "
            + "with a regular directory, or point it at one inside the folder (symlink leads outside the workbench folder)"
        let runner = ScriptedCLIRunner(results: [
            .success(createdJSON(id)),
            .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: stderr)),
            .success(Data(#"{"skill":"missing","hook":false,"mcp":false}"#.utf8))
        ])
        let vm = makeVM(runner)
        await vm.createWorkbench(folder: URL(fileURLWithPath: "/tmp/acme"))
        let note = try XCTUnwrap(vm.installErrors[id])
        XCTAssertFalse(note.contains("Repair"), note)
        XCTAssertTrue(note.contains("replace the link with a regular directory"), note)
    }

    func testCreateInstallNoteForASymlinkedSkillFileSkipsRepair() {
        let note = WorkbenchesViewModel.createInstallNote(
            "/tmp/acme/.claude/skills/watchtower-workbench/SKILL.md is a symlink; not writing through it "
                + "(remove the link and run the install again)")
        XCTAssertFalse(note.contains("Repair"))
        XCTAssertTrue(note.contains("remove the link"))
        XCTAssertTrue(WorkbenchesViewModel.createInstallNote("claude not found").contains("use Repair"))
    }

    func testCreateFailureShowsTheCLIErrorAndAnnouncesNothing() async {
        let runner = FakeCLIRunner(error: CLIRunnerError.nonZeroExit(code: 1, stderr: "/tmp/acme: not a directory"))
        let vm = makeVM(runner)
        var announced = false
        vm.onWorkbenchCreated = { _, _ in announced = true }
        await vm.createWorkbench(folder: URL(fileURLWithPath: "/tmp/acme"))
        XCTAssertTrue(vm.errorMessage?.contains("not a directory") == true)
        XCTAssertNil(vm.selectedWorkbenchID)
        XCTAssertFalse(announced)
    }

    /// Open Folder… on a folder a workbench is already bound to (board #778)
    /// opens that workbench — any spelling of it, APFS being case-insensitive
    /// — and runs no `workbench create`, which would refuse it.
    func testOpenFolderOnABoundFolderOpensItsWorkbenchWithoutCreating() async throws {
        let (acme, beta) = try await pool.write { d in
            (try TestDatabase.insertWorkbench(d), try TestDatabase.insertWorkbench(d, name: "beta", folder: "/tmp/beta"))
        }
        let runner = FakeCLIRunner()
        let vm = makeVM(runner)
        vm.drill(into: acme)
        vm.panelVisible = false

        let outcome = await vm.openFolder(URL(fileURLWithPath: "/tmp/Beta"))

        XCTAssertEqual(outcome, .opened)
        XCTAssertTrue(runner.invocations.isEmpty, "\(runner.invocations)")
        XCTAssertEqual(vm.selectedWorkbenchID, beta)
        XCTAssertEqual(vm.drilledWorkbenchID, beta)
        XCTAssertFalse(vm.panelVisible, "opening a bound workbench leaves the hidden panel hidden")
        XCTAssertNil(vm.errorMessage)
    }

    /// The bound-folder match (board #778): any case, a trailing slash, and
    /// `/private` on either side (Go keeps it, Foundation strips it) — but
    /// the exact folder only, never a parent, child or sibling prefix.
    func testWorkbenchIDBoundToMatchesTheFolderOnly() async throws {
        let (tmp, priv) = try await pool.write { d in
            (try TestDatabase.insertWorkbench(d, name: "acme", folder: "/tmp/acme"),
             try TestDatabase.insertWorkbench(d, name: "beta", folder: "/private/tmp/beta"))
        }
        let vm = makeVM()
        await vm.reload()
        let cases: [(String, Int64?)] = [
            ("/tmp/acme", tmp), ("/tmp/ACME", tmp), ("/tmp/acme/", tmp), ("/private/tmp/acme", tmp),
            ("/tmp/beta", priv), ("/private/tmp/Beta/", priv),
            ("/tmp/acme2", nil), ("/tmp/acme/sub", nil), ("/tmp", nil), ("/private/tmp", nil), ("/tmp/beta2", nil)
        ]
        for (path, want) in cases {
            XCTAssertEqual(vm.workbenchID(boundTo: URL(fileURLWithPath: path)), want, path)
        }
    }

    /// The location warning is decided after the reload (board #778): a
    /// bound folder under ~/Documents opens without it; an unbound one asks
    /// and creates nothing until `createFromOpenedFolder`.
    func testOpenFolderWarnsOnlyForANewWorkbenchInASensitiveLocation() async throws {
        let home = "/Users/owner"
        let bound = try await pool.write {
            try TestDatabase.insertWorkbench($0, name: "notes", folder: "\(home)/Documents/notes")
        }
        let runner = FakeCLIRunner()
        let vm = makeVM(runner)

        let opened = await vm.openFolder(URL(fileURLWithPath: "\(home)/Documents/notes"), home: home)
        XCTAssertEqual(opened, .opened)
        XCTAssertEqual(vm.selectedWorkbenchID, bound)

        let asked = await vm.openFolder(URL(fileURLWithPath: "\(home)/Documents/other"), home: home)
        XCTAssertEqual(asked, .confirmLocation("~/Documents"))
        XCTAssertTrue(runner.invocations.isEmpty, "nothing is created before the owner confirms: \(runner.invocations)")
    }

    /// A folder bound between the list read and the create (another window,
    /// the CLI): the CLI's refusal opens that workbench instead of an error.
    func testCreateRefusedAsAlreadyBoundOpensTheBoundWorkbench() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let runner = FakeCLIRunner(error: CLIRunnerError.nonZeroExit(
            code: 1, stderr: "Error: /private/tmp/acme: folder is already bound to a workbench"))
        let vm = makeVM(runner)

        await vm.createWorkbench(folder: URL(fileURLWithPath: "/tmp/acme"))

        XCTAssertEqual(runner.invocations.map { Array($0.prefix(2)) }, [["workbench", "create"]])
        XCTAssertEqual(vm.selectedWorkbenchID, id)
        XCTAssertNil(vm.errorMessage)
        XCTAssertFalse(vm.isCreating)
    }

    /// A failed reload stops Open Folder…: neither a switch nor a create,
    /// and the list comes on screen with the reload's error.
    func testOpenFolderStopsWhenTheReloadFails() async throws {
        let acme = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let runner = FakeCLIRunner()
        let vm = makeVM(runner)
        await vm.reload()
        vm.drill(into: acme)
        vm.panelVisible = false
        try await pool.write { try $0.execute(sql: "ALTER TABLE projects RENAME TO projects_hidden") }

        let outcome = await vm.openFolder(URL(fileURLWithPath: "/tmp/gamma"))

        XCTAssertEqual(outcome, .stopped)
        XCTAssertTrue(runner.invocations.isEmpty, "\(runner.invocations)")
        XCTAssertTrue(vm.errorMessage?.contains("Could not load workbenches") == true, vm.errorMessage ?? "nil")
        XCTAssertTrue(vm.panelVisible)
        XCTAssertNil(vm.drilledWorkbenchID, "the list, with the error, is on screen")
        try await pool.write { try $0.execute(sql: "ALTER TABLE projects_hidden RENAME TO projects") }
    }

    /// Open Folder… on any other folder creates the workbench, bringing the
    /// list (and with it the create's progress and errors) on screen first.
    func testOpenFolderOnANewFolderShowsTheListAndCreates() async throws {
        let acme = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let runner = FakeCLIRunner(error: CLIRunnerError.nonZeroExit(code: 1, stderr: "no such folder"))
        let vm = makeVM(runner)
        vm.drill(into: acme)
        vm.panelVisible = false

        let outcome = await vm.openFolder(URL(fileURLWithPath: "/tmp/gamma"), home: "/Users/owner")

        XCTAssertEqual(outcome, .created)
        XCTAssertEqual(runner.invocations.first.map { Array($0.prefix(2)) }, ["workbench", "create"])
        XCTAssertTrue(runner.invocations.first?.contains("/tmp/gamma") == true, "\(runner.invocations)")
        XCTAssertTrue(vm.panelVisible)
        XCTAssertNil(vm.drilledWorkbenchID, "the list is on screen")
        XCTAssertTrue(vm.errorMessage?.contains("no such folder") == true)
    }

    func testRepairRunsIntegrateAndRefreshesTheStatus() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let runner = FakeCLIRunner(stdout: Data(#"{"skill":"unchanged","hook":true,"mcp":true}"#.utf8))
        let vm = makeVM(runner)
        await vm.repairInstall(projectID: id)
        XCTAssertEqual(runner.invocations, [
            ["integrate", "claude-code", "--workbench", String(id)],
            ["integrate", "status", "--workbench", String(id), "--json"]
        ])
        XCTAssertEqual(vm.installStatus[id]?.needsRepair, false)
    }

    /// Switching projects cancels the page's `.task(id:)` status read while
    /// the CLI still runs: the cancellation is not an error, and the last
    /// known status stays.
    func testCancelledStatusReadKeepsTheStatusAndReportsNothing() async throws {
        let runner = FakeCLIRunner(stdout: Data(#"{"skill":"unchanged","hook":true,"mcp":true}"#.utf8))
        let vm = makeVM(runner)
        await vm.refreshInstallStatus(projectID: 1)
        XCTAssertNotNil(vm.installStatus[1])

        runner.blockUntilCancelled = true
        let read = Task { await vm.refreshInstallStatus(projectID: 1) }
        read.cancel()
        await read.value

        XCTAssertEqual(vm.installStatus[1]?.needsRepair, false, "the previous status is kept")
        XCTAssertNil(vm.installErrors[1])
        XCTAssertNil(vm.errorMessage)
    }

    /// House rule: started → navigated away → result arrives. The process
    /// runner terminates the child on cancel, so the read can fail with a
    /// non-zero exit rather than CancellationError — still silent.
    func testStatusReadThatFailsAfterTheOwnerSwitchedAwayIsSilent() async throws {
        let held = HeldCLIRunner(error: CLIRunnerError.nonZeroExit(code: 15, stderr: ""))
        let vm = makeVM(held)
        vm.selectedWorkbenchID = 1
        let read = Task { await vm.refreshInstallStatus(projectID: 1) }
        await awaitStarted(held)

        vm.selectedWorkbenchID = 2
        read.cancel()
        held.release()
        await read.value

        XCTAssertNil(vm.installErrors[1])
        XCTAssertNil(vm.installErrors[2])
        XCTAssertNil(vm.errorMessage, "nothing lands in the shared list-wide error line")
    }

    func testStatusReadFailureIsScopedToItsProjectAndClearedByTheNextRead() async throws {
        let runner = ScriptedCLIRunner(results: [
            .success(Data(#"{"skill":"missing","hook":false,"mcp":true}"#.utf8)),
            .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "boom")),
            .success(Data(#"{"skill":"unchanged","hook":true,"mcp":true}"#.utf8))
        ])
        let vm = makeVM(runner)
        await vm.refreshInstallStatus(projectID: 1)
        await vm.refreshInstallStatus(projectID: 1)
        XCTAssertTrue(vm.installErrors[1]?.contains("boom") == true)
        XCTAssertEqual(vm.installStatus[1]?.needsRepair, true, "the last known status (and its Repair) stays")
        XCTAssertNil(vm.installErrors[2])
        XCTAssertNil(vm.errorMessage)

        await vm.refreshInstallStatus(projectID: 1)
        XCTAssertNil(vm.installErrors[1])
        XCTAssertEqual(vm.installStatus[1]?.needsRepair, false)
    }

    /// Selecting the new project starts the page's own status read, racing
    /// `createWorkbench`'s: a later read that still needs repair keeps the note.
    func testCreateTimeInstallNoteSurvivesTheNextStatusRead() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let missing = Data(#"{"skill":"missing","hook":false,"mcp":false}"#.utf8)
        let runner = ScriptedCLIRunner(results: [
            .success(createdJSON(id)),
            .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "claude not found")),
            .success(missing),
            .success(missing),
            .success(Data(#"{"skill":"unchanged","hook":true,"mcp":true}"#.utf8))
        ])
        let vm = makeVM(runner)
        await vm.createWorkbench(folder: URL(fileURLWithPath: "/tmp/acme"))
        await vm.refreshInstallStatus(projectID: id)
        XCTAssertTrue(vm.installErrors[id]?.contains("claude not found") == true, "the note still explains Repair")

        await vm.refreshInstallStatus(projectID: id)
        XCTAssertNil(vm.installErrors[id], "a healthy install clears it")
    }

    /// A successful Repair of one project leaves the list-wide line (another
    /// operation's failure) alone.
    func testRepairSuccessLeavesTheListWideErrorAlone() async throws {
        let runner = FakeCLIRunner(stdout: Data(#"{"skill":"unchanged","hook":true,"mcp":true}"#.utf8))
        let vm = makeVM(runner)
        vm.errorMessage = "Could not load workbenches"
        await vm.repairInstall(projectID: 1)
        XCTAssertEqual(vm.errorMessage, "Could not load workbenches")
    }

    func testRepairFailureStaysShownAfterTheStatusRefresh() async throws {
        let runner = ScriptedCLIRunner(results: [
            .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "claude not found")),
            .success(Data(#"{"skill":"missing","hook":false,"mcp":false}"#.utf8))
        ])
        let vm = makeVM(runner)
        await vm.repairInstall(projectID: 3)
        XCTAssertTrue(vm.installErrors[3]?.contains("Repair failed") == true)
        XCTAssertEqual(vm.installStatus[3]?.needsRepair, true)
    }

    // MARK: - Codex part (board #399)

    private func statusJSON(codex: String) -> Data {
        Data(#"{"skill":"unchanged","hook":true,"mcp":true,"codex":\#(codex)}"#.utf8)
    }

    private let codexMissing = #"{"found":false,"skill":false,"hooks_trusted":null,"imported_duplicates":false}"#
    private let codexBare = #"{"found":true,"skill":false,"hooks_trusted":false,"imported_duplicates":false}"#
    private let codexBroken = #"{"found":true,"skill":true,"hooks_trusted":false,"imported_duplicates":false}"#
    private let codexReady = #"{"found":true,"skill":true,"hooks_trusted":true,"imported_duplicates":false}"#

    /// D5: Setup installs the Codex part only when the status finds codex.
    func testSetupRunsCodexInstallOnlyWhenFound() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let without = ScriptedCLIRunner(results: [
            .success(createdJSON(id)), .success(Data()), .success(statusJSON(codex: codexMissing))
        ])
        await makeVM(without).createWorkbench(folder: URL(fileURLWithPath: "/tmp/acme"))
        XCTAssertEqual(without.invocations.map { Array($0.prefix(2)) }, [
            ["workbench", "create"], ["integrate", "claude-code"], ["integrate", "status"]
        ], "no codex: nothing about it runs")

        let with = ScriptedCLIRunner(results: [
            .success(createdJSON(id)), .success(Data()), .success(statusJSON(codex: codexBare)),
            .success(Data()), .success(statusJSON(codex: codexReady))
        ])
        let vm = makeVM(with)
        await vm.createWorkbench(folder: URL(fileURLWithPath: "/tmp/acme"))
        XCTAssertEqual(with.invocations, [
            ["workbench", "create", "--folder", "/tmp/acme", "--json"],
            ["integrate", "claude-code", "--workbench", String(id)],
            ["integrate", "status", "--workbench", String(id), "--json"],
            ["integrate", "codex", "--workbench", String(id)],
            ["integrate", "status", "--workbench", String(id), "--json"]
        ])
        XCTAssertEqual(vm.installStatus[id]?.needsRepair, false)
        XCTAssertNil(vm.installErrors[id])
    }

    /// With `agents[]`, Setup's Codex step runs the Codex row's own
    /// `repair_argv`, never the hard-coded `integrate codex`; a row without
    /// one Repair may run gets no automatic step, only its setup error.
    func testSetupRunsTheCodexRowsArgvFromAgentsRows() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        func status(codexState: String, argv: String) -> Data {
            let claude = #"{"id":"claude","found":true,"skill":true,"group_prompt":true,"state":"ready","#
                + #""repair_argv":["integrate","claude-code","--workbench","1"]}"#
            let codex = #"{"id":"codex","found":true,"skill":false,"group_prompt":true,"state":""#
                + codexState + #"","repair_argv":"# + argv + "}"
            return Data(#"{"skill":"unchanged","hook":true,"mcp":true,"agents":["#.utf8) + Data("\(claude),\(codex)]}".utf8)
        }
        let rowArgv = #"["integrate","codex","--workbench","\#(id)","--from-row"]"#
        let runner = ScriptedCLIRunner(results: [
            .success(createdJSON(id)), .success(Data()), .success(status(codexState: "not_set_up", argv: rowArgv)),
            .success(Data()), .success(status(codexState: "ready", argv: rowArgv))
        ])
        await makeVM(runner).createWorkbench(folder: URL(fileURLWithPath: "/tmp/acme"))
        XCTAssertEqual(runner.invocations, [
            ["workbench", "create", "--folder", "/tmp/acme", "--json"],
            ["integrate", "claude-code", "--workbench", String(id)],
            ["integrate", "status", "--workbench", String(id), "--json"],
            ["integrate", "codex", "--workbench", String(id), "--from-row"],
            ["integrate", "status", "--workbench", String(id), "--json"]
        ])

        let noArgv = status(codexState: "not_set_up", argv: #"["integrate","codex","--remove"]"#)
        let refused = ScriptedCLIRunner(results: [
            .success(createdJSON(id)), .success(Data()), .success(noArgv)
        ])
        let vm = makeVM(refused)
        await vm.createWorkbench(folder: URL(fileURLWithPath: "/tmp/acme"))
        XCTAssertEqual(refused.invocations.map { Array($0.prefix(2)) }, [
            ["workbench", "create"], ["integrate", "claude-code"], ["integrate", "status"]
        ], "no argv Repair may run: no automatic step, and nothing ran, so no second status read")
        XCTAssertEqual(vm.setupError(projectID: id, agent: "codex"),
                       "Codex was not set up: this watchtower gives no setup step for it.",
                       "the per-agent setup error shows instead")
    }

    /// A broken Codex row with no argv Repair may run is a repair the
    /// watchtower gives no step for, never "not set up".
    func testSetupNamesABrokenCodexRowWithoutAStepAsARepair() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let codex = #"{"id":"codex","found":true,"skill":true,"group_prompt":true,"state":"broken","repair_argv":[]}"#
        let broken = Data(#"{"skill":"unchanged","hook":true,"mcp":true,"agents":[\#(codex)]}"#.utf8)
        let runner = ScriptedCLIRunner(results: [.success(createdJSON(id)), .success(Data()), .success(broken)])
        let vm = makeVM(runner)
        await vm.createWorkbench(folder: URL(fileURLWithPath: "/tmp/acme"))
        XCTAssertEqual(runner.invocations.count, 3, "nothing ran: \(runner.invocations)")
        XCTAssertEqual(vm.setupError(projectID: id, agent: "codex"),
                       "Codex needs repair: this watchtower gives no repair step for it.")
    }

    /// With `agents[]`, the header's Set up Codex runs the Codex row's own
    /// `repair_argv`, never the hard-coded `integrate codex`; a row without
    /// one it may run is not offered, and a call runs nothing and leaves the
    /// same setup error as Setup's.
    func testSetUpCodexRunsTheCodexRowsArgvFromAgentsRows() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        func status(codexState: String, argv: String) -> Data {
            let codex = #"{"id":"codex","found":true,"skill":false,"group_prompt":true,"state":""#
                + codexState + #"","repair_argv":"# + argv + "}"
            return Data(#"{"skill":"unchanged","hook":true,"mcp":true,"agents":["#.utf8) + Data("\(codex)]}".utf8)
        }
        let rowArgv = #"["integrate","codex","--workbench","\#(id)","--from-row"]"#
        let runner = ScriptedCLIRunner(results: [
            .success(status(codexState: "not_set_up", argv: rowArgv)),
            .success(Data()),
            .success(status(codexState: "ready", argv: rowArgv))
        ])
        let vm = makeVM(runner)
        await vm.refreshInstallStatus(projectID: id)
        XCTAssertEqual(vm.installStatus[id]?.canSetUpCodex, true)
        await vm.setUpCodex(projectID: id)
        XCTAssertEqual(runner.invocations, [
            ["integrate", "status", "--workbench", String(id), "--json"],
            ["integrate", "codex", "--workbench", String(id), "--from-row"],
            ["integrate", "status", "--workbench", String(id), "--json"]
        ])

        let noArgv = status(codexState: "not_set_up", argv: #"["integrate","codex","--remove"]"#)
        let refused = ScriptedCLIRunner(results: [.success(noArgv)])
        let vm2 = makeVM(refused)
        await vm2.refreshInstallStatus(projectID: id)
        let noStep = "Codex was not set up: this watchtower gives no setup step for it."
        XCTAssertEqual(vm2.installStatus[id]?.canSetUpCodex, false, "the button is not offered")
        XCTAssertEqual(vm2.installStatus[id]?.codexSetupNotice(failure: nil)?.help, noStep,
                       "the row shows the setup error, with no Set up Codex to try again")
        await vm2.setUpCodex(projectID: id)
        XCTAssertEqual(refused.invocations.count, 1, "nothing ran: \(refused.invocations)")
        XCTAssertEqual(vm2.setupError(projectID: id, agent: "codex"), noStep)
    }

    /// Set up Codex re-checks at click time: with no status read nothing
    /// runs (no legacy fallback without a status saying it has no
    /// `agents[]`), and a Codex part that no longer needs setup or repair
    /// runs nothing and leaves no error, from either status shape.
    func testSetUpCodexRunsNothingWithoutANeedAtClickTime() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let sentinel = Result<Data, Error>.failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "unexpected run"))
        let unread = ScriptedCLIRunner(results: [sentinel])
        let vm = makeVM(unread)
        await vm.setUpCodex(projectID: id)
        XCTAssertEqual(unread.invocations, [], "no status: nothing runs")
        XCTAssertNil(vm.setupError(projectID: id, agent: "codex"))

        let readyRow = #"{"id":"codex","found":true,"skill":true,"group_prompt":true,"state":"ready","#
            + #""repair_argv":["integrate","codex","--workbench","1"]}"#
        let rowStatus = Data(#"{"skill":"unchanged","hook":true,"mcp":true,"agents":[\#(readyRow)]}"#.utf8)
        for ready in [rowStatus, statusJSON(codex: codexReady)] {
            let runner = ScriptedCLIRunner(results: [.success(ready), sentinel])
            let vm = makeVM(runner)
            await vm.refreshInstallStatus(projectID: id)
            await vm.setUpCodex(projectID: id)
            XCTAssertEqual(runner.invocations.map { Array($0.prefix(2)) }, [["integrate", "status"]],
                           "a whole Codex part: nothing runs")
            XCTAssertNil(vm.setupError(projectID: id, agent: "codex"))
        }
    }

    /// A failed Codex step never fails the Claude Code setup: the workbench
    /// is announced as installed, its Claude Code setup session starts, and
    /// the Codex failure is a note beside Repair.
    func testFailedCodexSetupLeavesClaudeSetupAlone() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let runner = ScriptedCLIRunner(results: [
            .success(createdJSON(id)), .success(Data()), .success(statusJSON(codex: codexBare)),
            .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "codex app-server timed out")),
            .success(statusJSON(codex: codexBare))
        ])
        let vm = makeVM(runner)
        vm.readDefaultAgent = { .codex }
        var announced: [Bool] = []
        vm.onWorkbenchCreated = { announced.append($1) }
        await vm.createWorkbench(folder: URL(fileURLWithPath: "/tmp/acme"))
        XCTAssertEqual(announced, [true])
        XCTAssertTrue(vm.installErrors[id]?.contains("Setting up Codex failed") == true, "\(vm.installErrors)")
        XCTAssertTrue(vm.setupError(projectID: id, agent: "codex")?.contains("timed out") == true, "the failure survives the status read")
        XCTAssertEqual(vm.installStatus[id]?.needsRepair, false, "Claude Code is whole")
        XCTAssertEqual(vm.installStatus[id]?.codexNeedsSetup, true, "Set up Codex is offered again")
        XCTAssertEqual(vm.installStatus[id]?.codexSetupNotice(failure: vm.setupError(projectID: id, agent: "codex"))?.isWarning, true,
                       "a failed setup is the warning state")
        let rows = try await pool.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: id) }
        XCTAssertEqual(rows.map(\.kind), [.claude], "Codex is the default, but its part is not in the folder")
    }

    /// With Codex the default and its part installed, the setup session runs Codex.
    func testSetupSessionRunsTheDefaultAgent() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let runner = ScriptedCLIRunner(results: [
            .success(createdJSON(id)), .success(Data()), .success(statusJSON(codex: codexBare)),
            .success(Data()), .success(statusJSON(codex: codexReady))
        ])
        let vm = makeVM(runner)
        vm.readDefaultAgent = { .codex }
        await vm.createWorkbench(folder: URL(fileURLWithPath: "/tmp/acme"))
        let rows = try await pool.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: id) }
        XCTAssertEqual(rows.map(\.kind), [.codex])
        XCTAssertEqual(rows.first?.agentSessionID, nil, "Codex mints its own id")
    }

    // MARK: - Setup of the other installed agents (#3033)

    /// `integrate status --json` with `agents[]`: the primary agent ready, then `rows`.
    private func agentsStatus(_ id: Int64, _ rows: String...) -> Data {
        let primary = agentRow("claude", id, state: "ready", mcp: "true")
        return Data(#"{"skill":"unchanged","hook":true,"mcp":true,"agents":["#.utf8)
            + Data(([primary] + rows).joined(separator: ",").utf8) + Data("]}".utf8)
    }

    /// One `agents[]` row. `skill` is true by default: the shared skill
    /// folder may be written by another agent's step.
    private func agentRow(
        _ agent: String, _ id: Int64, state: String, found: Bool = true, skill: Bool = true, mcp: String = "false"
    ) -> String {
        #"{"id":"\#(agent)","found":\#(found),"skill":\#(skill),"mcp":\#(mcp),"group_prompt":true,"state":"\#(state)","#
            + #""repair_argv":["integrate","\#(agent)","--workbench","\#(id)"]}"#
    }

    /// Creates a workbench with a sample agent registered and the default,
    /// and returns the calls, the setup session's agents and the view model.
    private func createWithSampleDefault(
        _ id: Int64, afterInstall results: [Result<Data, Error>]
    ) async throws -> (calls: [[String]], sessions: [String], vm: WorkbenchesViewModel) {
        let saved = AgentRegistry.shared.snapshot
        AgentRegistry.shared.replace(.bundled(adding: "sample-agent", displayName: "Sample"))
        defer { AgentRegistry.shared.replace(saved) }
        let runner = ScriptedCLIRunner(results: [.success(createdJSON(id)), .success(Data())] + results)
        let vm = makeVM(runner)
        vm.readDefaultAgent = { AgentKind(registryID: "sample-agent") }
        await vm.createWorkbench(folder: URL(fileURLWithPath: "/tmp/acme"))
        let rows = try await pool.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: id) }
        let calls = runner.invocations.filter { $0.first == "integrate" }.dropFirst().map { Array($0.prefix(2)) }
        return (Array(calls), rows.map(\.kind.rawValue), vm)
    }

    /// An installed agent with files of its own is set up by Setup, after
    /// Codex's step, and runs the setup session when it is the default.
    func testSetupSetsUpEveryInstalledAgentAndStartsTheDefaultOne() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let codexReadyRow = agentRow("codex", id, state: "ready", mcp: "null")
        let run = try await createWithSampleDefault(id, afterInstall: [
            .success(agentsStatus(id, agentRow("codex", id, state: "not_set_up", skill: false, mcp: "null"),
                                  agentRow("sample-agent", id, state: "not_set_up", skill: false))),
            .success(Data()),
            .success(agentsStatus(id, codexReadyRow, agentRow("sample-agent", id, state: "not_set_up"))),
            .success(Data()),
            .success(agentsStatus(id, codexReadyRow, agentRow("sample-agent", id, state: "ready", mcp: "true")))
        ])
        XCTAssertEqual(run.calls, [
            ["integrate", "status"], ["integrate", "codex"], ["integrate", "status"],
            ["integrate", "sample-agent"], ["integrate", "status"]
        ], "Codex once, then the other agent, though the shared skill is already there")
        XCTAssertEqual(run.sessions, ["sample-agent"])
        XCTAssertNil(run.vm.installErrors[id])
    }

    /// The default agent's own step fails while the shared skill is in the
    /// folder: its failure is kept under its id, the next agent is still set
    /// up, and the setup session runs the primary agent.
    func testSetupKeepsAnAgentsFailureAndStartsThePrimaryAgent() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let sample = agentRow("sample-agent", id, state: "not_set_up")
        let run = try await createWithSampleDefault(id, afterInstall: [
            .success(agentsStatus(id, sample, agentRow("next-agent", id, state: "not_set_up"))),
            .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "hooks.json is not valid JSON")),
            .success(Data()),
            .success(agentsStatus(id, sample, agentRow("next-agent", id, state: "ready", mcp: "true")))
        ])
        XCTAssertEqual(run.calls, [
            ["integrate", "status"], ["integrate", "sample-agent"], ["integrate", "next-agent"], ["integrate", "status"]
        ])
        XCTAssertEqual(run.sessions, [AgentKind.primary.rawValue], "found and the shared skill are not enough")
        let error = try XCTUnwrap(run.vm.setupError(projectID: id, agent: "sample-agent"))
        XCTAssertTrue(error.hasPrefix("Setting up Sample failed — use Re-run Setup."), error)
        XCTAssertTrue(error.contains("hooks.json is not valid JSON"), error)
        XCTAssertNil(run.vm.setupError(projectID: id, agent: "next-agent"))
    }

    /// The default agent's step fails although the part then reads as whole:
    /// a failed step is enough to run the primary agent.
    func testSetupStartsThePrimaryAgentWhenTheStepFailedOnAReadyPart() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let run = try await createWithSampleDefault(id, afterInstall: [
            .success(agentsStatus(id, agentRow("sample-agent", id, state: "not_set_up"))),
            .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "stopped")),
            .success(agentsStatus(id, agentRow("sample-agent", id, state: "ready", mcp: "true")))
        ])
        XCTAssertEqual(run.sessions, [AgentKind.primary.rawValue])
        XCTAssertNil(run.vm.setupError(projectID: id, agent: "sample-agent"), "a whole part has no setup error to show")
    }

    /// The step ran, and the part is still broken: the primary agent runs.
    func testSetupStartsThePrimaryAgentWhenTheDefaultOnesPartIsBroken() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let broken = agentsStatus(id, agentRow("sample-agent", id, state: "broken", mcp: "true"))
        let run = try await createWithSampleDefault(id, afterInstall: [.success(broken), .success(Data()), .success(broken)])
        XCTAssertEqual(run.calls, [["integrate", "status"], ["integrate", "sample-agent"], ["integrate", "status"]])
        XCTAssertEqual(run.sessions, [AgentKind.primary.rawValue])
    }

    /// The status after the step cannot be read (the app's CLI died): what
    /// is known is the state before it, so the primary agent runs.
    func testSetupStartsThePrimaryAgentWhenTheStatusAfterTheStepIsUnread() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let run = try await createWithSampleDefault(id, afterInstall: [
            .success(agentsStatus(id, agentRow("sample-agent", id, state: "not_set_up"))),
            .success(Data()),
            .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "killed"))
        ])
        XCTAssertEqual(run.sessions, [AgentKind.primary.rawValue])
    }

    /// An agent whose CLI is not on the Mac, one already set up and one with
    /// no argv Repair may run get no step.
    func testSetupRunsNothingForAnAgentThatNeedsNoStep() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let noArgv = #"{"id":"no-argv","found":true,"skill":true,"state":"not_set_up","repair_argv":[]}"#
        let run = try await createWithSampleDefault(id, afterInstall: [
            .success(agentsStatus(id, agentRow("sample-agent", id, state: "absent", found: false),
                                  agentRow("whole", id, state: "ready", mcp: "true"), noArgv))
        ])
        XCTAssertEqual(run.calls, [["integrate", "status"]])
        XCTAssertEqual(run.sessions, [AgentKind.primary.rawValue])
    }

    /// Codex's step fails, then another agent's step writes the shared skill,
    /// so the Codex row reads as good enough to start: the primary agent runs
    /// the setup session, and Codex's step is not run a second time.
    func testSetupStartsThePrimaryAgentWhenCodexsStepFailed() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let bare = agentRow("codex", id, state: "not_set_up", skill: false, mcp: "null")
        let shared = agentRow("codex", id, state: "ready", mcp: "null")
        let runner = ScriptedCLIRunner(results: [
            .success(createdJSON(id)), .success(Data()),
            .success(agentsStatus(id, bare, agentRow("sample-agent", id, state: "not_set_up", skill: false))),
            .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "codex app-server timed out")),
            .success(agentsStatus(id, bare, agentRow("sample-agent", id, state: "not_set_up", skill: false))),
            .success(Data()),
            .success(agentsStatus(id, shared, agentRow("sample-agent", id, state: "ready", mcp: "true")))
        ])
        let vm = makeVM(runner)
        vm.readDefaultAgent = { .codex }
        await vm.createWorkbench(folder: URL(fileURLWithPath: "/tmp/acme"))
        XCTAssertEqual(runner.invocations.filter { $0.starts(with: ["integrate", "codex"]) }.count, 1)
        XCTAssertEqual(runner.invocations.filter { $0.starts(with: ["integrate", "sample-agent"]) }.count, 1)
        let rows = try await pool.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: id) }
        XCTAssertEqual(rows.map(\.kind.rawValue), [AgentKind.primary.rawValue])
    }

    /// The same rule with a CLI that sends no `agents[]`.
    func testSetupStartsThePrimaryAgentWhenTheOlderCodexStepFailed() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let runner = ScriptedCLIRunner(results: [
            .success(createdJSON(id)), .success(Data()), .success(statusJSON(codex: codexBroken)),
            .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "codex app-server timed out")),
            .success(statusJSON(codex: codexBroken))
        ])
        let vm = makeVM(runner)
        vm.readDefaultAgent = { .codex }
        await vm.createWorkbench(folder: URL(fileURLWithPath: "/tmp/acme"))
        let rows = try await pool.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: id) }
        XCTAssertEqual(rows.map(\.kind.rawValue), [AgentKind.primary.rawValue])
    }

    /// The owner opens another workbench while an agent's step runs: the
    /// notice and the setup session still go to the created one.
    func testSetupFinishesOnTheCreatedWorkbenchAfterASwitch() async throws {
        let (id, other) = try await pool.write { d in
            (try TestDatabase.insertWorkbench(d), try TestDatabase.insertWorkbench(d, name: "beta", folder: "/tmp/beta"))
        }
        let runner = HeldStepRunner(holding: "sample-agent", results: createResults(id))
        defer { runner.release() }
        let vm = makeVM(runner)
        var announced: [Int64] = []
        vm.onWorkbenchCreated = { project, _ in announced.append(project.id) }
        let create = Task { await vm.createWorkbench(folder: URL(fileURLWithPath: "/tmp/acme")) }
        await runner.held.wait()
        vm.selectedWorkbenchID = other
        runner.release()
        await create.value

        XCTAssertEqual(announced, [id])
        let sessions = try await pool.read { d in
            (try TerminalSessionQueries.fetchForWorkbench(d, projectID: id).count,
             try TerminalSessionQueries.fetchForWorkbench(d, projectID: other).count)
        }
        XCTAssertEqual(sessions.0, 1, "the created workbench has its setup session")
        XCTAssertEqual(sessions.1, 0, "the other workbench has none")
        XCTAssertEqual(vm.selectedWorkbenchID, other, "the owner stays where they went")
    }

    /// Setup holds the folder's install lock from its first install to its
    /// end: Re-run Setup and Repair start nothing meanwhile.
    func testSetupBlocksAParallelInstallUntilItEnds() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        for step in ["claude-code", "sample-agent"] {
            let runner = HeldStepRunner(holding: step, results: createResults(id))
            defer { runner.release() }
            let vm = makeVM(runner)
            let create = Task { await vm.createWorkbench(folder: URL(fileURLWithPath: "/tmp/acme")) }
            await runner.held.wait()
            XCTAssertTrue(vm.isInstalling(projectID: id), step)
            let before = runner.invocations.count
            await vm.resync(projectID: id)
            await vm.repairInstall(projectID: id)
            XCTAssertEqual(runner.invocations.count, before, "no second install while \(step) runs")
            runner.release()
            await create.value
            XCTAssertFalse(vm.isInstalling(projectID: id), step)
        }
    }

    /// While `create` runs its workbench may already be listed, with no id
    /// known here: no install starts on any workbench until the create says it.
    func testNoInstallStartsWhileTheCreateRuns() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        for created in [true, false] {
            let refused = Result<Data, Error>.failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "stopped"))
            let runner = HeldStepRunner(prefix: ["workbench", "create"], results: [
                .success(statusJSON(codex: codexBare))
            ] + (created ? createResults(id) : [refused]))
            defer { runner.release() }
            let vm = makeVM(runner)
            await vm.reload()
            await vm.refreshInstallStatus(projectID: id)
            let create = Task { await vm.createWorkbench(folder: URL(fileURLWithPath: "/tmp/acme")) }
            await runner.held.wait()
            XCTAssertTrue(vm.refusesInstall(projectID: id), "the buttons are off")
            XCTAssertFalse(vm.isInstalling(projectID: id), "nothing runs in that folder yet")
            let before = runner.invocations.count
            await vm.resync(projectID: id)
            await vm.repairInstall(projectID: id)
            await vm.setUpCodex(projectID: id)
            XCTAssertEqual(runner.invocations.count, before, "no install while the create runs")
            runner.release()
            await create.value
            XCTAssertFalse(vm.refusesInstall(projectID: id), "created: \(created)")
        }
    }

    /// The lock goes with every way out of Setup: a failed install, and a
    /// workbench that is no longer there when the steps end.
    func testSetupReleasesTheInstallLockOnEveryExit() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let failure = Result<Data, Error>.failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "stopped"))
        for (project, results) in [(id, [failure]), (id + 100, [.success(Data()), failure])] {
            let vm = makeVM(ScriptedCLIRunner(results: [.success(createdJSON(project))] + results))
            await vm.createWorkbench(folder: URL(fileURLWithPath: "/tmp/acme"))
            XCTAssertFalse(vm.isInstalling(projectID: project), "\(project)")
            XCTAssertFalse(vm.isCreating)
        }
    }

    /// The app closes while an agent's step runs. The next app finds the
    /// folder half set up and holds no lock: Re-run Setup finishes the part.
    func testAHalfSetUpFolderIsFinishedByRerunSetupAfterARestart() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let closed = HeldStepRunner(holding: "sample-agent", results: createResults(id))
        defer { closed.release() }
        let first = makeVM(closed)
        let create = Task { await first.createWorkbench(folder: URL(fileURLWithPath: "/tmp/acme")) }
        await closed.held.wait()

        let runner = ScriptedCLIRunner(results: [
            .success(agentsStatus(id, agentRow("sample-agent", id, state: "not_set_up"))),
            .success(Data(#"""
            {"id":\#(id),"integration_ok":true,"integration_error":"","skill":"unchanged","hooks_added":false,"excluded":[],
             "mcp_registered":true,"mcp_command":"","suggestions":[],"suggestions_error":""}
            """#.utf8)),
            .success(agentsStatus(id, agentRow("sample-agent", id, state: "ready", mcp: "true")))
        ])
        let second = makeVM(runner)
        await second.reload()
        await second.refreshInstallStatus(projectID: id)
        XCTAssertEqual(second.installStatus[id]?.setupParts.map(\.id), ["sample-agent"])
        XCTAssertFalse(second.isInstalling(projectID: id), "the ⋯ menu's Re-run Setup is off only then")
        await second.resync(projectID: id)
        XCTAssertEqual(runner.invocations.map { Array($0.prefix(2)) }, [
            ["integrate", "status"], ["workbench", "resync"], ["integrate", "status"]
        ])
        XCTAssertNil(second.resyncErrors[id])
        XCTAssertEqual(second.installStatus[id]?.setupParts.map(\.id), [])

        closed.release()
        await create.value
    }

    /// Setup's calls with one more agent to set up: create, the primary
    /// install, the status, the agent's step, the status after it.
    private func createResults(_ id: Int64) -> [Result<Data, Error>] {
        [
            .success(createdJSON(id)), .success(Data()),
            .success(agentsStatus(id, agentRow("sample-agent", id, state: "not_set_up"))),
            .success(Data()),
            .success(agentsStatus(id, agentRow("sample-agent", id, state: "ready", mcp: "true")))
        ]
    }

    /// Repair runs each agent's part only when it needs it; a Codex failure
    /// is its own note.
    func testRepairRunsOnlyThePartsThatNeedIt() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let runner = ScriptedCLIRunner(results: [
            .success(statusJSON(codex: codexBroken)),
            .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "codex app-server timed out")),
            .success(statusJSON(codex: codexBroken))
        ])
        let vm = makeVM(runner)
        await vm.refreshInstallStatus(projectID: id)
        await vm.repairInstall(projectID: id)
        XCTAssertEqual(runner.invocations.map { Array($0.prefix(2)) }, [
            ["integrate", "status"], ["integrate", "codex"], ["integrate", "status"]
        ], "the Claude Code part is whole: not re-installed")
        XCTAssertTrue(vm.installErrors[id]?.contains("Repairing Codex failed") == true, "\(vm.installErrors)")
        XCTAssertFalse(vm.installErrors[id]?.contains("Repair failed") == true, "Claude Code did not fail")
        XCTAssertEqual(vm.installStatus[id]?.needsRepair, true, "a broken Codex part is the orange state")
    }

    /// With `agents[]`, Repair runs each broken part's `repair_argv`, then
    /// each part never set up; a part that is whole is not touched, and the
    /// legacy dispatch does not run.
    func testRepairRunsTheAgentsRowsArgv() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let ready = #"{"id":"claude","found":true,"skill":true,"group_prompt":true,"state":"ready","#
            + #""repair_argv":["integrate","claude-code","--workbench","1"]}"#
        let broken = #"{"id":"acme-agent","found":true,"skill":true,"group_prompt":true,"state":"broken","#
            + #""repair_argv":["integrate","acme","--workbench","1"]}"#
        let bare = #"{"id":"codex","found":true,"skill":false,"group_prompt":true,"state":"not_set_up","#
            + #""repair_argv":["integrate","codex","--workbench","1"]}"#
        let status = Data(#"{"skill":"unchanged","hook":true,"mcp":true,"agents":["#.utf8)
            + Data("\(ready),\(broken),\(bare)]}".utf8)
        let runner = ScriptedCLIRunner(results: [
            .success(status),
            .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "acme broke")),
            .success(Data()),
            .success(status)
        ])
        let vm = makeVM(runner)
        await vm.refreshInstallStatus(projectID: id)
        await vm.repairInstall(projectID: id)
        XCTAssertEqual(runner.invocations, [
            ["integrate", "status", "--workbench", String(id), "--json"],
            ["integrate", "acme", "--workbench", "1"],
            ["integrate", "codex", "--workbench", "1"],
            ["integrate", "status", "--workbench", String(id), "--json"]
        ])
        XCTAssertTrue(vm.installErrors[id]?.contains("acme broke") == true, "\(vm.installErrors)")
    }

    /// A part never set up whose Repair step fails keeps its error under
    /// its own id: it never shows as Codex's, and a status whose row for it
    /// is whole clears it.
    func testSetupErrorsAreKeptPerAgent() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        func status(acme: String) -> Data {
            let codex = #"{"id":"codex","found":true,"skill":true,"group_prompt":true,"state":"ready"}"#
            let part = #"{"id":"acme-agent","found":true,"skill":false,"group_prompt":true,"state":""#
                + acme + #"","repair_argv":["integrate","acme","--workbench","1"]}"#
            return Data(#"{"skill":"unchanged","hook":true,"mcp":true,"agents":["#.utf8) + Data("\(codex),\(part)]}".utf8)
        }
        let runner = ScriptedCLIRunner(results: [
            .success(status(acme: "not_set_up")),
            .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "acme timed out")),
            .success(status(acme: "not_set_up")),
            .success(status(acme: "ready"))
        ])
        let vm = makeVM(runner)
        await vm.refreshInstallStatus(projectID: id)
        await vm.repairInstall(projectID: id)

        XCTAssertTrue(vm.setupError(projectID: id, agent: "acme-agent")?.contains("acme timed out") == true)
        XCTAssertNil(vm.setupError(projectID: id, agent: "codex"))
        XCTAssertNil(vm.installStatus[id]?.codexSetupNotice(failure: vm.setupError(projectID: id, agent: "codex")),
                     "Codex's row is ready: no Codex notice")
        XCTAssertTrue(vm.installErrors[id]?.contains("acme timed out") == true, "\(vm.installErrors)")

        await vm.refreshInstallStatus(projectID: id)
        XCTAssertNil(vm.setupError(projectID: id, agent: "acme-agent"), "its row is whole now")
        XCTAssertNil(vm.installErrors[id])
    }

    /// A Codex part never set up is neutral (no Repair); Set up Codex runs
    /// the same install, and a status finding it whole clears a failure.
    func testSetUpCodexRunsTheCodexInstall() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let runner = ScriptedCLIRunner(results: [
            .success(statusJSON(codex: codexBare)),
            .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "codex app-server timed out")),
            .success(statusJSON(codex: codexBare)),
            .success(Data()),
            .success(statusJSON(codex: codexReady))
        ])
        let vm = makeVM(runner)
        await vm.refreshInstallStatus(projectID: id)
        XCTAssertEqual(vm.installStatus[id]?.needsRepair, false, "never set up is no repair")
        XCTAssertEqual(vm.installStatus[id]?.codexSetupNotice(failure: nil)?.isWarning, false)

        await vm.setUpCodex(projectID: id)
        XCTAssertTrue(vm.setupError(projectID: id, agent: "codex")?.contains("timed out") == true)

        await vm.setUpCodex(projectID: id)
        XCTAssertEqual(runner.invocations.map { Array($0.prefix(2)) }, [
            ["integrate", "status"], ["integrate", "codex"], ["integrate", "status"],
            ["integrate", "codex"], ["integrate", "status"]
        ])
        XCTAssertNil(vm.setupError(projectID: id, agent: "codex"))
        XCTAssertNil(vm.installErrors[id])
        XCTAssertEqual(vm.installStatus[id]?.codexNeedsSetup, false)
    }

    func testRevealSelectsTheProjectAndPane() {
        let vm = makeVM()
        vm.selectedWorkbenchID = 4
        vm.layout.show(.files)
        XCTAssertEqual(vm.layout.visiblePanes, [.files], "the reveal must move the pane")
        vm.reveal(WorkbenchRoute(projectID: 4, pane: .board, subjectID: 9))
        XCTAssertEqual(vm.selectedWorkbenchID, 4)
        XCTAssertEqual(vm.layout.visiblePanes, [.board])
    }

    /// Home's click on a session ready to check: that session's Branch
    /// review beside its terminal, the way the strip's Review button puts it.
    func testRevealReviewShowsTheSessionsChangesBesideItsTerminal() {
        let vm = makeVM()
        vm.selectedWorkbenchID = 3
        vm.reveal(WorkbenchRoute(projectID: 4, pane: .review, subjectID: 9))
        XCTAssertEqual(vm.selectedWorkbenchID, 4)
        XCTAssertEqual(vm.layout(projectID: 4).visiblePanes, [.session(9), .changes(9)])
    }

    /// House rule: an async operation started from a screen survives leaving
    /// it. The VM lives on AppState, so the create keeps running while the
    /// owner is on another tab and the result is there when they return.
    /// Run setup again calls `initWorkbenches` a second time (board #593):
    /// the replaced view model and notification center stop their loops
    /// at once, so nothing polls or notifies twice.
    func testInitWorkbenchesAgainStopsThePreviousLoops() throws {
        let appState = AppState.isolated()
        appState.terminalCenter.makeProcess = { FakeTerminalSession() }
        let initWorkbenches = {
            appState.initWorkbenches(
                dbPool: self.pool, cliRunner: nil, notifier: RecordingWorkbenchNotifier(),
                sessionNotifier: RecordingSessionNotifier()
            )
        }
        initWorkbenches()
        let oldVM = try XCTUnwrap(appState.workbenchesViewModel)
        let oldNotices = try XCTUnwrap(appState.workbenchNotificationCenter)
        XCTAssertNotNil(oldVM.titleTask)
        XCTAssertTrue(oldNotices.isPolling)

        initWorkbenches()
        defer {
            appState.sessionReportCenter?.stop()
            appState.sessionAgentStateCenter?.stop()
            appState.workbenchNotificationCenter?.stop()
            appState.workbenchesViewModel?.stop()
        }

        XCTAssertFalse(appState.workbenchesViewModel === oldVM)
        XCTAssertNil(oldVM.titleTask, "the old title poll is stopped")
        XCTAssertFalse(oldNotices.isPolling, "the old notification poll is stopped")
        XCTAssertTrue(appState.workbenchNotificationCenter?.isPolling ?? false, "the new one polls")
        XCTAssertNotNil(appState.workbenchesViewModel?.titleTask)
    }

    func testCreateSurvivesNavigatingAwayAndSelectsTheProjectOnReturn() async throws {
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let held = HeldCLIRunner(stdout: createdJSON(id))
        let appState = AppState.isolated()
        appState.terminalCenter.makeProcess = { FakeTerminalSession() }
        appState.initWorkbenches(
            dbPool: pool, cliRunner: held, notifier: RecordingWorkbenchNotifier(),
            sessionNotifier: RecordingSessionNotifier()
        )
        let vm = try XCTUnwrap(appState.workbenchesViewModel)
        appState.selectedDestination = .workbench

        let run = Task { await vm.createWorkbench(folder: URL(fileURLWithPath: "/tmp/acme")) }
        await awaitStarted(held)
        XCTAssertTrue(vm.isCreating)

        appState.selectedDestination = .inbox
        held.release()
        await run.value

        appState.selectedDestination = .workbench
        XCTAssertTrue(appState.workbenchesViewModel === vm, "the same AppState-owned VM, not a fresh one")
        XCTAssertEqual(vm.selectedWorkbenchID, id)
        XCTAssertFalse(vm.isCreating)
    }

    /// AppState wiring: after a failed install the first-run terminal must
    /// not start (setup would run without the skill/hook/MCP server).
    func testFailedInstallStartsNoFirstRunTerminal() async throws {
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt-create-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        let id = try await pool.write { try TestDatabase.insertWorkbench($0, name: "acme", folder: folder.path) }
        let runner = ScriptedCLIRunner(results: [
            .success(createdJSON(id)),
            .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "claude not found")),
            .success(Data(#"{"skill":"missing","hook":false,"mcp":false}"#.utf8))
        ])
        let appState = AppState.isolated()
        appState.terminalCenter.makeProcess = { FakeTerminalSession() }
        appState.initWorkbenches(
            dbPool: pool, cliRunner: runner, notifier: RecordingWorkbenchNotifier(),
            sessionNotifier: RecordingSessionNotifier()
        )
        let vm = try XCTUnwrap(appState.workbenchesViewModel)

        await vm.createWorkbench(folder: folder)

        XCTAssertEqual(vm.selectedWorkbenchID, id)
        XCTAssertTrue(appState.terminalCenter.states.isEmpty, "no terminal after a failed install")
        let rows = try await pool.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: id) }
        XCTAssertTrue(rows.isEmpty, "no setup session row after a failed install")
    }

    /// A double click on Start Claude Code / Open terminal: two overlapping
    /// calls create one row and start one process.
    func testConcurrentOpenMostRecentSessionCreatesOneRow() async throws {
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt-open-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        let id = try await pool.write { try TestDatabase.insertWorkbench($0, name: "acme", folder: folder.path) }
        var processes: [FakeTerminalSession] = []
        let center = TerminalCenter {
            let process = FakeTerminalSession(pid: 0)
            processes.append(process)
            return process
        }
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults,
                                      terminalCenter: center)
        await vm.reload()
        let project = try XCTUnwrap(vm.summaries.first { $0.id == id }?.project)

        async let first: Void = vm.openMostRecentSession(project: project)
        async let second: Void = vm.openMostRecentSession(project: project)
        _ = await (first, second)

        let rows = try await pool.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: id) }
        XCTAssertEqual(rows.count, 1)
        XCTAssertEqual(processes.flatMap(\.launches).count, 1)

        await vm.openMostRecentSession(project: project)
        let after = try await pool.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: id) }
        XCTAssertEqual(after.map(\.id), rows.map(\.id), "the next open reuses the row")
        XCTAssertEqual(processes.flatMap(\.launches).count, 1, "a running session is not relaunched")
        XCTAssertEqual(center.focusOrder, [rows[0].id])
    }

    /// A failed list load says nothing about the project's sessions, so Open
    /// terminal must not start a duplicate "New session" row from it.
    func testOpenMostRecentSessionStartsNothingWhenTheLoadFails() async throws {
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt-open-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        let id = try await pool.write { try TestDatabase.insertWorkbench($0, name: "acme", folder: folder.path) }
        var processes: [FakeTerminalSession] = []
        let center = TerminalCenter {
            let process = FakeTerminalSession(pid: 0)
            processes.append(process)
            return process
        }
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults,
                                      terminalCenter: center)
        await vm.reload()
        let project = try XCTUnwrap(vm.summaries.first { $0.id == id }?.project)

        try await pool.write { try $0.execute(sql: "ALTER TABLE terminal_sessions RENAME TO terminal_sessions_hidden") }
        await vm.openMostRecentSession(project: project)
        try await pool.write { try $0.execute(sql: "ALTER TABLE terminal_sessions_hidden RENAME TO terminal_sessions") }

        let rows = try await pool.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: id) }
        XCTAssertTrue(rows.isEmpty)
        XCTAssertTrue(processes.flatMap(\.launches).isEmpty)
        XCTAssertNotNil(vm.sessionErrors[id])
    }

    /// A created and installed workbench gets one "Workbench setup" claude row,
    /// started fresh with its own session id and the first-run prompt. Since
    /// Go hub 3 Task 8 Go starts it (`workbench session start`, the prompt on
    /// stdin; its argv is pinned by Go's launch fixtures) and the pane attaches
    /// to Go's run: the same session, running and focused, as before.
    func testInstalledProjectStartsTheSetupSessionFresh() async throws {
        try await assertSetupSessionStartsFresh(defaultAgent: nil)
    }

    /// An owner whose default agent is Codex, with no Codex part in the new
    /// folder: the setup session falls back to the agent whose install just
    /// succeeded, Claude Code (the primary agent), never to the configured
    /// default again (#2850).
    func testTheSetupFallsBackToThePrimaryAgentNotTheConfiguredDefault() async throws {
        let saved = AgentRegistry.shared.snapshot
        AgentRegistry.shared.replace(.bundled(defaultAgent: "codex"))
        defer { AgentRegistry.shared.replace(saved) }
        try await assertSetupSessionStartsFresh(defaultAgent: .codex)
    }

    /// An unknown configured default agent is no "agent without its part":
    /// the setup session reaches the start's guard and is refused naming the
    /// id — no Claude Code in its place, no session row (spec P1, #2850).
    func testTheSetupWithAnUnknownDefaultAgentIsRefusedByName() async throws {
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt-create-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        let id = try await pool.write { try TestDatabase.insertWorkbench($0, name: "acme", folder: folder.path) }
        let scripted = ScriptedCLIRunner(results: [
            .success(createdJSON(id)),
            .success(Data()),
            .success(Data(#"{"skill":"installed","hook":true,"mcp":true}"#.utf8))
        ])
        let runner = ScriptedSessionStartRunner(pool: pool, base: scripted)
        let appState = AppState.isolated()
        appState.initWorkbenches(
            dbPool: pool, cliRunner: runner, notifier: RecordingWorkbenchNotifier(),
            sessionNotifier: RecordingSessionNotifier()
        )
        let vm = try XCTUnwrap(appState.workbenchesViewModel)
        let unknown = AgentKind(registryID: "sample-agent")
        vm.readDefaultAgent = { unknown }

        await vm.createWorkbench(folder: folder)

        XCTAssertEqual(vm.sessionErrors[id], AgentChoicePresentation.unknownDefaultAgentRefusal(unknown))
        let rows = try await pool.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: id) }
        XCTAssertTrue(rows.isEmpty, "no session row, no Claude Code in its place")
        XCTAssertFalse(runner.invocations.contains { $0.starts(with: ["workbench", "session", "start"]) })
    }

    /// A default agent whose sessions cannot be started yet is not swapped
    /// for the primary agent either: refused with its reason, no session row.
    func testTheSetupWithAPendingDefaultAgentIsRefusedWithItsReason() async throws {
        let saved = AgentRegistry.shared.snapshot
        defer { AgentRegistry.shared.replace(saved) }
        AgentRegistry.shared.replace(.bundled(adding: "sample-agent", displayName: "Sample", launchPending: "not built yet"))
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt-create-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        let id = try await pool.write { try TestDatabase.insertWorkbench($0, name: "acme", folder: folder.path) }
        let scripted = ScriptedCLIRunner(results: [
            .success(createdJSON(id)),
            .success(Data()),
            .success(Data(#"{"skill":"installed","hook":true,"mcp":true}"#.utf8))
        ])
        let runner = ScriptedSessionStartRunner(pool: pool, base: scripted)
        let appState = AppState.isolated()
        appState.initWorkbenches(
            dbPool: pool, cliRunner: runner, notifier: RecordingWorkbenchNotifier(),
            sessionNotifier: RecordingSessionNotifier()
        )
        let vm = try XCTUnwrap(appState.workbenchesViewModel)
        let pending = AgentKind(registryID: "sample-agent")
        vm.readDefaultAgent = { pending }

        await vm.createWorkbench(folder: folder)

        XCTAssertNotNil(pending.launchRefusal)
        XCTAssertEqual(vm.sessionErrors[id], pending.launchRefusal)
        let rows = try await pool.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: id) }
        XCTAssertTrue(rows.isEmpty, "no session row, no Claude Code in its place")
        XCTAssertFalse(runner.invocations.contains { $0.starts(with: ["workbench", "session", "start"]) })
    }

    private func assertSetupSessionStartsFresh(
        defaultAgent: AgentKind?, file: StaticString = #filePath, line: UInt = #line
    ) async throws {
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt-create-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        let id = try await pool.write { try TestDatabase.insertWorkbench($0, name: "acme", folder: folder.path) }
        let scripted = ScriptedCLIRunner(results: [
            .success(createdJSON(id)),
            .success(Data()),
            .success(Data(#"{"skill":"installed","hook":true,"mcp":true}"#.utf8))
        ])
        let runner = ScriptedSessionStartRunner(pool: pool, base: scripted)
        let appState = AppState.isolated()
        let process = FakeTerminalSession(pid: 0)
        appState.terminalCenter.makeProcess = { process }
        appState.terminalCenter.shell = { "/bin/zsh" }
        let host = await FakeGoSessionHost.install(on: appState.terminalCenter)
        defer { host.detachAll(appState.terminalCenter) }
        runner.onStarted = { id in await MainActor.run { host.launch(row: id) } }
        appState.initWorkbenches(
            dbPool: pool, cliRunner: runner, notifier: RecordingWorkbenchNotifier(),
            sessionNotifier: RecordingSessionNotifier()
        )
        let vm = try XCTUnwrap(appState.workbenchesViewModel)
        if let defaultAgent { vm.readDefaultAgent = { defaultAgent } }

        await vm.createWorkbench(folder: folder)

        let rows = try await pool.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: id) }
        let row = try XCTUnwrap(rows.first)
        XCTAssertEqual(rows.count, 1)
        XCTAssertEqual(row.kind, .claude, file: file, line: line)
        XCTAssertEqual(row.title, TerminalSessionNaming.setupTitle)
        let uuid = try XCTUnwrap(row.agentSessionID)
        XCTAssertTrue(TerminalLaunch.isValidSessionID(uuid))
        XCTAssertEqual(appState.terminalCenter.states[row.id], .running)
        XCTAssertEqual(appState.terminalCenter.focusOrder, [row.id])
        let start = try XCTUnwrap(runner.invocations.first { $0.starts(with: ["workbench", "session", "start"]) })
        XCTAssertEqual(start, ["workbench", "session", "start", "--workbench", String(id), "--agent", "claude",
                               "--place", "auto", "--title", TerminalSessionNaming.setupTitle, "--brief-stdin", "--json"])
        XCTAssertEqual(runner.stdinInputs.last.flatMap { String(bytes: $0, encoding: .utf8) }, TerminalLaunch.firstRunPrompt)
        XCTAssertTrue(process.launches.isEmpty, "Go launched it; nothing launches from Swift")
        XCTAssertEqual(vm.terminalSessions[id]?.map(\.id), [row.id])
    }

    func testNavigateToProjectSetsThePendingRouteAndTheTab() {
        let appState = AppState.isolated()
        appState.navigateToWorkbench(WorkbenchRoute(projectID: 2, pane: .board))
        XCTAssertEqual(appState.selectedDestination, .workbench)
        XCTAssertEqual(appState.pendingWorkbenchRoute, WorkbenchRoute(projectID: 2, pane: .board))
    }

}

/// Returns one scripted result per call, in order (the last one repeats).
final class ScriptedCLIRunner: CLIRunnerProtocol, @unchecked Sendable {
    private let lock = NSLock()
    private var results: [Result<Data, Error>]
    private var recorded: [[String]] = []

    init(results: [Result<Data, Error>]) {
        self.results = results
    }

    var invocations: [[String]] {
        lock.lock()
        defer { lock.unlock() }
        return recorded
    }

    func run(args: [String]) async throws -> Data {
        let next = lock.withLock {
            recorded.append(args)
            return results.count > 1 ? results.removeFirst() : results[0]
        }
        return try next.get()
    }
}

/// A scripted runner that holds the first `integrate <agent>` (or another
/// call by its prefix) until `release()`; a second one passes, so a test of the lock fails, not hangs.
private final class HeldStepRunner: CLIRunnerProtocol, @unchecked Sendable {
    /// Released once the held step was asked for.
    let held = AsyncGate()
    private let finish = AsyncGate()
    private let prefix: [String]
    private let scripted: ScriptedCLIRunner

    convenience init(holding agent: String, results: [Result<Data, Error>]) {
        self.init(prefix: ["integrate", agent], results: results)
    }

    init(prefix: [String], results: [Result<Data, Error>]) {
        self.prefix = prefix
        scripted = ScriptedCLIRunner(results: results)
    }

    var invocations: [[String]] { scripted.invocations }

    func release() { finish.release() }

    func run(args: [String]) async throws -> Data {
        let result: Result<Data, Error>
        do { result = .success(try await scripted.run(args: args)) } catch { result = .failure(error) }
        if args.starts(with: prefix), invocations.filter({ $0.starts(with: prefix) }).count == 1 {
            held.release()
            await finish.wait()
        }
        return try result.get()
    }
}
