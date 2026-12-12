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
    package static func classify(path: String) throws -> Self {
        let fd = open(path, O_RDONLY | O_CLOEXEC)
        if fd < 0 {
            let code = errno
            if code == ENOENT { return .absent }
            throw POSIXError(POSIXErrorCode(rawValue: code) ?? .EIO)
        }
        defer { close(fd) }

        var buffer = [UInt8](repeating: 0, count: Self.sqliteHeader.count)
        var filled = 0
        while filled < buffer.count {
            let n = buffer.withUnsafeMutableBytes { raw in
                read(fd, raw.baseAddress.map { $0 + filled }, raw.count - filled)
            }
            if n < 0 {
                let code = errno
                if code == EINTR { continue }
                throw POSIXError(POSIXErrorCode(rawValue: code) ?? .EIO)
            }
            if n == 0 { break }
            filled += n
        }
        if filled == 0 { return .absent }
        return filled == Self.sqliteHeader.count && buffer == Self.sqliteHeader ? .plaintext : .encrypted
    }
}
