import XCTest
import GRDB
import Observation
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// #577: the app-wide "Watchtower isn't running" banner, its Start, and the
/// one daemon start chain.
/// A suspension that ends only when opened.
@MainActor
private final class HeldGate {
    private var waiters: [CheckedContinuation<Void, Never>] = []
    private var isOpen = false

    func wait() async {
        guard !isOpen else { return }
        await withCheckedContinuation { waiters.append($0) }
    }

    func open() {
        isOpen = true
        waiters.forEach { $0.resume() }
        waiters = []
    }
}

/// A features CLI that reports memory on: a Turn on only restarts.
private final class EnabledFeaturesRunner: CLIRunnerProtocol, @unchecked Sendable {
    func run(args: [String]) async throws -> Data {
        let row = #"{"id":"memory","title":"memory","description":"d","tagline":"t","benefits":[],"icon":"i","#
            + #""state":"enabled","core":false,"parent":"","config_key":"memory.enabled","#
            + #""cost":"light","feeds_into":[],"sub_toggles":[]}"#
        return Data((#"{"features":["# + row + "]}").utf8)
    }
}

@MainActor
final class DaemonBannerTests: XCTestCase {
    private var poolPaths: [String] = []

    override func tearDown() {
        poolPaths.forEach(TestDatabase.cleanup(path:))
        poolPaths = []
        super.tearDown()
    }

    private func makePool() throws -> DatabasePool {
        let (pool, path) = try TestDatabase.createPool()
        poolPaths.append(path)
        return pool
    }

    private func makeAppState(_ daemon: FakeDaemon) -> AppState {
        let appState = AppState.isolated()
        appState.daemonControlOverride = daemon
        appState.daemonStartWaitBound = .milliseconds(200)
        appState.daemonStartPollInterval = .milliseconds(5)
        return appState
    }

    /// Waits until `condition` holds, re-checking on every change of what it
    /// reads — no deadline.
    private func waitUntil(_ condition: @escaping @MainActor () -> Bool) async {
        await untilObserved(condition)
    }

    // MARK: - Start

    /// A running daemon with nothing on the banner: Start does nothing.
    /// With a failure on the banner (a restart that did not take, the old
    /// daemon still running) Retry restarts for real and clears only on
    /// success.
    func testStartWhenAlreadyRunningIsNoFailure() async {
        let daemon = FakeDaemon()
        daemon.running = true
        let appState = makeAppState(daemon)
        appState.startDaemonFromBanner()
        await appState.daemonStartChain?.value
        XCTAssertEqual(daemon.starts, 0)
        XCTAssertEqual(daemon.restarts, 0)
        XCTAssertNil(appState.daemonStartFailure)

        appState.daemonStartFailure = "The background sync did not restart: boom"
        appState.startDaemonFromBanner()
        await appState.daemonStartChain?.value
        XCTAssertEqual(daemon.starts, 0)
        XCTAssertEqual(daemon.restarts, 1, "Retry of a restart failure restarts")
        XCTAssertNil(appState.daemonStartFailure)
    }

    func testRetryOfARestartFailureKeepsItWhenTheRestartFails() async {
        let daemon = FakeDaemon()
        daemon.running = true
        let failure = DaemonRestartError.stopTimedOut(pid: 4242)
        daemon.restartError = failure
        let appState = makeAppState(daemon)
        appState.daemonStartFailure = "The background sync did not restart: boom"
        appState.startDaemonFromBanner()
        await appState.daemonStartChain?.value
        XCTAssertEqual(daemon.restarts, 1)
        XCTAssertEqual(appState.daemonStartFailure, AppState.daemonRestartFailureText(failure))
    }

    // MARK: - Full reset

    func testFullResetDeletesNothingWhenTheDaemonDoesNotStop() async {
        let daemon = FakeDaemon()
        daemon.running = true
        daemon.stopTimesOut = true
        let appState = makeAppState(daemon)
        var removed = false
        let stopped = await appState.stopDaemonAndRemoveEverything { removed = true }
        XCTAssertFalse(stopped)
        XCTAssertFalse(removed, "nothing is deleted while the daemon may still write")
        XCTAssertEqual(daemon.stops, 1)
        XCTAssertEqual(AppState.resetDaemonDidNotStopText,
                       "The background sync did not stop, so nothing was deleted. Try again.")
    }

    func testFullResetDeletesOnceTheDaemonStopped() async {
        let daemon = FakeDaemon()
        daemon.running = true
        let appState = makeAppState(daemon)
        var removed = false
        var removedWhileRunning = true
        let stopped = await appState.stopDaemonAndRemoveEverything {
            removed = true
            removedWhileRunning = daemon.running
        }
        XCTAssertTrue(stopped)
        XCTAssertTrue(removed)
        XCTAssertFalse(removedWhileRunning, "deleted, after the stop")
        XCTAssertEqual(daemon.waits, 1)
    }

    func testStartThatStaysUpClearsTheBanner() async {
        let daemon = FakeDaemon()
        let appState = makeAppState(daemon)
        appState.startDaemonFromBanner()
        await appState.daemonStartChain?.value
        XCTAssertEqual(daemon.starts, 1)
        XCTAssertNil(appState.daemonStartFailure)
    }

    func testStartThatDiesShowsTheFailureWithLogs() async {
        let daemon = FakeDaemon()
        daemon.diesAfterStart = true
        let appState = makeAppState(daemon)
        appState.startDaemonFromBanner()
        await appState.daemonStartChain?.value
        XCTAssertEqual(appState.daemonStartFailure, AppState.daemonDiedAfterStartText)
        XCTAssertEqual(appState.daemonBanner, .failed(AppState.daemonDiedAfterStartText))
    }

    func testFailedStartShowsTheFailure() async {
        let daemon = FakeDaemon()
        daemon.startSucceeds = false
        let appState = makeAppState(daemon)
        appState.startDaemonFromBanner()
        await appState.daemonStartChain?.value
        XCTAssertEqual(appState.daemonStartFailure, AppState.daemonStartFailureText(nil))
    }

    /// Another process starts the daemon between the check and the detach, so
    /// the CLI refuses with "daemon already running": a daemon runs, which is
    /// what was asked for, so the banner stays quiet.
    func testStartThatLosesToAnotherDaemonIsNoFailure() async {
        let starts: [(AppState) -> Void] = [
            { $0.startDaemonFromBanner() }, { $0.startDaemonIfDown(caller: "test") }, { $0.ensureDaemonRunning() },
            { app in app.enqueueDaemonStart { await app.startAfterStop(app.daemonControl) } } // Slack disconnect's start
        ]
        for start in starts {
            let daemon = FakeDaemon()
            daemon.startSucceeds = false
            daemon.onStart = { daemon.running = true }
            let appState = makeAppState(daemon)
            appState.daemonManager.errorMessage = "Failed to start daemon (exit code 1): daemon already running (PID 1)"
            start(appState)
            await appState.daemonStartChain?.value
            XCTAssertEqual(daemon.starts, 1)
            XCTAssertNil(appState.daemonStartFailure)
            XCTAssertNil(appState.daemonManager.errorMessage, "the tray shows no error either")
            XCTAssertTrue(appState.daemonManager.isRunning, "the banner does not wait for the next poll")
        }
    }

    /// Slack's disconnect: a daemon that outlived the stop still syncs the
    /// removed account, so it is restarted, and a failure of that is shown.
    func testStartAfterAStopThatDidNotTakeRestarts() async {
        let daemon = FakeDaemon()
        daemon.running = true
        let appState = makeAppState(daemon)
        await appState.startAfterStop(daemon)
        XCTAssertEqual([daemon.starts, daemon.restarts], [0, 1])
        XCTAssertNil(appState.daemonStartFailure)

        daemon.restartError = DaemonRestartError.timedOut
        await appState.startAfterStop(daemon)
        XCTAssertEqual(appState.daemonStartFailure, AppState.daemonRestartFailureText(DaemonRestartError.timedOut))
    }

    /// Onboarding's finish needs a daemon that read what the steps wrote: one
    /// another process started meanwhile is restarted, not reported.
    func testBringUpThatLosesToAnotherDaemonRestartsIt() async {
        let daemon = FakeDaemon()
        daemon.startSucceeds = false
        daemon.onStart = { daemon.running = true }
        let appState = makeAppState(daemon)
        appState.bringUpDaemonInBackground(startOnly: false)
        await appState.daemonStartChain?.value
        XCTAssertEqual([daemon.starts, daemon.restarts], [1, 1])
        XCTAssertNil(appState.daemonStartFailure)
    }

    /// A start's queue item ends only once its daemon shows up, so whatever
    /// is queued behind it finds that daemon.
    func testStartsHoldTheQueueUntilTheDaemonIsUp() async {
        let starts: [(AppState) -> Void] = [
            { $0.startDaemonIfDown(caller: "test") }, { $0.ensureDaemonRunning() },
            { $0.bringUpDaemonInBackground(startOnly: false) }
        ]
        for start in starts {
            let daemon = FakeDaemon()
            daemon.runningAfterChecks = 5
            let appState = makeAppState(daemon)
            appState.daemonStartWaitBound = .seconds(5)
            start(appState)
            let seen = await appState.enqueueDaemonStart { daemon.daemonIsRunning() }.value
            XCTAssertTrue(seen)
        }
    }

    /// Two paths at once run one after the other: the second sees the
    /// first's daemon and starts nothing.
    func testStartsAreSerialized() async {
        let daemon = FakeDaemon()
        daemon.holdRestart = true
        let appState = makeAppState(daemon)
        let restart = appState.enqueueDaemonStart { try? await daemon.restartWaiting() }
        appState.startDaemonFromBanner()
        await untilObserved { daemon.isRestartParked }
        XCTAssertTrue(daemon.isRestartParked)
        XCTAssertEqual(daemon.starts, 0, "the banner's start waits for the restart")
        daemon.releaseRestart()
        await restart.value
        await appState.daemonStartChain?.value
        XCTAssertEqual(daemon.starts, 0, "already running after the restart")
        XCTAssertNil(appState.daemonStartFailure)
    }

    /// A Turn on during a banner Start waits for its alive check: its
    /// restart's stop half must not read as "started but stopped again".
    func testTurnOnDuringBannerStartIsNoFalseFailure() async {
        let appState = AppState.isolated(featuresRunner: EnabledFeaturesRunner())
        let daemon = FakeDaemon()
        appState.daemonControlOverride = daemon
        appState.daemonStartWaitBound = .seconds(5)
        appState.daemonStartPollInterval = .milliseconds(10)
        daemon.runningAfterChecks = 5
        daemon.stopsDuringRestart = true
        daemon.holdRestart = true

        appState.startDaemonFromBanner()
        let turnOn = Task { await appState.turnOnFeatureFromEmptyState("memory") }
        await untilObserved { daemon.isRestartParked }
        XCTAssertTrue(daemon.isRestartParked)
        XCTAssertEqual(daemon.starts, 1, "the banner's start ran first")
        XCTAssertNil(appState.daemonStartFailure, "its alive check ran before the restart")
        daemon.releaseRestart()
        await turnOn.value
        await appState.daemonStartChain?.value
        XCTAssertNil(appState.daemonStartFailure)
        XCTAssertNil(appState.emptyStateTurnOnError(for: "memory"))
    }

    /// A restart failure stays while the old daemon keeps running (a poll
    /// seeing it is no success); only a successful restart clears it.
    func testRestartFailureStaysUntilASuccessfulRestart() async throws {
        let daemon = FakeDaemon()
        let appState = makeAppState(daemon)
        appState.daemonManager.isRunning = true
        appState.daemonStartFailure = "The background sync did not restart: boom"
        appState.daemonManager.isRunning = true
        XCTAssertNotNil(appState.daemonStartFailure, "a running poll is not a restart")
        try await appState.restartOnChain(daemon)
        XCTAssertNil(appState.daemonStartFailure)
    }

    /// The launch start that fails says so on the banner.
    func testLaunchStartFailureShowsOnTheBanner() async {
        let daemon = FakeDaemon()
        daemon.startSucceeds = false
        let appState = makeAppState(daemon)
        appState.ensureDaemonRunning()
        await appState.ensureDaemonTask?.value
        XCTAssertEqual(appState.daemonStartFailure, AppState.daemonStartFailureText(nil))
    }

    /// The launch start fails because the old daemon is still there: that is
    /// a restart that did not take, and Retry restarts it.
    func testLaunchStartNextToTheOldDaemonIsARestartFailure() async {
        let daemon = FakeDaemon()
        daemon.running = true
        daemon.stopKeepsRunning = true
        daemon.startSucceeds = false
        let appState = makeAppState(daemon)
        appState.ensureDaemonRunning()
        await appState.ensureDaemonTask?.value
        XCTAssertEqual(appState.daemonStartFailure, AppState.daemonOldStillRunningText(nil))

        appState.startDaemonFromBanner()
        await appState.daemonStartChain?.value
        XCTAssertEqual(daemon.restarts, 1)
        XCTAssertNil(appState.daemonStartFailure)
    }

    /// Slack disconnect is one item: a banner Start enqueued meanwhile runs
    /// after its start, never between its stop and start; a failed
    /// disconnect still starts the daemon again.
    func testSlackDisconnectIsOneItem() async {
        let daemon = FakeDaemon()
        let appState = makeAppState(daemon)
        var log: [String] = []
        let gate = HeldGate()
        let (stopped, stop) = AsyncStream<Void>.makeStream()
        let disconnect = Task {
            await appState.disconnectSlackOnQueue(
                stop: {
                    log.append("stop")
                    stop.yield()
                },
                disconnect: {
                    await gate.wait()
                    log.append("disconnect")
                    return false
                },
                start: {
                    log.append("start")
                    daemon.running = true
                })
        }
        var stops = stopped.makeAsyncIterator()
        _ = await stops.next() // the item is between its stop and its start
        appState.startDaemonFromBanner()
        XCTAssertEqual(daemon.starts, 0, "the banner waits for the whole item")
        gate.open()
        let disconnected = await disconnect.value
        await appState.daemonStartChain?.value
        XCTAssertFalse(disconnected)
        XCTAssertEqual(log, ["stop", "disconnect", "start"])
        XCTAssertEqual(daemon.starts, 0, "the item's start left a daemon running")
        XCTAssertNil(appState.daemonStartFailure)
    }

    // MARK: - Owner's stop and Dismiss

    func testDismissHidesUntilANewStop() async throws {
        let appState = AppState.isolated()
        let fake = try XCTUnwrap(appState.readinessEnvironmentOverride as? FakeReadinessEnvironment)
        let center = appState.readinessCenter
        center.start(pool: try makePool())
        defer { center.stop() }
        await waitUntil { !center.readiness.isEmpty }
        appState.daemonManager.isRunning = false
        fake.daemonRunning = false
        fake.daemonNotRunningSince = fake.now.addingTimeInterval(-60)
        center.refresh()
        XCTAssertEqual(appState.daemonBanner, .stopped)

        appState.dismissDaemonBanner()
        XCTAssertNil(appState.daemonBanner)

        // A start, then a new stop: a new down stretch shows it again.
        appState.daemonManager.isRunning = true
        appState.daemonManager.isRunning = false
        XCTAssertEqual(appState.daemonBanner, .stopped)
    }

    /// One Dismiss hides a failure and "isn't running" together.
    func testDismissHidesBoth() async throws {
        let appState = try await downAppState()
        appState.daemonStartFailure = "boom"
        XCTAssertEqual(appState.daemonBanner, .failed("boom"))
        appState.dismissDaemonBanner()
        XCTAssertNil(appState.daemonBanner)
    }

    /// The daemon stopped, then a Start that fails: the failure shows.
    func testStopThenFailedStartShowsTheBanner() async throws {
        let appState = try await downAppState()
        let daemon = FakeDaemon()
        daemon.startSucceeds = false
        appState.daemonControlOverride = daemon
        XCTAssertEqual(appState.daemonBanner, .stopped)
        appState.startDaemonFromBanner()
        await appState.daemonStartChain?.value
        XCTAssertEqual(appState.daemonBanner, .failed(AppState.daemonStartFailureText(nil)))
    }

    /// A pid file that shows up late (migrations after an update) is no
    /// failure; the banner says Starting… meanwhile and ignores a second Start.
    func testSlowPidIsNoFalseFailure() async {
        let daemon = FakeDaemon()
        daemon.runningAfterChecks = 10
        let appState = makeAppState(daemon)
        appState.daemonStartWaitBound = .seconds(5)
        appState.startDaemonFromBanner()
        XCTAssertEqual(appState.daemonBanner, .starting)
        appState.startDaemonFromBanner()
        await appState.daemonStartChain?.value
        XCTAssertEqual(daemon.starts, 1, "a second Start while starting is ignored")
        XCTAssertNil(appState.daemonStartFailure)
        XCTAssertFalse(appState.isStartingDaemon)
    }

    /// An AppState whose readiness says the daemon has been down past the grace.
    private func downAppState() async throws -> AppState {
        let appState = AppState.isolated()
        appState.daemonStartWaitBound = .milliseconds(200)
        appState.daemonStartPollInterval = .milliseconds(5)
        let fake = try XCTUnwrap(appState.readinessEnvironmentOverride as? FakeReadinessEnvironment)
        let center = appState.readinessCenter
        center.start(pool: try makePool())
        addTeardownBlock { @MainActor in center.stop() }
        await waitUntil { !center.readiness.isEmpty }
        appState.daemonManager.isRunning = false
        fake.daemonRunning = false
        fake.daemonNotRunningSince = fake.now.addingTimeInterval(-60)
        center.refresh()
        return appState
    }

    // MARK: - Shown after the grace

    func testBannerFollowsNotRunningSince() async throws {
        let appState = AppState.isolated()
        XCTAssertTrue(appState.readinessEnvironmentOverride is FakeReadinessEnvironment)
        let center = appState.readinessCenter
        let fake = try XCTUnwrap(appState.readinessEnvironmentOverride as? FakeReadinessEnvironment)
        center.start(pool: try makePool())
        defer { center.stop() }
        await waitUntil { !center.readiness.isEmpty }
        XCTAssertNil(appState.daemonBanner)

        fake.daemonRunning = false
        fake.daemonNotRunningSince = fake.now.addingTimeInterval(-5)
        center.refresh()
        XCTAssertNil(appState.daemonBanner, "a restart's few seconds show nothing")

        fake.daemonNotRunningSince = fake.now.addingTimeInterval(-FeatureReadiness.daemonDownGrace)
        center.refresh()
        XCTAssertEqual(appState.daemonBanner, .stopped)

        fake.daemonRunning = true
        fake.daemonNotRunningSince = nil
        center.refresh()
        XCTAssertNil(appState.daemonBanner)
    }

    /// The live environment follows `DaemonManager`: a status flip
    /// re-evaluates without a tick (a running row is preparing only while
    /// the daemon runs).
    func testCenterReevaluatesOnDaemonManagerChange() async throws {
        let dir = NSTemporaryDirectory() + "watchtower_test_\(UUID().uuidString)"
        try FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(atPath: dir) }
        let manager = DaemonManager()
        manager.isRunning = true
        let environment = LiveReadinessEnvironment(
            daemon: manager, visibility: FeatureVisibilityStore(), configPath: dir + "/config.yaml",
            backgroundAI: { .allowedByOwner }, workspaceDir: { dir }
        )
        let pool = try makePool()
        let startedAt = ISO8601DateFormatter().string(from: Date())
        try await pool.write { db in
            try db.execute(
                sql: "INSERT INTO pipeline_runs (pipeline, status, started_at) VALUES ('knowledge-index', 'running', ?)",
                arguments: [startedAt])
        }
        let center = ReadinessCenter(environment: environment, tickInterval: .seconds(3600))
        center.start(pool: pool)
        defer { center.stop() }
        await waitUntil { if case .preparing = center.readiness(for: .knowledgeIndex) { true } else { false } }

        manager.isRunning = false
        await waitUntil { if case .preparing = center.readiness(for: .knowledgeIndex) { false } else { true } }
        XCTAssertFalse(center.daemonDown, "just went down: within the grace")
    }
}
