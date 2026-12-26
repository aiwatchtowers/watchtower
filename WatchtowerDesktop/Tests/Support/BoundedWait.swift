import Foundation

/// Yields until `condition` holds: true when it held. Bounded by a count,
/// never by a deadline, so a condition that never holds fails its assertion
/// instead of hanging the run (a view's button runs its press in a Task; a
/// fake's write lands a few turns later).
///
/// The turns alone pass in about two seconds of main-actor spinning, while a
/// press also waits for work off the main actor. On a loaded machine that
/// work may get no thread in the meantime, so after the turns come rests:
/// short sleeps that leave the CPU to it.
@MainActor
public func settles(_ condition: () -> Bool) async -> Bool {
    await settles(turns: 100_000, rests: 10_000, condition)
}

/// The same with its own bound, for a condition that is expected not to
/// hold: at most `turns` yields, then `rests` sleeps of a millisecond.
@MainActor
public func settles(turns: Int, rests: Int = 0, _ condition: () -> Bool) async -> Bool {
    for _ in 0..<turns {
        if condition() { return true }
        await Task.yield()
    }
    for _ in 0..<rests {
        if condition() { return true }
        try? await Task.sleep(for: .milliseconds(1))
    }
    return condition()
}

/// Holds the first caller of `pass()` until `release()`; later callers go
/// straight through. Safe from any executor (a fake's async closure runs off
/// the main actor), and a release that comes before the first caller lets it
/// through instead of parking it forever.
public final class HeldGate: @unchecked Sendable {
    private let lock = NSLock()
    private var parked: CheckedContinuation<Void, Never>?
    private var released = false
    private var count = 0

    public init() {}

    /// The first caller is parked here now.
    public var isHolding: Bool { lock.withLock { parked != nil } }
    /// How many callers came through `pass()`.
    public var passes: Int { lock.withLock { count } }

    public func pass() async {
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            let through = lock.withLock { () -> Bool in
                count += 1
                guard count == 1, !released else { return true }
                parked = continuation
                return false
            }
            if through { continuation.resume() }
        }
    }

    public func release() {
        let continuation = lock.withLock { () -> CheckedContinuation<Void, Never>? in
            released = true
            defer { parked = nil }
            return parked
        }
        continuation?.resume()
    }
}
