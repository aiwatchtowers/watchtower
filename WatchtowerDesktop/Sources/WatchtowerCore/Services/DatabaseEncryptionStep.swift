import Foundation
import Observation

/// The process seam of `DatabaseEncryptionStep`. The child type and
/// `decodeLastJSONLine` are compaction's.
package protocol EncryptionCLI: Sendable {
    /// `db encrypt --check --json`, 30 s timeout; throws on spawn failure,
    /// timeout, non-zero exit or undecodable output.
    func check() async throws -> EncryptionCheck
    /// Spawns `db encrypt --if-due --json` with no timeout. `onPhase` gets
    /// its `{"phase":"encrypt"}` line (the first export starts) as it
    /// arrives, on a background thread.
    func startEncrypt(onPhase: @escaping @Sendable () -> Void) throws -> any CompactionChild
    /// `watchtower chat shutdown`, bounded: ends every chat turn and session
    /// before the daemon stops for the encryption (spec §6.1).
    func chatShutdown() async
}

/// A run that encrypted `watchtower.db` (spec §6.5's done notice): the key
/// it now opens with, and the plaintext copies the run found beside it.
package struct EncryptionDone: Equatable, Sendable {
    package let keyID: String
    package let copies: [PlaintextCopy]

    package init(keyID: String, copies: [PlaintextCopy]) {
        self.keyID = keyID
        self.copies = copies
    }
}

// MARK: - DatabaseEncryptionStep

/// The launch step between `db migrate` and compaction (spec §6.1):
/// `db encrypt --check`, and when a run has work, ends chat sessions, stops
/// the daemon and runs `db encrypt --if-due` while the splash shows
/// progress. Best effort throughout: every failure is logged, the notices of
/// spec §6.5 are set, and the launch continues.
///
/// Elapsed time counts the injected `sleep(1 s)` calls, never the wall
/// clock, as `DatabaseCompactionStep`'s does.
@MainActor @Observable
package final class DatabaseEncryptionStep {
    package enum Phase: Equatable {
        case idle, checking, encrypting(bytes: Int64), finished
    }

    package private(set) var phase: Phase = .idle
    package private(set) var elapsedSeconds = 0
    /// A non-blocking notice for the owner, shown once per launch.
    package private(set) var notice: String?
    /// Set after a run that encrypted `watchtower.db`, interrupted or not
    /// (spec §6.5); the done notice is recorded from it.
    package private(set) var done: EncryptionDone?
    /// The last decoded `--check` line: the key screen reads `swapped` and
    /// `restore_offered` from it (spec §6.5, R9).
    package private(set) var lastCheck: EncryptionCheck?
    /// The step stopped the daemon: a launch that then cannot open the
    /// database brings it back.
    @ObservationIgnored package private(set) var stoppedDaemon = false
    /// Runs the daemon stop. The app routes it through its start queue, so a
    /// start already running finishes before the stop; the default runs it
    /// directly.
    @ObservationIgnored package var serializeDaemonStop: @MainActor (
        _ stop: @escaping @Sendable () async -> Void
    ) async -> Void = { await $0() }

    package var isRunning: Bool {
        switch phase {
        case .checking, .encrypting: true
        case .idle, .finished: false
        }
    }

    package var canSkip: Bool {
        guard childIsRunning else { return false }
        return elapsedSeconds >= Self.skipAfterSeconds && skipRequestedAt == nil
    }

    /// The `db encrypt --if-due` child runs: the splash shows its line and
    /// Skip, over the key screen too (Try Again re-runs the step).
    package var isEncrypting: Bool { childIsRunning }

    private var childIsRunning: Bool {
        if case .encrypting = phase { return true }
        return false
    }

    package static let skipAfterSeconds = DatabaseCompactionStep.skipAfterSeconds
    package static let killAfterSkipSeconds = DatabaseCompactionStep.killAfterSkipSeconds
    /// How long a quit waits for the child to exit on SIGTERM before SIGKILL.
    package static let quitGrace = DatabaseCompactionStep.quitGrace
    /// The file whose encryption the done notice follows (spec §6.5).
    package static let mainDatabase = "watchtower.db"

    @ObservationIgnored private let cli: any EncryptionCLI
    @ObservationIgnored private let stopDaemon: @Sendable () async -> Void
    @ObservationIgnored private let sleep: @Sendable (Duration) async -> Void
    @ObservationIgnored private let log: @Sendable (String) -> Void
    @ObservationIgnored private var child: (any CompactionChild)?
    /// The running `--check`, cancelled by a quit.
    @ObservationIgnored private var checkTask: Task<EncryptionCheck, any Error>?
    /// The app quit while the step ran: nothing more is started.
    @ObservationIgnored private var quitRequested = false
    /// `elapsedSeconds` when Skip sent SIGTERM; nil until then.
    @ObservationIgnored private var skipRequestedAt: Int?
    @ObservationIgnored private var killed = false
    /// Quits waiting for the running child to exit, by id.
    @ObservationIgnored private var exitWaiters: [UUID: CheckedContinuation<Bool, Never>] = [:]

    package init(
        cli: any EncryptionCLI,
        stopDaemon: @escaping @Sendable () async -> Void,
        sleep: @escaping @Sendable (Duration) async -> Void,
        log: @escaping @Sendable (String) -> Void
    ) {
        self.cli = cli
        self.stopDaemon = stopDaemon
        self.sleep = sleep
        self.log = log
    }

    /// Returns when the launch may continue; never throws. Runs once: a
    /// second call is a no-op.
    package func run(resolveDBPath: () throws -> String) async {
        guard phase == .idle else { return }
        defer { phase = .finished }
        // No workspace database yet (fresh install): nothing to encrypt.
        guard (try? resolveDBPath()) != nil else { return }

        phase = .checking
        guard let check = await runCheck(), !quitRequested else { return }
        lastCheck = check
        // Not due, `no_keychain`, `restored` and the failure cap (`gave_up`)
        // are silent: the gave-up notice comes only from the run that
        // reached the cap (O12).
        guard check.due else {
            log("DB encryption: not due (\(check.skipped.isEmpty ? "nothing to encrypt" : check.skipped))")
            return
        }
        guard check.diskOk else {
            log("DB encryption skipped: \(check.needsDiskBytes) bytes of free disk needed, \(check.freeDiskBytes) available")
            notice = DatabaseEncryptionCopy.diskNotice(needs: check.needsDiskBytes, available: check.freeDiskBytes)
            return
        }

        // Spec §6.1: chat sessions end and the daemon stops before the run;
        // the CLI refuses with exit 3 while a daemon runs.
        await cli.chatShutdown()
        guard !quitRequested else { return }
        await serializeDaemonStop(stopDaemon)
        stoppedDaemon = true
        guard !quitRequested else { return }
        let child: any CompactionChild
        do {
            child = try cli.startEncrypt { [log] in log("DB encryption: the export started") }
        } catch {
            log("DB encryption could not start: \(error.localizedDescription)")
            return
        }
        self.child = child
        phase = .encrypting(bytes: check.dbBytes)
        let ticker = Task { await self.tick() }
        let exit = await child.waitForExit()
        ticker.cancel()
        self.child = nil
        resumeExitWaiters(exited: true)
        handle(exit, check: check)
    }

    /// The `--check`, cancellable by a quit; nil when it failed (logged).
    private func runCheck() async -> EncryptionCheck? {
        let checkTask = Task { [cli] in try await cli.check() }
        self.checkTask = checkTask
        defer { self.checkTask = nil }
        do {
            return try await checkTask.value
        } catch is CancellationError {
            log("DB encryption check cancelled by quit")
        } catch {
            log("DB encryption check failed, skipping: \(error.localizedDescription)")
        }
        return nil
    }

    /// "Skip for now": SIGTERM now, SIGKILL on the first tick more than
    /// `killAfterSkipSeconds` ticks later if the child is still alive. The
    /// CLI holds a SIGTERM from a swap to the end of that file's retire
    /// (R5), so the child may take a moment to exit.
    package func skip() {
        guard canSkip, let child else { return }
        skipRequestedAt = elapsedSeconds
        log("DB encryption: skipped by the owner, stopping the child")
        child.terminate()
    }

    /// The app is quitting: cancels a running `--check` (its child is
    /// terminated) and SIGTERMs a running encryption child, so neither
    /// outlives the app, and nothing more is started. Returns once the child
    /// has exited, or SIGKILLs it after `quitGrace`. No-op when the step is
    /// not running.
    package func terminateForQuit() async {
        guard isRunning else { return }
        quitRequested = true
        checkTask?.cancel()
        guard let child else { return }
        child.terminate()
        guard await !childExits(within: Self.quitGrace) else { return }
        log("DB encryption: the child did not exit within \(Self.quitGrace) of SIGTERM at quit, killing it")
        child.kill()
    }

    package func dismissNotice() {
        notice = nil
    }

    /// A fresh step for a re-run of the launch's database steps (Try Again)
    /// takes over the notice the previous one still shows: it stays until
    /// dismissed, and this step's own notice, if its run sets one, replaces
    /// it.
    package func carryOverNotice(from previous: DatabaseEncryptionStep) {
        guard phase == .idle, notice == nil else { return }
        notice = previous.notice
    }

    /// Whether the running child exits before `grace` elapses (the injected
    /// sleep).
    private func childExits(within grace: Duration) async -> Bool {
        guard child != nil else { return true }
        let id = UUID()
        return await withCheckedContinuation { continuation in
            exitWaiters[id] = continuation
            Task { @MainActor [weak self, sleep] in
                await sleep(grace)
                self?.exitWaiters.removeValue(forKey: id)?.resume(returning: false)
            }
        }
    }

    private func resumeExitWaiters(exited: Bool) {
        let waiters = exitWaiters.values
        exitWaiters = [:]
        waiters.forEach { $0.resume(returning: exited) }
    }

    // MARK: Ticking

    private func tick() async {
        while !Task.isCancelled {
            await sleep(.seconds(1))
            guard !Task.isCancelled, childIsRunning else { return }
            elapsedSeconds += 1
            if let skipAt = skipRequestedAt, !killed,
               elapsedSeconds - skipAt > Self.killAfterSkipSeconds {
                killed = true
                log("DB encryption: the child ignored SIGTERM for more than \(Self.killAfterSkipSeconds) s, killing it")
                child?.kill()
            }
        }
    }

    // MARK: Exit handling

    /// Spec §6.6's table: (exit, `skipped`) → a notice, `done`, or a log
    /// line. Exits 2–7 count only when the result line names the same skip;
    /// any other combination is logged with stderr.
    private func handle(_ exit: CompactionExit, check: EncryptionCheck) {
        let output: EncryptionRunOutput?
        var decodeError: String?
        do {
            output = try decodeLastJSONLine(EncryptionRunOutput.self, from: exit.stdout)
        } catch {
            output = nil
            decodeError = error.localizedDescription
        }
        let stderr = CLILog.detail(exit.stderr)
        // Exit 0 logs its missing line once, in `logSuccess`.
        if let decodeError, exit.status != 0 || exit.reason != .exit {
            log("DB encryption: no result line (exit \(exit.status)): \(decodeError)")
        }
        if exit.reason == .uncaughtSignal {
            log("DB encryption: the child was killed by signal \(exit.status): \(stderr)")
            return
        }
        // Whatever the exit, a run that encrypted watchtower.db (a Skip
        // held to the end of that file included) leads to the done notice.
        if let output, output.files.contains(Self.mainDatabase), let keyID = output.keyID, !keyID.isEmpty {
            done = EncryptionDone(keyID: keyID, copies: output.plaintextCopies)
        }
        switch (exit.status, output?.skipped) {
        case (0, _):
            logSuccess(output, decodeError: decodeError, stderr: stderr)
        case (1, nil):
            log("DB encryption failed: \(output?.error ?? stderr)")
            notice = output?.gaveUp == true ? DatabaseEncryptionCopy.gaveUpNotice : DatabaseEncryptionCopy.failedNotice
        case (1, "gave_up"):
            log("DB encryption skipped: the failure cap is reached for this version (\(output?.failures ?? 0) failures)")
        case (2, "disk"):
            log("DB encryption skipped for disk space")
            notice = DatabaseEncryptionCopy.diskNotice(needs: check.needsDiskBytes, available: check.freeDiskBytes)
        case (3, "daemon_running"):
            log("DB encryption skipped: the daemon is still running")
        case (4, "interrupted"):
            let finished = output?.files ?? []
            log(finished.isEmpty
                ? "DB encryption interrupted; it is due again next launch"
                : "DB encryption interrupted after \(finished.joined(separator: ", ")); the rest is due next launch")
        case (5, "in_use"):
            log("DB encryption skipped: another process has the database open")
            notice = DatabaseEncryptionCopy.inUseNotice
        case (6, "busy"):
            log("DB encryption skipped: another encryption is running")
        case (7, "unsupported_fs"):
            log("DB encryption skipped: the disk can't swap files safely")
            notice = DatabaseEncryptionCopy.unsupportedNotice
        default:
            log("DB encryption ended with exit status \(exit.status) (\(output?.skipped ?? "no skip given")): \(stderr)")
        }
    }

    private func logSuccess(_ output: EncryptionRunOutput?, decodeError: String?, stderr: String) {
        guard let output else {
            log("DB encryption: exit 0 without a result line (\(decodeError ?? "no line")): \(stderr)")
            return
        }
        guard output.encrypted else {
            log("DB encryption: nothing done (\(output.skipped ?? "no reason given"))")
            return
        }
        guard !output.files.isEmpty else {
            // A run that only repaired an earlier run's state (a pending key
            // committed, a swap retired) encrypts no file.
            log("DB encryption: an earlier run's state repaired, no file encrypted, in \(output.durationMs ?? 0) ms")
            return
        }
        let files = output.files.joined(separator: ", ")
        log("DB encrypted (\(files)): \(output.bytes ?? 0) bytes in \(output.durationMs ?? 0) ms")
        if done == nil {
            log("DB encryption: \(Self.mainDatabase) was not part of this run, so no done notice")
        }
    }
}
