import Foundation
import WatchtowerCore

// Fakes the launch-step tests share (`DatabaseCompactionLaunchTests`,
// `DatabaseEncryptionLaunchTests`, `DatabaseRestoreCenterTests`): nothing
// here spawns a process.

/// The calls a launch makes, in order.
final class LaunchLog: @unchecked Sendable {
    private let lock = NSLock()
    private var stored: [String] = []
    var items: [String] { lock.withLock { stored } }
    func append(_ item: String) { lock.withLock { stored.append(item) } }
    func clear() { lock.withLock { stored.removeAll() } }
}

/// A `db compact` or `db encrypt` child that exits when the test says (or
/// on terminate, when `exitsOnTerminate`).
final class LaunchFakeChild: CompactionChild, @unchecked Sendable {
    private let lock = NSLock()
    private var result: CompactionExit?
    private var waiter: CheckedContinuation<CompactionExit, Never>?
    private var terminates = 0
    private var exitOnTerminate = false
    private var log: LaunchLog?
    private var phaseHandler: (@Sendable (CompactionRunPhase) -> Void)?

    var onPhase: (@Sendable (CompactionRunPhase) -> Void)? {
        get { lock.withLock { phaseHandler } }
        set { lock.withLock { phaseHandler = newValue } }
    }

    var calls: LaunchLog? {
        get { lock.withLock { log } }
        set { lock.withLock { log = newValue } }
    }

    var terminateCount: Int { lock.withLock { terminates } }
    var exitsOnTerminate: Bool {
        get { lock.withLock { exitOnTerminate } }
        set { lock.withLock { exitOnTerminate = newValue } }
    }

    /// The result line an exit on terminate prints.
    let interruptedLine: String

    init(interruptedLine: String = #"{"compacted":false,"skipped":"interrupted"}"#) {
        self.interruptedLine = interruptedLine
    }

    func terminate() {
        let exits = lock.withLock { terminates += 1; return exitOnTerminate }
        calls?.append("terminate")
        if exits { exit(status: 4, stdout: interruptedLine) }
    }

    func kill() {}

    func exit(status: Int32, stdout: String = "") {
        let exit = CompactionExit(status: status, stdout: Data(stdout.utf8), stderr: "")
        let resume: CheckedContinuation<CompactionExit, Never>? = lock.withLock {
            guard result == nil else { return nil }
            result = exit
            defer { waiter = nil }
            return waiter
        }
        resume?.resume(returning: exit)
    }

    func waitForExit() async -> CompactionExit {
        await withCheckedContinuation { continuation in
            let ready: CompactionExit? = lock.withLock {
                if let result { return result }
                waiter = continuation
                return nil
            }
            if let ready { continuation.resume(returning: ready) }
        }
    }
}

/// A one-second sleep that returns only when the test releases it.
final class LaunchFakeSleeper: @unchecked Sendable {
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
}
