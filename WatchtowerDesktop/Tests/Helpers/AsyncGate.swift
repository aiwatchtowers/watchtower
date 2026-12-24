import Foundation

/// Suspends `wait()` callers until `release()` is called, then lets every
/// subsequent `wait()` (including ones that arrive after release) return
/// immediately — lets a test control exactly when an async fake (an
/// `engineFactory`, a CLI runner) resolves relative to other actions it
/// wants to interleave first (e.g. `cancel()`).
final class AsyncGate: @unchecked Sendable {
    private let lock = NSLock()
    private var released = false
    private var waiters: [CheckedContinuation<Void, Never>] = []

    func wait() async {
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            lock.lock()
            if released {
                lock.unlock()
                continuation.resume()
            } else {
                waiters.append(continuation)
                lock.unlock()
            }
        }
    }

    func release() {
        lock.lock()
        released = true
        let toResume = waiters
        waiters = []
        lock.unlock()
        toResume.forEach { $0.resume() }
    }
}
