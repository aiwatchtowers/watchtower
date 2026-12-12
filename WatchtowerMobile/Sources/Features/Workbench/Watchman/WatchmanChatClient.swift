import Foundation
import GRDB
import Observation
import WatchtowerKit
import WatchtowerSync
import os

/// `tune_turn` in its orchestrator form (orchestrator spec §6.6): a message to the Watchman chat of one workbench.
/// No conversation id: the tower opens the workbench's chat itself. The applied result is `conversation_id`,
/// `turn_id`, `owner_message_id` and `already` (a second delivery of one `client_key` answers the first turn).
struct OrchestratorTurnParams: ActionParams {
    static let actionKind = ActionKind.tuneTurn
    static let contextTypeName = "orchestrator"

    let contextType: String
    let contextID: String
    let text: String
    let clientKey: String

    init(workbenchID: Int64, text: String, clientKey: String) {
        contextType = Self.contextTypeName
        contextID = String(workbenchID)
        self.text = text
        self.clientKey = clientKey
    }

    enum CodingKeys: String, CodingKey {
        case contextType
        case contextID = "contextId"
        case text, clientKey
    }

    /// The orchestrator turn this outbox row carries; nil for a tune chat's turn and for anything else.
    init?(action: ActionRequestPayload) {
        guard action.kind == Self.actionKind, let read = try? Self(wireParams: action.params),
              read.contextType == Self.contextTypeName else { return nil }
        self = read
    }

    var workbenchID: Int64? { Int64(contextID) }
}

enum WatchmanChatText {
    static let sending = "Sending…"
    static let expiredTap = "Too old — nothing changed. Tap again."
    static let notSent = "Not sent"
}

/// The phone's side of the Watchman chats of one hub (orchestrator spec §5, §6.6): the messages it sent and the
/// taps it made (undo, Confirm, Cancel, Refresh, Clear chat, I merged it), for the session's lifetime, so a send's
/// late outcome lands where it was made. A message keeps its `client_key` until an answer arrives: a resend after a
/// failure (or after the app restarted, from the outbox row) carries the same key, so the tower answers the first
/// turn and runs nothing twice.
@MainActor
@Observable
final class WatchmanChatClient {
    private static let logger = Logger(subsystem: "com.watchtower.mobile", category: "watchman-chat")

    struct Link {
        var enqueue: @MainActor (_ id: String, _ kind: ActionKind, _ params: [String: JSONValue]) async throws -> Void
        /// Drops a failed outbox row once its outcome is on the screen.
        var dismiss: @MainActor (_ id: String) -> Void
        var sendError: @MainActor (Error) -> String = BoardWriteText.sendError
    }

    enum State: Equatable {
        /// Being written to the outbox.
        case sending
        /// In the outbox: on its way, or waiting for the Mac.
        case queued
        /// The tower refused it (its sentence), or it never left the phone.
        case failed(String)
    }

    struct Outgoing: Identifiable, Equatable {
        /// The outbox row's id: a resend writes a new row.
        var id: String
        let workbenchID: Int64
        let text: String
        /// Kept across resends and restarts until an answer arrives.
        let clientKey: String
        let createdAt: Date
        var state: State
    }

    struct Tap: Identifiable, Equatable {
        let id: String
        let workbenchID: Int64
        let params: OrchestratorActParams
        var state: State
        /// The tower took it after its 10 minutes: nothing changed, the card stays.
        var expired = false

        var command: OrchestratorActParams.Command? { params.kind }
    }

    private(set) var messages: [Outgoing] = []
    private(set) var taps: [Tap] = []

    @ObservationIgnored private let link: Link
    @ObservationIgnored private let now: () -> Date
    @ObservationIgnored private var observation: ResilientObservation?
    /// Rows this client saw in the outbox: one that leaves without a failure was answered.
    @ObservationIgnored private var seenRows: Set<String> = []
    /// Failed rows a resend is replacing: the outbox still holds them until the new row is stored.
    @ObservationIgnored private var replacing: Set<String> = []

    init(link: Link, now: @escaping () -> Date = Date.init) {
        self.link = link
        self.now = now
    }

    /// The app's client over `outbox` and `store`.
    convenience init(store: ReplicaStore, outbox: ActionOutbox) {
        self.init(link: Link(
            enqueue: { id, kind, params in
                _ = try await outbox.enqueue(kind: kind, entityRecordName: nil, params: params, id: id)
            },
            dismiss: { id in
                do {
                    _ = try store.dismissAction(id: id)
                } catch {
                    Self.logger.warning("watchman row not dismissed: \(String(describing: type(of: error)), privacy: .public)")
                }
            }
        ))
    }

    // MARK: - Reading

    /// The composer's unsent text, per workbench: switching projects never carries a draft into another one.
    private(set) var drafts: [Int64: String] = [:]

    func draft(workbenchID: Int64) -> String { drafts[workbenchID] ?? "" }

    func setDraft(_ text: String, workbenchID: Int64) { drafts[workbenchID] = text.isEmpty ? nil : text }

    func messages(workbenchID: Int64) -> [Outgoing] { messages.filter { $0.workbenchID == workbenchID } }
    func taps(workbenchID: Int64) -> [Tap] { taps.filter { $0.workbenchID == workbenchID } }

    /// The newest tap of `command` for this workbench (and action or item), if one is still shown.
    func tap(_ command: OrchestratorActParams.Command, workbenchID: Int64, actionID: Int64? = nil, item: Int64? = nil) -> Tap? {
        taps.last {
            (command == .merged || $0.workbenchID == workbenchID) && $0.command == command
                && (actionID == nil || $0.params.params.actionID == actionID) && (item == nil || $0.params.params.item == item)
        }
    }

    // MARK: - Writing

    /// Sends a message to the workbench's Watchman with a fresh `client_key`.
    func send(text: String, workbenchID: Int64) async {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return }
        let message = Outgoing(
            id: UUID().uuidString, workbenchID: workbenchID, text: trimmed, clientKey: UUID().uuidString.lowercased(),
            createdAt: now(), state: .sending)
        messages.append(message)
        await write(message)
    }

    /// Sends a failed message again under its first `client_key`. The failed row stays until the new one is
    /// stored: a write that fails, or an app killed in between, still has the message and its key on relaunch.
    func resend(_ id: String) async {
        guard let index = messages.firstIndex(where: { $0.id == id }), case .failed = messages[index].state else { return }
        let newID = UUID().uuidString
        replacing.insert(id)
        messages[index].id = newID
        messages[index].state = .sending
        defer { replacing.remove(id) }
        if await write(messages[index]) {
            seenRows.remove(id)
            link.dismiss(id)
        } else {
            // Nothing new was stored: the message stays on its failed row, Send again tries once more.
            update(message: newID) { $0.id = id }
        }
    }

    /// Drops a failed message the owner gave up on.
    func discard(_ id: String) {
        guard let index = messages.firstIndex(where: { $0.id == id }), case .failed = messages[index].state else { return }
        link.dismiss(id)
        messages.remove(at: index)
    }

    /// One of the console's taps. A failed tap of the same kind on the same thing gives way to it.
    func tap(_ params: OrchestratorActParams, workbenchID: Int64) async {
        for old in taps where (params.kind == .merged || old.workbenchID == workbenchID) && old.params.command == params.command
            && old.params.params.actionID == params.params.actionID && old.params.params.item == params.params.item {
            forget(old.id)
        }
        let tap = Tap(id: params.params.requestID, workbenchID: workbenchID, params: params, state: .sending)
        taps.append(tap)
        do {
            try await link.enqueue(tap.id, OrchestratorActParams.actionKind, try params.wireParams())
            update(tap: tap.id) { if $0.state == .sending { $0.state = .queued } }
        } catch {
            let text = link.sendError(error)
            update(tap: tap.id) { $0.state = .failed(text) }
        }
    }

    /// Drops a tap whose outcome was shown.
    func forget(_ id: String) {
        guard let index = taps.firstIndex(where: { $0.id == id }) else { return }
        if case .failed = taps[index].state { link.dismiss(id) }
        taps.remove(at: index)
    }

    // MARK: - The outbox

    /// Observes the outbox's `tune_turn` and `watchman_act` rows for the session's lifetime.
    func observe(store: ReplicaStore) {
        guard observation == nil else { return }
        observation = ResilientObservation(
            name: "watchman-chat",
            reader: store.reader,
            observation: { [store] in
                ValueObservation.tracking(regions: [ReplicaStore.pendingActionsRegion]) { db in
                    try store.pendingActions(from: db).filter { $0.action.kind == .tuneTurn || $0.action.kind == .watchmanAct }
                }
                .removeDuplicates()
            },
            onChange: { [weak self] in self?.receive(rows: $0) }
        )
    }

    /// The outbox's rows, in full, on every change.
    func receive(rows: [PendingAction]) {
        var present: Set<String> = []
        // A resend killed before it cleared the failed row leaves two rows of one key: the live one stands, else
        // the newest failure (the outbox lists rows oldest first).
        let liveKeys = Set(rows.compactMap { row in
            row.state == .failed ? nil : OrchestratorTurnParams(action: row.action)?.clientKey
        })
        var newestFailed: [String: PendingAction] = [:]
        for row in rows where row.state == .failed && !replacing.contains(row.id) {
            guard let key = OrchestratorTurnParams(action: row.action)?.clientKey else { continue }
            if let kept = newestFailed[key], kept.createdAt > row.createdAt { continue }
            newestFailed[key] = row
        }
        for row in rows {
            if let turn = OrchestratorTurnParams(action: row.action), let workbenchID = turn.workbenchID {
                if replacing.contains(row.id) { continue }
                if row.state == .failed,
                   liveKeys.contains(turn.clientKey) || newestFailed[turn.clientKey]?.id != row.id {
                    link.dismiss(row.id)
                    continue
                }
                present.insert(row.id)
                receive(row: row, turn: turn, workbenchID: workbenchID)
            } else if let act = OrchestratorActParams(action: row.action), act.kind != nil {
                // A merge tap names no workbench: its item finds its card wherever it shows.
                let workbenchID = act.params.workbenchID ?? taps.first { $0.id == row.id }?.workbenchID ?? 0
                present.insert(row.id)
                receive(row: row, act: act, workbenchID: workbenchID)
            }
        }
        // A row that left the outbox without failing was answered: the record shows its outcome.
        for gone in seenRows.subtracting(present) {
            messages.removeAll { $0.id == gone && $0.state != .sending }
            taps.removeAll { $0.id == gone && $0.state != .sending }
        }
        seenRows = present
    }

    /// An `applied` echo: the answer arrived, the key is done.
    func receiveApplied(_ action: ActionRequestPayload) {
        messages.removeAll { $0.id == action.id }
        taps.removeAll { $0.id == action.id }
    }

    private func receive(row: PendingAction, turn: OrchestratorTurnParams, workbenchID: Int64) {
        let state = Self.state(of: row)
        if let index = messages.firstIndex(where: { $0.id == row.id }) {
            messages[index].state = state
        } else {
            // From before a relaunch: the row keeps the key.
            messages.append(Outgoing(
                id: row.id, workbenchID: workbenchID, text: turn.text, clientKey: turn.clientKey, createdAt: row.createdAt,
                state: state))
            messages.sort { $0.createdAt < $1.createdAt }
        }
    }

    private func receive(row: PendingAction, act: OrchestratorActParams, workbenchID: Int64) {
        let state = Self.state(of: row)
        let expired = row.state == .failed && row.reason == .expired
        if let index = taps.firstIndex(where: { $0.id == row.id }) {
            taps[index].state = expired ? .failed(WatchmanChatText.expiredTap) : state
            taps[index].expired = expired
        } else {
            // A tap from before a relaunch.
            var tap = Tap(id: row.id, workbenchID: workbenchID, params: act, state: state, expired: expired)
            if expired { tap.state = .failed(WatchmanChatText.expiredTap) }
            taps.append(tap)
        }
    }

    private static func state(of row: PendingAction) -> State {
        row.state == .failed ? .failed(row.failureText(fallback: WatchmanChatText.notSent)) : .queued
    }

    /// True when the outbox row was stored.
    @discardableResult
    private func write(_ message: Outgoing) async -> Bool {
        let params = OrchestratorTurnParams(workbenchID: message.workbenchID, text: message.text, clientKey: message.clientKey)
        do {
            try await link.enqueue(message.id, OrchestratorTurnParams.actionKind, try params.wireParams())
            update(message: message.id) { if $0.state == .sending { $0.state = .queued } }
            return true
        } catch {
            let text = link.sendError(error)
            update(message: message.id) { $0.state = .failed(text) }
            return false
        }
    }

    private func update(message id: String, _ change: (inout Outgoing) -> Void) {
        guard let index = messages.firstIndex(where: { $0.id == id }) else { return }
        change(&messages[index])
    }

    private func update(tap id: String, _ change: (inout Tap) -> Void) {
        guard let index = taps.firstIndex(where: { $0.id == id }) else { return }
        change(&taps[index])
    }
}
