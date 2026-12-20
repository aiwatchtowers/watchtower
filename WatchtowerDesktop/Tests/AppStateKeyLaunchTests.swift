import Foundation
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerInterface
import WatchtowerTestSupport
import XCTest

/// The launch's key failure (spec §8): the key screen instead of
/// onboarding, no daemon start anywhere while it shows, Start fresh through
/// the CLI into onboarding, and Try Again / Check Again re-running the open.
/// A fake daemon and a fake CLI; nothing spawns a process.
@MainActor
final class AppStateKeyLaunchTests: XCTestCase {
    private var dbManager: DatabaseManager?
    private var dbPath: String?

    override func setUpWithError() throws {
        try super.setUpWithError()
        (dbManager, dbPath) = try TestDatabase.createDatabaseManager()
    }

    override func tearDown() async throws {
        await AppState.stopIsolatedSidebarCounts()
        if let dbPath { TestDatabase.cleanup(path: dbPath) }
    }

    private func makeAppState(_ opens: KeyOpenScript) -> (AppState, FakeDaemon) {
        let open: @Sendable () throws -> DatabaseManager = { try opens.open() }
        let appState = AppState.isolated(openDatabase: open)
        let daemon = FakeDaemon()
        appState.daemonControlOverride = daemon
        return (appState, daemon)
    }

    private func screen(_ appState: AppState) -> NavigationRoot.Screen {
        NavigationRoot.screen(
            isLoading: appState.isLoading, ambiguousWorkspaces: appState.ambiguousWorkspaces,
            databaseKeyFailure: appState.databaseKeyFailure, needsOnboarding: appState.needsOnboarding
        )
    }

    private static let startFreshLine = #"{"ok":true,"set_aside":["watchtower.db.unreadable-20261212T100000Z"]}"#

    /// A lost key on a fresh-looking install would reconcile into onboarding
    /// (step `.purpose`); it shows the key screen instead, and a daemon the
    /// launch's steps held off is not brought back.
    func testKeyFailureDoesNotReconcileOnboarding() async throws {
        let (appState, daemon) = makeAppState(KeyOpenScript([.failure(DatabaseKeyFailure.keyMissing)]))
        appState.onboarding.goTo(.purpose)
        appState.deferredRestartDuringLaunch = true

        await appState.openDatabaseAndStartDaemon()
        await appState.daemonStartChain?.value

        XCTAssertEqual(appState.databaseKeyFailure, .keyMissing)
        XCTAssertFalse(appState.needsOnboarding, "never reconciled")
        XCTAssertEqual(appState.onboarding.currentStep, .purpose)
        XCTAssertFalse(appState.isLoading)
        XCTAssertNil(appState.databaseManager)
        XCTAssertEqual(screen(appState), .databaseKey)
        XCTAssertEqual(daemon.starts + daemon.restarts, 0)
    }

    /// Every start entry is a no-op while the key screen shows, the tray's
    /// Sync Now, Pause and Resume included.
    func testKeyFailureBlocksDaemonStarts() async throws {
        let (appState, daemon) = makeAppState(KeyOpenScript([.failure(DatabaseKeyFailure.locked)]))
        appState.onboarding.goTo(.complete)
        await appState.openDatabaseAndStartDaemon()
        XCTAssertEqual(appState.databaseKeyFailure, .locked)
        let tower = TowerFakeTransport()
        appState.towerClient = TowerClient(transport: tower, clock: ContinuousClock(), restartDaemon: nil, startDaemon: nil)
        var syncNows = 0
        appState.traySyncNow = { syncNows += 1 }

        appState.ensureDaemonRunning()
        appState.bringUpDaemonInBackground(startOnly: true)
        appState.bringUpDaemonInBackground(startOnly: false)
        appState.startDaemonFromBanner()
        appState.startDaemonIfDown(caller: "test")
        try await appState.restartOnChain(daemon)
        let restarted = await appState.restartDaemonForTower()
        XCTAssertFalse(restarted)
        await appState.startDaemonForTower()
        appState.deferredRestartDuringLaunch = true
        appState.restoreDaemonStoppedForCompaction()
        appState.startChatDaemon()
        await appState.syncNowFromTray()
        await appState.pauseSync()
        await appState.resumeSync()
        await appState.daemonStartChain?.value

        XCTAssertEqual(daemon.starts, 0)
        XCTAssertEqual(daemon.restarts, 0)
        XCTAssertEqual(daemon.stops, 0)
        XCTAssertEqual(syncNows, 0)
        XCTAssertFalse(tower.requests.contains { $0.command.hasPrefix("sync.") })
    }

    /// On a finished install: Start fresh runs the CLI, then onboarding from
    /// its first step (the persisted `.complete` no longer keeps it out).
    func testStartFreshRunsCLIThenOnboarding() async throws {
        let (appState, daemon) = makeAppState(KeyOpenScript([.failure(DatabaseKeyFailure.keyMissing)]))
        appState.onboarding.goTo(.complete)
        await appState.openDatabaseAndStartDaemon()
        XCTAssertEqual(screen(appState), .databaseKey)
        let cli = FakeCLIRunner(stdout: Data(Self.startFreshLine.utf8))
        appState.startFreshRunner = { cli }

        await appState.startFreshFromKeyScreen()

        XCTAssertEqual(cli.invocations, [["db", "start-fresh", "--json"]])
        XCTAssertTrue(appState.needsOnboarding)
        XCTAssertEqual(appState.onboarding.currentStep, .purpose)
        XCTAssertEqual(OnboardingStateMachineV2(defaults: AppState.isolatedDefaults).currentStep, .purpose, "persisted")
        XCTAssertNil(appState.databaseManager)
        XCTAssertNil(appState.databaseKeyFailure)
        XCTAssertNil(appState.startFreshError)
        XCTAssertEqual(screen(appState), .onboarding)
        await appState.daemonStartChain?.value
        XCTAssertEqual(daemon.starts + daemon.restarts, 0, "onboarding's open starts it, not Start fresh")
    }

    /// Start fresh offered only when the key is lost: a locked Keychain never
    /// runs the CLI.
    func testStartFreshNeedsALostKey() async throws {
        let (appState, _) = makeAppState(KeyOpenScript([.failure(DatabaseKeyFailure.locked)]))
        await appState.openDatabaseAndStartDaemon()
        let cli = FakeCLIRunner(stdout: Data(Self.startFreshLine.utf8))
        appState.startFreshRunner = { cli }

        await appState.startFreshFromKeyScreen()

        XCTAssertTrue(cli.invocations.isEmpty)
        XCTAssertEqual(appState.databaseKeyFailure, .locked)
    }

    /// From onboarding's finish: Start fresh goes back to the first step.
    func testStartFreshFromOnboardingRestartsAtPurpose() async throws {
        let (appState, _) = makeAppState(KeyOpenScript([.failure(DatabaseKeyFailure.wrongKey)]))
        appState.isLoading = false // the launch landed in onboarding
        appState.needsOnboarding = true
        appState.onboarding.goTo(.connect)
        await appState.leaveOnboardingStep(.connect, route: OnboardingRoute(goals: [.tasksAndJira])) {}
        XCTAssertEqual(appState.databaseKeyFailure, .wrongKey)
        XCTAssertEqual(appState.databaseKeyFailureSource, .onboarding)
        XCTAssertEqual(appState.onboarding.currentStep, .connect)
        let cli = FakeCLIRunner(stdout: Data(Self.startFreshLine.utf8))
        appState.startFreshRunner = { cli }

        await appState.startFreshFromKeyScreen()

        XCTAssertEqual(cli.invocations.count, 1)
        XCTAssertEqual(appState.onboarding.currentStep, .purpose)
        XCTAssertTrue(appState.needsOnboarding)
        XCTAssertNil(appState.databaseKeyFailure)
        XCTAssertEqual(screen(appState), .onboarding)
    }

    /// A refusal keeps the key screen with the CLI's sentence; nothing else
    /// changes.
    func testStartFreshFailureStaysOnScreen() async throws {
        let (appState, _) = makeAppState(KeyOpenScript([.failure(DatabaseKeyFailure.keyMissing)]))
        appState.onboarding.goTo(.complete)
        await appState.openDatabaseAndStartDaemon()
        let message = "Watchtower's background sync is running. Stop it (watchtower sync stop) and try again."
        let line = #"{"ok":false,"error":"daemon_running","message":"\#(message)"}"#
        let cli = FakeCLIRunner(stdout: Data(line.utf8))
        appState.startFreshRunner = { cli }

        await appState.startFreshFromKeyScreen()

        XCTAssertEqual(appState.startFreshError, message)
        XCTAssertEqual(appState.databaseKeyFailure, .keyMissing)
        XCTAssertEqual(appState.onboarding.currentStep, .complete)
        XCTAssertFalse(appState.needsOnboarding)
        XCTAssertEqual(screen(appState), .databaseKey)
        XCTAssertFalse(appState.isDatabaseKeyActionRunning)
    }

    /// A CLI that is missing or fails to run is a failure on screen, never a
    /// silent success.
    func testStartFreshWithoutCLIStaysOnScreen() async throws {
        let (appState, _) = makeAppState(KeyOpenScript([.failure(DatabaseKeyFailure.keyMissing)]))
        await appState.openDatabaseAndStartDaemon()
        appState.startFreshRunner = { nil }

        await appState.startFreshFromKeyScreen()

        XCTAssertNotNil(appState.startFreshError)
        XCTAssertEqual(appState.databaseKeyFailure, .keyMissing)
    }

    /// Try Again after a locked Keychain: the launch's open runs again and
    /// its success starts the daemon once.
    func testTryAgainReopens() async throws {
        let manager = try XCTUnwrap(dbManager)
        let opens = KeyOpenScript([.failure(DatabaseKeyFailure.locked), .success(manager)])
        let (appState, daemon) = makeAppState(opens)
        appState.onboarding.goTo(.complete)
        await appState.openDatabaseAndStartDaemon()
        XCTAssertEqual(screen(appState), .databaseKey)

        await appState.retryDatabaseKeyOpen()
        await appState.daemonStartChain?.value

        XCTAssertEqual(opens.count, 2)
        XCTAssertNil(appState.databaseKeyFailure)
        XCTAssertNotNil(appState.databaseManager)
        XCTAssertEqual(screen(appState), .main)
        XCTAssertEqual(daemon.starts, 1)
    }

    /// Check Again with the key still missing stays (and starts nothing);
    /// once it is back (a returned key), the database opens.
    func testCheckAgainReopens() async throws {
        let manager = try XCTUnwrap(dbManager)
        let opens = KeyOpenScript([
            .failure(DatabaseKeyFailure.keyMissing), .failure(DatabaseKeyFailure.keyMissing), .success(manager)
        ])
        let (appState, daemon) = makeAppState(opens)
        appState.onboarding.goTo(.complete)
        await appState.openDatabaseAndStartDaemon()

        await appState.retryDatabaseKeyOpen()
        await appState.daemonStartChain?.value
        XCTAssertEqual(appState.databaseKeyFailure, .keyMissing)
        XCTAssertEqual(daemon.starts, 0)

        await appState.retryDatabaseKeyOpen()
        await appState.daemonStartChain?.value
        XCTAssertEqual(opens.count, 3)
        XCTAssertNil(appState.databaseKeyFailure)
        XCTAssertEqual(screen(appState), .main)
        XCTAssertEqual(daemon.starts, 1)
    }

    /// A re-open that now fails for another reason leaves the key screen for
    /// that error's usual path.
    func testRetryWithAnotherErrorLeavesTheKeyScreen() async throws {
        let opens = KeyOpenScript([
            .failure(DatabaseKeyFailure.locked), .failure(WatchtowerDatabaseError.ambiguousWorkspace(["a", "b"]))
        ])
        let (appState, _) = makeAppState(opens)
        await appState.openDatabaseAndStartDaemon()

        await appState.retryDatabaseKeyOpen()

        XCTAssertNil(appState.databaseKeyFailure)
        XCTAssertEqual(screen(appState), .ambiguousWorkspace)
    }
}

/// The opens a test scripts, in order; the last repeats.
final class KeyOpenScript: @unchecked Sendable {
    private let lock = NSLock()
    private var results: [Result<DatabaseManager, any Error>]
    private var opens = 0

    init(_ results: [Result<DatabaseManager, any Error>]) {
        self.results = results
    }

    var count: Int { lock.withLock { opens } }

    func open() throws -> DatabaseManager {
        let result = lock.withLock {
            opens += 1
            return results.count > 1 ? results.removeFirst() : results[0]
        }
        return try result.get()
    }
}
