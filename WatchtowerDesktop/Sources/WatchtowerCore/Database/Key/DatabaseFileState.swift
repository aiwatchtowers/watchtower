import Darwin
import Foundation

/// What a database file's first bytes say about it (spec §5.6): the header,
/// not the sidecar, decides. Go's `dbfile.Classify`.
package enum DatabaseFileState: Equatable {
    /// A missing or zero-byte file: a new database.
    case absent
    /// A file that starts with the SQLite header.
    case plaintext
    /// Any other non-empty file, a short one included.
    case encrypted

    /// The first 16 bytes of every plaintext SQLite file.
    private static let sqliteHeader = Array("SQLite format 3\u{0}".utf8)

    /// Reads at most the first 16 bytes of `path`. An unreadable file throws
    /// its `POSIXError`, never a guess.
    ///
    /// Use it on the database files themselves (`watchtower.db`,
    /// `agentlog.db`), which this process may hold SQLite connections on. The
    /// header is read through a descriptor kept open for the life of the
    /// process, one per distinct file read here (`HeldDescriptors`): closing
    /// any descriptor on a file drops every POSIX lock the process holds on
    /// it, the SHARED lock of the app's GRDB pool included, and `db encrypt`
    /// proves no one holds the file by those locks. Every file read here stays
    /// allocated on disk until the app quits, even once unlinked, so other
    /// files (an `.encrypting` temp, a copy) go through `classifyTransient`.
    package static func classify(path: String) throws -> Self {
        try state(of: HeldDescriptors.shared.header(path: path, count: sqliteHeader.count, keep: true))
    }

    /// `classify` for a file this process opens no SQLite connection on: an
    /// `.encrypting` temp, a plaintext copy. It keeps no descriptor, so a
    /// file it read and that is later removed frees its space. A file
    /// `classify` has read before is read through its kept descriptor, so a
    /// database swapped to a temp name loses no lock either. Go's
    /// `dbfile.ClassifyTransient`.
    package static func classifyTransient(path: String) throws -> Self {
        try state(of: HeldDescriptors.shared.header(path: path, count: sqliteHeader.count, keep: false))
    }

    /// How many descriptors `classify` keeps open (tests).
    package static var heldDescriptorCount: Int { HeldDescriptors.shared.count }

    /// nil is a missing file.
    private static func state(of header: [UInt8]?) -> Self {
        guard let header, !header.isEmpty else { return .absent }
        return header == sqliteHeader ? .plaintext : .encrypted
    }
}

/// The descriptors `DatabaseFileState.classify` keeps, one per distinct file
/// (device and inode), never closed: a close would drop the POSIX locks this
/// process's SQLite connections hold on that file. A new file at a path (a
/// swap, a recreate) gets a new descriptor; the old one stays open, and so
/// does the old file's space on disk once it is unlinked. The set stays
/// small only because `classify` is used on database files alone. `stray`
/// holds a descriptor that turned out to duplicate a kept one (the path
/// changed between the stat and the open), kept for the same reason. Go's
/// `dbfile.held`.
private final class HeldDescriptors: @unchecked Sendable {
    static let shared = HeldDescriptors()

    private struct Inode: Hashable {
        let dev: UInt64
        let ino: UInt64

        init(_ info: stat) {
            dev = UInt64(UInt32(bitPattern: info.st_dev))
            ino = info.st_ino
        }
    }

    private let lock = NSLock()
    private var byInode: [Inode: Int32] = [:]
    private var stray: [Int32] = []

    var count: Int { lock.withLock { byInode.count + stray.count } }

    /// The first `count` bytes of the file at `path` (fewer for a short
    /// file), or nil when there is none. With `keep` the file's descriptor is
    /// kept; without it a descriptor is closed only when no kept one names
    /// the same file. The lock is held from the lookup to the close, so a
    /// `keep` read cannot start keeping the file in between.
    func header(path: String, count: Int, keep: Bool) throws -> [UInt8]? {
        guard let info = try Self.fileStat(path) else { return nil }
        lock.lock()
        defer { lock.unlock() }
        if let kept = byInode[Inode(info)] { return try Self.read(kept, count: count) }
        let fd = open(path, O_RDONLY | O_CLOEXEC)
        if fd < 0 {
            let code = errno
            if code == ENOENT { return nil }
            throw Self.error(code)
        }
        // The path may name another file by now: a kept one must not lose
        // its locks to this descriptor's close.
        var opened = Darwin.stat()
        guard fstat(fd, &opened) == 0 else {
            let code = errno
            stray.append(fd) // an unknown file: never closed
            throw Self.error(code)
        }
        if let kept = byInode[Inode(opened)] {
            stray.append(fd)
            return try Self.read(kept, count: count)
        }
        if keep {
            byInode[Inode(opened)] = fd
            return try Self.read(fd, count: count)
        }
        defer { close(fd) }
        return try Self.read(fd, count: count)
    }

    /// `stat` of `path`; nil when it is missing. A directory or another
    /// non-regular file throws: it is never opened (a FIFO would block).
    private static func fileStat(_ path: String) throws -> Darwin.stat? {
        var info = Darwin.stat()
        guard stat(path, &info) == 0 else {
            let code = errno
            if code == ENOENT { return nil }
            throw error(code)
        }
        switch info.st_mode & S_IFMT {
        case S_IFREG: return info
        case S_IFDIR: throw POSIXError(.EISDIR)
        default: throw POSIXError(.EINVAL)
        }
    }

    /// Up to `count` bytes from offset 0, without moving a shared offset.
    private static func read(_ fd: Int32, count: Int) throws -> [UInt8] {
        var buffer = [UInt8](repeating: 0, count: count)
        var filled = 0
        while filled < count {
            let n = buffer.withUnsafeMutableBytes { raw in
                pread(fd, raw.baseAddress.map { $0 + filled }, count - filled, off_t(filled))
            }
            if n < 0 {
                let code = errno
                if code == EINTR { continue }
                throw error(code)
            }
            if n == 0 { break }
            filled += n
        }
        return Array(buffer.prefix(filled))
    }

    private static func error(_ code: Int32) -> POSIXError {
        POSIXError(POSIXErrorCode(rawValue: code) ?? .EIO)
    }
}
