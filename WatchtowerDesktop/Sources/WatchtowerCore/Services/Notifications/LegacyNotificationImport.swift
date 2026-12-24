import Foundation
import os
import WatchtowerInterface

/// The one-time import of the Mac's pre-module notification switches
/// (`UserDefaults`) into the shared rules (spec "One-time import of the old
/// switches", NOTIFY-03). The same mapping gives the gate's overlay before
/// the import lands (plan deviation 10), so that launch neither drops nor
/// adds a notification.
///
/// Mapping (an absent bool key means on):
/// - `quietHoursEnabled` (the old Pause) → `paused_mac` only; `paused_phone`
///   stays off, so the phone's agent pushes go on as before.
/// - `notifyDecisions` off → `briefing.decision` off on the Mac.
/// - `notifyDailySummary` off → `briefing.ready` off on the Mac.
/// - `projects.notifications` off → every Mac-capable `agent.*` kind off on the Mac.
/// - `planUsage.notifications` off → `account.plan_limit` off on the Mac.
/// - `notifyMeetingReminders` off → `meeting.reminder` off on the Mac.
/// - `transcription.voiceNotifications` off → `meeting.voices_to_label` off on the Mac.
/// - `calendar.reminderMinutes` (absent 5, clamped 0…60) → `reminder_minutes`.
///
/// The phone's `notifications.workAlerts` is not imported, and the old keys
/// are not deleted.
package enum LegacyNotificationImport {
    package struct Plan: Equatable, Sendable {
        package var pausedMac: Bool
        package var reminderMinutes: Int
        /// The kinds turned off on the Mac, in catalog order.
        package var macOff: [NotificationKind]

        package init(pausedMac: Bool, reminderMinutes: Int, macOff: [NotificationKind]) {
            self.pausedMac = pausedMac
            self.reminderMinutes = reminderMinutes
            self.macOff = macOff
        }
    }

    // The keys the retired Settings → Notifications switches wrote
    // (`@AppStorage`, removed in plan Task 11). No screen writes them any
    // more; they stay here, byte for byte, so the import still reads what an
    // owner saved before the module. Do not delete or rename them.
    static let decisionsKey = "notifyDecisions"
    static let workbenchesKey = "projects.notifications"
    static let meetingRemindersKey = "notifyMeetingReminders"
    static let voicesKey = "transcription.voiceNotifications"
    static let reminderMinutesKey = "calendar.reminderMinutes"
    static let defaultReminderMinutes = 5

    private static let logger = Logger(subsystem: "com.watchtower.desktop", category: "notifications")

    /// What the old switches in `defaults` amount to.
    package static func plan(_ defaults: UserDefaults) -> Plan {
        func off(_ key: String) -> Bool {
            (defaults.object(forKey: key) as? Bool ?? true) == false
        }
        var offKinds = Set<NotificationKind>()
        if off(decisionsKey) { offKinds.insert(.briefingDecision) }
        if !NotificationPreferences.briefingEnabled(defaults) { offKinds.insert(.briefingReady) }
        if off(workbenchesKey) {
            offKinds.formUnion(NotificationKind.allCases.filter { $0.info.category == .agents && $0.info.macCapable })
        }
        if off(PlanUsageNoticePolicy.enabledKey) { offKinds.insert(.accountPlanLimit) }
        if off(meetingRemindersKey) { offKinds.insert(.meetingReminder) }
        if off(voicesKey) { offKinds.insert(.meetingVoicesToLabel) }
        let minutes = (defaults.object(forKey: reminderMinutesKey) as? Int) ?? defaultReminderMinutes
        return Plan(
            pausedMac: NotificationPreferences.isPaused(defaults),
            reminderMinutes: min(max(minutes, 0), 60),
            // An always-on kind is never switched off, so its refusal can
            // never stop the import.
            macOff: NotificationKind.allCases.filter { offKinds.contains($0) && !$0.info.lockedMac }
        )
    }

    /// The rules the Mac gate decides with until the import lands: the
    /// default settings and routes with the plan applied. A kind turned off
    /// keeps its default phone route.
    package static func overlay(_ defaults: UserDefaults) -> (NotificationSettingsSnapshot, [String: NotificationRoute]) {
        let plan = plan(defaults)
        var settings = NotificationSettingsSnapshot.defaults
        settings.pausedMac = plan.pausedMac
        settings.reminderMinutes = plan.reminderMinutes
        var routes: [String: NotificationRoute] = [:]
        for kind in plan.macOff {
            routes[kind.rawValue] = NotificationRoute(mac: false, phone: kind.info.defaultPhone)
        }
        return (settings, routes)
    }

    /// Writes the plan through the tower: one `set_settings` (pause and
    /// reminder minutes), one `set_route` per kind turned off, then
    /// `mark_imported`. True when every write landed or `importedAt` says the
    /// import already ran (nothing is sent then). Stops at the first write
    /// that does not land and returns false: `imported_at` stays null and
    /// the next attempt sends everything again (the writes are upserts;
    /// `LegacyNotificationImporter` retries within the session).
    package static func run(tower: any TowerSending, defaults: UserDefaults, importedAt: Date?) async -> Bool {
        guard importedAt == nil else { return true }
        let plan = plan(defaults)
        do {
            let _: Ack = try await tower.perform(.notificationsSetSettings) { requestID in
                NotificationsSetSettingsRequest(
                    requestID: requestID, pausedMac: plan.pausedMac, reminderMinutes: plan.reminderMinutes)
            }
            for kind in plan.macOff {
                let _: Ack = try await tower.perform(.notificationsSetRoute) { requestID in
                    NotificationsSetRouteRequest(
                        requestID: requestID, kindID: kind.rawValue, device: NotificationDevice.mac.rawValue, on: false)
                }
            }
            let _: Ack = try await tower.perform(.notificationsSetSettings) { requestID in
                NotificationsSetSettingsRequest(requestID: requestID, markImported: true)
            }
            return true
        } catch {
            logger.error("legacy notification import did not land, retrying in this session: \(error.localizedDescription, privacy: .public)")
            return false
        }
    }

    /// Any answer object: the import reads nothing from the write results.
    private struct Ack: Decodable, Sendable {}
}
