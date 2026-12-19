import Foundation
import SwiftUI
import ViewInspector
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport
import XCTest

/// The launch's migrate → encrypt → compact → open order (db encryption
/// spec §6.1), the daemon-start gate around the encryption step, the quit,
/// Try Again's fresh step, the splash and the notice slot (spec §6.5). The
/// steps run against fake CLIs and children; nothing spawns a process.
@MainActor
final class DatabaseEncryptionLaunchTests: XCTestCase {
    private let calls = LaunchLog()
    private let sleeper = LaunchFakeSleeper()
    private var children: [LaunchFakeChild] = []
    private var clis: [EncryptFakeCLI] = []

    override func tearDown() async throws {
        // A child the test left running exits, so no launch stays parked.
        children.forEach { $0.exit(status: 0) }
        clis.forEach { $0.child.exit(status: 0) }
        sleeper.releaseAll()
    }

    // MARK: - Order

    func testOrderMigrateEncryptCompactOpen() async {
        let made = makeAppState()
        let launch = Task { await made.appState.migrateCompactOpen() }
        await untilTurn { made.appState.databaseEncryptionInProgress && self.calls.items.contains("encrypt run") }
        XCTAssertFalse(calls.items.contains("compaction check"), "compaction waits for the encryption")
        made.cli.child.exit(status: 0, stdout: Self.encryptedLine)
        _ = await launch.value
        XCTAssertEqual(calls.items, [
            "migrate", "encrypt check", "chatShutdown", "stopDaemon", "encrypt run", "compaction check", "open"
        ])
    }

    // MARK: - Daemon gate

    func testDaemonStartsBlockedWhileEncrypting() async throws {
        let made = makeAppState()
        let appState = made.appState
        var syncNows = 0
        appState.traySyncNow = { syncNows += 1 }
        let launch = Task { await appState.migrateCompactOpen() }
        await untilTurn { appState.databaseEncryptionInProgress && self.calls.items.contains("encrypt run") }

        appState.ensureDaemonRunning()
        try await appState.restartOnChain(made.daemon)
        await appState.syncNowFromTray()
        await appState.daemonStartChain?.value
        XCTAssertEqual(made.daemon.starts, 0)
        XCTAssertEqual(made.daemon.restarts, 0)
        XCTAssertEqual(syncNows, 0, "Sync Now waits for the encryption")

        made.cli.child.exit(status: 0, stdout: Self.encryptedLine)
        _ = await launch.value
        appState.ensureDaemonRunning()
        await appState.daemonStartChain?.value
        XCTAssertEqual(made.daemon.starts, 1, "the launch's own start goes through once the steps end")
        await appState.syncNowFromTray()
        XCTAssertEqual(syncNows, 1)
    }

    /// The encryption step stopped the daemon and the database then did not
    /// open: a finished install brings it back.
    func testDaemonRestoredAfterFailedOpenWhenEncryptionStoppedIt() async {
        let made = makeAppState()
        made.appState.onboarding.goTo(.complete)
        let launch = Task { await made.appState.migrateCompactOpen() }
        await untilTurn { self.calls.items.contains("encrypt run") }
        made.cli.child.exit(status: 0, stdout: Self.encryptedLine)
        guard case .failure(let error) = await launch.value else { return XCTFail("the fake open throws") }
        await made.appState.handleLaunchDatabaseFailure(error)
        await made.appState.daemonStartChain?.value
        XCTAssertTrue(made.appState.databaseEncryption.stoppedDaemon)
        XCTAssertFalse(made.appState.databaseCompaction.stoppedDaemon, "compaction was not due")
        XCTAssertEqual(made.daemon.starts, 1)
    }

    // MARK: - Quit

    /// ⌘Q while the step encrypts SIGTERMs the child before the daemon stop;
    /// compaction never runs, and no daemon starts after it.
    func testQuitDuringEncryptionStopsChildAndNoDaemonStarts() async throws {
        let made = makeAppState()
        made.cli.child.exitsOnTerminate = true
        let appState = made.appState
        let launch = Task { await appState.migrateCompactOpen() }
        await untilTurn { appState.databaseEncryptionInProgress && self.calls.items.contains("encrypt run") }

        await TrayAppDelegate.stopDaemonForQuit(appState) { self.calls.append("quitStopDaemon") }
        XCTAssertEqual(made.cli.child.terminateCount, 1)
        _ = await launch.value
        let items = calls.items
        XCTAssertLessThan(
            try XCTUnwrap(items.firstIndex(of: "terminate")), try XCTUnwrap(items.firstIndex(of: "quitStopDaemon")),
            "the child goes before the daemon stop"
        )
        XCTAssertFalse(items.contains("compaction check"), "a quitting launch runs no compaction")
        XCTAssertTrue(appState.quitDuringLaunchDatabaseSteps)

        appState.ensureDaemonRunning()
        await appState.daemonStartChain?.value
        XCTAssertEqual(made.daemon.starts, 0, "a quitting app starts no daemon")
    }

    // MARK: - Try Again

    /// The key screen with `.encryptionUnfinished`; Try Again runs a fresh
    /// step, whose `db encrypt --if-due` runs before the open.
    func testTryAgainRerunsEncryptionStep() async {
        let opens = KeyOpenScript([
            .failure(DatabaseKeyFailure.encryptionUnfinished(swapped: false)), .failure(CocoaError(.fileNoSuchFile))
        ])
        let made = makeAppState(open: { try opens.open() }, childExitsAtOnce: true)
        await made.appState.openDatabaseAndStartDaemon()
        XCTAssertEqual(made.appState.databaseKeyFailure, .encryptionUnfinished(swapped: false))
        XCTAssertEqual(made.appState.databaseKeyScreenModel?.actions, [.tryAgain, .reportProblem, .quit])
        let first = made.appState.databaseEncryption
        calls.clear()

        await made.appState.retryDatabaseKeyOpen()

        XCTAssertFalse(made.appState.databaseEncryption === first, "a fresh step")
        XCTAssertEqual(made.appState.databaseEncryption.phase, .finished)
        XCTAssertEqual(calls.items, ["migrate", "encrypt check", "chatShutdown", "stopDaemon", "encrypt run", "open"])
        XCTAssertEqual(opens.count, 2)
    }

    /// A run that encrypted `watchtower.db` records the done notice's key as
    /// the launch's step ends, so a Try Again that replaces the step (only
    /// its notice carries over) keeps it (spec §6.5, O11 (a)).
    func testDoneRecordedBeforeTryAgainReplacesTheStep() async {
        let opens = KeyOpenScript([
            .failure(DatabaseKeyFailure.encryptionUnfinished(swapped: false)), .failure(CocoaError(.fileNoSuchFile))
        ])
        let made = makeAppState(open: { try opens.open() }, childExitsAtOnce: true)
        await made.appState.openDatabaseAndStartDaemon()
        XCTAssertEqual(made.appState.encryptionDone.pendingKeyID, "k1", "recorded before the key screen")

        // The second run repairs the pending sidecar and encrypts no file.
        made.cli.exitsAtOnce = (0, #"{"encrypted":true,"files":[],"duration_ms":1}"#)
        await made.appState.retryDatabaseKeyOpen()

        XCTAssertNil(made.appState.databaseEncryption.done, "the fresh step encrypted nothing")
        XCTAssertEqual(made.appState.encryptionDone.pendingKeyID, "k1")
        XCTAssertEqual(
            AppState.isolatedDefaults.string(forKey: EncryptionDoneCenter.keyIDDefaultsKey), "k1",
            "kept for the next launch"
        )
    }

    /// Try Again re-runs `db encrypt --if-due` with the splash in front of
    /// the key screen: its line, and Skip from 15 s, which ends the child;
    /// then the key screen comes back (the open still fails).
    func testTryAgainShowsTheSplashWithSkipWhileEncrypting() async throws {
        let opens = KeyOpenScript([.failure(DatabaseKeyFailure.encryptionUnfinished(swapped: false))])
        let made = makeAppState(
            open: { try opens.open() }, childExitsAtOnce: true, childStatus: 1, childLine: try Self.goldenText("key_missing.json")
        )
        await made.appState.openDatabaseAndStartDaemon()
        XCTAssertEqual(screen(made.appState), .databaseKey)
        // The first run's ticker may wait on a sleep: let it see its cancel.
        sleeper.releaseAll()
        made.cli.exitsAtOnce = nil

        let retry = Task { await made.appState.retryDatabaseKeyOpen() }
        await untilTurn { made.appState.databaseEncryption.isEncrypting && self.sleeper.pendingCount == 1 }
        XCTAssertEqual(screen(made.appState), .splash, "the splash, not the key screen's spinner")
        let step = made.appState.databaseEncryption
        let splash = SplashView(compaction: made.appState.databaseCompaction, encryption: step)
        XCTAssertNoThrow(try splash.inspect().find(text: DatabaseEncryptionCopy.progressLine(bytes: 1_000, elapsedSeconds: 0)))
        XCTAssertThrowsError(try splash.inspect().find(button: "Skip for now"))
        for elapsed in 1...15 {
            sleeper.releaseOne()
            await untilTurn { step.elapsedSeconds == elapsed && self.sleeper.pendingCount == 1 }
        }
        try splash.inspect().find(button: "Skip for now").tap()
        XCTAssertEqual(made.cli.child.terminateCount, 1)

        made.cli.child.exit(status: 4, stdout: #"{"encrypted":false,"skipped":"interrupted"}"#)
        await retry.value
        XCTAssertEqual(screen(made.appState), .databaseKey)
        XCTAssertEqual(opens.count, 2)
    }

    private func screen(_ appState: AppState) -> NavigationRoot.Screen {
        NavigationRoot.screen(
            isLoading: appState.isLoading,
            ambiguousWorkspaces: appState.ambiguousWorkspaces,
            databaseKeyFailure: appState.databaseKeyFailure,
            needsOnboarding: appState.needsOnboarding,
            encrypting: appState.databaseEncryption.isEncrypting
        )
    }

    // MARK: - The key screen

    /// The swapped state whose run ended on the key error: the key screen
    /// (with Restore, the check offered it) answers it, not the failed notice.
    func testSwappedKeyFailureShowsTheKeyScreenWithoutTheFailedNotice() async throws {
        let made = makeAppState(
            check: try Self.goldenCheck("check_swapped_restore_offered.json"),
            open: { throw DatabaseKeyFailure.encryptionUnfinished(swapped: true) },
            childExitsAtOnce: true, childStatus: 1, childLine: try Self.goldenText("key_missing.json")
        )
        await made.appState.openDatabaseAndStartDaemon()
        XCTAssertEqual(made.appState.databaseKeyFailure, .encryptionUnfinished(swapped: true, restoreOffered: true))
        XCTAssertNil(made.appState.databaseEncryption.notice)
        XCTAssertEqual(
            made.appState.databaseKeyScreenModel?.actions, [.tryAgain, .restoreUnencryptedCopy, .reportProblem, .quit]
        )
    }

    // MARK: - Splash and notices

    /// The encryption line and subtitle while it encrypts, Skip from 15 s;
    /// a leftover's 0 bytes leave the size out.
    func testSplashShowsEncryptionLineAndSkipFrom15Seconds() async throws {
        let made = makeAppState(check: Self.dueCheck(dbBytes: 0))
        let step = made.appState.databaseEncryption
        let launch = Task { await made.appState.migrateCompactOpen() }
        await untilTurn { self.sleeper.pendingCount == 1 }

        let splash = SplashView(compaction: made.appState.databaseCompaction, encryption: step)
        XCTAssertNoThrow(try splash.inspect().find(text: "Encrypting your database — 0:00"))
        XCTAssertNoThrow(try splash.inspect().find(text: "This happens once, after this update."))
        XCTAssertThrowsError(try splash.inspect().find(button: "Skip for now"))
        for elapsed in 1...15 {
            sleeper.releaseOne()
            await untilTurn { step.elapsedSeconds == elapsed && self.sleeper.pendingCount == 1 }
        }
        try splash.inspect().find(button: "Skip for now").tap()
        XCTAssertEqual(made.cli.child.terminateCount, 1)

        made.cli.child.exit(status: 4, stdout: #"{"encrypted":false,"skipped":"interrupted"}"#)
        _ = await launch.value
        XCTAssertNil(SplashProgress.current(compaction: made.appState.databaseCompaction, encryption: step))
    }

    func testSplashSizeFromTheCheck() {
        XCTAssertEqual(
            DatabaseEncryptionCopy.progressLine(bytes: 1_400_000_000, elapsedSeconds: 4),
            "Encrypting your database — \(DatabaseEncryptionCopy.byteText(1_400_000_000)), 0:04"
        )
    }

    /// The daemon banner hides both; the encryption notice wins over
    /// compaction's, whose notice shows once the encryption one is dismissed.
    func testNoticePrecedence() async throws {
        XCTAssertNil(LaunchDatabaseNotice.current(daemonBannerShown: true, encryption: "e", compaction: "c"))
        XCTAssertEqual(LaunchDatabaseNotice.current(daemonBannerShown: false, encryption: "e", compaction: "c"), .encryption("e"))
        XCTAssertEqual(LaunchDatabaseNotice.current(daemonBannerShown: false, encryption: nil, compaction: "c"), .compaction("c"))
        XCTAssertNil(LaunchDatabaseNotice.current(daemonBannerShown: false, encryption: nil, compaction: nil))
        // The done notice is a Stage 3 notice: after this launch's
        // encryption notice, before compaction's.
        let done = EncryptionDoneNotice(text: "d", copiesLine: nil, deleteButton: nil, deleteError: nil, listError: nil)
        XCTAssertEqual(
            LaunchDatabaseNotice.current(daemonBannerShown: false, encryption: "e", done: done, compaction: "c"),
            .encryption("e")
        )
        XCTAssertEqual(
            LaunchDatabaseNotice.current(daemonBannerShown: false, encryption: nil, done: done, compaction: "c"), .done(done)
        )
        XCTAssertNil(LaunchDatabaseNotice.current(daemonBannerShown: true, encryption: nil, done: done, compaction: nil))

        // Both steps short of disk: two notices, the encryption one first.
        let made = makeAppState(
            check: Self.dueCheck(dbBytes: 1_000, diskOk: false),
            compaction: DiskShortCompactionCLI(calls: calls)
        )
        _ = await made.appState.migrateCompactOpen()
        let encryption = made.appState.databaseEncryption
        let compaction = made.appState.databaseCompaction
        let encryptionText = try XCTUnwrap(encryption.notice)
        let compactionText = try XCTUnwrap(compaction.notice)
        XCTAssertEqual(
            LaunchDatabaseNotice.current(daemonBannerShown: false, encryption: encryption.notice, compaction: compaction.notice),
            .encryption(encryptionText)
        )
        encryption.dismissNotice()
        XCTAssertEqual(
            LaunchDatabaseNotice.current(daemonBannerShown: false, encryption: encryption.notice, compaction: compaction.notice),
            .compaction(compactionText)
        )
    }

    // MARK: - Helpers

    nonisolated static let encryptedLine = #"{"encrypted":true,"files":["watchtower.db","agentlog.db"],"key_id":"k1","duration_ms":5}"#

    nonisolated private static let goldens = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()   // Tests
        .deletingLastPathComponent()   // WatchtowerDesktop
        .deletingLastPathComponent()   // repo root
        .appendingPathComponent("cmd/testdata/db_encrypt_answers")

    nonisolated static func goldenText(_ name: String) throws -> String {
        try String(contentsOf: goldens.appendingPathComponent(name), encoding: .utf8)
    }

    nonisolated static func goldenCheck(_ name: String) throws -> EncryptionCheck {
        try JSONDecoder().decode(EncryptionCheck.self, from: Data(goldenText(name).utf8))
    }

    nonisolated static func dueCheck(dbBytes: Int64, diskOk: Bool = true) -> EncryptionCheck {
        EncryptionCheck(
            due: true, reason: "plaintext", files: ["watchtower.db"], dbBytes: dbBytes, walBytes: 0,
            freeDiskBytes: 10 * dbBytes, needsDiskBytes: 2 * dbBytes, diskOk: diskOk, skipped: "", failures: 0,
            swapped: false, restoreOffered: false
        )
    }

    private struct Made {
        let appState: AppState
        let daemon: FakeDaemon
        let cli: EncryptFakeCLI
    }

    /// An app state whose encryption step is due (`check`) and whose
    /// compaction is not, unless a test passes its own CLI. Each step the app
    /// makes (Try Again makes another) runs the same fake CLI; with
    /// `childExitsAtOnce` every run's child exits with `childStatus` and
    /// `childLine` as it starts.
    private func makeAppState(
        check: EncryptionCheck = DatabaseEncryptionLaunchTests.dueCheck(dbBytes: 1_000),
        open: @escaping @Sendable () throws -> DatabaseManager = { throw CocoaError(.fileNoSuchFile) },
        compaction: (any CompactionCLI)? = nil,
        childExitsAtOnce: Bool = false,
        childStatus: Int32 = 0,
        childLine: String = DatabaseEncryptionLaunchTests.encryptedLine
    ) -> Made {
        let calls = calls
        let sleeper = sleeper
        let cli = EncryptFakeCLI(calls: calls, check: check)
        if childExitsAtOnce { cli.exitsAtOnce = (childStatus, childLine) }
        let makeEncryption: @MainActor () -> DatabaseEncryptionStep = {
            DatabaseEncryptionStep(
                cli: cli,
                stopDaemon: { calls.append("stopDaemon") },
                sleep: { _ in await sleeper.sleep() },
                log: { _ in }
            )
        }
        let appState = AppState.isolated(
            migrateDatabase: { calls.append("migrate") },
            openDatabase: {
                calls.append("open")
                return try open()
            },
            databaseCompaction: DatabaseCompactionStep(
                cli: compaction ?? RecordingNotDueCompactionCLI(calls: calls),
                stopDaemon: { calls.append("compaction stopDaemon") },
                sleep: { _ in await sleeper.sleep() },
                log: { _ in }
            ),
            databaseEncryption: makeEncryption
        )
        let daemon = FakeDaemon()
        appState.daemonControlOverride = daemon
        appState.daemonStartWaitBound = .milliseconds(50)
        appState.daemonStartPollInterval = .milliseconds(5)
        children.append(cli.child)
        clis.append(cli)
        return Made(appState: appState, daemon: daemon, cli: cli)
    }
}

// MARK: - Fakes

/// `db encrypt` over a scripted check and a fake child; a later run (Try
/// Again) gets a fresh child.
final class EncryptFakeCLI: EncryptionCLI, @unchecked Sendable {
    private let lock = NSLock()
    private let calls: LaunchLog
    private var checks: [EncryptionCheck]
    private var current = LaunchFakeChild(interruptedLine: #"{"encrypted":false,"skipped":"interrupted"}"#)
    private var started = false
    private var exitAtOnce: (Int32, String)?

    /// The checks in order; the last repeats.
    init(calls: LaunchLog, check: EncryptionCheck, later: [EncryptionCheck] = []) {
        self.calls = calls
        checks = [check] + later
    }

    /// The child of the run that runs now, or ran last.
    var child: LaunchFakeChild { lock.withLock { current } }

    /// Every run's child exits with this status and line as it starts.
    var exitsAtOnce: (Int32, String)? {
        get { lock.withLock { exitAtOnce } }
        set { lock.withLock { exitAtOnce = newValue } }
    }

    func check() async throws -> EncryptionCheck {
        calls.append("encrypt check")
        return lock.withLock { checks.count > 1 ? checks.removeFirst() : checks[0] }
    }

    func chatShutdown() async {
        calls.append("chatShutdown")
    }

    func startEncrypt(onPhase: @escaping @Sendable () -> Void) throws -> any CompactionChild {
        calls.append("encrypt run")
        let (child, exitNow): (LaunchFakeChild, (Int32, String)?) = lock.withLock {
            // The first run takes the child a test set up; each later run a
            // fresh one.
            if started {
                current = LaunchFakeChild(interruptedLine: #"{"encrypted":false,"skipped":"interrupted"}"#)
            }
            started = true
            return (current, exitAtOnce)
        }
        child.calls = calls
        if let (status, line) = exitNow { child.exit(status: status, stdout: line) }
        return child
    }
}

/// `db compact --check` that records itself and answers not due.
struct RecordingNotDueCompactionCLI: CompactionCLI {
    let calls: LaunchLog

    func check() async throws -> CompactionCheck {
        calls.append("compaction check")
        return try await NotDueCompactionCLI().check()
    }

    func chatShutdown() async {}

    func startCompact(onPhase: @escaping @Sendable (CompactionRunPhase) -> Void) throws -> any CompactionChild {
        throw NotDueCompactionCLI.Unexpected()
    }
}

/// `db compact --check` that is due but short of disk: a notice, no run.
private struct DiskShortCompactionCLI: CompactionCLI {
    let calls: LaunchLog

    func check() async throws -> CompactionCheck {
        calls.append("compaction check")
        return CompactionCheck(
            due: true, reason: "freelist", dbBytes: 1_000, walBytes: 0, freeDiskBytes: 100, needsDiskBytes: 2_000,
            diskOk: false
        )
    }

    func chatShutdown() async {}

    func startCompact(onPhase: @escaping @Sendable (CompactionRunPhase) -> Void) throws -> any CompactionChild {
        throw NotDueCompactionCLI.Unexpected()
    }
}
