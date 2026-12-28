import Foundation
import UserNotifications
import WatchtowerCore
import WatchtowerInterface

/// Where `NotificationService` adds a Mac notification: the system's center
/// in the app, a recorder in tests (`UNUserNotificationCenter` needs an app
/// bundle and crashes under `swift test`).
protocol NotificationPosting: Sendable {
    /// Adds `request` and does not wait for the system's answer.
    func add(_ request: UNNotificationRequest)
    /// Adds `request` and reports whether the system took it.
    func addConfirmed(_ request: UNNotificationRequest) async throws
}

struct LiveNotificationPosting: NotificationPosting {
    func add(_ request: UNNotificationRequest) {
        UNUserNotificationCenter.current().add(request)
    }

    func addConfirmed(_ request: UNNotificationRequest) async throws {
        try await UNUserNotificationCenter.current().add(request)
    }
}

extension NotificationPosting where Self == LiveNotificationPosting {
    static var live: LiveNotificationPosting { LiveNotificationPosting() }
}

/// Hands a Mac-detected notice to the hub's outbox (`notifications.emit`),
/// which decides for the phone (deviation 13). `key` is the notice's
/// idempotency key: a repeat of it is a no-op.
protocol NoticeEmitting: Sendable {
    func emit(key: String, kind: NotificationKind, title: String, body: String, deeplink: String) async throws
}

/// Why an emit did not land, as a code only (Go's refusal code, or the
/// client's failure kind); never the notice's text.
struct NoticeEmitError: Error, Equatable {
    let code: String
}

/// The live emitter: `notifications.emit` over the Mac's tower socket.
struct TowerNoticeEmitter: NoticeEmitting {
    let tower: any TowerSending

    /// The answer's state is not needed: any object means it landed.
    private struct Landed: Decodable, Sendable {}

    func emit(key: String, kind: NotificationKind, title: String, body: String, deeplink: String) async throws {
        let outcome: TowerActOutcome<Landed> = await tower.act(
            .notificationsEmit, key: "\(TowerCommand.notificationsEmit.rawValue)|\(key)"
        ) { requestID in
            NotificationsEmitRequest(
                requestID: requestID, key: key, kindID: kind.rawValue, title: title, body: body, deeplink: deeplink)
        }
        switch outcome {
        case .ok: return
        case .refused(let refusal): throw NoticeEmitError(code: refusal.code.rawValue)
        case .unknown: throw NoticeEmitError(code: "unknown")
        case .failed(let failure): throw NoticeEmitError(code: "\(failure.kind)")
        }
    }
}

/// A center that holds or drops a notice for the Mac still hands it to the
/// phone at detection (deviation 13): `NotificationService.emitOnly`.
protocol NoticeEmitOnly {
    func emitOnly(kind: NotificationKind, request: UNNotificationRequest)
}

extension NotificationKind {
    /// Where a tap on the phone's notice opens (deviation 11 maps it to the
    /// phone's tabs).
    var deeplink: String {
        switch self {
        case .meetingReminder, .meetingStillRecording, .meetingCallAudioSilent, .meetingTranscript,
             .meetingVoicesToLabel:
            "tab:calendar"
        case .automationRun, .automationDisabled, .automationNotPushed:
            "tab:automations"
        case .briefingReady, .briefingDecision, .agentTargetDone, .agentTaskNeedsYou, .agentActionApproval,
             .accountPlanLimit, .accountPurge:
            "tab:inbox"
        case .agentAsk, .agentPermission, .agentSessionStopped, .agentSessionFailed, .agentChatAnswer,
             .targetsExtract, .accountUpdate, .accountPhoneTyping, .accountBoardConfig, .accountLocalSent:
            "tab:home"
        }
    }
}

extension WorkbenchNoticeKind {
    /// The notification kind the routes decide a workbench notice on.
    var notificationKind: NotificationKind {
        switch self {
        case .agentAsks, .askOpened: .agentAsk
        case .targetDone: .agentTargetDone
        case .taskNeedsYou: .agentTaskNeedsYou
        case .actionAwaitsApproval: .agentActionApproval
        }
    }
}
