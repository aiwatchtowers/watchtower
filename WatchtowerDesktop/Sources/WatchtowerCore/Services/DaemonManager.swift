import Foundation

// MARK: - DaemonRestartError

/// Why `DaemonManager.restart()` failed to leave a live daemon behind.
package enum DaemonRestartError: LocalizedError, Equatable {
    /// `sync stop` returned non-zero and the daemon still had not exited by
    /// `restartStopGrace` — `--detach` was never attempted, since starting
    /// one next to a process that might still be live would risk two
    /// daemons. `pid` is nil only if the pid file vanished between the
    /// timeout firing and the diagnostic re-read (the process is still gone
    /// either way).
    case stopTimedOut(pid: pid_t?)
    /// `sync --daemon --detach` itself exited non-zero.
    case startFailed(status: Int32, stderr: String)
    /// No `watchtower` binary was resolvable at all — `restart()` did
    /// nothing, which must not read as a quiet success.
    case cliNotFound
    /// A `watchtower` call did not finish within `cliCallTimeout`; it was
    /// stopped and reaped before this was thrown.
    case timedOut

    package var errorDescription: String? {
        switch self {
        case .stopTimedOut(let pid):
            let who = pid.map { "pid \($0)" } ?? "the old daemon"
            let graceSeconds = Int(DaemonManager.restartStopGrace.components.seconds)
            return "Daemon restart: \(who) did not stop within \(graceSeconds)s; refusing to start a second daemon"
        case let .startFailed(status, stderr):
            return DaemonManager.startFailureMessage(status: status, stderr: stderr)
        case .cliNotFound:
            return "watchtower binary not found in PATH"
        case .timedOut:
            return "a watchtower command did not finish within \(DaemonManager.cliCallTimeout.components.seconds) s and was stopped"
        }
    }
}

// MARK: - PidWaitOutcome

/// Result of `DaemonManager.waitForPidDeath`.
enum PidWaitOutcome: Equatable {
    case died
    case timedOut
}

@MainActor
@Observable
package final class DaemonManager {
    package var isRunning = false {
        didSet {
            if isRunning {
                if notRunningSince != nil { notRunningSince = nil }
            } else if notRunningSince == nil {
                notRunningSince = Date()
            }
            if isRunning != oldValue { onRunningChanged?(isRunning) }
        }
    }
    /// Since when the daemon has been seen down: set by the first status
    /// read (or stop) that finds it not running, cleared when it runs. nil
    /// before the first read, so a launch never reads as "down" before
    /// anything was checked. Readiness waits `FeatureReadiness.daemonDownGrace`
    /// on it, so a restart does not flicker.
    package private(set) var notRunningSince: Date?
    /// Called when `isRunning` flips (the status poll included).
    @ObservationIgnored package var onRunningChanged: (@MainActor (Bool) -> Void)?
    /// Called when the status poll sees a newer `lastSyncTime`: a sync cycle
    /// finished, so rows the daemon wrote from its process are there to read.
    @ObservationIgnored package var onSyncFinished: (@MainActor () -> Void)?
    /// The daemon's live sync heartbeat, refreshed by `checkStatus()`. nil when
    /// no heartbeat file exists yet (no sync has run since the daemon shipped
    /// this file) — read it through `SyncProgress.isSyncing`, never through
    /// `active` alone.
    package var syncProgress: SyncProgress?
    package var lastSyncTime: Date?
    package var watchtowerPath: String?
    package var errorMessage: String?

    private var pollTask: Task<Void, Never>?

    package init() {
        // Defer path lookup to first use to avoid blocking init
    }

    package func resolvePathIfNeeded() {
        guard watchtowerPath == nil else { return }
        watchtowerPath = Self.findWatchtowerSync()
    }

    package func startPolling() {
        resolvePathIfNeeded()
        pollTask?.cancel()
        pollTask = Task { [weak self] in
            while !Task.isCancelled {
                self?.checkStatus()
                try? await Task.sleep(for: .seconds(10))
            }
        }
    }

    package func stopPolling() {
        pollTask?.cancel()
        pollTask = nil
    }

    package func checkStatus() {
        isRunning = Self.isDaemonRunning()
        syncProgress = Self.readSyncProgress()
        let previous = lastSyncTime
        lastSyncTime = Self.readLastSyncTime() ?? lastSyncTime
        // A first sync (no previous time) counts too; at most one extra refresh.
        if let latest = lastSyncTime, previous.map({ latest > $0 }) ?? true { onSyncFinished?() }
    }

    /// When the active workspace's last sync finished: `last_sync.json` is
    /// written at the end of every run (and only then). nil before the
    /// first one.
    nonisolated package static func readLastSyncTime() -> Date? {
        guard let dir = Constants.activeWorkspaceDir(),
              let attributes = try? FileManager.default.attributesOfItem(atPath: "\(dir)/last_sync.json")
        else { return nil }
        return attributes[.modificationDate] as? Date
    }

    /// Reads the active workspace's sync heartbeat. Scoped to the active
    /// workspace (not a scan of every workspace dir, unlike the PID check):
    /// another workspace's stale heartbeat would misreport this one's state.
    nonisolated package static func readSyncProgress() -> SyncProgress? {
        guard let dir = Constants.activeWorkspaceDir(),
              let data = FileManager.default.contents(atPath: "\(dir)/sync_progress.json")
        else { return nil }
        return try? JSONDecoder().decode(SyncProgress.self, from: data)
    }

    /// Asks the running daemon to sync now (SIGUSR1 via the CLI) instead of
    /// waiting for its next poll. Does nothing useful without a daemon — the
    /// CLI exits non-zero, which lands in `errorMessage` — because the daemon
    /// holds an exclusive lock on syncing.
    package func syncNow() async {
        resolvePathIfNeeded()
        guard let path = watchtowerPath else {
            errorMessage = "watchtower binary not found in PATH"
            return
        }
        do {
            let status = try await Self.runProcess(path: path, arguments: ["sync", "--now"])
            errorMessage = status == 0 ? nil : "Failed to request a sync (exit code \(status))"
            if status == 0 {
                checkStatus()
            }
        } catch {
            errorMessage = error.localizedDescription
        }
    }

    // C4 fix: async to avoid blocking main thread
    /// `noSync` starts it with `--no-sync` (the app's start before
    /// onboarding finishes): the socket serves, no sync cycle runs.
    package func startDaemon(noSync: Bool = false) async {
        resolvePathIfNeeded()
        guard let path = watchtowerPath else {
            errorMessage = "watchtower binary not found in PATH"
            return
        }

        do {
            let result = try await Self.launchDetachedDaemon(path: path, noSync: noSync)
            if result.status == 0 {
                isRunning = true
                errorMessage = nil
            } else {
                errorMessage = Self.startFailureMessage(status: result.status, stderr: result.stderr)
            }
        } catch {
            errorMessage = error.localizedDescription
        }
    }

    /// The Settings error line for a failed start. The CLI's stderr is the
    /// only diagnostic when `sync --daemon --detach` rejects the config: that
    /// happens before the daemon opens daemon.log, so the log stays empty.
    nonisolated static func startFailureMessage(status: Int32, stderr: String) -> String {
        let detail = stderr.trimmingCharacters(in: .whitespacesAndNewlines)
        let base = "Failed to start daemon (exit code \(status))"
        return detail.isEmpty ? base : "\(base): \(detail)"
    }

    // C4 fix: async to avoid blocking main thread
    package func stopDaemon() async {
        guard let path = watchtowerPath else { return }

        do {
            let status = try await Self.runProcess(path: path, arguments: ["sync", "stop", "--internal"])
            if status == 0 {
                isRunning = false
                errorMessage = nil
            } else {
                errorMessage = "Failed to stop daemon (exit code \(status))"
            }
        } catch {
            errorMessage = error.localizedDescription
        }
    }

    /// The one place CLI subprocesses are configured (working directory, muted
    /// output), shared by the unbounded `runProcess` and the bounded stop.
    nonisolated private static func makeProcess(path: String, arguments: [String]) -> Process {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: path)
        process.currentDirectoryURL = Constants.processWorkingDirectory()
        process.arguments = arguments
        process.environment = Constants.appEnvironment() // #3057: no agent marker reaches the CLI
        process.standardOutput = FileHandle.nullDevice
        process.standardError = FileHandle.nullDevice
        return process
    }

    /// The bound on one `watchtower` call (`sync stop`, `sync --daemon
    /// --detach`, `sync --now`): a hung CLI is stopped, so a daemon start
    /// queue item always ends.
    package nonisolated static let cliCallTimeout: Duration = .seconds(60)

    /// Run a process off the main thread, bounded by `timeout`.
    nonisolated static func runProcess(
        path: String, arguments: [String], timeout: Duration = cliCallTimeout
    ) async throws -> Int32 {
        let process = makeProcess(path: path, arguments: arguments)
        try process.run()
        try await waitOrStop(process, timeout: timeout)
        return process.terminationStatus
    }

    /// Waits for `process` up to `timeout`. Past it: SIGTERM, then SIGKILL
    /// after 2 s, then waits for the exit and throws `.timedOut` — the
    /// caller never moves on with the child still alive. (Only the CLI
    /// process itself: a daemon `--detach` already handed off must survive.)
    nonisolated static func waitOrStop(_ process: Process, timeout: Duration) async throws {
        let clock = ContinuousClock()
        let start = clock.now
        while process.isRunning, clock.now - start < timeout {
            try? await Task.sleep(for: .milliseconds(50))
        }
        guard process.isRunning else { return }
        let pid = process.processIdentifier
        NSLog("DaemonManager: watchtower call (pid %d) passed its bound; stopping it", pid)
        process.terminate()
        let terminated = clock.now
        while process.isRunning, clock.now - terminated < .seconds(2) {
            try? await Task.sleep(for: .milliseconds(20))
        }
        if process.isRunning { kill(pid, SIGKILL) }
        // Off the concurrency pool (see ProcessPipes).
        await ProcessPipes.offPool { process.waitUntilExit() }
        throw DaemonRestartError.timedOut
    }

    /// The environment the daemon is launched with: `base` plus the login
    /// shell's agent homes (`Constants.agentHomeVariables`), each when it is
    /// an absolute path. Nothing else is taken from `login` (PATH and the
    /// rest stay the app's), and `login == nil` (the shell did not answer)
    /// leaves `base` as it is. The daemon's transcript readers only trust
    /// files under their agent's own home, which an app launched from the
    /// Dock does not have.
    nonisolated static func daemonEnvironment(
        base: [String: String], login: [String: String]?
    ) -> [String: String] {
        var env = base
        for name in Constants.agentHomeVariables {
            if let home = login?[name], home.hasPrefix("/") { env[name] = home }
        }
        return env
    }

    /// The one launch of `sync --daemon --detach`, shared by `startDaemon()`
    /// and `restart()`, so both give the daemon the owner's `CODEX_HOME`.
    /// `noSync` adds `--no-sync` (a start argument, never stored).
    /// `loginEnvironment` and `processFactory` are test seams.
    nonisolated static func launchDetachedDaemon(
        path: String,
        noSync: Bool = false,
        loginEnvironment: () async -> [String: String]? = { await Constants.resolvedLoginEnvironment() },
        processFactory: (String, [String]) -> Process = makeProcess
    ) async throws -> (status: Int32, stderr: String) {
        let login = await loginEnvironment()
        let arguments = ["sync", "--daemon", "--detach"] + (noSync ? ["--no-sync"] : [])
        return try await runProcessCapturingStderr(
            path: path, arguments: arguments
        ) { path, arguments in
            let process = processFactory(path, arguments)
            process.environment = daemonEnvironment(base: Constants.appEnvironment(), login: login)
            return process
        }
    }

    /// `runProcess` with the child's stderr kept instead of muted, for the one
    /// call whose failure has no other trace (see `startFailureMessage`).
    /// The pipe is drained before `waitUntilExit` so a chatty child cannot
    /// block on a full pipe.
    nonisolated private static func runProcessCapturingStderr(
        path: String,
        arguments: [String],
        processFactory: (String, [String]) -> Process = makeProcess
    ) async throws -> (status: Int32, stderr: String) {
        let process = processFactory(path, arguments)
        let pipe = Pipe()
        process.standardError = pipe
        try process.run()
        let drained = ProcessPipes.drain(pipe)
        try await waitOrStop(process, timeout: cliCallTimeout)
        let data = await drained.value
        let status = process.terminationStatus
        // Latin-1 never fails, so a non-UTF-8 diagnostic degrades to mojibake
        // instead of vanishing.
        let stderr = String(bytes: data, encoding: .utf8) ?? String(bytes: data, encoding: .isoLatin1) ?? ""
        return (status, stderr)
    }

    /// Public entry point for external callers (e.g. DataSettings reset).
    package nonisolated static func checkDaemonRunning() -> Bool {
        isDaemonRunning()
    }

    /// Whether the active workspace's own daemon runs — not just any
    /// workspace's (see `activeWorkspaceDaemonPID()`).
    package nonisolated static func checkActiveWorkspaceDaemonRunning() -> Bool {
        activeWorkspaceDaemonPID(logAmbiguity: false) != nil
    }

    /// Restart the detached daemon. Source syncers (Calendar, Gmail, Jira) are
    /// wired only at daemon startup, and the daemon runs an immediate sync +
    /// pipeline cycle on start — so a restart right after connecting a source
    /// makes its data and AI products appear right away instead of waiting for
    /// the next poll.
    ///
    /// Never leaves the system without a daemon (H11, owner decision 10): a
    /// `sync stop` that returns non-zero (normal while an AI call is in
    /// flight — the CLI gives it only 10 s of SIGTERM grace) does not mean
    /// the daemon is dead, and starting `--detach` next to a still-live one
    /// would either get refused ("already running") after the old one dies
    /// moments later — leaving no daemon until the app relaunches — or, in
    /// the worse case, race a second one in. So a non-zero stop is followed
    /// by polling pid liveness up to `restartStopGrace`; `--detach` runs only
    /// once the pid is confirmed dead, and `.stopTimedOut` is thrown instead
    /// of attempted if it never dies. `noSync` starts the new one with
    /// `--no-sync` (a restart before onboarding finishes).
    package nonisolated static func restart(noSync: Bool = false) async throws {
        try await restart(noSync: noSync, cliPath: ownerCLIPath()) { activeWorkspaceDaemonPID() }
    }

    /// `restart()` over an explicit CLI and pid read, so a test drives it with
    /// a stand-in script. After the detach it waits (up to `daemonUpBound`)
    /// for the new daemon's pid file: `--detach` exits before the child writes
    /// it, and a restart or start queued right behind this one would find no
    /// daemon to stop and be refused with "daemon already running". A daemon
    /// not up by then is left to the status poll, as before.
    nonisolated static func restart(
        noSync: Bool,
        cliPath: String?,
        upBound: Duration = daemonUpBound,
        daemonPID: () -> pid_t?
    ) async throws {
        guard let path = cliPath else {
            throw DaemonRestartError.cliNotFound
        }

        var stopStatus: Int32 = 1
        do {
            stopStatus = try await runProcess(path: path, arguments: ["sync", "stop", "--internal"])
        } catch {
            NSLog("DaemonManager: restart: `sync stop` failed to spawn: %@", error.localizedDescription)
        }

        if stopStatus != 0 {
            let outcome = await waitForPidDeath(
                isAlive: { daemonPID() != nil },
                step: restartPollStep,
                deadline: restartStopGrace
            )
            if outcome == .timedOut {
                throw DaemonRestartError.stopTimedOut(pid: daemonPID())
            }
        }

        let result = try await launchDetachedDaemon(path: path, noSync: noSync)
        if result.status != 0 {
            // The old daemon is gone (above), so one running now was started
            // by another process around this stop: the restart's goal is met.
            if daemonPID() != nil { return }
            throw DaemonRestartError.startFailed(status: result.status, stderr: result.stderr)
        }

        let clock = ContinuousClock()
        let detached = clock.now
        while daemonPID() == nil, clock.now - detached < upBound {
            try? await Task.sleep(for: restartPollStep)
        }
    }

    /// The CLI that acts on the owner's real daemon; nil in a test run, whose
    /// stop, start or restart would hit the daemon of the Mac it runs on.
    /// Tests pass a stand-in script instead.
    package nonisolated static func ownerCLIPath() -> String? {
        Constants.runsUnderXCTest ? nil : Constants.findCLIPath()
    }

    /// How long a start or restart waits for the new daemon's pid file.
    package nonisolated static let daemonUpBound: Duration = .seconds(10)

    /// Bound on how long `restart()` waits for a `sync stop` that returned
    /// non-zero to actually take the daemon down before it gives up and
    /// refuses to start a second one next to a possibly-still-live process.
    /// Generous on purpose: `sync stop`'s own SIGTERM grace is only 10 s, and
    /// an in-flight AI call routinely outlasts that — this is the ceiling on
    /// how long a restart may leave the system without a daemon at all, not
    /// a redundant timeout layered on top of the CLI's.
    package nonisolated static let restartStopGrace: Duration = .seconds(60)

    /// Poll interval while waiting out `restartStopGrace`.
    nonisolated private static let restartPollStep: Duration = .milliseconds(250)

    /// Waits up to `restartStopGrace` for the active workspace's daemon to
    /// be gone; throws `.stopTimedOut` if it never goes.
    package nonisolated static func waitForDaemonExit() async throws {
        let outcome = await waitForPidDeath(
            isAlive: { activeWorkspaceDaemonPID() != nil },
            step: restartPollStep,
            deadline: restartStopGrace
        )
        if outcome == .timedOut {
            throw DaemonRestartError.stopTimedOut(pid: activeWorkspaceDaemonPID())
        }
    }

    /// Polls `isAlive` every `step` until it reports death or `deadline`
    /// (wall time from the first call) elapses. `isAlive` is the only I/O
    /// seam; `now` and `sleep` are the clock (real by default), so both
    /// branches are pinned with a fake counter and a fake clock instead of a
    /// real process and real time.
    nonisolated static func waitForPidDeath(
        isAlive: () -> Bool,
        step: Duration,
        deadline: Duration,
        now: () -> ContinuousClock.Instant = { ContinuousClock.now },
        sleep: (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    ) async -> PidWaitOutcome {
        let start = now()
        while isAlive() {
            if now() - start >= deadline {
                return .timedOut
            }
            await sleep(step)
        }
        return .died
    }

    /// How long a terminated `sync stop` gets to actually die before the wait
    /// gives up and says so.
    nonisolated private static let sigtermGrace: Duration = .milliseconds(250)

    /// Stop the daemon with a bounded wait: `sync stop --internal` (an app
    /// stop: no stopped marker, chat sessions left to whoever ends them —
    /// spec §7; the daemon gets up to
    /// 10 s of SIGTERM grace from the CLI) under an outer watchdog. If the CLI
    /// hangs, the watchdog terminates the subprocess once the timeout expires,
    /// so no caller can block forever — the next launch adopts or replaces the
    /// daemon. Used by both callers that cannot afford an open-ended wait: the
    /// quit path (`terminateLater` must reply) and the launch path (the store
    /// sync runs before the database opens, behind the splash).
    ///
    /// `sleep` is the watchdog's clock (real by default): the timeout and the
    /// SIGTERM grace each race the child's exit against one `sleep` call, so
    /// a test decides when either runs out.
    package nonisolated static func stopDaemonBounded(
        timeout: Duration = .seconds(12),
        cliPath: String? = ownerCLIPath(),
        sleep: @escaping @Sendable (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    ) async {
        await runBounded(["sync", "stop", "--internal"], timeout: timeout, cliPath: cliPath, sleep: sleep)
    }

    /// `watchtower chat shutdown` with a short `chat.sock` step: the app has
    /// already asked the engine (or, at compaction, needs the sessions gone
    /// whatever the engine does), so the direct reap — cancel and close over
    /// each session socket, 2 s, SIGTERM, SIGKILL 3 s later — always runs
    /// inside the watchdog: about 1 + 5 s of the 12.
    package static let chatShutdownArguments = ["chat", "shutdown", "--socket-timeout", "1s"]

    /// `chatShutdownArguments` under the same watchdog as the bounded stop:
    /// the chat's stop when the engine could not end it (spec §7).
    package nonisolated static func chatShutdownBounded(
        timeout: Duration = .seconds(12),
        cliPath: String? = ownerCLIPath(),
        sleep: @escaping @Sendable (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    ) async {
        await runBounded(chatShutdownArguments, timeout: timeout, cliPath: cliPath, sleep: sleep)
    }

    nonisolated private static func runBounded(
        _ arguments: [String],
        timeout: Duration,
        cliPath: String?,
        sleep: @escaping @Sendable (Duration) async -> Void
    ) async {
        guard let path = cliPath else { return }

        let verb = arguments.prefix(2).joined(separator: " ")
        let process = makeProcess(path: path, arguments: arguments)
        let exit = ProcessExitSignal()
        process.terminationHandler = { _ in exit.fire() }
        do {
            try process.run()
        } catch {
            NSLog("DaemonManager: could not spawn `%@` at %@: %@", verb, path, error.localizedDescription)
            return
        }

        // Race: process exit vs timeout. Timeout wins → terminate subprocess
        if await exit.wait(orSleep: timeout, sleep: sleep) { return }
        guard process.isRunning else { return }
        let pid = process.processIdentifier
        process.terminate()
        // Observe the outcome instead of sleeping blind: SIGTERM is a request,
        // and a child that ignores it is worth a line in the log.
        if await exit.wait(orSleep: sigtermGrace, sleep: sleep) { return }
        if process.isRunning {
            NSLog("DaemonManager: `%@` (pid %d) survived SIGTERM; leaving it to the OS", verb, pid)
        }
    }

    nonisolated private static func isDaemonRunning() -> Bool {
        runningDaemonPID() != nil
    }

    /// Reads a `daemon.pid` file (`"PID"` or `"PID TIMESTAMP"`) and confirms
    /// liveness via `kill(pid, 0)`. The one parsing routine shared by the
    /// broad, all-workspaces scan (`runningDaemonPID`) and the active-workspace-
    /// only lookup `restart()` actually needs (`activeWorkspaceDaemonPID`) —
    /// factored out so a test can pin it against a temp file directly, without
    /// touching `Constants.databasePath`.
    nonisolated static func livePID(atPath pidPath: String) -> pid_t? {
        guard let pidStr = try? String(contentsOfFile: pidPath, encoding: .utf8)
            .trimmingCharacters(in: .whitespacesAndNewlines) else { return nil }

        // PID file may contain "PID TIMESTAMP" format
        let pidComponent = pidStr.components(separatedBy: " ").first ?? pidStr
        guard let pid = pid_t(pidComponent), pid > 0 else { return nil }
        // pid 0 addresses the caller's own process group and pid <= 0 has its
        // own special meanings to `kill(2)` — none of them "a daemon we
        // started", so a corrupt/zeroed pid file must never read as live.

        return kill(pid, 0) == 0 ? pid : nil
    }

    /// Scans every workspace's `daemon.pid` for a live process (not scoped to
    /// the active workspace, unlike `readSyncProgress` — a daemon can be
    /// running against ANY workspace and must still count for the broad
    /// "is any daemon alive" question `isDaemonRunning()`/`checkDaemonRunning()`
    /// ask). Returns the pid of the first live one found. `restart()` itself
    /// does NOT use this — see `activeWorkspaceDaemonPID()` — a stale pid file
    /// in an unrelated workspace must never make `restart()` wait out the
    /// whole `restartStopGrace` for a daemon it was never trying to stop.
    nonisolated private static func runningDaemonPID() -> pid_t? {
        let dataPath = Constants.databasePath
        let fm = FileManager.default

        guard let contents = try? fm.contentsOfDirectory(atPath: dataPath) else { return nil }

        for dir in contents {
            guard !dir.hasPrefix(".") else { continue }
            if let pid = livePID(atPath: "\(dataPath)/\(dir)/daemon.pid") {
                return pid
            }
        }

        return nil
    }

    /// The active workspace's own `daemon.pid` — what `sync stop`/`sync
    /// --daemon --detach` actually operate on (`cmd/sync.go`'s
    /// `pidFilePath(cfg)`). This is what `restart()`'s wait loop must poll:
    /// the broad `runningDaemonPID()` scan sees every workspace directory
    /// (several, on a machine with worktree-derived workspaces), and a
    /// stale/reused pid in an unrelated one would otherwise make `restart()`
    /// spin out the full `restartStopGrace` and refuse to bring the actual
    /// daemon back. Falls back to the broad scan (logged) only when the
    /// active workspace itself cannot be resolved — still safer than
    /// skipping the liveness check outright. `logAmbiguity: false` is for a
    /// caller polling on a loop (the Calendar tab's health check), which
    /// would otherwise repeat that line every few seconds.
    nonisolated private static func activeWorkspaceDaemonPID(logAmbiguity: Bool = true) -> pid_t? {
        guard let dir = Constants.activeWorkspaceDir() else {
            if logAmbiguity {
                NSLog("DaemonManager: restart: active workspace is ambiguous; falling back to a scan of every workspace's daemon.pid")
            }
            return runningDaemonPID()
        }
        return livePID(atPath: "\(dir)/daemon.pid")
    }

    nonisolated private static func findWatchtowerSync() -> String? {
        ownerCLIPath()
    }
}

/// A child's exit as an awaitable event (its `terminationHandler` fires it),
/// so `stopDaemonBounded` waits on the exit itself instead of polling
/// `isRunning`. Fired once; every wait after that returns at once.
private final class ProcessExitSignal: @unchecked Sendable {
    private let lock = NSLock()
    private var fired = false
    private var waiters: [UUID: CheckedContinuation<Void, Never>] = [:]

    func fire() {
        lock.lock()
        fired = true
        let resumed = waiters
        waiters = [:]
        lock.unlock()
        resumed.values.forEach { $0.resume() }
    }

    /// Returns when the child has exited (true) or the task is cancelled
    /// (whether it had exited by then).
    func wait() async -> Bool {
        let id = UUID()
        await withTaskCancellationHandler {
            await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
                lock.lock()
                if fired || Task.isCancelled {
                    lock.unlock()
                    continuation.resume()
                    return
                }
                waiters[id] = continuation
                lock.unlock()
            }
        } onCancel: {
            lock.lock()
            let continuation = waiters.removeValue(forKey: id)
            lock.unlock()
            continuation?.resume()
        }
        lock.lock()
        defer { lock.unlock() }
        return fired
    }

    /// Races the exit against `sleep(duration)`: true when the child exited
    /// first. The loser is cancelled.
    func wait(orSleep duration: Duration, sleep: @escaping @Sendable (Duration) async -> Void) async -> Bool {
        await withTaskGroup(of: Bool.self) { group in
            group.addTask { await self.wait() }
            group.addTask { await sleep(duration); return false }
            let first = await group.next() ?? false
            group.cancelAll()
            return first
        }
    }
}
