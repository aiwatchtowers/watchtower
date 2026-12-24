import Foundation
import os

/// Says that On This Mac Only was turned on and not turned off again: an empty
/// file beside config.yaml (Go: `internal/config/local_only_marker.go`). With
/// it a file that lost `ai.local_only`, or is lost itself, does not read as the
/// switch being off. `watchtower ai local set` removes it with any write that
/// leaves the switch off, also one it finds off by hand; the app never does.
package enum LocalOnlyMarker {
    package static func path(for configPath: String) -> String { configPath + ".local-only" }

    /// One that cannot be looked at counts as there.
    package static func exists(for configPath: String) -> Bool {
        var info = stat()
        return lstat(path(for: configPath), &info) == 0 || errno != ENOENT
    }

    /// Writes a missing marker, for a reader that found the switch on. The
    /// reader may be late by an off, so the file is read again under the write
    /// lock and has to say on still. While somebody else holds the lock nothing
    /// happens: the next read tries again.
    package static func keep(for configPath: String) throws {
        guard !exists(for: configPath) else { return }
        try ConfigFileLock.ifFree(configPath: configPath) {
            guard LocalOnlySettings.saysOn(configPath: configPath) else { return }
            let fd = open(path(for: configPath), O_WRONLY | O_CREAT | O_CLOEXEC, 0o600)
            guard fd >= 0 else { throw ConfigFileLock.LockError.system(errno) }
            close(fd)
        }
    }

    /// `keep` for a read, which never fails over it; a failure is logged once.
    static func keepOrLog(for configPath: String) {
        do {
            try keep(for: configPath)
        } catch {
            guard failed.withLock({ $0.insert(configPath).inserted }) else { return }
            log.error("On This Mac Only marker can't be written: \(String(describing: error), privacy: .public)")
        }
    }

    private static let failed = OSAllocatedUnfairLock(initialState: Set<String>())
    private static let log = Logger(subsystem: "com.watchtower.desktop", category: "local-only")
}
