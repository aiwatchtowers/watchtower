import Foundation

/// A result in the grant's folder, for the owner's account alone.
enum BrowserResultFile {
    /// Writes `<name>-<n>.<ext>` with the next free number. Never over another file
    /// (the CLI writes there too) or through a link, and never creates the folder:
    /// one that is gone belongs to a grant that is over. Leaves nothing half
    /// written.
    @Sendable
    static func write(_ data: Data, folder: String, name: String, ext: String) throws -> String {
        for number in 1...100_000 {
            let path = "\(folder)/\(name)-\(number).\(ext)"
            let file = Darwin.open(path, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW | O_CLOEXEC, 0o600)
            if file < 0 {
                if errno == EEXIST { continue }
                throw POSIXError(POSIXErrorCode(rawValue: errno) ?? .EIO)
            }
            let handle = FileHandle(fileDescriptor: file, closeOnDealloc: true)
            do {
                try handle.write(contentsOf: data)
                try handle.close()
                return path
            } catch {
                unlink(path)
                throw error
            }
        }
        throw POSIXError(.ENOSPC)
    }
}
