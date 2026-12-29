import Foundation

/// The notification categories, in the order the screens show them; the
/// Swift twin of Go `notify.Categories()` (`internal/notify/catalog.go`).
package enum NotificationKindCategory: String, CaseIterable, Sendable {
    case agents
    case meetings
    case briefing
    case automations
    case targets
    case account

    package var title: String {
        switch self {
        case .agents: "Agents & Workbench"
        case .meetings: "Meetings"
        case .briefing: "Briefing & Decisions"
        case .automations: "Automations"
        case .targets: "Targets"
        case .account: "Account & System"
        }
    }
}

/// What the catalog says about one kind: where it can go, where it goes by
/// default, whether the Mac can't turn it off, and whether the hub pushes it
/// to the phone itself (the Mac never emits a hub-native kind).
package struct NotificationKindInfo: Equatable, Sendable {
    package let category: NotificationKindCategory
    package let macCapable: Bool
    package let phoneCapable: Bool
    package let defaultMac: Bool
    package let defaultPhone: Bool
    package let lockedMac: Bool
    package let hubNative: Bool

    package init(
        category: NotificationKindCategory,
        macCapable: Bool,
        phoneCapable: Bool,
        defaultMac: Bool,
        defaultPhone: Bool,
        lockedMac: Bool,
        hubNative: Bool
    ) {
        self.category = category
        self.macCapable = macCapable
        self.phoneCapable = phoneCapable
        self.defaultMac = defaultMac
        self.defaultPhone = defaultPhone
        self.lockedMac = lockedMac
        self.hubNative = hubNative
    }

    package func capable(_ device: NotificationDevice) -> Bool {
        switch device {
        case .mac: macCapable
        case .phone: phoneCapable
        }
    }

    /// The kind on both devices it can reach; locked to the Mac when `locked`.
    fileprivate static func both(_ category: NotificationKindCategory, locked: Bool = false) -> Self {
        Self(category: category, macCapable: true, phoneCapable: true,
             defaultMac: true, defaultPhone: false, lockedMac: locked, hubNative: false)
    }

    fileprivate static func macOnly(_ category: NotificationKindCategory) -> Self {
        Self(category: category, macCapable: true, phoneCapable: false,
             defaultMac: true, defaultPhone: false, lockedMac: false, hubNative: false)
    }

    /// A kind the hub pushes itself: on for both devices by default.
    fileprivate static let hub = Self(category: .agents, macCapable: true, phoneCapable: true,
                                      defaultMac: true, defaultPhone: true, lockedMac: false, hubNative: true)
}

/// Every notification Watchtower can post, by its catalog id; the Swift twin
/// of Go `notify.Kinds()`, in the same order. `NotificationRuleTests` pins it
/// against `internal/notify/testdata/catalog.json`.
package enum NotificationKind: String, CaseIterable, Sendable {
    case agentAsk = "agent.ask"
    case agentPermission = "agent.permission"
    case agentSessionStopped = "agent.session_stopped"
    case agentSessionFailed = "agent.session_failed"
    case agentTargetDone = "agent.target_done"
    case agentTaskNeedsYou = "agent.task_needs_you"
    case agentActionApproval = "agent.action_approval"
    case agentChatAnswer = "agent.chat_answer"
    case meetingReminder = "meeting.reminder"
    case meetingStillRecording = "meeting.still_recording"
    case meetingCallAudioSilent = "meeting.call_audio_silent"
    case meetingTranscript = "meeting.transcript"
    case meetingVoicesToLabel = "meeting.voices_to_label"
    case briefingReady = "briefing.ready"
    case briefingDecision = "briefing.decision"
    case automationRun = "automation.run"
    case automationDisabled = "automation.disabled"
    case automationNotPushed = "automation.not_pushed"
    case targetsExtract = "targets.extract"
    case accountPlanLimit = "account.plan_limit"
    case accountPurge = "account.purge"
    case accountUpdate = "account.update"
    case accountPhoneTyping = "account.phone_typing"
    case accountBoardConfig = "account.board_config"
    case accountLocalSent = "account.local_sent"

    package var info: NotificationKindInfo {
        switch self {
        case .agentAsk, .agentPermission, .agentSessionStopped, .agentSessionFailed: .hub
        case .agentTargetDone, .agentTaskNeedsYou, .agentActionApproval: .both(.agents)
        case .agentChatAnswer:
            NotificationKindInfo(category: .agents, macCapable: false, phoneCapable: true,
                                 defaultMac: false, defaultPhone: true, lockedMac: false, hubNative: true)
        case .meetingReminder, .meetingTranscript, .meetingVoicesToLabel: .both(.meetings)
        case .meetingStillRecording: .both(.meetings, locked: true)
        case .meetingCallAudioSilent: .macOnly(.meetings)
        case .briefingReady, .briefingDecision: .both(.briefing)
        case .automationRun, .automationDisabled, .automationNotPushed: .both(.automations)
        case .targetsExtract: .macOnly(.targets)
        case .accountPlanLimit: .both(.account)
        case .accountPurge: .both(.account, locked: true)
        case .accountUpdate, .accountPhoneTyping, .accountBoardConfig, .accountLocalSent: .macOnly(.account)
        }
    }
}
