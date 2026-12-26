import Darwin
import Foundation

/// This app process: when the system started it, and a token no other process of the app shares (board #3119). A
/// relaunch is a new process, so what an earlier one left behind (a queued request, unsent open numbers) is told apart
/// from this one's own.
enum AppProcess {
    /// The kernel's start time of this process; the first read's time when the kernel does not answer.
    static let launchedAt: Date = kernelStartTime() ?? Date()

    /// Unique to this process.
    static let id = UUID().uuidString

    /// How long this process has been running. iOS may start ("prewarm") a process long before the user opens the
    /// app, so this is not the time since the launch the user saw (`launchAge`).
    static func age() -> TimeInterval { max(0, Date().timeIntervalSince(launchedAt)) }

    /// Seconds on a monotonic clock that keeps counting while the device sleeps (`ContinuousClock`), from an
    /// arbitrary origin: spans measured on it never go negative, whatever the wall clock does.
    static func elapsed() -> TimeInterval {
        let span = ContinuousClock.now - origin
        return TimeInterval(span.components.seconds) + TimeInterval(span.components.attoseconds) / 1e18
    }

    private static let origin = ContinuousClock.now

    /// The process's first return to the foreground (`elapsed()`), the launch the user saw; nil before it.
    @MainActor private static var firstActivation: TimeInterval?

    /// The app became active: the first call marks the launch the user saw. Called from the app's own scene phase
    /// (`WatchtowerMobileApp`, mounted from the first frame, onboarding included) and from `AppEnvironment.setActive`
    /// (the root tabs); both run on the main actor and only the first call writes, so whichever comes first wins.
    @MainActor static func noteActivated() {
        if firstActivation == nil { firstActivation = elapsed() }
    }

    /// Time since the process's first return to the foreground; nil before it (a background launch).
    @MainActor static func launchAge() -> TimeInterval? { firstActivation.map { max(0, elapsed() - $0) } }

    private static func kernelStartTime() -> Date? {
        var info = kinfo_proc()
        var size = MemoryLayout<kinfo_proc>.stride
        var mib: [Int32] = [CTL_KERN, KERN_PROC, KERN_PROC_PID, getpid()]
        guard sysctl(&mib, u_int(mib.count), &info, &size, nil, 0) == 0, size > 0 else { return nil }
        let start = info.kp_proc.p_un.__p_starttime
        guard start.tv_sec > 0 else { return nil }
        return Date(timeIntervalSince1970: TimeInterval(start.tv_sec) + TimeInterval(start.tv_usec) / 1_000_000)
    }
}
