import Foundation
import WatchtowerCore

/// A real `NotificationRoutesStore` over tables a test sets by hand: change
/// the settings or a route, and the store reads them at once (the daemon's
/// write plus the watch's re-read, in one step).
package final class TestNotificationRoutes: @unchecked Sendable {
    private final class Tables: @unchecked Sendable {
        let lock = NSLock()
        var settings = NotificationSettingsSnapshot.defaults
        var routes: [String: NotificationRoute] = [:]
    }

    private let tables: Tables
    package let store: NotificationRoutesStore

    package init(
        settings: NotificationSettingsSnapshot = .defaults,
        routes: [NotificationKind: NotificationRoute] = [:]
    ) {
        let tables = Tables()
        self.tables = tables
        tables.settings = settings
        tables.routes = Dictionary(uniqueKeysWithValues: routes.map { ($0.key.rawValue, $0.value) })
        store = NotificationRoutesStore(read: {
            tables.lock.withLock { (tables.settings, tables.routes) }
        }, log: { _ in })
        store.refresh()
    }

    package var settings: NotificationSettingsSnapshot {
        get { tables.lock.withLock { tables.settings } }
        set {
            tables.lock.withLock { tables.settings = newValue }
            store.refresh()
        }
    }

    /// The default settings with quiet hours on over the minute of `date` in
    /// the Mac's time zone (the one the store decides in).
    package static func quiet(covering date: Date) -> NotificationSettingsSnapshot {
        let parts = Calendar.autoupdatingCurrent.dateComponents([.hour, .minute], from: date)
        let minute = (parts.hour ?? 0) * 60 + (parts.minute ?? 0)
        var settings = NotificationSettingsSnapshot.defaults
        settings.quietEnabled = true
        settings.quietStartMin = minute
        settings.quietEndMin = (minute + 1) % 1440
        return settings
    }

    /// Pauses (or resumes) the Mac.
    package func pauseMac(_ paused: Bool) {
        settings.pausedMac = paused
    }

    /// Sets the route of `kind`.
    package func route(_ kind: NotificationKind, mac: Bool, phone: Bool) {
        tables.lock.withLock { tables.routes[kind.rawValue] = NotificationRoute(mac: mac, phone: phone) }
        store.refresh()
    }
}
