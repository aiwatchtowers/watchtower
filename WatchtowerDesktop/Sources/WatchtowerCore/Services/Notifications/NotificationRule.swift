import Foundation

package enum NotificationDevice: String, Sendable {
    case mac
    case phone
}

/// Why the rule delivered or refused; the raw values are Go `notify.Reason`.
package enum NotificationReason: String, Sendable {
    case ok
    case paused
    case routeOff = "route_off"
    case quiet
    case notCapable = "not_capable"
}

package struct NotificationDecision: Equatable, Sendable {
    package let deliver: Bool
    package let reason: NotificationReason

    package init(deliver: Bool, reason: NotificationReason) {
        self.deliver = deliver
        self.reason = reason
    }

    package static let ok = Self(deliver: true, reason: .ok)

    static func refuse(_ reason: NotificationReason) -> Self {
        Self(deliver: false, reason: reason)
    }
}

/// The global rules (the `notification_settings` row); Go `notify.Settings`.
package struct NotificationSettingsSnapshot: Equatable, Sendable {
    package var pausedMac: Bool
    package var pausedPhone: Bool
    package var quietEnabled: Bool
    /// Minute of day, 0…1439, inclusive.
    package var quietStartMin: Int
    /// Minute of day, 0…1439, exclusive.
    package var quietEndMin: Int
    /// `away` or `always`; the away rule is the hub's, not the rule's.
    package var phoneMode: String
    package var reminderMinutes: Int
    /// When the old preferences were imported; nil until then.
    package var importedAt: Date?

    package init(
        pausedMac: Bool,
        pausedPhone: Bool,
        quietEnabled: Bool,
        quietStartMin: Int,
        quietEndMin: Int,
        phoneMode: String,
        reminderMinutes: Int,
        importedAt: Date?
    ) {
        self.pausedMac = pausedMac
        self.pausedPhone = pausedPhone
        self.quietEnabled = quietEnabled
        self.quietStartMin = quietStartMin
        self.quietEndMin = quietEndMin
        self.phoneMode = phoneMode
        self.reminderMinutes = reminderMinutes
        self.importedAt = importedAt
    }

    /// The settings of a store nobody has written yet (Go `DefaultSettings`).
    package static let defaults = Self(
        pausedMac: false, pausedPhone: false, quietEnabled: false,
        quietStartMin: 22 * 60, quietEndMin: 8 * 60, phoneMode: "away",
        reminderMinutes: 5, importedAt: nil
    )
}

/// Where one kind goes: a `notification_routes` override row.
package struct NotificationRoute: Equatable, Sendable {
    package var mac: Bool
    package var phone: Bool

    package init(mac: Bool, phone: Bool) {
        self.mac = mac
        self.phone = phone
    }
}

/// The Swift port of Go `notify.Resolve`; both answer every case of
/// `internal/notify/testdata/resolve_vectors.json` alike (NOTIFY-04).
package enum NotificationRule {
    /// Decides whether a notification of `kindID` reaches `device` at `now`.
    /// The checks run in order: pause, capability, locked (Mac only), route,
    /// quiet hours. Quiet hours read `now`'s minute of day in `calendar`'s
    /// time zone (the Mac's local time). An unknown kind is not_capable; a
    /// route for an unknown kind is ignored.
    package static func resolve(
        kindID: String,
        device: NotificationDevice,
        now: Date,
        calendar: Calendar,
        settings: NotificationSettingsSnapshot,
        routes: [String: NotificationRoute]
    ) -> NotificationDecision {
        switch device {
        case .mac where settings.pausedMac, .phone where settings.pausedPhone:
            return .refuse(.paused)
        case .mac, .phone:
            break
        }
        guard let kind = NotificationKind(rawValue: kindID), kind.info.capable(device) else {
            return .refuse(.notCapable)
        }
        if device == .mac, kind.info.lockedMac { return .ok }
        let route = effective(kind, routes: routes)
        let on = device == .mac ? route.mac : route.phone
        guard on else { return .refuse(.routeOff) }
        if settings.quietEnabled {
            let parts = calendar.dateComponents([.hour, .minute], from: now)
            let minute = (parts.hour ?? 0) * 60 + (parts.minute ?? 0)
            if inQuiet(minute: minute, start: settings.quietStartMin, end: settings.quietEndMin) {
                return .refuse(.quiet)
            }
        }
        return .ok
    }

    /// The route of `kind`: its override when `routes` has one, else its
    /// defaults. A device the kind cannot reach is always false.
    package static func effective(_ kind: NotificationKind, routes: [String: NotificationRoute]) -> NotificationRoute {
        let info = kind.info
        var route = routes[kind.rawValue] ?? NotificationRoute(mac: info.defaultMac, phone: info.defaultPhone)
        route.mac = route.mac && info.macCapable
        route.phone = route.phone && info.phoneCapable
        return route
    }

    /// Whether `minute` falls in `[start, end)`. The window wraps past
    /// midnight when `start > end` and is empty when `start == end`.
    package static func inQuiet(minute: Int, start: Int, end: Int) -> Bool {
        if start == end { return false }
        if start < end { return minute >= start && minute < end }
        return minute >= start || minute < end
    }
}
