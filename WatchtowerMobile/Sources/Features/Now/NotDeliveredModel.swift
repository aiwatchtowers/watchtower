import Foundation
import WatchtowerKit
import WatchtowerSync

/// One ordered outbox row as Now and the Not delivered list read it (relay client Phase 1): what the action is,
/// when it was made, its place in the queue and where it stands. Built from the replica's `PendingAction`; a
/// legacy row (no `action_seq`) is not one.
struct OutboxItem: Equatable, Identifiable {
    let id: String
    let kind: ActionKind
    let entityRecordName: String?
    let params: [String: JSONValue]
    let createdAt: Date
    let seq: UInt64
    let delivery: Delivery
    let reason: UndeliveredReason?
    /// The tower answered it (`received`, `held`) and never said how it ended.
    let isAnswered: Bool

    init(
        id: String,
        kind: ActionKind,
        entityRecordName: String?,
        params: [String: JSONValue],
        createdAt: Date,
        seq: UInt64,
        delivery: Delivery,
        reason: UndeliveredReason?,
        isAnswered: Bool = false
    ) {
        self.id = id
        self.kind = kind
        self.entityRecordName = entityRecordName
        self.params = params
        self.createdAt = createdAt
        self.seq = seq
        self.delivery = delivery
        self.reason = reason
        self.isAnswered = isAnswered
    }

    /// nil for a legacy row.
    init?(_ row: PendingAction) {
        guard let seq = row.actionSeq, let delivery = row.delivery else { return nil }
        self.init(
            id: row.id, kind: row.action.kind, entityRecordName: row.entityRecordName, params: row.action.params,
            createdAt: row.createdAt, seq: seq, delivery: delivery, reason: row.undeliveredReason,
            isAnswered: row.hubAnswered)
    }

    /// The ordered rows in `delivery`, oldest (lowest seq) first.
    static func rows(_ pending: [PendingAction], _ delivery: Delivery) -> [Self] {
        ordered(pending.compactMap(Self.init), delivery)
    }

    /// The items in `delivery`, oldest (lowest seq) first.
    static func ordered(_ items: [Self], _ delivery: Delivery) -> [Self] {
        items.filter { $0.delivery == delivery }.sorted { $0.seq < $1.seq }
    }
}

/// The one-line summary of an action the phone made: "Move “Fix login” to Done". The entity's title comes from
/// the replica; a missing one reads as the kind's noun ("a task").
enum ActionSummary {
    static let inputLimit = 60
    static let fallback = "An action from this iPhone"

    /// The verb of an action on a session: "Stop", "Finish", "Interrupt", "Close".
    private static func sessionVerb(_ kind: ActionKind) -> String {
        switch kind {
        case .sessionFinishRequest: "Finish"
        case .sessionInterrupt: "Interrupt"
        case .sessionClose: "Close"
        default: "Stop"
        }
    }

    static func text(for item: OutboxItem, snapshot: WorkbenchReplicaSnapshot) -> String {
        let entity = entityID(item.entityRecordName)
        switch item.kind {
        case .askAnswer:
            let title = quoted(entity.flatMap { id in snapshot.asks.first { $0.id == id }?.title }, or: "an ask")
            let answer = (try? AskAnswerParams(wireParams: item.params)).flatMap { verdict($0.answer) }
            return ["Answer \(title)", answer].compactMap { $0 }.joined(separator: " — ")
        case .boardTargetStatus:
            let column = (try? BoardTargetStatusParams(wireParams: item.params)).map { BoardRowModel.statusLabel($0.status) }
            return ["Move \(target(entity, snapshot))", column.map { "to \($0)" }].compactMap { $0 }.joined(separator: " ")
        case .boardCommentAdd:
            return "Comment on \(target(entity, snapshot))"
        case .boardCommentReply:
            let targetID = entity.flatMap { id in snapshot.comments.first { $0.id == id }?.targetID }
            return "Comment on \(target(targetID, snapshot))"
        case .boardTargetCreate:
            let text = (try? BoardTargetCreateParams(wireParams: item.params))?.text
            return "New task \(quoted(text.map(oneLine), or: "on the board"))"
        case .sessionStart:
            return "Start a session for \(target(entity, snapshot))"
        case .watchmanStart:
            return "Start Watchman on \(watchmanTask(item, entity: entity, snapshot: snapshot))"
        case .watchmanStartDraft:
            return "Draft a goal for \(watchmanTask(item, entity: entity, snapshot: snapshot))"
        case .sessionInput:
            let text = (try? SessionInputParams(wireParams: item.params)).map { clipped(oneLine($0.text)) }
            return "Send \(quoted(text, or: "a message"))"
        case .sessionStop, .sessionFinishRequest, .sessionInterrupt, .sessionClose:
            return "\(sessionVerb(item.kind)) \(session(entity, snapshot))"
        case .permissionAnswer:
            let allow = (try? PermissionAnswerParams(wireParams: item.params))?.behavior == .allow
            return "\(allow ? "Allow" : "Deny") a permission request"
        case .automationRun:
            let name = entity.flatMap { id in
                snapshot.workbenches.lazy.compactMap { $0.automations?.first { $0.id == id }?.name }.first
            }
            return "Run \(quoted(name, or: "an automation"))"
        case .inboxAct:
            return InboxPhoneText.verb(of: item.params).map(InboxPhoneText.inInbox) ?? InboxPhoneText.inboxAction
        case .watchmanAct:
            // An older console tap (orchestrator.undo, …; gone with #3058) reads as "A Watchman action".
            return watchman(item.params, snapshot: snapshot)
        default:
            return watchmanMode(item, entity: entity, snapshot: snapshot) ?? fallback
        }
    }

    /// The Watchman mode's kinds (hand-over, its edits, take back, its undo, the goal, a decision's judgement); nil for any other kind.
    private static func watchmanMode(_ item: OutboxItem, entity: Int64?, snapshot: WorkbenchReplicaSnapshot) -> String? {
        switch item.kind {
        case .watchmanHandOver:
            return "Hand \(session(entity, snapshot)) to Watchman"
        case .watchmanGoalEdit:
            return "Change Watchman's goal on \(session(entity, snapshot))"
        case .watchmanInstructionEdit:
            return "Change Watchman's instruction on \(session(entity, snapshot))"
        case .watchmanTakeBack:
            return "Take back \(session(entity, snapshot))"
        case .watchmanUndoTakeBack:
            return "Hand \(session(entity, snapshot)) back to Watchman"
        case .watchmanGoalSet:
            return "Set the goal of \(target(entity, snapshot))"
        case .watchmanFeedback:
            return item.params["verdict"] == .string("corrected") ? "Correct a Watchman decision" : "OK a Watchman decision"
        default:
            return nil
        }
    }

    private static func watchman(_ params: [String: JSONValue], snapshot: WorkbenchReplicaSnapshot) -> String {
        if let save = try? WatchmanSettingsSetParams(wireParams: params), save.command == WatchmanSettingsSetParams.commandName {
            return "Save Watchman settings for \(quoted(snapshot.workbench(save.params.workbenchID)?.name, or: "a workbench"))"
        }
        return params["command"] == .string(OrchestratorActParams.Command.merged.rawValue)
            ? "Tell Watchman a merge is done" : "A Watchman action"
    }

    /// `owner_ask-109` → 109: everything after the first hyphen.
    private static func entityID(_ recordName: String?) -> Int64? {
        recordName?.split(separator: "-", maxSplits: 1).dropFirst().first.flatMap { Int64($0) }
    }

    private static func target(_ id: Int64?, _ snapshot: WorkbenchReplicaSnapshot) -> String {
        quoted(id.flatMap { id in snapshot.targets.first { $0.id == id }?.text }, or: "a task")
    }

    /// The target, else the typed task of a start without one (`brief` of the start, `text` of its draft).
    private static func watchmanTask(_ item: OutboxItem, entity: Int64?, snapshot: WorkbenchReplicaSnapshot) -> String {
        if entity != nil { return target(entity, snapshot) }
        guard case let .string(text)? = item.params["brief"] ?? item.params["text"] else { return "a task" }
        return quoted(clipped(oneLine(text)), or: "a task")
    }

    private static func session(_ id: Int64?, _ snapshot: WorkbenchReplicaSnapshot) -> String {
        quoted(id.flatMap(snapshot.session)?.title, or: "a session")
    }

    private static func quoted(_ title: String?, or noun: String) -> String {
        guard let title, !title.isEmpty else { return noun }
        return "“\(title)”"
    }

    /// A review's verdict, else the first question's picks (or its "Other"); nil for a checklist.
    private static func verdict(_ answer: OwnerAskAnswer) -> String? {
        if answer.verdict == .approved { return "Approved" }
        if answer.verdict == .changes { return "Changes requested" }
        guard let first = answer.answers.first else { return nil }
        let picks = first.labels + (first.other.isEmpty ? [] : [first.other])
        return picks.isEmpty ? nil : picks.joined(separator: ", ")
    }

    private static func oneLine(_ text: String) -> String {
        text.split(whereSeparator: \.isNewline).joined(separator: " ")
    }

    private static func clipped(_ text: String) -> String {
        text.count > inputLimit ? "\(text.prefix(inputLimit))…" : text
    }
}

/// The Not delivered list (relay client Phase 1, mockup 5a): the actions that never reached the Mac, oldest first,
/// each with its summary, time and why, and a Retry — or, on a row Retry may not send again (a close, a retired
/// Watchman chat action), its own Dismiss; Dismiss All behind a confirmation. Retry is disabled on a row while its
/// retry runs, and a failed retry's or dismiss's message shows under that row only.
struct NotDeliveredModel {
    static let title = "Not delivered"
    static let retryTitle = "Retry"
    static let dismissAllTitle = "Dismiss All"
    static let dismissTitle = "Dismiss"
    static let lockedRetryError = "Unlock your iPhone to retry."
    static let startOnItsWayError = "A start is already on its way."
    static let otherRetryError = "Couldn't retry. Try again."
    static let dismissErrorText = "Couldn't dismiss. Try again."

    let footer: String
    let rows: [NotDeliveredRow]

    /// `items`: the Not delivered rows, oldest first (`OutboxItem.rows(_:.undelivered)`).
    init(
        items: [OutboxItem],
        snapshot: WorkbenchReplicaSnapshot,
        macName: String,
        now: Date,
        calendar: Calendar,
        retrying: Set<String>,
        errors: [String: String]
    ) {
        let mac = TowerText.name(macName)
        footer = items.contains(where: Self.isUnfinishedStart)
            ? "These actions never reached \(mac), or it never said how they ended. Retry sends them again, after anything you did since."
            : "These actions never reached \(mac). Retry sends them again, after anything you did since."
        let format = RecordingsFormat(calendar: calendar, now: now)
        rows = items.map { item in
            NotDeliveredRow(
                id: item.id, summary: ActionSummary.text(for: item, snapshot: snapshot),
                detail: Self.detail(item, mac: mac, sentenceMac: TowerText.sentenceName(macName), format: format),
                isRetrying: retrying.contains(item.id), error: errors[item.id], canRetry: Self.retries(item))
        }
    }

    /// One row's Dismiss (a row without Retry): nil once the row is gone — removed now, or gone already (a Dismiss All, the
    /// tower's settling, any other delete: `remove` finds nothing and returns false) — else `dismissErrorText`, and
    /// the row stays as it was (the delete is one write; a failed one leaves the replica untouched).
    static func dismissError(_ id: String, remove: (String) throws -> Bool) -> String? {
        do {
            _ = try remove(id)
            return nil
        } catch {
            return dismissErrorText
        }
    }

    /// The line under a close, which has no Retry.
    static let closeAgain = "Close it again from the session"
    /// The line under a retired Watchman chat action, which has no Retry.
    static let consoleGone = "The Watchman chat is gone — dismiss it"

    /// Whether Retry may send the action again as it was. Not a close: sent again unseen it could stop an agent
    /// that started working since, so the owner closes again through the confirmation (phone session close).
    static func retries(_ kind: ActionKind) -> Bool {
        kind != .sessionClose
    }

    /// The line under a Watchman start the tower answered and never finished, which has no Retry.
    static func startMayRun(_ sentenceMac: String) -> String {
        "\(sentenceMac) got it but never said how it ended. The session may be running: check Workbench"
    }

    /// A Watchman start the tower answered and never finished (#3675): sent again it could start a second session.
    static func isUnfinishedStart(_ item: OutboxItem) -> Bool {
        item.kind == .watchmanStart && item.isAnswered
    }

    /// Whether Retry may send this row again: not a close, not a Watchman start the tower answered, and not an action of the Watchman chat retired with #3058
    /// (a message to it, an undo/confirm/clear/refresh tap) — an older tower would still run it, unseen here.
    static func retries(_ item: OutboxItem) -> Bool {
        retries(item.kind) && !retiredConsole(item) && !isUnfinishedStart(item)
    }

    /// A row of the retired Watchman chat: a `tune_turn` in its `orchestrator` context, or a `watchman_act` whose
    /// command is one of the chat's `orchestrator.*` taps. A merge tap and a settings save are not.
    static func retiredConsole(_ item: OutboxItem) -> Bool {
        switch item.kind {
        case .tuneTurn: item.params["context_type"] == .string("orchestrator")
        case .watchmanAct: if case let .string(command)? = item.params["command"] { command.hasPrefix("orchestrator.") } else { false }
        default: false
        }
    }

    /// A row's sub line: its time, plus why for a withdrawn one; for one the hub's move to Relay left behind (R32),
    /// only that. A close says to close it again.
    private static func detail(_ item: OutboxItem, mac: String, sentenceMac: String, format: RecordingsFormat) -> String {
        if isUnfinishedStart(item) { return "\(format.when(item.createdAt)) · \(startMayRun(sentenceMac))" }
        let line = reasonLine(item, mac: mac, sentenceMac: sentenceMac, format: format)
        if retiredConsole(item) { return "\(line) · \(consoleGone)" }
        return retries(item.kind) ? line : "\(line) · \(closeAgain)"
    }

    private static func reasonLine(_ item: OutboxItem, mac: String, sentenceMac: String, format: RecordingsFormat) -> String {
        switch item.reason {
        case .hubOnRelay: "\(sentenceMac) runs over Relay now"
        case .noAnswer: "\(format.when(item.createdAt)) · No answer from \(mac) for 24 hours"
        case .refused, nil: format.when(item.createdAt)
        }
    }

    /// The Dismiss All confirmation's title.
    var confirmTitle: String {
        rows.count == 1 ? "Dismiss 1 action? It won't be sent." : "Dismiss \(rows.count) actions? They won't be sent."
    }

    /// A failed Retry's message: the keychain locked, another start on its way, or anything else.
    static func retryErrorText(_ error: Error) -> String {
        if case KeyStoreError.locked? = error as? KeyStoreError {
            return lockedRetryError
        }
        if error as? StartRetryError == .onItsWay { return startOnItsWayError }
        return otherRetryError
    }

    var toneUses: [ToneUse] {
        rows.flatMap { row in
            (row.canRetry
                ? [ToneUse(element: "not delivered \(row.id) retry", tone: row.isRetrying ? .secondary : .accent, role: .info)]
                : [])
                + (row.error.map { _ in [ToneUse(element: "not delivered \(row.id) error", tone: .secondary, role: .info)] } ?? [])
        } + [ToneUse(element: "dismiss all", tone: .red, role: .status)]
    }
}

/// One Not delivered row: the summary, "Today 09:58" (plus " · No answer from Work Mac for 24 hours" for a
/// withdrawn one, or only "Work Mac runs over Relay now" for one the hub's move to Relay left behind), and a failed
/// retry's message.
struct NotDeliveredRow: Equatable, Identifiable {
    let id: String
    let summary: String
    let detail: String
    let isRetrying: Bool
    let error: String?
    /// false for a close, a retired Watchman chat action or a Watchman start the tower answered (`NotDeliveredModel.retries`): no Retry on the row, its
    /// own Dismiss instead.
    let canRetry: Bool
}
