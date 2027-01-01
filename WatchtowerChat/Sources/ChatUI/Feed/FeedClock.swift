import Foundation

/// The time a feed's own waits run on (a landing, a check, a relayout held back, a rest): the system's. A debug build can
/// be moved on by hand (`skip`), so that a hosted feed test does not sit those waits out.
@MainActor
enum FeedClock {
    static var now: Date {
        #if DEBUG
        Date().addingTimeInterval(ahead)
        #else
        Date()
        #endif
    }

    /// Seconds that only go up.
    static var uptime: TimeInterval {
        #if DEBUG
        ProcessInfo.processInfo.systemUptime + ahead
        #else
        ProcessInfo.processInfo.systemUptime
        #endif
    }

    static var instant: ContinuousClock.Instant {
        #if DEBUG
        ContinuousClock.now.advanced(by: .seconds(ahead))
        #else
        ContinuousClock.now
        #endif
    }

    /// Returns after `duration`, or once the task is cancelled.
    static func sleep(for duration: Duration) async {
        #if DEBUG
        lastID += 1
        let id = lastID
        await withTaskCancellationHandler {
            await withCheckedContinuation { done in
                guard !Task.isCancelled else { return done.resume() }
                wait(id, duration / .seconds(1), isAnimation: false) { done.resume() }
            }
        } onCancel: {
            // The wait is over early: it leaves the list and nothing holds what the caller captured.
            Task { @MainActor in finish(id) }
        }
        #else
        try? await Task.sleep(for: duration)
        #endif
    }

    /// Runs `work` in `seconds` on the main queue. `isAnimation`: SwiftUI animates meanwhile, on the system's time.
    static func after(_ seconds: TimeInterval, isAnimation: Bool = false, _ work: @escaping () -> Void) {
        #if DEBUG
        lastID += 1
        wait(lastID, seconds, isAnimation: isAnimation, work)
        #else
        DispatchQueue.main.asyncAfter(deadline: .now() + seconds, execute: work)
        #endif
    }

    #if DEBUG
    private struct Wait {
        let due: Date
        let isAnimation: Bool
        let work: () -> Void
    }

    private static var ahead: TimeInterval = 0
    private static var waits: [Int: Wait] = [:]
    private static var lastID = 0

    private static func wait(_ id: Int, _ seconds: TimeInterval, isAnimation: Bool, _ work: @escaping () -> Void) {
        waits[id] = Wait(due: now.addingTimeInterval(seconds), isAnimation: isAnimation, work: work)
        DispatchQueue.main.asyncAfter(deadline: .now() + seconds) { finish(id) }
    }

    /// Runs a wait's work, once.
    private static func finish(_ id: Int) { waits.removeValue(forKey: id)?.work() }

    /// Tests: moves every feed's time on and runs what came due, in the order it did. Not while a jump is animated in any
    /// feed of the process, unless `overAnimations`: SwiftUI's animation cannot be moved on with it. Tells whether it
    /// moved the time. The time only goes up, so nothing is put back after a test.
    @discardableResult
    static func skip(_ seconds: TimeInterval, overAnimations: Bool = false) -> Bool {
        guard overAnimations || !waits.values.contains(where: \.isAnimation) else { return false }
        ahead += seconds
        let end = now
        while let next = waits.filter({ $0.value.due <= end }).min(by: { ($0.value.due, $0.key) < ($1.value.due, $1.key) }) {
            finish(next.key)
        }
        return true
    }
    #endif
}
