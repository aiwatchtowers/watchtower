import CryptoKit
import Darwin
import Foundation

package enum SessionHostPaths {
    /// `<tmp>/watchtower-sh-<first 8 hex of SHA-256(bundleID)>.sock`: short
    /// enough for `sockaddr_un` (104 bytes on macOS) and the same for the app
    /// and the host (Go twin). `tempDir` may end with a slash or not.
    package static func socketPath(bundleID: String, tempDir: String) -> String {
        let digest = SHA256.hash(data: Data(bundleID.utf8))
        let hex = digest.prefix(4).map { String(format: "%02x", $0) }.joined()
        let dir = tempDir.hasSuffix("/") ? tempDir : tempDir + "/"
        return dir + "watchtower-sh-" + hex + ".sock"
    }

    /// The host socket of this user (#3134, owner ask #2687): in the
    /// per-user temp folder `confstr(_CS_DARWIN_USER_TEMP_DIR)` names,
    /// never TMPDIR — an agent session's client has no TMPDIR and must reach
    /// the same host as the app (Go twin `DefaultSocket`).
    package static func hostSocketPath(bundleID: String) -> String {
        socketPath(bundleID: bundleID, tempDir: hostSocketDir(userTempDir: userTempDir()))
    }

    /// The host socket folder: the per-user temp folder, `/tmp` when it
    /// cannot be read (Go twin `darwinHostDir`).
    package static func hostSocketDir(userTempDir: String?) -> String {
        guard let userTempDir, !userTempDir.isEmpty else { return "/tmp" }
        return userTempDir
    }

    /// `confstr(_CS_DARWIN_USER_TEMP_DIR)`; nil when it cannot be read.
    package static func userTempDir() -> String? {
        let size = confstr(_CS_DARWIN_USER_TEMP_DIR, nil, 0)
        guard size > 0 else { return nil }
        var buffer = [CChar](repeating: 0, count: size)
        guard confstr(_CS_DARWIN_USER_TEMP_DIR, &buffer, size) > 0 else { return nil }
        let dir = String(cString: buffer)
        return dir.isEmpty ? nil : dir
    }

    /// The sockets of earlier hosts a live run may still sit in (#3134):
    /// `/tmp`'s (where a client without TMPDIR started one) and the process
    /// temp folder's, without the primary socket and duplicates (Go twin
    /// `legacySocketsFor`). Only asked, never started.
    package static func legacySocketPaths(bundleID: String, primary: String, processTempDir: String) -> [String] {
        var out: [String] = []
        var seen = [canonical(primary)]
        for dir in ["/tmp", processTempDir] {
            let socket = socketPath(bundleID: bundleID, tempDir: dir)
            let key = canonical(socket)
            if seen.contains(key) { continue }
            seen.append(key)
            out.append(socket)
        }
        return out
    }

    /// `path` with its folder's symlinks resolved (`/tmp` and `/private/tmp`
    /// are one folder) and `//` collapsed: two spellings of one socket are
    /// one host.
    private static func canonical(_ path: String) -> String {
        var path = path
        while path.contains("//") { path = path.replacingOccurrences(of: "//", with: "/") }
        let url = URL(fileURLWithPath: path)
        let dir = url.deletingLastPathComponent().path
        guard let real = realpath(dir, nil) else { return path }
        defer { free(real) }
        return String(cString: real) + "/" + url.lastPathComponent
    }

    /// Whether something of `owner`'s may serve the unix socket at `path`:
    /// false when no file is there, it is not `owner`'s on both ends (the
    /// path and, through a symlink, the socket), a link does not resolve
    /// (dangling, a loop, through a plain file),
    /// or nothing listens (a crashed host's stale file: the connection is refused);
    /// true otherwise — a host that answers, or one
    /// that hangs, which the caller asks under its own bound.
    package static func socketListens(_ path: String, owner: uid_t = getuid()) -> Bool {
        var info = stat()
        if lstat(path, &info) != 0 { return errno != ENOENT }
        // Ours on both ends, or not our host (never asked, its pids never
        // signalled). The path first (anyone may make one in /tmp, a link to
        // our own primary socket or to a place we cannot read included):
        // another user's is not our host whatever it leads to. Then what it
        // leads to: a dangling link, a link loop or a link through a plain
        // file is no socket; one that cannot be read otherwise may still be
        // a host (asked, and fails closed); the socket's binder must be us.
        if info.st_uid != owner { return false }
        var target = stat()
        if stat(path, &target) != 0 { return ![ENOENT, ELOOP, ENOTDIR].contains(errno) }
        if target.st_uid != owner { return false }
        let fd = socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else { return true }
        defer { close(fd) }
        _ = fcntl(fd, F_SETFL, fcntl(fd, F_GETFL) | O_NONBLOCK)
        var address = sockaddr_un()
        let bytes = Array(path.utf8)
        guard bytes.count < MemoryLayout.size(ofValue: address.sun_path) else { return true }
        address.sun_family = sa_family_t(AF_UNIX)
        address.sun_len = UInt8(MemoryLayout<sockaddr_un>.size)
        withUnsafeMutableBytes(of: &address.sun_path) { raw in
            raw.copyBytes(from: bytes)
            raw[bytes.count] = 0
        }
        let result = withUnsafePointer(to: &address) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                connect(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        if result == 0 { return true }
        return errno != ECONNREFUSED && errno != ENOENT
    }

    /// The session host scope of a workspace: the first 16 hex of
    /// SHA-256 of its database path (standardized). Row ids are per
    /// workspace database, the host is one per user: a run is this
    /// workspace's only when its scope matches.
    package static func scope(databasePath: String) -> String {
        let path = URL(fileURLWithPath: databasePath).standardizedFileURL.path
        return SHA256.hash(data: Data(path.utf8)).prefix(8).map { String(format: "%02x", $0) }.joined()
    }
}
