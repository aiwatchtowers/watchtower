import Foundation
import os

/// Runs the one-time import (`LegacyNotificationImport`) for one app session
/// and keeps the gate's overlay (plan deviation 10) exactly as long as the
/// database says the import has not run.
///
/// - `start()` reads the database once. `imported_at` set: nothing to do.
///   Otherwise, null or a failed read, it sets the overlay (the plan the old
///   `UserDefaults` keys imply, read-only) and keeps attempting, with a
///   backoff from `firstDelay` doubling to `maxDelay`, until an attempt is
///   done. A failed first read so retries in the session rather than leaving
///   an owner with the old Pause on, or kinds off, unsilenced until the next
///   launch.
/// - An attempt reads the database first, and writes nothing until a read
///   succeeds: importing over an unknown state could undo rules the owner
///   changed after a real import. `imported_at` set by anyone (a real import
///   the failed first read hid, an earlier attempt whose answer was lost,
///   another process) clears the overlay and ends the import without a
///   write. Otherwise it runs the import; when every write landed it
///   re-reads the store and clears the overlay. A failed read or write
///   leaves the overlay and tries again later.
/// - Attempts never overlap: one that starts while another runs returns at
///   once. After the import is done no attempt writes again.
package final class LegacyNotificationImporter: Sendable {
    package typealias Read = @Sendable () throws -> NotificationRoutesStore.Snapshot

    private struct State: Sendable {
        var running = false
        var done = false
        var loop: Task<Void, Never>?
    }

    private let store: NotificationRoutesStore
    private let tower: any TowerSending
    /// `UserDefaults` is thread-safe; the SDK does not mark it Sendable.
    nonisolated(unsafe) private let defaults: UserDefaults
    private let read: Read
    private let firstDelay: Duration
    private let maxDelay: Duration
    private let state = OSAllocatedUnfairLock(initialState: State())

    package init(
        store: NotificationRoutesStore,
        tower: any TowerSending,
        defaults: UserDefaults,
        firstDelay: Duration = .seconds(5),
        maxDelay: Duration = .seconds(60),
        read: @escaping Read
    ) {
        self.store = store
        self.tower = tower
        self.defaults = defaults
        self.read = read
        self.firstDelay = firstDelay
        self.maxDelay = maxDelay
    }

    deinit {
        state.withLock { $0.loop }?.cancel()
    }

    /// Whether the import is done (written now or found written).
    package var isDone: Bool {
        state.withLock { $0.done }
    }

    /// Sets the overlay and starts the attempts unless the database reads
    /// `imported_at` set; the returned task ends when the import is done
    /// (nil: nothing started).
    @discardableResult
    package func start() -> Task<Void, Never>? {
        if let (settings, _) = try? read(), settings.importedAt != nil {
            state.withLock { $0.done = true }
            return nil
        }
        store.setOverlay(LegacyNotificationImport.overlay(defaults))
        // The loop holds the importer until the import is done or `stop()`,
        // so the caller need not keep it.
        let loop = Task {
            var delay = self.firstDelay
            while !Task.isCancelled {
                await self.attempt()
                if self.isDone { return }
                try? await Task.sleep(for: delay)
                delay = min(delay * 2, self.maxDelay)
            }
        }
        state.withLock { $0.loop = loop }
        return loop
    }

    /// One attempt; returns at once while another runs or once done.
    package func attempt() async {
        let claimed = state.withLock { state -> Bool in
            guard !state.running, !state.done else { return false }
            state.running = true
            return true
        }
        guard claimed else { return }
        let done = await attemptClaimed()
        state.withLock { state in
            state.running = false
            if done { state.done = true }
        }
        if done { store.setOverlay(nil) }
    }

    private func attemptClaimed() async -> Bool {
        guard let (settings, _) = try? read() else { return false }
        if settings.importedAt != nil { return true }
        guard await LegacyNotificationImport.run(tower: tower, defaults: defaults, importedAt: nil) else { return false }
        store.refresh()
        return true
    }

    /// Stops the attempts; the overlay stays as it is.
    package func stop() {
        let loop = state.withLock { state in
            defer { state.loop = nil }
            return state.loop
        }
        loop?.cancel()
    }
}
