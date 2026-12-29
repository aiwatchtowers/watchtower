import Foundation
import WatchtowerInterface
import WatchtowerSync

// MARK: - Settings → Notifications (notifications module)

extension DemoSeed {
    /// The `notification_settings-tower` record as a hub with the shipped defaults publishes it: the iPhone gets the
    /// agent alerts only, nothing is paused and quiet hours are off.
    static func notificationSettingsRecords(now: Date, limitedToAgents: Bool = false) throws -> [CloudRecord] {
        let payload = try JSONEncoder().encode(notificationSettings(limitedToAgents: limitedToAgents))
        return [CloudRecordFactory.record(for: SliceRecord(kind: .notificationSettings, id: "tower", modifiedAt: now, payload: payload))]
    }

    /// The catalog in the hub's order (`internal/notify/catalog.go`), with its defaults.
    static func notificationSettings(
        limitedToAgents: Bool = false, pausedMac: Bool = false, pausedPhone: Bool = false
    ) -> NotificationsState {
        let categories = [
            ("agents", "Agents & Workbench"), ("meetings", "Meetings"), ("briefing", "Briefing & Decisions"),
            ("automations", "Automations"), ("targets", "Targets"), ("account", "Account & System")
        ].map { NotificationCategory(id: $0.0, title: $0.1) }
        // id, category, title, caption, Mac capable, iPhone capable, iPhone default
        let kinds: [DemoKind] = [
            DemoKind("agent.ask", "agents", "Agent asks a question or opens an ask", "", true, true, true),
            DemoKind("agent.permission", "agents", "Permission needed", "", true, true, true),
            DemoKind("agent.session_stopped", "agents", "Session stopped or finished",
                     "Stopped, finished, a goal reached or a check-in.", true, true, true),
            DemoKind("agent.session_failed", "agents", "Session failed", "", true, true, true),
            DemoKind("agent.target_done", "agents", "Target done", "", true, true, false),
            DemoKind("agent.task_needs_you", "agents", "Task needs you", "", true, true, false),
            DemoKind("agent.action_approval", "agents", "Action awaits approval", "", true, true, false),
            DemoKind("agent.chat_answer", "agents", "Chat answer ready", "", false, true, true),
            DemoKind("meeting.reminder", "meetings", "Meeting reminder", "", true, true, false),
            DemoKind("meeting.still_recording", "meetings", "Meeting ended — still recording", "", true, true, false),
            DemoKind("meeting.call_audio_silent", "meetings", "Call audio silent", "Withdrawn when the call's audio comes back.",
                     true, false, false),
            DemoKind("meeting.transcript", "meetings", "Transcript ready / failed", "", true, true, false),
            DemoKind("meeting.voices_to_label", "meetings", "Voices to label", "Also needs Voice recognition in Settings → Meetings.",
                     true, true, false),
            DemoKind("briefing.ready", "briefing", "Briefing ready", "", true, true, false),
            DemoKind("briefing.decision", "briefing", "New decision", "", true, true, false),
            DemoKind("automation.run", "automations", "Run finished", "", true, true, false),
            DemoKind("automation.disabled", "automations", "Automation turned off", "", true, true, false),
            DemoKind("automation.not_pushed", "automations", "Automation not pushed", "", true, true, false),
            DemoKind("targets.extract", "targets", "Extraction ready or failed", "", true, false, false),
            DemoKind("account.plan_limit", "account", "Plan limits", "", true, true, false),
            DemoKind("account.purge", "account", "Data removal after revoked access", "", true, true, false),
            DemoKind("account.update", "account", "Update available", "", true, false, false),
            DemoKind("account.phone_typing", "account", "A phone asks to type on this tower", "", true, false, false),
            DemoKind("account.board_config", "account", "Jira board settings changed", "", true, false, false),
            DemoKind("account.local_sent", "account", "Ticked data is being sent", "", true, false, false)
        ]
        let lockedMac: Set = ["meeting.still_recording", "account.purge"]
        let hubNative: Set = ["agent.ask", "agent.permission", "agent.session_stopped", "agent.session_failed", "agent.chat_answer"]
        return NotificationsState(
            categories: categories,
            kinds: kinds.map {
                NotificationKindState(
                    id: $0.id, category: $0.category, title: $0.title, caption: $0.caption, macCapable: $0.mac,
                    phoneCapable: $0.phone, lockedMac: lockedMac.contains($0.id), hubNative: hubNative.contains($0.id),
                    defaultMac: $0.mac, defaultPhone: $0.phoneOn, mac: $0.mac, phone: $0.phoneOn)
            },
            settings: NotificationSettings(
                pausedMac: pausedMac, pausedPhone: pausedPhone, quietEnabled: false, quietStartMin: 1320, quietEndMin: 480,
                phoneMode: "away", reminderMinutes: 5),
            linkedPhones: 1, phoneLimitedToAgents: limitedToAgents)
    }

    /// One catalog kind of the demo record.
    private struct DemoKind {
        let id, category, title, caption: String
        let mac, phone, phoneOn: Bool

        init(_ id: String, _ category: String, _ title: String, _ caption: String, _ mac: Bool, _ phone: Bool, _ phoneOn: Bool) {
            (self.id, self.category, self.title, self.caption) = (id, category, title, caption)
            (self.mac, self.phone, self.phoneOn) = (mac, phone, phoneOn)
        }
    }
}
