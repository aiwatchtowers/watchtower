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

    /// How long this process has been running.
    static func age() -> TimeInterval { max(0, Date().timeIntervalSince(launchedAt)) }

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
