import Foundation

/// A clock's `sleep` under the test's hand: each sleep waits until the test
/// passes its duration, or its task is cancelled.
final class StepSleep: @unchecked Sendable {
    private let lock = NSLock()
    private var nextID = 0
    private var sleepers: [Int: (duration: Duration, continuation: CheckedContinuation<Void, Error>)] = [:]
    private var watchers: [(duration: Duration, continuation: CheckedContinuation<Void, Never>)] = []

    func sleep(_ duration: Duration) async throws {
        let id = lock.withLock {
            nextID += 1
            return nextID
        }
        try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, Error>) in
                let woken = lock.withLock { () -> [CheckedContinuation<Void, Never>]? in
                    // Under the lock `onCancel` takes: a cancel is seen here or there.
                    guard !Task.isCancelled else { return nil }
                    sleepers[id] = (duration, continuation)
                    let woken = watchers.filter { $0.duration == duration }.map(\.continuation)
                    watchers.removeAll { $0.duration == duration }
                    return woken
                }
                guard let woken else { return continuation.resume(throwing: CancellationError()) }
                woken.forEach { $0.resume() }
            }
        } onCancel: {
            lock.withLock { sleepers.removeValue(forKey: id) }?.continuation.resume(throwing: CancellationError())
        }
    }

    func isSleeping(_ duration: Duration) -> Bool {
        lock.withLock { sleepers.values.contains { $0.duration == duration } }
    }

    /// Returns once something sleeps for `duration`.
    func untilSleeping(_ duration: Duration) async {
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            let already = lock.withLock { () -> Bool in
                if sleepers.values.contains(where: { $0.duration == duration }) { return true }
                watchers.append((duration, continuation))
                return false
            }
            if already { continuation.resume() }
        }
    }

    /// Ends every sleep of `duration`, once there is one.
    func pass(_ duration: Duration) async {
        await untilSleeping(duration)
        let ended = lock.withLock { () -> [CheckedContinuation<Void, Error>] in
            let ended = sleepers.filter { $0.value.duration == duration }
            ended.keys.forEach { sleepers[$0] = nil }
            return ended.values.map(\.continuation)
        }
        ended.forEach { $0.resume() }
    }
}
