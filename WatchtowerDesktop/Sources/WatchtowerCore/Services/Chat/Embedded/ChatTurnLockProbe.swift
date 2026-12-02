import Foundation

/// Whether another process runs a turn in an Inbox Tune conversation right
/// now: the composed `ai query --compose inbox_tuning` child holds an
/// exclusive flock on `<db dir>/chat_turns/<conversation>.lock` until it
/// exits (spec 2026-11-28, "The turn lock"). The Swift twin of Go's
/// `fsutil.ProbeLockFile` and `chatstore.TurnLockPathFor`, with the same
/// rule: the database file's symlinks are resolved first, the file is opened
/// without `O_CREAT` (`O_RDONLY|O_CLOEXEC`), so a missing file or folder is
/// a free lock and nothing is created, then `flock(LOCK_EX|LOCK_NB)` — busy
/// means running, and a lock it got is released at once.
package enum ChatTurnLockProbe {
    /// Go's `chatstore.TurnLocksDirName`.
    package static let folderName = "chat_turns"

    package struct ProbeError: Error, CustomStringConvertible {
        package let operation: String
        package let code: Int32

        package init(operation: String, code: Int32) {
            self.operation = operation
            self.code = code
        }

        package var description: String { "\(operation): errno \(code)" }
    }

    /// The lock file of `conversationID` beside the real database file
    /// `dbPath` names (symlinks resolved, then its folder). Throws when the
    /// file cannot be resolved (it is missing).
    package static func lockPath(dbPath: String, conversationID: Int64) throws -> String {
        guard let resolved = realpath(dbPath, nil) else { throw ProbeError(operation: "realpath", code: errno) }
        defer { free(resolved) }
        let folder = (String(cString: resolved) as NSString).deletingLastPathComponent
        return (folder as NSString).appendingPathComponent("\(folderName)/\(conversationID).lock")
    }

    /// Whether another holder has the lock at `path` now.
    package static func isHeld(path: String) throws -> Bool {
        var fd: Int32
        repeat { fd = open(path, O_RDONLY | O_CLOEXEC) } while fd < 0 && errno == EINTR
        if fd < 0 {
            let code = errno
            if code == ENOENT { return false }
            throw ProbeError(operation: "open", code: code)
        }
        defer { close(fd) }
        // An interrupted call is tried again, as Go's flockNB does.
        var result: Int32
        repeat { result = flock(fd, LOCK_EX | LOCK_NB) } while result != 0 && errno == EINTR
        if result == 0 {
            flock(fd, LOCK_UN)
            return false
        }
        let code = errno
        if code == EWOULDBLOCK { return true }
        throw ProbeError(operation: "flock", code: code)
    }

    /// Whether another process runs a turn in `conversationID` of the
    /// database `dbPath`. A missing database file is a free lock.
    package static func isHeld(dbPath: String, conversationID: Int64) throws -> Bool {
        let path: String
        do {
            path = try lockPath(dbPath: dbPath, conversationID: conversationID)
        } catch let error as ProbeError where error.code == ENOENT {
            return false
        }
        return try isHeld(path: path)
    }
}
