import Foundation
import WatchtowerCore

extension AppState {
    /// Bind status-loss reporting only once Settings actually creates its
    /// shared service; unrelated daemon observations never read configuration.
    func makeSharedConfig() -> ConfigService {
        let service = ConfigService()
        observedRoutingApplication = service.routingApplication
        observedProviderConnection = service.providerConnection
        return service
    }

    /// The daemon start chain's last item, for tests to await.
    var daemonStartChain: Task<Void, Never>? { daemonStartQueue.tail }

    /// A start or restart's failure: the app-wide banner shows it with Retry.
    /// Lives on the queue, so restarts made outside AppState (account and
    /// grant changes, Settings) land in the same banner.
    var daemonStartFailure: String? {
        get { daemonStartQueue.failure }
        set { daemonStartQueue.failure = newValue }
    }

    /// Runs `operation` on the one daemon start queue (`DaemonStartQueue`),
    /// after every earlier start or restart: the entry point for every
    /// start, restart and stop-then-start the app makes. Enqueued
    /// synchronously; await `.value` for the result.
    @discardableResult
    func enqueueDaemonStart<T: Sendable>(_ operation: @escaping @MainActor () async -> T) -> Task<T, Never> {
        daemonStartQueue.enqueue(operation)
    }

    /// A successful start or restart, on any path that reports it to the
    /// queue (`DaemonStartQueue.succeeded`), also drops the empty states'
    /// failed-restart errors: that daemon picked their feature up (#575).
    func wireDaemonStartQueue() {
        daemonStartQueue.onSuccess = { [weak self] in self?.clearRestartFailedTurnOnErrors() }
    }

    /// Starts (or, with `startOnly` false, restarts) the daemon in the
    /// background, on the start queue. The compaction gate is checked when
    /// enqueued and again when the item runs: an item queued before the step
    /// started can reach the front while it runs.
    func bringUpDaemonInBackground(startOnly: Bool) {
        guard !daemonStartBlocked("bringUpDaemonInBackground") else { return }
        let daemon = daemonControl
        enqueueDaemonStart { [weak self] in
            guard self?.daemonStartBlocked("bringUpDaemonInBackground") != true else { return }
            let up = startOnly && daemon.daemonIsRunning()
                ? true
                : await OnboardingFinishPlan.bringUpDaemon(daemon)
            guard let self else { return }
            if up {
                await waitForStartedDaemon(daemon)
                daemonStartQueue.succeeded()
            } else {
                daemonStartFailure = Self.daemonStartFailureText(daemonManager.errorMessage)
            }
        }
    }

    /// The banner's Start and Retry. With a daemon running, a failure on the
    /// banner means a restart did not take (the old daemon kept running, so
    /// a new account or feature is not wired in): Retry restarts it for real
    /// and clears only on success. A running daemon with nothing on the
    /// banner needs nothing. Otherwise it starts one and, after a detach that
    /// exited 0, waits (up to `daemonStartWaitBound`) for it to show up; only
    /// a daemon still absent then reads "started but stopped again". The
    /// banner says "Starting…" meanwhile, and a second Start is ignored.
    func startDaemonFromBanner() {
        guard !isStartingDaemon, !daemonStartBlocked("startDaemonFromBanner") else { return }
        isStartingDaemon = true
        let daemon = daemonControl
        let bound = daemonStartWaitBound
        let interval = daemonStartPollInterval
        let now = daemonStartWaitNow
        let sleep = daemonStartWaitSleep
        enqueueDaemonStart { [weak self] in
            defer { self?.isStartingDaemon = false }
            // Queued before the compaction step, run during it.
            guard self?.daemonStartBlocked("startDaemonFromBanner") != true else { return }
            if daemon.daemonIsRunning() {
                guard self?.daemonStartFailure != nil else { return }
                do {
                    // Inside this item: never `restartOnChain`, which would
                    // enqueue behind it.
                    try await daemon.restartWaiting(noSync: self?.daemonRunsWithoutSync ?? false)
                    self?.daemonStartQueue.succeeded()
                } catch {
                    self?.daemonStartFailure = Self.daemonRestartFailureText(error)
                }
                return
            }
            guard await daemon.startDetached(noSync: self?.daemonRunsWithoutSync ?? false) else {
                self?.startRefused(daemon)
                return
            }
            let up = await Self.waitUntilRunning(daemon, bound: bound, interval: interval, now: now, sleep: sleep)
            if up {
                self?.daemonStartQueue.succeeded()
            } else {
                self?.daemonStartFailure = Self.daemonDiedAfterStartText
            }
        }
    }

    /// One start inside a queue item, no daemon running: done once the daemon
    /// is up, or by `startRefused`.
    func startInItem(_ daemon: any DaemonControl) async {
        if await daemon.startDetached(noSync: daemonRunsWithoutSync) {
            await waitForStartedDaemon(daemon)
            daemonStartQueue.succeeded()
        } else {
            startRefused(daemon)
        }
    }

    /// The start half of a stop-then-start item. A daemon that outlived the
    /// stop still has what it wired at its own start: it is restarted.
    func startAfterStop(_ daemon: any DaemonControl) async {
        guard daemon.daemonIsRunning() else { return await startInItem(daemon) }
        do {
            try await daemon.restartWaiting(noSync: daemonRunsWithoutSync)
            daemonStartQueue.succeeded()
        } catch {
            daemonStartFailure = Self.daemonRestartFailureText(error)
        }
    }

    /// A start made because no daemon ran, refused by the CLI. When one runs
    /// now, another process started it in between ("daemon already running"):
    /// what was asked for is there, so nothing is shown. Else the banner says why.
    func startRefused(_ daemon: any DaemonControl) {
        if daemon.daemonIsRunning() {
            daemonManager.errorMessage = nil
            daemonManager.isRunning = true
            daemonStartQueue.succeeded()
        } else {
            daemonStartFailure = Self.daemonStartFailureText(daemonManager.errorMessage)
        }
    }

    /// Keeps a start's queue item open until its daemon shows up (the detach
    /// exits before the pid file is there), so a restart queued behind it
    /// finds a daemon to stop. One not up by the bound is left to the status
    /// poll.
    func waitForStartedDaemon(_ daemon: any DaemonControl) async {
        _ = await Self.waitUntilRunning(
            daemon, bound: min(daemonStartWaitBound, DaemonManager.daemonUpBound), interval: daemonStartPollInterval,
            now: daemonStartWaitNow, sleep: daemonStartWaitSleep)
    }

    private static func waitUntilRunning(
        _ daemon: any DaemonControl,
        bound: Duration,
        interval: Duration,
        now: () -> ContinuousClock.Instant,
        sleep: (Duration) async -> Void
    ) async -> Bool {
        let deadline = now() + bound
        while !daemon.daemonIsRunning() {
            guard now() < deadline else { return false }
            await sleep(interval)
        }
        return true
    }

    /// Dismiss hides both: the failure, and "isn't running" for this down
    /// stretch (a start, then a new stop, brings it back).
    func dismissDaemonBanner() {
        daemonStartFailure = nil
        stoppedBannerDismissedFor = daemonManager.notRunningSince
    }

    /// A restart on the start queue (a Turn on, the feature offer, Settings,
    /// the Inbox action strip): never in the middle of a banner Start's
    /// wait. A success clears the banner's failure. During the compaction
    /// step — when called, or when its queued item runs — it returns without
    /// restarting and without an error: the launch's own `ensureDaemonRunning`,
    /// after the step, starts a daemon that reads the new config.
    func restartOnChain(_ daemon: any DaemonControl) async throws {
        guard !daemonStartBlocked("restartOnChain") else { return }
        let result = await enqueueDaemonStart { [weak self] () -> Result<Bool, any Error> in
            guard self?.daemonStartBlocked("restartOnChain") != true else { return .success(false) }
            do {
                try await daemon.restartWaiting()
                return .success(true)
            } catch {
                return .failure(error)
            }
        }.value
        // A skipped restart is no success: the banner's failure stays.
        if case .success(true) = result { daemonStartQueue.succeeded() }
        _ = try result.get()
    }

    /// Connections → Slack disconnect as one item: stop, disconnect, start, so
    /// no other start lands between them. Whether the disconnect went through.
    /// The start is skipped during the compaction step.
    func disconnectSlackOnQueue(
        stop: @escaping @MainActor () async -> Void,
        disconnect: @escaping @MainActor () async -> Bool,
        start: @escaping @MainActor () async -> Void
    ) async -> Bool {
        await enqueueDaemonStart { () -> Bool in
            // Spec §7: the chat ends first; the stop is `--internal`.
            await self.shutdownChat()
            await stop()
            let done = await disconnect()
            if !self.daemonStartBlocked("Slack disconnect") { await start() }
            return done
        }.value
    }

    /// Ends every chat turn and session (spec §7): the engine's
    /// `chat_shutdown`, else `watchtower chat shutdown`. Quit, the data wipe
    /// and Slack disconnect run it before their daemon stop.
    ///
    /// `forGood` (quit, wipe): the chat client is held first — no new turn,
    /// no daemon start from a lost connection — and every daemon start is
    /// refused (`daemonStartBlocked`) until `releaseStopForGood`, so nothing
    /// brings a daemon back behind the `--internal` stop, which leaves no
    /// marker.
    func shutdownChat(forGood: Bool = false) async {
        if forGood { await beginStopForGood() }
        let client = chatClient
        await QuitCoordinator.shutdownChat(
            engine: { await client?.shutdown() ?? false },
            cli: chatShutdownCLI
        )
    }

    /// The start of a stop that ends the app (quit, wipe): the chat client
    /// refuses new turns and starts nothing, and every daemon start is
    /// refused.
    func beginStopForGood() async {
        stoppingForGood = true
        await chatClient?.holdForStop(true)
    }

    /// A wipe whose daemon did not stop: the app goes on, so its chat,
    /// its daemon starts and its recipe pushes come back.
    func releaseStopForGood() async {
        stoppingForGood = false
        await chatClient?.holdForStop(false)
        automationPushCenter?.quitGivenUp()
        syncAutomationPushCenter()
    }

    static func daemonRestartFailureText(_ error: any Error) -> String {
        "The background sync did not restart: \(error.localizedDescription)"
    }

    /// Settings → Data's full reset: end the recipe pushes, stop the daemon, wait until it is really
    /// gone, and only then `remove` everything — one start-queue item, so no
    /// start lands in between. False: it did not stop and nothing was removed.
    func stopDaemonAndRemoveEverything(_ remove: @escaping @MainActor () -> Void) async -> Bool {
        let daemon = daemonControl
        return await enqueueDaemonStart { () -> Bool in
            // Spec §7: every chat turn and session ends first — also with no
            // daemon running (the CLI reaps sessions a crash left alive), so
            // nothing writes into what is about to be removed — and no start
            // follows (the app quits after the wipe).
            await self.shutdownChat(forGood: true)
            // A push reads the database and writes into the owner's folder:
            // it is over before the daemon stops, as in the quit.
            await self.automationPushCenter?.stopForQuit()
            if daemon.daemonIsRunning() {
                await daemon.stopDaemonNow()
            }
            do {
                try await daemon.waitUntilStopped()
            } catch {
                await self.releaseStopForGood()
                return false
            }
            remove()
            return true
        }.value
    }

    /// The launch start failed while a daemon is still running (the old one,
    /// still exiting or not stopped): Retry restarts it.
    static func daemonOldStillRunningText(_ detail: String?) -> String {
        let reason = detail.map { " (\($0))" } ?? ""
        return "The background sync did not restart: the previous one is still running\(reason)."
    }

    static let resetDaemonDidNotStopText = "The background sync did not stop, so nothing was deleted. Try again."

    static func daemonStartFailureText(_ detail: String?) -> String {
        let reason = detail.map { ": \($0)." } ?? "."
        return "The background sync did not start\(reason)"
    }

    static let daemonDiedAfterStartText = "The background sync started but stopped again. The logs say why."

    /// What the app-wide banner shows: "Starting…" while the banner's Start
    /// waits, a failure (it carries the reason), else "isn't running" once
    /// readiness saw the daemon down past the grace — unless the owner
    /// dismissed this down stretch.
    var daemonBanner: DaemonBanner? {
        let since = daemonManager.notRunningSince
        let dismissed = since != nil && since == stoppedBannerDismissedFor
        return DaemonBanner.current(
            failure: daemonStartFailure,
            daemonDown: readinessCenter.daemonDown && !dismissed,
            starting: isStartingDaemon)
    }
}
