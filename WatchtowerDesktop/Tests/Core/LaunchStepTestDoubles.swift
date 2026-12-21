import Foundation
@testable import WatchtowerCore

// Test doubles shared by the launch's database steps (`DatabaseCompactionStep`
// and `DatabaseEncryptionStep`): both drive a `CompactionChild`, a clock of
// injected one-second sleeps and a cancellable `--check`.

final class LaunchStepRecorder: @unchecked Sendable {
    private let lock = NSLock()
    private var stored: [String] = []
    var items: [String] { lock.withLock { stored } }
    func append(_ item: String) { lock.withLock { stored.append(item) } }
    func clear() { lock.withLock { stored.removeAll() } }
}

/// A `db compact` / `db encrypt` child that exits when the test says (or on
/// terminate, when `exitsOnTerminate`, with exit 4 and `interruptedLine`).
final class LaunchStepChild: CompactionChild, @unchecked Sendable {
    /// The result line the child prints when SIGTERM ends it.
    let interruptedLine: String
    private let lock = NSLock()
    private var result: CompactionExit?
    private var waiter: CheckedContinuation<CompactionExit, Never>?
    private var terminates = 0
    private var kills = 0
    private var exitOnTerminate = false
    private var phaseHandler: (@Sendable (CompactionRunPhase) -> Void)?

    var onPhase: (@Sendable (CompactionRunPhase) -> Void)? {
        get { lock.withLock { phaseHandler } }
        set { lock.withLock { phaseHandler = newValue } }
    }

    /// The child prints a phase line.
    func emit(_ phase: CompactionRunPhase) {
        onPhase?(phase)
    }

    var terminateCount: Int { lock.withLock { terminates } }
    var killCount: Int { lock.withLock { kills } }
    var exitsOnTerminate: Bool {
        get { lock.withLock { exitOnTerminate } }
        set { lock.withLock { exitOnTerminate = newValue } }
    }

    init(interruptedLine: String = #"{"compacted":false,"skipped":"interrupted"}"#) {
        self.interruptedLine = interruptedLine
    }

    func terminate() {
        let exits = lock.withLock { terminates += 1; return exitOnTerminate }
        if exits { exit(status: 4, stdout: interruptedLine) }
    }

    func kill() {
        lock.withLock { kills += 1 }
    }

    func exit(
        status: Int32,
        reason: Process.TerminationReason = .exit,
        stdout: String = "",
        stderr: String = ""
    ) {
        let resume: CheckedContinuation<CompactionExit, Never>?
        let exit = CompactionExit(status: status, reason: reason, stdout: Data(stdout.utf8), stderr: stderr)
        lock.lock()
        if result != nil {
            lock.unlock()
            return
        }
        result = exit
        resume = waiter
        waiter = nil
        lock.unlock()
        resume?.resume(returning: exit)
    }

    func waitForExit() async -> CompactionExit {
        await withCheckedContinuation { continuation in
            lock.lock()
            if let result {
                lock.unlock()
                continuation.resume(returning: result)
            } else {
                waiter = continuation
                lock.unlock()
            }
        }
    }
}

/// A `--check` that answers only once its task is cancelled.
final class LaunchStepParkedCheck: @unchecked Sendable {
    private let lock = NSLock()
    private var waiter: CheckedContinuation<Void, Never>?
    private var cancelled = false

    var isParked: Bool { lock.withLock { waiter != nil } }
    var wasCancelled: Bool { lock.withLock { cancelled } }

    func park() async {
        await withTaskCancellationHandler {
            await withCheckedContinuation { continuation in
                let resumeNow = lock.withLock { () -> Bool in
                    if cancelled { return true }
                    waiter = continuation
                    return false
                }
                if resumeNow { continuation.resume() }
            }
        } onCancel: {
            let parked = lock.withLock { () -> CheckedContinuation<Void, Never>? in
                cancelled = true
                defer { waiter = nil }
                return waiter
            }
            parked?.resume()
        }
    }
}

/// A one-second sleep that returns only when the test releases it.
final class LaunchStepSleeper: @unchecked Sendable {
    private let lock = NSLock()
    private var pending: [CheckedContinuation<Void, Never>] = []

    var pendingCount: Int { lock.withLock { pending.count } }

    func sleep() async {
        await withCheckedContinuation { continuation in
            lock.withLock { pending.append(continuation) }
        }
    }

    func releaseOne() {
        let next = lock.withLock { pending.isEmpty ? nil : pending.removeFirst() }
        next?.resume()
    }

    func releaseAll() {
        let all = lock.withLock { defer { pending = [] }; return pending }
        all.forEach { $0.resume() }
    }

    /// A sleep that takes no time but still suspends. The steps' tickers
    /// loop on `sleep` while the child runs; a sleep that returns without
    /// suspending can run inline on the main actor, so the ticker never
    /// gives the main actor back to the run that would cancel it (a
    /// livelock).
    static func instant(_: Duration) async {
        await Task.yield()
    }
}
