import Foundation
import Observation
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

extension AppState {
    /// An AppState for tests: its onboarding state lives in a throwaway
    /// suite, not the test runner's `.standard` domain (the v2 machine writes
    /// its step and drops the legacy keys on init), and nothing it would
    /// start on its own spawns a process or asks macOS for a permission —
    /// the people load, completion's daemon start and the app-wide DB wiring
    /// are no-ops unless a test passes its own. The workbench page's state
    /// (layouts, inspector) lives in the same suite. One suite per test
    /// process, emptied per instance, so a run leaves no per-test plist
    /// behind. Readiness reads a fake environment, never the live config,
    /// workspace directory or stamps; Home's Getting ready memory lives in
    /// the same suite. The launch's migration is a no-op and its encryption
    /// and compaction steps check fake CLIs that report not due, unless a
    /// test passes its own; the key screen's restore runs a CLI that refuses,
    /// and the done notice's `db plaintext-copies` one that finds nothing.
    static func isolated(
        migrateDatabase: @escaping @Sendable () -> Void = {},
        openDatabase: @escaping @Sendable () throws -> DatabaseManager = { throw CocoaError(.fileNoSuchFile) },
        databaseCompaction: DatabaseCompactionStep? = nil,
        databaseEncryption: (@MainActor () -> DatabaseEncryptionStep)? = nil,
        databaseRestoreCLI: (any DatabaseRestoreCLI)? = nil,
        encryptionDoneCLI: (any PlaintextCopiesCLI)? = nil,
        peopleRosterRun: @escaping PeopleRosterLoad.Run = { _, _ in (0, "") },
        featuresRunner: any CLIRunnerProtocol = FakeCLIRunner(stdout: Data(#"{"features":[]}"#.utf8)),
        managedPolicy: [String: Any] = [:],
        onboardingGoals: ((UserDefaults) -> OnboardingGoalsModel)? = nil
    ) -> AppState {
        UserDefaults.standard.removePersistentDomain(forName: isolatedSuiteName)
        let defaults = isolatedDefaults
        let appState = AppState(
            onboardingDefaults: defaults,
            workbenchDefaults: defaults,
            migrateDatabase: migrateDatabase,
            openDatabase: openDatabase,
            databaseCompaction: databaseCompaction ?? DatabaseCompactionStep(
                cli: NotDueCompactionCLI(), stopDaemon: {}, sleep: { _ in }, log: { _ in }
            ),
            databaseEncryption: databaseEncryption ?? {
                // Not due: the ticker never starts, so the sleep never runs.
                DatabaseEncryptionStep(cli: NotDueEncryptionCLI(), stopDaemon: {}, sleep: { _ in }, log: { _ in })
            },
            databaseRestoreCLI: databaseRestoreCLI ?? NoRestoreCLI(),
            encryptionDoneCLI: encryptionDoneCLI ?? NoCopiesCLI(),
            peopleRosterRun: peopleRosterRun,
            featureManager: FeatureManagerService(runner: featuresRunner),
            onboardingGoals: onboardingGoals?(defaults)
        ) { managedPolicy } // never this Mac's managed preferences
        appState.daemonControlOverride = FakeDaemon()
        appState.modelCatalogLaunchOverride = {} // never runs the CLI
        appState.consentCatalogReloadOverride = { true } // the seeded catalog stands for the read
        let wipe = FakeCLIRunner()
        appState.findWipeLLMRunner = { wipe } // never wipes a real workspace
        appState.daemonStartQueue = DaemonStartQueue()
        appState.wireAppDatabaseOverride = { _ in }
        appState.serveAgentBrowserOverride = { _ in } // never a socket…
        appState.agentBrowserTry = AgentBrowserHome.OnlyTry() // …nor this process's only try
        appState.chatShutdownCLI = {} // never `watchtower chat shutdown` on this Mac
        appState.readinessEnvironmentOverride = FakeReadinessEnvironment()
        appState.homeDefaultsOverride = defaults
        appState.welcomeTourDefaults = defaults // never this Mac's tour flag
        appState.launchStepsDBPathOverride = { "/isolated/watchtower.db" }
        // Never reads this Mac's recovery file nor runs its CLI.
        appState.databaseKeyRecovery.readFile = { .absent }
        appState.databaseKeyRecovery.cli = { nil }
        // The Home card reads no live sidecar; its memory is in Home's suite.
        appState.databaseKeyRecovery.readSidecar = { nil }
        // The banner Start's wait for the daemon runs on a clock that moves
        // only when slept on: its bound is a count of polls, not real time.
        let startClock = SleptOnClock()
        appState.daemonStartWaitNow = { startClock.now }
        appState.daemonStartWaitSleep = { await startClock.sleep($0) }
        isolatedAppStates.append(WeakAppState(appState))
        return appState
    }

    /// Stops the sidebar counts of every `isolated()` app state made since
    /// the last call (`stopSidebarCounts()`), for a test case whose tearDown
    /// deletes the database after an onboarding finish built them.
    static func stopIsolatedSidebarCounts() async {
        let made = isolatedAppStates
        isolatedAppStates = []
        for state in made.compactMap(\.value) {
            await state.stopSidebarCounts()?.value
        }
    }

    /// The suite `isolated()` hands out. Preferences are shared across
    /// processes, and several test processes run at once: the shards of one
    /// run (scripts/swift-test-sharded.sh, WATCHTOWER_TEST_SHARD) and the
    /// gates of other worktrees on the same machine, whose shard numbers
    /// repeat. One fixed name would let another process's `isolated()` empty
    /// this one's live suite (a flaky "inspector flag gone" in
    /// WorkbenchesViewModelDeleteTests), so the name carries the pid, and an
    /// exit hook removes the plist.
    static let isolatedSuiteName: String = {
        let shard = ProcessInfo.processInfo.environment["WATCHTOWER_TEST_SHARD"].map { ".shard\($0)" } ?? ""
        let name = "WatchtowerDesktopTests.onboarding\(shard).pid\(ProcessInfo.processInfo.processIdentifier)"
        atexit {
            let name = AppState.isolatedSuiteName
            UserDefaults.standard.removePersistentDomain(forName: name)
            UserDefaults.standard.synchronize()
            let plist = NSHomeDirectory() + "/Library/Preferences/\(name).plist"
            try? FileManager.default.removeItem(atPath: plist)
        }
        return name
    }()

    static var isolatedDefaults: UserDefaults {
        UserDefaults(suiteName: isolatedSuiteName) ?? .standard
    }

    /// Stops the sidebar counts `completeOnboarding()` builds before the
    /// test's database goes (board #526): the build is cancelled — one not
    /// started yet builds nothing — and a built view model stops observing.
    /// Returns the build, for an async test to await.
    @discardableResult
    func stopSidebarCounts() -> Task<Void, Never>? {
        let setup = sidebarCountsSetup
        setup?.cancel()
        sidebarCountsViewModel?.stopObserving()
        return setup
    }
}

/// A clock that moves only when slept on: `sleep` adds its duration to `now`
/// and returns at once (after a yield, as a real sleep would let others run).
@MainActor
final class SleptOnClock {
    private(set) var now = ContinuousClock.now

    func sleep(_ duration: Duration) async {
        now += duration
        await Task.yield()
    }
}

/// Counts the daemon calls; `running` is what it reports, `startSucceeds`
/// and `restartError` what start and restart do. `holdRestart` parks a
/// restart until `releaseRestart()`.
@MainActor
@Observable
final class FakeDaemon: DaemonControl {
    var running = false
    var startSucceeds = true
    /// The start exits 0 but the daemon is gone right after.
    var diesAfterStart = false
    /// A restart reports the daemon down while it runs (its stop half).
    var stopsDuringRestart = false
    /// A stop leaves the old daemon running (still exiting, or it ignored it).
    var stopKeepsRunning = false
    /// After a start, this many `daemonIsRunning()` reads still say no (a
    /// slow pid file).
    var runningAfterChecks = 0
    private var pendingChecks = 0
    var restartError: Error?
    var holdRestart = false
    /// The stopped daemon's process never goes.
    var stopTimesOut = false
    private(set) var waits = 0
    private(set) var starts = 0
    /// Each start's `noSync`, in order.
    private(set) var startNoSync: [Bool] = []
    /// Each restart's `noSync`, in order.
    private(set) var restartNoSync: [Bool] = []
    /// Told at each start, before it returns (what the launch did before it).
    var onStart: (() -> Void)?
    /// A start parks until `releaseStart()`.
    var holdStart = false
    private var parkedStart: CheckedContinuation<Void, Never>?
    private(set) var restarts = 0
    private(set) var stops = 0
    /// The most restarts ever running at once (a start queue runs one).
    private(set) var mostRestartsAtOnce = 0
    private var restartsNow = 0
    private var parked: CheckedContinuation<Void, Never>?

    var isRestartParked: Bool { parked != nil }

    func daemonIsRunning() -> Bool {
        guard pendingChecks == 0 else {
            pendingChecks -= 1
            return false
        }
        return running
    }

    var isStartParked: Bool { parkedStart != nil }

    func startDetached(noSync: Bool) async -> Bool {
        starts += 1
        startNoSync.append(noSync)
        onStart?()
        if holdStart {
            await withCheckedContinuation { parkedStart = $0 }
        }
        // A failed start leaves whatever ran before as it was.
        if startSucceeds { running = !diesAfterStart }
        if startSucceeds { pendingChecks = runningAfterChecks }
        return startSucceeds
    }

    func restartWaiting(noSync: Bool) async throws {
        restarts += 1
        restartNoSync.append(noSync)
        restartsNow += 1
        mostRestartsAtOnce = max(mostRestartsAtOnce, restartsNow)
        defer { restartsNow -= 1 }
        if stopsDuringRestart { running = false }
        if holdRestart {
            await withCheckedContinuation { parked = $0 }
        }
        if let restartError { throw restartError }
        running = true
    }

    func stopDaemonNow() async {
        stops += 1
        if !stopKeepsRunning { running = false }
    }

    func waitUntilStopped() async throws {
        waits += 1
        if stopTimesOut { throw DaemonRestartError.stopTimedOut(pid: 4242) }
    }

    func releaseStart() {
        parkedStart?.resume()
        parkedStart = nil
    }

    func releaseRestart() {
        parked?.resume()
        parked = nil
    }
}

/// `db compact --check` on a database that needs nothing.
struct NotDueCompactionCLI: CompactionCLI {
    struct Unexpected: Error {}

    func check() async throws -> CompactionCheck {
        CompactionCheck(
            due: false, reason: "", dbBytes: 0, walBytes: 0, freeDiskBytes: 0, needsDiskBytes: 0, diskOk: true
        )
    }

    func chatShutdown() async {}

    func startCompact(onPhase: @escaping @Sendable (CompactionRunPhase) -> Void) throws -> any CompactionChild {
        throw Unexpected()
    }
}

/// `db encrypt --check` on a workspace with nothing to encrypt.
struct NotDueEncryptionCLI: EncryptionCLI {
    struct Unexpected: Error {}

    func check() async throws -> EncryptionCheck {
        EncryptionCheck(
            due: false, reason: "", files: [], dbBytes: 0, walBytes: 0, freeDiskBytes: 0, needsDiskBytes: 0,
            diskOk: true, skipped: "", failures: 0, swapped: false, restoreOffered: false
        )
    }

    func chatShutdown() async {}

    func startEncrypt(onPhase: @escaping @Sendable () -> Void) throws -> any CompactionChild {
        throw Unexpected()
    }
}

/// The key screen's restore in tests that do not script it: never this
/// Mac's CLI.
struct NoRestoreCLI: DatabaseRestoreCLI {
    struct Unexpected: Error {}

    func restorePlaintext() async throws -> RestoreAnswer {
        throw Unexpected()
    }
}

/// `db plaintext-copies` that finds nothing and never deletes.
struct NoCopiesCLI: PlaintextCopiesCLI {
    struct Unexpected: Error {}

    func listCopies() async throws -> [PlaintextCopy] { [] }

    func deleteCopies(_ names: [String]) async throws -> PlaintextCopiesDeleteAnswer {
        throw Unexpected()
    }
}

@MainActor private var isolatedAppStates: [WeakAppState] = []

private struct WeakAppState {
    weak var value: AppState?

    init(_ value: AppState) {
        self.value = value
    }
}
