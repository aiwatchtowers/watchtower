import Foundation
import WatchtowerCore

/// Holds an Inbox Tune conversation's turn lock the way a composed
/// `ai query --compose` child does (`flock(LOCK_EX)` on
/// `<db dir>/chat_turns/<conv>.lock`, the folder made 0700), so a test can
/// stand in for a turn another process runs. Released by `release()` or
/// when let go.
package final class TestTurnLock {
    package let path: String
    private var fd: Int32

    package init(dbPath: String, conversationID: Int64) throws {
        path = try ChatTurnLockProbe.lockPath(dbPath: dbPath, conversationID: conversationID)
        try FileManager.default.createDirectory(atPath: (path as NSString).deletingLastPathComponent,
                                                withIntermediateDirectories: true,
                                                attributes: [.posixPermissions: 0o700])
        fd = open(path, O_RDWR | O_CREAT | O_CLOEXEC, 0o600)
        guard fd >= 0 else { throw ChatTurnLockProbe.ProbeError(operation: "open", code: errno) }
        guard flock(fd, LOCK_EX | LOCK_NB) == 0 else {
            let code = errno
            close(fd)
            throw ChatTurnLockProbe.ProbeError(operation: "flock", code: code)
        }
    }

    package func release() {
        guard fd >= 0 else { return }
        close(fd)
        fd = -1
    }

    deinit { release() }
}
