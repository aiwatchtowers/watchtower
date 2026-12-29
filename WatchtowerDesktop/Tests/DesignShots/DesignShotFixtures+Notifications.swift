import AppKit
import DesignKit
import Foundation
import SwiftUI
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerInterface
import WatchtowerTestSupport

/// The Notifications screen's fixture: Go's `notifications.get` answer as
/// the shipped catalog gives it (titles and captions of
/// `internal/notify/catalog.go`, the defaults of the plan's Global
/// Constraints), plus the screen's shots on it. `NotificationsViewModelTests`
/// reads the same state.
@MainActor
enum NotificationsShotFixtures {
    /// The catalog's titles and captions, by kind id.
    nonisolated private static let text: [NotificationKind: (title: String, caption: String)] = [
        .agentAsk: ("Agent asks a question or opens an ask", ""),
        .agentPermission: ("Permission needed", ""),
        .agentSessionStopped: ("Session stopped or finished", "Stopped, finished, a goal reached or a check-in."),
        .agentSessionFailed: ("Session failed", ""),
        .agentTargetDone: ("Target done", ""),
        .agentTaskNeedsYou: ("Task needs you", ""),
        .agentActionApproval: ("Action awaits approval", ""),
        .agentChatAnswer: ("Chat answer ready", ""),
        .meetingReminder: ("Meeting reminder", ""),
        .meetingStillRecording: ("Meeting ended — still recording", ""),
        .meetingCallAudioSilent: ("Call audio silent", "Withdrawn when the call's audio comes back."),
        .meetingTranscript: ("Transcript ready / failed", ""),
        .meetingVoicesToLabel: ("Voices to label", "Also needs Voice recognition in Settings → Meetings."),
        .briefingReady: ("Briefing ready", ""),
        .briefingDecision: ("New decision", ""),
        .automationRun: ("Run finished", ""),
        .automationDisabled: ("Automation turned off", ""),
        .automationNotPushed: ("Automation not pushed", ""),
        .targetsExtract: ("Extraction ready or failed", ""),
        .accountPlanLimit: ("Plan limits", ""),
        .accountPurge: ("Data removal after revoked access", ""),
        .accountUpdate: ("Update available", ""),
        .accountPhoneTyping: ("A phone asks to type on this Mac", ""),
        .accountBoardConfig: ("Jira board settings changed", ""),
        .accountLocalSent: ("Ticked data is being sent", "")
    ]

    /// The shipped defaults: every kind on its default routes, the default
    /// settings, `linkedPhones` iPhones.
    nonisolated static func state(linkedPhones: Int? = 2, phoneLimitedToAgents: Bool = false) -> NotificationsState {
        NotificationsState(
            categories: NotificationKindCategory.allCases.map { NotificationCategory(id: $0.rawValue, title: $0.title) },
            kinds: NotificationKind.allCases.map { kind in
                let info = kind.info
                return NotificationKindState(
                    id: kind.rawValue, category: info.category.rawValue,
                    title: text[kind]?.title ?? kind.rawValue, caption: text[kind]?.caption ?? "",
                    macCapable: info.macCapable, phoneCapable: info.phoneCapable, lockedMac: info.lockedMac,
                    hubNative: info.hubNative, defaultMac: info.defaultMac, defaultPhone: info.defaultPhone,
                    mac: info.defaultMac, phone: info.defaultPhone
                )
            },
            settings: WatchtowerInterface.NotificationSettings(
                pausedMac: false, pausedPhone: false, quietEnabled: false, quietStartMin: 1320, quietEndMin: 480,
                phoneMode: "away", reminderMinutes: 5
            ),
            linkedPhones: linkedPhones,
            phoneLimitedToAgents: phoneLimitedToAgents
        )
    }

    /// `state` as Go's JSON.
    nonisolated static func json(_ state: NotificationsState) -> String {
        (try? JSONEncoder().encode(state)).flatMap { String(bytes: $0, encoding: .utf8) } ?? "{}"
    }

    /// `state` as a write's answer.
    nonisolated static func writeJSON(_ state: NotificationsState) -> String {
        (try? JSONEncoder().encode(NotificationsWriteResult(state: state))).flatMap { String(bytes: $0, encoding: .utf8) } ?? "{}"
    }

    /// A fake tower whose `notifications.get` answers `state`.
    nonisolated static func tower(_ state: NotificationsState) -> FakeScreenTower {
        let tower = FakeScreenTower()
        tower.always(.notificationsGet, .ok(json(state)))
        return tower
    }

    // MARK: - Shots

    static let shotSize = NSSize(width: 820, height: 1300)
    private static let failureDefaultsSuite = "DesignShotsTests.notifications"

    static var shots: [DesignShot] {
        [
            shot("notifications-normal") { _ in },
            shot("notifications-permission-denied") { $0.permissionDenied = true },
            shot("notifications-emit-failure", defaults: failureDefaults()) { _ in },
            shot("notifications-mac-only-pause", state: {
                var state = state()
                state.settings.pausedMac = true
                return state
            }()) { _ in },
            shot("notifications-phone-limited", state: state(phoneLimitedToAgents: true)) { _ in }
        ]
    }

    /// The shots' clock: the emit failure happened earlier the same day.
    private static let shotNow: Date = {
        var parts = DateComponents()
        parts.year = 2026
        parts.month = 12
        parts.day = 20
        parts.hour = 10
        return Calendar.current.date(from: parts) ?? Date(timeIntervalSince1970: 1_797_760_800)
    }()

    private static func failureDefaults() -> UserDefaults {
        let defaults = UserDefaults(suiteName: failureDefaultsSuite) ?? .standard
        defaults.set(shotNow.addingTimeInterval(-19 * 60), forKey: NotificationService.lastEmitFailureKey)
        return defaults
    }

    private static func emptyDefaults() -> UserDefaults {
        let defaults = UserDefaults(suiteName: DesignShotFixtures.defaultsSuite) ?? .standard
        defaults.removeObject(forKey: NotificationService.lastEmitFailureKey)
        return defaults
    }

    static func cleanUp() {
        UserDefaults().removePersistentDomain(forName: failureDefaultsSuite)
    }

    private static func shot(
        _ name: String,
        state: NotificationsState = state(),
        defaults: UserDefaults? = nil,
        adjust: @escaping @MainActor (NotificationsViewModel) -> Void
    ) -> DesignShot {
        DesignShot(name: name, prepare: {
            let vm = NotificationsViewModel(tower: tower(state), defaults: defaults ?? emptyDefaults()) { shotNow }
            await vm.load()
            adjust(vm)
            return AnyView(NotificationsView(vm: vm, idleCaption: AgentSessionCaps.idleNoticeCaption())
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                .detailBackground())
        }, size: shotSize)
    }
}
