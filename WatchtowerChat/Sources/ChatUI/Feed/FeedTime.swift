import Foundation

/// The time a feed's own waits run on (a landing, a check, a relayout held back, a rest): the system's. A debug build can
/// be moved on by hand (`skip`), so that a hosted feed test does not sit those waits out.
@MainActor
enum FeedTime {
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

    /// Returns after `duration`. A cancelled caller checks for that itself: a debug build sleeps on to the end.
    static func sleep(for duration: Duration) async {
        #if DEBUG
        await withCheckedContinuation { done in
            after(duration / .seconds(1)) { done.resume() }
        }
        #else
        try? await Task.sleep(for: duration)
        #endif
    }

    /// Runs `work` in `seconds` on the main queue. `isAnimation`: SwiftUI animates meanwhile, on the system's time.
    static func after(_ seconds: TimeInterval, isAnimation: Bool = false, _ work: @escaping () -> Void) {
        #if DEBUG
        lastID += 1
        let id = lastID
        waits[id] = Wait(due: now.addingTimeInterval(seconds), isAnimation: isAnimation, work: work)
        DispatchQueue.main.asyncAfter(deadline: .now() + seconds) { waits.removeValue(forKey: id)?.work() }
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

    /// Tests: moves every feed's time on and runs what came due, in the order it did. Not while a jump is animated,
    /// unless `overAnimations`: SwiftUI's animation cannot be moved on with it. The time only goes up, so nothing is put
    /// back after a test.
    static func skip(_ seconds: TimeInterval, overAnimations: Bool = false) {
        guard overAnimations || !waits.values.contains(where: \.isAnimation) else { return }
        ahead += seconds
        let end = now
        while let next = waits.filter({ $0.value.due <= end }).min(by: { ($0.value.due, $0.key) < ($1.value.due, $1.key) }) {
            waits[next.key] = nil
            next.value.work()
        }
    }
    #endif
}
