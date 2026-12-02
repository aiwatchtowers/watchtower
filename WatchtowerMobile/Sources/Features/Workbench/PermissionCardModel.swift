import Foundation
import WatchtowerKit
import WatchtowerSync

/// Why the permission card is read-only on this phone (#517, spec
/// 2026-10-17 §5.4): its own toggle is off, or the Mac has not allowed it
/// to answer. The typing grant never implies it.
enum PermissionHint: Equatable {
    case turnOn
    case waitingForMac(TowerHost)
    /// This phone's grant record did not read (#2574): whether the Mac allowed it is unknown.
    case grantProblem(GrantProblem, hubName: String)

    var text: String {
        switch self {
        case .turnOn: "Turn on \"Answer permission prompts from this phone\" to answer here."
        case let .waitingForMac(host): host.permissionsWait
        case let .grantProblem(problem, hubName): problem.text(hubName)
        }
    }
}

/// What the phone may do with a session's permission prompt: the Mac's
/// grant, the phone's toggle, the sends waiting for the outbox, and the
/// request whose answer the Mac applied this run.
struct PermissionAccess: Equatable {
    var grant: DeviceGrant?
    /// `WorkbenchReplicaSnapshot.grantProblem`, with the hub's name for its line.
    var grantProblem: GrantProblem?
    var hubName = ""
    var requested = false
    var inFlight: Set<String> = []
    var sentRequestID: Int64?
}

extension PermissionAccess {
    /// The workchat's access: this phone's grant from the replica, or why it did not read, with the hub's name.
    init(replica: WorkbenchReplicaSnapshot, deviceID: String?, requested: Bool, inFlight: Set<String>, sentRequestID: Int64?) {
        self.init(
            grant: replica.grant(for: deviceID), grantProblem: replica.grantProblem, hubName: replica.heartbeat?.macName ?? "",
            requested: requested, inFlight: inFlight, sentRequestID: sentRequestID
        )
    }
}

/// The card of a live Claude session's pending permission prompt (#517,
/// spec §5.4), in place of "Needs approval on the Mac": the tool and its
/// summary, **Allow once** and **Deny** while the phone may answer, read
/// only with a hint otherwise. A shortened request, or an Edit/Write/
/// NotebookEdit of a settings path, offers Deny only with a note
/// (`PermissionAllowBlock`, the rule the hub enforces too). Only the hook's
/// JSON decides the prompt; nothing is typed into the session (PROJ-16).
struct PermissionCardModel: Equatable {
    static let allowLabel = "Allow once"
    static let denyLabel = "Deny"

    let requestID: Int64
    let sessionID: Int64
    let tool: String
    /// Monospace and scrollable on screen; never clipped silently.
    let summary: String
    /// Why Allow once is not offered (Deny only); nil when it is.
    let allowBlock: PermissionAllowBlock?
    /// Allow once and Deny are live.
    let canAnswer: Bool
    /// nil when the phone may answer.
    let hint: PermissionHint?
    /// Allow on a Bash request asks first, showing the command.
    let confirmsAllow: Bool

    var allowConfirmTitle: String { "Allow this command once?" }
    /// The card shows Allow once.
    var offersAllow: Bool { allowBlock == nil }
    /// Allow once and Deny are on the card at all: not while the phone may
    /// not answer, where disabled buttons would read as broken (#1784); the
    /// hint and Turn On say how to get them.
    var showsButtons: Bool { hint == nil }

    /// The request the session's card shows: the pending one of a live
    /// session whose prompts the Mac takes from the phone
    /// (`takesFromPhone.permissionAnswer`; Codex keeps "Needs approval on the
    /// Mac", ask #521).
    static func request(for session: TerminalSessionState, in snapshot: WorkbenchReplicaSnapshot) -> PermissionRequest? {
        session.live && session.takesFromPhone.permissionAnswer ? snapshot.pendingPermission(for: session.id) : nil
    }

    /// The session shows a card this phone may answer: the bar's footer
    /// points at it instead of the Mac.
    static func answerable(_ session: TerminalSessionState, in snapshot: WorkbenchReplicaSnapshot, access: PermissionAccess) -> Bool {
        request(for: session, in: snapshot) != nil && hint(access, host: TowerHost(snapshot.heartbeat, device: access.grant?.deviceID)) == nil
    }

    /// The session's card with this phone's answers so far; nil without a
    /// pending request.
    static func card(
        for session: TerminalSessionState,
        in snapshot: WorkbenchReplicaSnapshot,
        access: PermissionAccess,
        now: Date
    ) -> Self? {
        request(for: session, in: snapshot).map {
            Self(
                request: $0, session: session,
                rows: PermissionAnswerRow.rows(sessionID: session.id, snapshot: snapshot, now: now), access: access,
                host: TowerHost(snapshot.heartbeat, device: access.grant?.deviceID)
            )
        }
    }

    static func hint(_ access: PermissionAccess, host: TowerHost) -> PermissionHint? {
        if !access.requested {
            .turnOn
        } else if access.grant?.permissionsAllowed == true {
            nil
        } else if access.grant == nil, let problem = access.grantProblem {
            .grantProblem(problem, hubName: access.hubName)
        } else {
            .waitingForMac(host)
        }
    }

    init(
        request: PermissionRequest,
        session: TerminalSessionState,
        rows: [PermissionAnswerRow],
        access: PermissionAccess,
        host: TowerHost
    ) {
        requestID = request.id
        sessionID = session.id
        tool = request.toolName
        summary = request.summary
        allowBlock = PermissionAllowBlock.check(
            toolName: request.toolName, summary: request.summary, clipped: request.summaryClipped == true
        )
        confirmsAllow = request.toolName == "Bash"
        hint = Self.hint(access, host: host)
        let answering = access.inFlight.contains(SessionInputSender.answerKey(session.id))
            || access.sentRequestID == request.id
            || rows.contains { $0.requestID == request.id && !$0.isFailed }
        canAnswer = hint == nil && session.live && !answering
    }
}

/// One answer the phone sent to a session's prompt, until the Mac applied
/// it: how far it got, or the Mac's refusal (with Dismiss) — e.g.
/// "Answered on your tower" when the Mac answered first. A row outlives its
/// request: the hub stops publishing a prompt once it is answered.
struct PermissionAnswerRow: Equatable, Identifiable {
    enum State: Equatable {
        case waiting(String)
        case failed(String)
    }

    var id: String { pending.id }
    let requestID: Int64?
    let state: State
    let pending: PendingAction

    var isFailed: Bool {
        if case .failed = state { true } else { false }
    }

    static let failedFallback = "Your tower could not take the answer"

    /// "Sent to the session" once the Mac applied an answer to the card's
    /// request (or to one no longer shown) and no row waits: never
    /// "Allowed" or "Denied", since a Mac answer that came first wins.
    static func notice(rows: [Self], permission: PermissionCardModel?, sentRequestID: Int64?) -> String? {
        let shown = sentRequestID != nil && (permission == nil || permission?.requestID == sentRequestID)
        return shown && rows.isEmpty ? SessionInputDelivery.submitted.text : nil
    }

    /// The session's answer rows, oldest first.
    static func rows(sessionID: Int64, snapshot: WorkbenchReplicaSnapshot, now: Date) -> [Self] {
        let entity = SessionStarter.sessionRecordName(sessionID)
        let online = MacStatus(heartbeat: snapshot.heartbeat, now: now).isOnline
        return snapshot.pending
            .filter { $0.action.kind == .permissionAnswer && $0.entityRecordName == entity }
            .map { row in
                let requestID: Int64? = if case let .integer(id)? = row.action.params["request_id"] { id } else { nil }
                let label = row.action.params["behavior"] == .string(PermissionAnswerParams.Behavior.allow.rawValue)
                    ? PermissionCardModel.allowLabel
                    : PermissionCardModel.denyLabel
                let state: State = switch (row.state, row.echoStatus) {
                case (.failed, _):
                    .failed(SessionStartText.failure(row, fallback: failedFallback))
                case (.pending, .received?):
                    .waiting("\(label) · \(SessionStartText.pickedUp)")
                case (.pending, _):
                    .waiting("\(label) · \(online ? BoardWriteText.sending : BoardWriteText.waitingForMac)")
                }
                return Self(requestID: requestID, state: state, pending: row)
            }
    }
}
