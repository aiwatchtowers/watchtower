import XCTest
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
@testable import WatchtowerCore
import WatchtowerTestSupport

/// Project setup's Worktrees section (#2987 spec §4.5, §6) over a fake CLI.
@MainActor
final class WorktreeCleanupSettingsTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var defaults: UserDefaults!
    private let utc = TimeZone(secondsFromGMT: 0) ?? .current

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "WorktreeCleanupSettingsTests-\(UUID().uuidString)"))
    }

    override func tearDown() {
        if let path { TestDatabase.cleanup(path: path) }
        super.tearDown()
    }

    // MARK: Fixtures

    private static func goldenData() throws -> Data {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("cmd/testdata/worktree_cleanup.golden.json")
        return try Data(contentsOf: url)
    }

    private static func json(
        mode: String = "remove_merged", folders: [String] = [], refused: String = "null", detectErrors: String = "[]"
    ) -> String {
        """
        {"workbench_id":1,"mode":"\(mode)","mode_is_default":true,"folders":[\(folders.joined(separator: ","))],\
        "detect_errors":\(detectErrors),"refused":\(refused)}
        """
    }

    private static let build = """
        {"path":".build","source":"detected","label":"Swift package","marker":"Package.swift","by_content":false,\
        "enabled":true,"added_by":"","session":"","added_at":"","detected":true}
        """
    private static let agentRow = """
        {"path":".derived-mobile","source":"added","label":"","marker":"","by_content":false,"enabled":true,\
        "added_by":"agent","session":"Phone tabs","added_at":"2026-12-12T10:00:00Z","detected":false}
        """
    private static let ownerRow = """
        {"path":".cache","source":"added","label":"","marker":"","by_content":false,"enabled":true,\
        "added_by":"owner","session":"","added_at":"2026-12-11T09:00:00Z","detected":false}
        """
    private static let offRow = """
        {"path":"target","source":"detected","label":"Rust or Maven","marker":"","by_content":false,\
        "enabled":false,"added_by":"","session":"","added_at":"","detected":false}
        """
    private static let disk = #"{"worktrees":14,"idle":9,"cache_bytes":33285996544,"total_bytes":50465865728,"partial":false}"#

    private func makeVM(_ runner: FakeWorktreeRunner) -> WorkbenchesViewModel {
        WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: runner), defaults: defaults)
    }

    private func section(_ vm: WorkbenchesViewModel) -> some View {
        ProjectSetupWorktreesSection(vm: vm, projectID: 1).environment(AppState(workbenchDefaults: AppState.isolatedDefaults))
    }

    // MARK: Wire

    func testTheGoldenDecodes() throws {
        let state = try JSONDecoder().decode(WorktreeCleanupSettings.self, from: Self.goldenData())
        XCTAssertEqual(state.modeValue, .cachesOnly)
        XCTAssertFalse(state.modeIsDefault)
        XCTAssertEqual(state.folders.map(\.path), [".build", "DerivedData", "node_modules", "target", ".cache", ".derived-mobile"])
        XCTAssertEqual(state.refused?.code, "not_ignored")
        XCTAssertEqual(state.refused?.message, "git does not ignore .scratch. Only folders git ignores can be caches.")
        XCTAssertTrue(state.detectErrors.isEmpty)
        XCTAssertTrue(state.folders[1].byContent)
        XCTAssertFalse(state.folders[3].enabled)
        XCTAssertFalse(state.folders[3].detected)
    }

    func testTheDiskJSONDecodes() throws {
        let disk = try JSONDecoder().decode(WorktreeDisk.self, from: Data(Self.disk.utf8))
        XCTAssertEqual(disk, WorktreeDisk(worktrees: 14, idle: 9, cacheBytes: 33_285_996_544, totalBytes: 50_465_865_728, partial: false))
        XCTAssertFalse(disk.line.contains("≥"))
    }

    func testTheFlagsAreSpelledAsTheCLITakesThem() {
        XCTAssertEqual(WorktreeCleanupChange.mode("remove_merged").flag, "--mode=remove-merged")
        XCTAssertEqual(WorktreeCleanupChange.mode("caches_only").flag, "--mode=caches-only")
        XCTAssertEqual(WorktreeCleanupChange.mode("leave").flag, "--mode=leave")
        XCTAssertEqual(WorktreeCleanupChange.off("node_modules").flag, "--off=node_modules")
        XCTAssertEqual(WorktreeCleanupChange.on(".build").flag, "--on=.build")
        XCTAssertEqual(WorktreeCleanupChange.add("-weird").flag, "--add=-weird")
        XCTAssertEqual(WorktreeCleanupChange.remove(".cache").flag, "--remove=.cache")
    }

    func testTheThreeModeCaptionsAreTheSpecsWords() {
        XCTAssertEqual(WorktreeCleanupMode.removeMerged.caption,
                       "Merged or pushed work: the worktree goes. Otherwise its caches go when the session ends, "
                       + "or after 3 idle days for a locked worktree or one with no session.")
        XCTAssertEqual(WorktreeCleanupMode.cachesOnly.caption, "Worktrees stay; their caches go when the session ends.")
        XCTAssertEqual(WorktreeCleanupMode.leave.caption, "Nothing is removed automatically. Delete and Clean Up… still work.")
        XCTAssertEqual(WorktreeCleanupMode.allCases.map(\.title),
                       ["Remove merged, drop caches", "Drop caches only", "Leave everything"])
    }

    // MARK: Rows

    func testAddedRowReadsWhoAndWhen() throws {
        let state = try JSONDecoder().decode(
            WorktreeCleanupSettings.self, from: Data(Self.json(folders: [Self.agentRow, Self.ownerRow]).utf8))
        XCTAssertEqual(state.folders[0].caption(timeZone: utc), "Added by an agent · session “Phone tabs” · Dec 12")
        XCTAssertEqual(state.folders[1].caption(timeZone: utc), "Added by you · Dec 11")
    }

    func testOffRowNotDetectedReadsNotDetectedNow() async throws {
        let runner = FakeWorktreeRunner(settings: Self.json(folders: [Self.offRow]), disk: Self.disk)
        let vm = makeVM(runner)
        await vm.loadWorktreeCleanup(projectID: 1)
        XCTAssertEqual(vm.worktreeCleanup[1]?.folders[0].caption(), "Rust or Maven · not detected now")
        XCTAssertNoThrow(try section(vm).inspect().find(text: "Rust or Maven · not detected now"))
    }

    func testDetectedRowHasNoRemoveButton() async throws {
        let runner = FakeWorktreeRunner(settings: Self.json(folders: [Self.build, Self.agentRow]), disk: Self.disk)
        let vm = makeVM(runner)
        await vm.loadWorktreeCleanup(projectID: 1)
        let sut = try section(vm).inspect()
        XCTAssertNoThrow(try sut.find(text: "Swift package · Package.swift"))
        XCTAssertNoThrow(try sut.find(ViewType.Toggle.self), "a detected row switches off")
        XCTAssertEqual(try sut.findAll(ViewType.Button.self).filter { (try? $0.labelView().image()) != nil }.count, 1,
                       "one remove button: the added row's")
    }

    func testEmptyListShowsTheMockupText() async throws {
        let runner = FakeWorktreeRunner(settings: Self.json(), disk: Self.disk)
        let vm = makeVM(runner)
        await vm.loadWorktreeCleanup(projectID: 1)
        XCTAssertEqual(ProjectSetupWorktreesSection.emptyText,
                       "No cache folders found in this project's files. Add one if your build leaves one.")
        XCTAssertNoThrow(try section(vm).inspect().find(
            text: "No cache folders found in this project's files. Add one if your build leaves one."))
    }

    // MARK: Writes

    func testAddRefusalShowsTheGoText() async throws {
        let refusal = #"{"code":"not_ignored","message":"git does not ignore src/generated. Only folders git ignores can be caches."}"#
        let runner = FakeWorktreeRunner(settings: Self.json(folders: [Self.build]), disk: Self.disk)
        let vm = makeVM(runner)
        await vm.loadWorktreeCleanup(projectID: 1)
        runner.settings = Self.json(folders: [Self.build], refused: refusal)
        let applied = await vm.setWorktreeCleanup(projectID: 1, change: .add("src/generated"))
        XCTAssertFalse(applied, "a refused add is not applied: the section keeps the typed text")
        XCTAssertEqual(vm.worktreeCleanupRefusals[1], "git does not ignore src/generated. Only folders git ignores can be caches.")
        XCTAssertNoThrow(try section(vm).inspect().find(
            text: "git does not ignore src/generated. Only folders git ignores can be caches."))
        XCTAssertEqual(runner.last(), ["workbench", "worktree-cleanup", "1", "--add=src/generated", "--json"])
        // The next accepted write clears it.
        runner.settings = Self.json(folders: [Self.build])
        await vm.setWorktreeCleanup(projectID: 1, change: .mode("leave"))
        XCTAssertNil(vm.worktreeCleanupRefusals[1])
    }

    func testWriteReplacesTheStateWithTheReturnedJSON() async throws {
        let runner = FakeWorktreeRunner(settings: Self.json(folders: [Self.build]), disk: Self.disk)
        let vm = makeVM(runner)
        await vm.loadWorktreeCleanup(projectID: 1)
        runner.settings = Self.json(mode: "leave", folders: [Self.build.replacingOccurrences(of: "\"enabled\":true", with: "\"enabled\":false")])
        let applied = await vm.setWorktreeCleanup(projectID: 1, change: .off(".build"))
        XCTAssertTrue(applied)
        XCTAssertEqual(vm.worktreeCleanup[1]?.mode, "leave")
        XCTAssertEqual(vm.worktreeCleanup[1]?.folders[0].enabled, false)
        XCTAssertEqual(runner.last(), ["workbench", "worktree-cleanup", "1", "--off=.build", "--json"])
    }

    func testFailedWriteShowsTheErrorAndKeepsTheStoredRows() async throws {
        let runner = FakeWorktreeRunner(settings: Self.json(folders: [Self.build, Self.agentRow]), disk: Self.disk)
        let vm = makeVM(runner)
        await vm.loadWorktreeCleanup(projectID: 1)
        let before = vm.worktreeCleanup[1]
        runner.failure = CLIRunnerError.nonZeroExit(code: 1, stderr: "database is locked\n")
        let applied = await vm.setWorktreeCleanup(projectID: 1, change: .remove(".derived-mobile"))
        XCTAssertFalse(applied)
        XCTAssertEqual(vm.worktreeCleanup[1], before, "no optimistic edit: the stored rows stay")
        XCTAssertEqual(vm.worktreeCleanupErrors[1], "database is locked")
        XCTAssertNoThrow(try section(vm).inspect().find(text: "database is locked"))
    }

    func testReopenShowsTheStoredState() async throws {
        let runner = FakeWorktreeRunner(settings: Self.json(mode: "caches_only", folders: [Self.build, Self.agentRow]), disk: Self.disk)
        let first = makeVM(runner)
        await first.loadWorktreeCleanup(projectID: 1)
        let reopened = makeVM(runner)
        XCTAssertNil(reopened.worktreeCleanup[1])
        await reopened.loadWorktreeCleanup(projectID: 1)
        XCTAssertEqual(reopened.worktreeCleanup[1], first.worktreeCleanup[1])
        XCTAssertEqual(reopened.worktreeCleanup[1]?.modeValue, .cachesOnly)
    }

    // MARK: Disk

    func testDiskLineShowsPartial() async throws {
        let partial = #"{"worktrees":14,"idle":9,"cache_bytes":33285996544,"total_bytes":50465865728,"partial":true}"#
        let runner = FakeWorktreeRunner(settings: Self.json(folders: [Self.build]), disk: partial)
        let vm = makeVM(runner)
        await vm.loadWorktreeCleanup(projectID: 1)
        XCTAssertTrue(try XCTUnwrap(vm.worktreeDisk[1]).line.contains("≥"))
        XCTAssertNoThrow(try section(vm).inspect().find(text: try XCTUnwrap(vm.worktreeDisk[1]).line))
    }

    func testDiskLineLoadsLazilyAfterTheSettings() async throws {
        let runner = FakeWorktreeRunner(settings: Self.json(folders: [Self.build]), disk: Self.disk, holdDisk: true)
        let vm = makeVM(runner)
        let load = Task { await vm.loadWorktreeCleanup(projectID: 1) }
        await runner.diskStarted.wait()
        XCTAssertNotNil(vm.worktreeCleanup[1], "the settings are shown first")
        XCTAssertNil(vm.worktreeDisk[1], "the disk line is still loading")
        XCTAssertNoThrow(try section(vm).inspect().find(text: "—"))
        runner.releaseDisk()
        await load.value
        XCTAssertEqual(vm.worktreeDisk[1]?.worktrees, 14)
    }

    func testDiskLoadIsCancelledOnLeave() async throws {
        let runner = FakeWorktreeRunner(settings: Self.json(folders: [Self.build]), disk: Self.disk, holdDisk: true)
        let vm = makeVM(runner)
        let load = Task { await vm.loadWorktreeCleanup(projectID: 1) }
        await runner.diskStarted.wait()
        load.cancel()
        runner.releaseDisk()
        await load.value
        XCTAssertNil(vm.worktreeDisk[1], "a cancelled load stores nothing")
        XCTAssertNil(vm.worktreeCleanupErrors[1])
    }

    func testDiskLineIsADashWhenTheDiskCallFails() async throws {
        let runner = FakeWorktreeRunner(settings: Self.json(folders: [Self.build]), disk: Self.disk)
        let vm = makeVM(runner)
        await vm.loadWorktreeCleanup(projectID: 1)
        XCTAssertNotNil(vm.worktreeDisk[1])
        runner.diskFailure = CLIRunnerError.nonZeroExit(code: 1, stderr: "boom")
        await vm.loadWorktreeCleanup(projectID: 1)
        XCTAssertNil(vm.worktreeDisk[1], "a failed refresh does not keep the old counts")
        XCTAssertNoThrow(try section(vm).inspect().find(text: "—"))
        XCTAssertNil(vm.worktreeCleanupErrors[1], "the counts are a courtesy: no error line")
    }

    func testDiskLineIsADashWhileAReloadRuns() async throws {
        let runner = FakeWorktreeRunner(settings: Self.json(folders: [Self.build]), disk: Self.disk)
        let vm = makeVM(runner)
        await vm.loadWorktreeCleanup(projectID: 1)
        XCTAssertNotNil(vm.worktreeDisk[1])
        runner.holdNextDisk()
        let reload = Task { await vm.loadWorktreeCleanup(projectID: 1) }
        await runner.diskStarted.wait()
        XCTAssertNil(vm.worktreeDisk[1], "the old counts are gone until the new ones arrive")
        runner.releaseDisk()
        await reload.value
        XCTAssertEqual(vm.worktreeDisk[1]?.worktrees, 14)
    }

    // MARK: Ordering

    func testAStaleLoadNeverOverwritesANewerWrite() async throws {
        let runner = FakeWorktreeRunner(settings: Self.json(mode: "remove_merged", folders: [Self.build]), disk: Self.disk)
        let vm = makeVM(runner)
        await vm.loadWorktreeCleanup(projectID: 1)
        runner.holdNextSettingsRead()
        let load = Task { await vm.loadWorktreeCleanup(projectID: 1) }
        await runner.readStarted.wait()
        runner.settings = Self.json(mode: "leave", folders: [Self.build])
        let applied = await vm.setWorktreeCleanup(projectID: 1, change: .mode("leave"))
        XCTAssertTrue(applied)
        runner.releaseRead()
        await load.value
        XCTAssertEqual(vm.worktreeCleanup[1]?.mode, "leave", "the older read, answered after the write, is dropped")
    }

    func testAWriteDuringTheSettingsReadStillLetsTheDiskScanRun() async throws {
        let runner = FakeWorktreeRunner(settings: Self.json(mode: "remove_merged", folders: [Self.build]), disk: Self.disk)
        let vm = makeVM(runner)
        await vm.loadWorktreeCleanup(projectID: 1)
        runner.holdNextSettingsRead()
        let load = Task { await vm.loadWorktreeCleanup(projectID: 1) }
        await runner.readStarted.wait()
        runner.settings = Self.json(mode: "leave", folders: [Self.build])
        await vm.setWorktreeCleanup(projectID: 1, change: .mode("leave"))
        runner.setDisk(#"{"worktrees":3,"idle":1,"cache_bytes":1000,"total_bytes":2000,"partial":false}"#)
        runner.releaseRead()
        await load.value
        XCTAssertEqual(vm.worktreeCleanup[1]?.mode, "leave", "the write's state stays")
        XCTAssertEqual(vm.worktreeDisk[1]?.worktrees, 3, "the latest load still scanned the disk")
    }

    func testALoadThatStartsWhileAWriteIsInFlightDoesNotOverwriteIt() async throws {
        let runner = FakeWorktreeRunner(settings: Self.json(mode: "remove_merged", folders: [Self.build]), disk: Self.disk)
        let vm = makeVM(runner)
        await vm.loadWorktreeCleanup(projectID: 1)
        runner.holdNextWrite()
        let write = Task { await vm.setWorktreeCleanup(projectID: 1, change: .mode("leave")) }
        await runner.writeStarted.wait()
        runner.settings = Self.json(mode: "caches_only", folders: [Self.build])
        await vm.loadWorktreeCleanup(projectID: 1)
        XCTAssertEqual(vm.worktreeCleanup[1]?.mode, "remove_merged", "a read taken while a write ran is dropped")
        runner.settings = Self.json(mode: "leave", folders: [Self.build])
        runner.releaseWrite()
        _ = await write.value
        XCTAssertEqual(vm.worktreeCleanup[1]?.mode, "leave", "the write's answer lands")
    }

    func testAFailedWriteRereadsWhatIsStored() async throws {
        let runner = FakeWorktreeRunner(settings: Self.json(folders: [Self.build]), disk: Self.disk)
        let vm = makeVM(runner)
        await vm.loadWorktreeCleanup(projectID: 1)
        runner.settings = Self.json(folders: [Self.build, Self.agentRow])
        runner.failNextWrite(CLIRunnerError.nonZeroExit(code: 1, stderr: "database is locked\n"))
        let applied = await vm.setWorktreeCleanup(projectID: 1, change: .mode("leave"))
        XCTAssertFalse(applied)
        XCTAssertEqual(vm.worktreeCleanup[1]?.folders.map(\.path), [".build", ".derived-mobile"],
                       "the screen shows what is stored, not what it last held")
        XCTAssertEqual(vm.worktreeCleanupErrors[1], "database is locked", "the write's error stays")
    }

    func testTheDraftClearsOnlyWhenItIsStillTheSubmittedText() {
        XCTAssertTrue(ProjectSetupWorktreesSection.shouldClearDraft("  src/gen ", submitted: "src/gen"))
        XCTAssertFalse(ProjectSetupWorktreesSection.shouldClearDraft("src/gen2", submitted: "src/gen"))
        XCTAssertFalse(ProjectSetupWorktreesSection.shouldClearDraft("", submitted: "src/gen"))
    }

    func testAFailedWriteNeverRunsTheDiskScan() async throws {
        let runner = FakeWorktreeRunner(settings: Self.json(folders: [Self.build]), disk: Self.disk)
        let vm = makeVM(runner)
        await vm.loadWorktreeCleanup(projectID: 1)
        let before = runner.allCalls().count
        runner.failNextWrite(CLIRunnerError.nonZeroExit(code: 1, stderr: "database is locked\n"))
        await vm.setWorktreeCleanup(projectID: 1, change: .mode("leave"))
        let after = runner.allCalls().dropFirst(before)
        XCTAssertEqual(after.count, 2, "the write and one settings re-read")
        XCTAssertFalse(after.contains { $0.contains("--disk") }, "the scan belongs to the section's load")
    }

    func testANewerWriteKeepsItsClearedErrorWhenAnOlderFailureFinishesLater() async throws {
        let runner = FakeWorktreeRunner(settings: Self.json(folders: [Self.build]), disk: Self.disk)
        let vm = makeVM(runner)
        await vm.loadWorktreeCleanup(projectID: 1)
        runner.failNextWrite(CLIRunnerError.nonZeroExit(code: 1, stderr: "database is locked\n"))
        runner.holdNextSettingsRead()
        let failing = Task { await vm.setWorktreeCleanup(projectID: 1, change: .mode("leave")) }
        await runner.readStarted.wait()
        runner.settings = Self.json(mode: "caches_only", folders: [Self.build])
        let applied = await vm.setWorktreeCleanup(projectID: 1, change: .mode("caches_only"))
        XCTAssertTrue(applied)
        runner.releaseRead()
        _ = await failing.value
        XCTAssertNil(vm.worktreeCleanupErrors[1], "the older failure does not overwrite the newer save")
        XCTAssertEqual(vm.worktreeCleanup[1]?.mode, "caches_only")
    }

    func testALoadClearsAnOldRefusal() async throws {
        let refusal = #"{"code":"not_ignored","message":"git does not ignore x."}"#
        let runner = FakeWorktreeRunner(settings: Self.json(folders: [Self.build], refused: refusal), disk: Self.disk)
        let vm = makeVM(runner)
        await vm.loadWorktreeCleanup(projectID: 1)
        await vm.setWorktreeCleanup(projectID: 1, change: .add("x"))
        XCTAssertNotNil(vm.worktreeCleanupRefusals[1])
        runner.settings = Self.json(folders: [Self.build])
        await vm.loadWorktreeCleanup(projectID: 1)
        XCTAssertNil(vm.worktreeCleanupRefusals[1], "an old refusal never sits under an empty field")
    }

    func testAFailedWritesRereadNeverReplacesANewerLoad() async throws {
        let runner = FakeWorktreeRunner(settings: Self.json(folders: [Self.build]), disk: Self.disk)
        let vm = makeVM(runner)
        await vm.loadWorktreeCleanup(projectID: 1)
        runner.failNextWrite(CLIRunnerError.nonZeroExit(code: 1, stderr: "database is locked\n"))
        runner.holdNextSettingsRead()
        let failing = Task { await vm.setWorktreeCleanup(projectID: 1, change: .mode("leave")) }
        await runner.readStarted.wait()
        // The owner reopens the screen after an agent added a folder.
        runner.settings = Self.json(folders: [Self.build, Self.agentRow])
        await vm.loadWorktreeCleanup(projectID: 1)
        runner.releaseRead()
        _ = await failing.value
        XCTAssertEqual(vm.worktreeCleanup[1]?.folders.map(\.path), [".build", ".derived-mobile"],
                       "the older re-read, answered after the newer load, is dropped")
    }

    func testTheLatestFailedWritesErrorStaysWhenAnOlderFailedWriteFinishesLater() async throws {
        let runner = FakeWorktreeRunner(settings: Self.json(folders: [Self.build]), disk: Self.disk)
        let vm = makeVM(runner)
        await vm.loadWorktreeCleanup(projectID: 1)
        runner.holdNextWrite()
        runner.failNextWrite(CLIRunnerError.nonZeroExit(code: 1, stderr: "database is locked\n"))
        let older = Task { await vm.setWorktreeCleanup(projectID: 1, change: .mode("leave")) }
        await runner.writeStarted.wait()
        runner.failNextWrite(CLIRunnerError.nonZeroExit(code: 1, stderr: "disk I/O error\n"))
        let applied = await vm.setWorktreeCleanup(projectID: 1, change: .mode("caches_only"))
        XCTAssertFalse(applied)
        XCTAssertEqual(vm.worktreeCleanupErrors[1], "disk I/O error")
        runner.releaseWrite()
        _ = await older.value
        XCTAssertEqual(vm.worktreeCleanupErrors[1], "disk I/O error",
                       "the older failure's re-read does not clear the newer write's error")
    }

    // MARK: Clean Up…

    func testCleanUpButtonOpensTheCleanupScreen() async throws {
        let runner = FakeWorktreeRunner(settings: Self.json(folders: [Self.build]), disk: Self.disk)
        let vm = makeVM(runner)
        await vm.loadWorktreeCleanup(projectID: 1)
        vm.openProjectSetup(projectID: 1)
        try section(vm).inspect().find(button: "Clean Up…").tap()
        XCTAssertEqual(vm.pageScreen(projectID: 1), .cleanUp)
    }
}

/// A fake `watchtower` for the section: `settings` answers every call without
/// `--disk`, `disk` the `--disk` one (held until released when `holdDisk`).
private final class FakeWorktreeRunner: CLIRunnerProtocol, @unchecked Sendable {
    private let lock = NSLock()
    private var _settings: String
    private var _failure: Error?
    private var calls: [[String]] = []
    private var disk: String
    private var holdDisk: Bool
    private var _writeFailure: Error?
    private var holdWrite = false
    private var _writeStarted = Signal()
    private var _writeGate = Signal()
    private var _diskFailure: Error?
    private var holdRead = false
    private var _diskStarted = Signal()
    private var _diskGate = Signal()
    private var _readStarted = Signal()
    private var _readGate = Signal()

    init(settings: String, disk: String, holdDisk: Bool = false) {
        _settings = settings
        self.disk = disk
        self.holdDisk = holdDisk
    }

    var diskStarted: Signal { lock.withLock { _diskStarted } }
    var writeStarted: Signal { lock.withLock { _writeStarted } }

    func setDisk(_ json: String) { lock.withLock { disk = json } }

    /// The next write call fails with `error` (after its hold, if held; reads are untouched).
    func failNextWrite(_ error: Error) { lock.withLock { _writeFailure = error } }

    /// The next write call waits for `releaseWrite`; its answer is taken after the wait.
    func holdNextWrite() {
        lock.withLock {
            holdWrite = true
            _writeStarted = Signal()
            _writeGate = Signal()
        }
    }

    func releaseWrite() { lock.withLock { _writeGate }.fire() }
    var readStarted: Signal { lock.withLock { _readStarted } }

    var diskFailure: Error? {
        get { lock.withLock { _diskFailure } }
        set { lock.withLock { _diskFailure = newValue } }
    }

    /// The next `--disk` call waits for `releaseDisk` (fresh latches).
    func holdNextDisk() {
        lock.withLock {
            holdDisk = true
            _diskStarted = Signal()
            _diskGate = Signal()
        }
    }

    /// The next settings read takes its answer, then waits for `releaseRead`.
    func holdNextSettingsRead() {
        lock.withLock {
            holdRead = true
            _readStarted = Signal()
            _readGate = Signal()
        }
    }

    func releaseRead() { lock.withLock { _readGate }.fire() }

    var settings: String {
        get { lock.withLock { _settings } }
        set { lock.withLock { _settings = newValue } }
    }

    var failure: Error? {
        get { lock.withLock { _failure } }
        set { lock.withLock { _failure = newValue } }
    }

    func last() -> [String]? { lock.withLock { calls.last } }
    func allCalls() -> [[String]] { lock.withLock { calls } }
    func releaseDisk() { lock.withLock { _diskGate }.fire() }

    func run(args: [String]) async throws -> Data {
        lock.withLock { calls.append(args) }
        if args.contains("--disk") {
            let (started, gate, hold, failure) = lock.withLock { (_diskStarted, _diskGate, holdDisk, _diskFailure) }
            started.fire()
            if hold { await gate.wait() }
            try Task.checkCancellation()
            if let failure { throw failure }
            return Data(lock.withLock { disk }.utf8)
        }
        if let failure { throw failure }
        let isRead = !args.contains { $0.hasPrefix("--") && $0 != "--json" }
        if !isRead {
            let (fail, hold, started, gate) = lock.withLock { () -> (Error?, Bool, Signal, Signal) in
                defer {
                    _writeFailure = nil
                    holdWrite = false
                }
                return (_writeFailure, holdWrite, _writeStarted, _writeGate)
            }
            if hold {
                started.fire()
                await gate.wait()
            }
            if let fail { throw fail }
            return Data(settings.utf8)
        }
        let answer = settings
        let (hold, started, gate) = lock.withLock { () -> (Bool, Signal, Signal) in
            let hold = holdRead && isRead
            if hold { holdRead = false }
            return (hold, _readStarted, _readGate)
        }
        if hold {
            started.fire()
            await gate.wait()
        }
        return Data(answer.utf8)
    }

    func run(args: [String], timeout: TimeInterval) async throws -> Data { try await run(args: args) }
    func run(args: [String], stdin: Data) async throws -> Data { try await run(args: args) }
}

/// A one-shot latch: `wait` returns once `fire` has been called (before or after).
private final class Signal: @unchecked Sendable {
    private let lock = NSLock()
    private var fired = false
    private var waiters: [CheckedContinuation<Void, Never>] = []

    func fire() {
        let pending = lock.withLock { () -> [CheckedContinuation<Void, Never>] in
            fired = true
            defer { waiters = [] }
            return waiters
        }
        pending.forEach { $0.resume() }
    }

    func wait() async {
        await withCheckedContinuation { (c: CheckedContinuation<Void, Never>) in
            let ready = lock.withLock { () -> Bool in
                if fired { return true }
                waiters.append(c)
                return false
            }
            if ready { c.resume() }
        }
    }
}
