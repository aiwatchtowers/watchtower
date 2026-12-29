import Foundation
import Observation
import WatchtowerKit
import WatchtowerSync

/// What the Mac did with a line the phone sent (`result.delivery` of an
/// `applied` echo, spec §6.6); `queued` is a submitted line the Mac sent
/// while the agent worked (`result.while_busy`, PROJ-16 amended), which
/// the agent reads at its next step; `typedReturnHeld` is a typed line whose
/// Return the Mac presses itself when the agent's tool ends
/// (`result.return_held`, PROJ-12).
enum SessionInputDelivery: String, Equatable {
    case submitted, typed, queued, typedReturnHeld

    var text: String {
        switch self {
        case .submitted: "Sent to the session"
        case .typed: "Typed into the session — press Return on the tower"
        case .queued: Self.queuedText
        case .typedReturnHeld: Self.returnHeldText
        }
    }

    /// What the delivery means for `session`: send while busy is only for a
    /// session that takes a line while its agent works (PROJ-16 amended,
    /// `TerminalSessionState.takesFromPhone`), so another session's `queued`
    /// reads as `submitted` even if a hub said `while_busy`.
    func resolved(for session: TerminalSessionState) -> Self {
        self == .queued && !session.takesFromPhone.inputWhileWorking ? .submitted : self
    }

    /// The line under the owner's bubble in the workchat (spec §5.4).
    func caption(for session: TerminalSessionState) -> String {
        switch resolved(for: session) {
        case .submitted: "Sent"
        case .typed, .queued, .typedReturnHeld: resolved(for: session).text
        }
    }

    static let queuedText = "Queued · the agent reads it at its next step"
    static let returnHeldText = "Typed into the session — it goes by itself when the tool ends"
}

/// The phone's lines to a session (spec §5.2, §6.6, PROJ-16): the
/// workchat's composer (`session_input`), Finish (`session_finish_request`) and a
/// held line's Cancel (`session_input_cancel`), through the outbox. Owned by
/// `AppEnvironment`, so a line's way survives leaving the session. Also a
/// permission prompt's answer (`permission_answer`) and Interrupt
/// (`session_interrupt`, #517): neither types anything the phone wrote.
///
/// One send per session and kind at a time (`SendGuard`); nothing retries
/// on its own. An `applied` echo removes its overlay row, so the outbox's
/// applied observer brings its delivery (`receiveApplied(_:)`).
@MainActor
@Observable
final class SessionInputSender {
    typealias Enqueue = (ActionKind, String, [String: JSONValue]) async throws -> String

    /// Session id → where its last applied line went this run.
    private(set) var delivered: [Int64: SessionInputDelivery] = [:]
    /// Action id → where that applied line went this run: the caption of
    /// its bubble until the feed shows the line.
    private(set) var lineDeliveries: [String: SessionInputDelivery] = [:]
    /// Action id → when this phone saw that line's `applied` echo, this run: "Agent took it" counts from it
    /// (`WorkchatLineProgress`).
    private(set) var lineDeliveredAt: [String: Date] = [:]
    /// Session id → where the phone's Finish went this run, until the next
    /// line to the session.
    private(set) var finishDeliveries: [Int64: SessionInputDelivery] = [:]
    /// Session id → the permission request whose answer the Mac applied
    /// this run.
    private(set) var answered: [Int64: Int64] = [:]
    var inFlight: Set<String> { sendGuard.inFlight }

    @ObservationIgnored private let sendGuard = SendGuard()
    @ObservationIgnored private let enqueue: Enqueue
    @ObservationIgnored private let remove: (String) throws -> Void
    @ObservationIgnored private let now: () -> Date

    init(enqueue: @escaping Enqueue, remove: @escaping (String) throws -> Void, now: @escaping () -> Date = Date.init) {
        self.enqueue = enqueue
        self.remove = remove
        self.now = now
    }

    /// The app's sender: actions through the outbox, Dismiss on the overlay.
    static func sending(through outbox: ActionOutbox, store: ReplicaStore) -> SessionInputSender {
        SessionInputSender(
            enqueue: { kind, entity, params in
                try await outbox.enqueue(kind: kind, entityRecordName: entity, params: params)
            },
            remove: { try store.dismissAction(id: $0) }
        )
    }

    nonisolated static func sendKey(_ sessionID: Int64) -> String {
        BoardWriter.key(.sessionInput, SessionStarter.sessionRecordName(sessionID))
    }

    nonisolated static func answerKey(_ sessionID: Int64) -> String {
        BoardWriter.key(.permissionAnswer, SessionStarter.sessionRecordName(sessionID))
    }

    nonisolated static func interruptKey(_ sessionID: Int64) -> String {
        BoardWriter.key(.sessionInterrupt, SessionStarter.sessionRecordName(sessionID))
    }

    /// Sends `text` to the session, normalized as the Mac does
    /// (`SessionInputText`); false for blank text, text over the Mac's
    /// limit, or while another line to it is on its way.
    @discardableResult
    func send(sessionID: Int64, text: String) async throws -> Bool {
        try await sendLine(sessionID: sessionID, text: text, uploadIDs: []) != nil
    }

    /// `send` with the line's images (`workbench_upload` ids), which let the text be empty; returns the action's id,
    /// nil when nothing was sent. The Mac counts its limit with the images' paths, so it may still refuse a long text.
    func sendLine(sessionID: Int64, text: String, uploadIDs: [String]) async throws -> String? {
        let line = SessionInputText.normalize(text)
        guard SessionInputText.isSendable(text) || (line.isEmpty && !uploadIDs.isEmpty) else { return nil }
        let params = try SessionInputParams(text: line, uploadIDs: uploadIDs.isEmpty ? nil : uploadIDs).wireParams()
        return try await run(.sessionInput, sessionID: sessionID, params: params)
    }

    /// Finish: the Mac types its fixed wrap-up line.
    @discardableResult
    func finish(sessionID: Int64) async throws -> Bool {
        try await run(.sessionFinishRequest, sessionID: sessionID, params: try SessionFinishRequestParams().wireParams()) != nil
    }

    /// Allow once or Deny on the session's prompt `requestID`; nothing
    /// (false) while an answer to the session is on its way.
    @discardableResult
    func answer(sessionID: Int64, requestID: Int64, behavior: PermissionAnswerParams.Behavior) async throws -> Bool {
        let params = try PermissionAnswerParams(requestID: requestID, behavior: behavior).wireParams()
        let entity = SessionStarter.sessionRecordName(sessionID)
        return try await sendGuard.run(Self.answerKey(sessionID)) {
            // Inside the guard: a refused duplicate keeps the last success.
            answered[sessionID] = nil
            _ = try await enqueue(.permissionAnswer, entity, params)
        }
    }

    /// Interrupt: the Mac sends one Esc while the session works.
    @discardableResult
    func interrupt(sessionID: Int64) async throws -> Bool {
        let params = try SessionInterruptParams().wireParams()
        let entity = SessionStarter.sessionRecordName(sessionID)
        return try await sendGuard.run(Self.interruptKey(sessionID)) {
            _ = try await enqueue(.sessionInterrupt, entity, params)
        }
    }

    /// Cancel on a held line: the Mac drops it if it was not typed yet.
    func cancel(_ row: PendingAction) async throws {
        let params = try SessionInputCancelParams().wireParams()
        _ = try await sendGuard.run(BoardWriter.key(.sessionInputCancel, row.action.recordName)) {
            _ = try await enqueue(.sessionInputCancel, row.action.recordName, params)
        }
    }

    /// Dismiss on a refused, expired or cancelled line.
    func dismiss(_ row: PendingAction) throws {
        try remove(row.id)
    }

    /// An `applied` echo of a line: keeps where it went (and when it `arrived` at the phone, before the main
    /// actor hop; the sender's clock when not given); of an answer: its request. Other kinds are not ours.
    func receiveApplied(_ action: ActionRequestPayload, arrived: Date? = nil) {
        if action.kind == .permissionAnswer,
           let sessionID = action.entityID.flatMap(Int64.init),
           case let .integer(requestID)? = action.params["request_id"] {
            answered[sessionID] = requestID
            return
        }
        guard action.kind == .sessionInput || action.kind == .sessionFinishRequest,
              let sessionID = action.entityID.flatMap(Int64.init) else { return }
        var delivery = SessionInputDelivery.submitted
        if case let .string(value)? = action.result?["delivery"], let known = SessionInputDelivery(rawValue: value) {
            delivery = known
        }
        if delivery == .submitted, action.result?["while_busy"] == .bool(true) {
            delivery = .queued
        }
        if delivery == .typed, action.result?["return_held"] == .bool(true) {
            delivery = .typedReturnHeld
        }
        delivered[sessionID] = delivery
        if action.kind == .sessionInput {
            lineDeliveries[action.id] = delivery
            // A repeated echo of the same line keeps the first sighting: the agent may already have taken it.
            if lineDeliveredAt[action.id] == nil { lineDeliveredAt[action.id] = arrived ?? now() }
        } else {
            finishDeliveries[sessionID] = delivery
        }
    }

    private func run(_ kind: ActionKind, sessionID: Int64, params: [String: JSONValue]) async throws -> String? {
        delivered[sessionID] = nil
        finishDeliveries[sessionID] = nil
        let entity = SessionStarter.sessionRecordName(sessionID)
        var id: String?
        _ = try await sendGuard.run(Self.sendKey(sessionID)) {
            id = try await enqueue(kind, entity, params)
        }
        return id
    }
}

extension TerminalSessionState {
    /// What this phone may send to the session (U5): the Mac's `phone` key,
    /// so the composer, Finish, the permission card and Interrupt follow
    /// what the hub takes, never the agent kind. A Mac older than the key
    /// took lines, permission answers and Interrupt from Claude Code
    /// sessions only, as Claude Code's capability row says, and refuses
    /// every other agent: such a record keeps that rule.
    var takesFromPhone: PhoneCaps {
        if let phone { return phone }
        guard agent == .claudeCode, let claude = AgentSessionCapabilities.of("claude") else { return .none }
        return PhoneCaps(claude)
    }
}

/// Whether this phone may type into the hub's sessions: the owner's own toggle (`DeviceSettings.typingRequested`)
/// and the Mac's grant (`DeviceGrant.typingAllowed`), PROJ-16.
struct PhoneTyping: Equatable {
    static let off = Self(grant: nil, requested: false)

    let allowed: Bool

    init(grant: DeviceGrant?, requested: Bool) {
        allowed = requested && grant?.typingAllowed == true
    }
}

/// The workchat's input (spec §5.4, §6.6, PROJ-16): the composer and Finish
/// show only on a phone whose typing the Mac allowed and whose own toggle
/// is on, for a live session that takes lines from the phone
/// (`takesFromPhone`). A Codex session takes them on a Mac since plan
/// 2026-11-05 Task G7, which holds a line until the agent is idle (ask
/// #523); on an older Mac it keeps "Write to Codex sessions on the Mac.". A
/// line the Mac refused shows the Mac's message, whatever its reason (U5: an
/// older phone reads `not_supported` that way). A session at a permission prompt takes
/// nothing from the phone: "Needs approval on the Mac" (or "Answer the
/// request above" when the screen's permission card takes this phone's
/// answer, #517), no send. Each line on its way shows how far the Mac got,
/// a held one why (with Cancel), a refused one the Mac's message (with
/// Dismiss).
struct SessionInputModel: Equatable {
    static let needsApproval = "Needs approval on the tower"
    static let answerAbove = "Answer the request above"
    /// Why a live session takes no line from this phone (board #515): the
    /// composer's place says what to do instead of staying empty.
    enum TypingHint: Equatable {
        /// The phone's own toggle is off: one tap asks the Mac.
        case turnOn
        /// Asked; the Mac has not allowed it yet.
        case waitingForMac(TowerHost)
        /// The session takes no line from the phone (an older Mac's Codex session, PROJ-16).
        case macOnly(TerminalSessionState.Agent)
        /// Asked, and this phone's grant record did not read (#2574): whether the Mac allowed it is unknown.
        case grantProblem(GrantProblem, hubName: String)

        var text: String {
            switch self {
            case .turnOn: "Turn on typing to tell this session something from your phone."
            case let .waitingForMac(host): host.typingWait
            case let .macOnly(agent): agent == .codexCLI ? "Write to Codex sessions on the tower." : "Write to this session on the tower."
            case let .grantProblem(problem, hubName): problem.text(hubName)
            }
        }
    }

    /// One line the phone sent, until the Mac applied it.
    struct LineRow: Equatable, Identifiable {
        enum State: Equatable {
            /// On its way or held: the caption says which.
            case waiting(String)
            /// Held: Cancel drops it on the Mac.
            case held(String)
            case failed(String)
        }

        var id: String { pending.id }
        /// The owner's words; "2 images" for a line of images only.
        let text: String
        let uploadIDs: [String]
        let state: State
        let pending: PendingAction
    }

    /// The composer is on screen.
    let showsBar: Bool
    /// In the composer's place on a live session this phone may not type to.
    let typingHint: TypingHint?
    /// Finish is in the actions menu.
    let showsFinish: Bool
    /// The session waits on a permission prompt: no send.
    let approvalText: String?
    let lines: [LineRow]
    /// Where the last applied line went.
    let notice: String?
    /// The state card offers Continue, and Now and the Sessions tab list the session under Waiting for you
    /// (`waitsToContinue`).
    let continues: Bool

    var canSend: Bool { showsBar && approvalText == nil }

    /// A failed turn the owner can pick up from this phone (#1784, #1785 follow-up): the session is still live at
    /// its prompt, takes lines from the phone, this phone may type (`typing`), and none of its lines or Finish is on
    /// its way (a second Continue would be sent twice). The one rule for the workchat's Continue, Now's and the
    /// Sessions tab's Waiting for you and the badges; not live or typing off, it is Ended.
    static func waitsToContinue(_ session: TerminalSessionState, in snapshot: WorkbenchReplicaSnapshot, typing: PhoneTyping) -> Bool {
        session.stateKind == .failed && session.live && session.takesFromPhone.input && typing.allowed
            && !snapshot.pending.contains { isLine($0, of: session) }
    }

    /// A line or Finish of the phone's for `session`.
    private static func isLine(_ row: PendingAction, of session: TerminalSessionState) -> Bool {
        (row.action.kind == .sessionInput || row.action.kind == .sessionFinishRequest)
            && row.entityRecordName == SessionStarter.sessionRecordName(session.id)
    }

    init(
        session: TerminalSessionState,
        snapshot: WorkbenchReplicaSnapshot,
        grant: DeviceGrant?,
        typingRequested: Bool,
        delivered: SessionInputDelivery?,
        now: Date,
        answersPermission: Bool = false
    ) {
        let typing = PhoneTyping(grant: grant, requested: typingRequested)
        let allowed = typing.allowed
        let takesLines = session.takesFromPhone.input
        showsBar = allowed && session.live && takesLines
        showsFinish = showsBar
        typingHint = if !session.live {
            nil
        } else if !takesLines {
            .macOnly(session.agent)
        } else if allowed {
            nil
        } else if !typingRequested {
            .turnOn
        } else if grant == nil, let problem = snapshot.grantProblem {
            .grantProblem(problem, hubName: snapshot.heartbeat?.macName ?? "")
        } else {
            .waitingForMac(TowerHost(snapshot.heartbeat, device: grant?.deviceID))
        }
        approvalText = session.stateKind == .needsApproval ? (answersPermission ? Self.answerAbove : Self.needsApproval) : nil
        notice = delivered?.text
        let online = MacStatus(heartbeat: snapshot.heartbeat, now: now).isOnline
        lines = snapshot.pending
            .filter { Self.isLine($0, of: session) }
            .map { Self.row($0, online: online) }
        continues = Self.waitsToContinue(session, in: snapshot, typing: typing)
    }

    private static func row(_ row: PendingAction, online: Bool) -> LineRow {
        let line = row.action.kind == .sessionInput ? try? SessionInputParams(wireParams: row.action.params) : nil
        let uploadIDs = line?.uploadIDs ?? []
        let text: String = if row.action.kind == .sessionFinishRequest {
            "Finish"
        } else if let line, !line.text.isEmpty || uploadIDs.isEmpty {
            line.text
        } else if !uploadIDs.isEmpty {
            uploadIDs.count == 1 ? "1 image" : "\(uploadIDs.count) images"
        } else {
            ""
        }
        let state: LineRow.State
        switch (row.state, row.echoStatus) {
        case (.failed, _):
            state = .failed(row.failureText(fallback: lineFailed))
        case (.pending, .held?):
            state = .held(heldText(row.reason))
        case (.pending, .received?):
            state = .waiting("Tower picked it up")
        case (.pending, _):
            state = .waiting(online ? "Sending…" : BoardWriteText.waitingForMac)
        }
        return LineRow(text: text, uploadIDs: uploadIDs, state: state, pending: row)
    }

    /// A refused line or Finish whose echo named no reason the phone words.
    static let lineFailed = "Your tower could not take this"

    /// Why the Mac holds a line (spec §6.6).
    static func heldText(_ reason: ActionReason?) -> String {
        switch reason {
        case .agentBusy?: "Queued · sends when the agent stops"
        case .needsApproval?: "Held — \(needsApproval)"
        case .promptHasText?: "Held — text is typed in the session on the tower"
        default: "Held — the tower can't read the session's state yet"
        }
    }
}
