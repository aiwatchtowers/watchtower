import Darwin
import Foundation

/// Descriptors at or above `OPEN_MAX` (#3572): `posix_spawn`'s dup2 action
/// refuses them, and a busy process gets there when its soft limit allows.
/// Raises the soft limit when it must; `release` closes everything it opened
/// and puts the limit back.
package final class HighDescriptors {
    package struct Failure: Error { let step: String, code: Int32 }

    private var held: [Int32] = []
    private var savedLimit: rlimit?

    package init() throws {
        var limit = rlimit()
        guard getrlimit(RLIMIT_NOFILE, &limit) == 0 else { throw Failure(step: "getrlimit", code: errno) }
        let needed = rlim_t(OPEN_MAX) + 1024
        if limit.rlim_cur < needed {
            savedLimit = limit
            limit.rlim_cur = needed
            guard setrlimit(RLIMIT_NOFILE, &limit) == 0 else { throw Failure(step: "setrlimit", code: errno) }
        }
    }

    deinit { release() }

    /// Takes every free descriptor below `OPEN_MAX`, so whatever the code
    /// under test opens next is above it.
    package func occupyTheLowOnes() throws {
        while true {
            let fd = open("/dev/null", O_RDONLY | O_CLOEXEC)
            guard fd >= 0 else { throw Failure(step: "open", code: errno) }
            held.append(fd)
            if fd >= OPEN_MAX { return }
        }
    }

    /// Moves `fd` to the first free number at or above `OPEN_MAX`.
    package static func raise(_ fd: Int32) throws -> Int32 {
        let high = fcntl(fd, F_DUPFD_CLOEXEC, OPEN_MAX)
        guard high >= 0 else { throw Failure(step: "F_DUPFD_CLOEXEC", code: errno) }
        close(fd)
        return high
    }

    package func release() {
        held.forEach { close($0) }
        held = []
        if var limit = savedLimit { setrlimit(RLIMIT_NOFILE, &limit) }
        savedLimit = nil
    }
}
