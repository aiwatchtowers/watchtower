import Foundation
import GRDB

// MARK: - Pending actions (optimistic overlay)

extension ReplicaStore {
    /// All overlay rows, oldest first (stable: created_at, then action_id).
    /// Failed rows stay visible until the user retries or dismisses them.
    /// Each row holds the sealed envelope the outbox sent (mobile E2E) and
    /// opens on read: a locked keychain throws `KeyStoreError.locked` (locked
    /// is its own state, never "no pending actions").
    public func pendingActions() throws -> [PendingAction] {
        try writer.read { db in try pendingActions(from: db) }
    }

    /// `pendingActions()` against an ALREADY-OPEN database — for the app's
    /// ValueObservation tracking closures, where a nested `writer.read` would
    /// trap on DatabasePool reentrancy (same rule as `fetchAll(_:kind:from:)`).
    public func pendingActions(from db: Database) throws -> [PendingAction] {
        try decodePendingActions(try Row.fetchAll(
            db,
            sql: "SELECT * FROM pending_actions ORDER BY created_at, action_id"
        ))
    }

    /// Overlay rows targeting one slice record (`target-42`), oldest first.
    public func pendingActions(forEntity recordName: String) throws -> [PendingAction] {
        try writer.read { db in
            try decodePendingActions(try Row.fetchAll(
                db,
                sql: """
                    SELECT * FROM pending_actions WHERE entity_record_name = ?
                    ORDER BY created_at, action_id
                    """,
                arguments: [recordName]
            ))
        }
    }

    /// ActionOutbox's write path (internal: the app enqueues via the outbox,
    /// never by inserting rows directly). Stores the sealed record exactly as
    /// it was sent (`sealed.payload` under `sealed.recordName`), so the overlay
    /// can re-surface the full request (retry re-enqueues it) without keeping
    /// a plaintext copy at rest. `alongside` runs in the same transaction.
    func insertPendingAction(
        _ action: ActionRequestPayload,
        entityRecordName: String?,
        sealed: CloudRecord,
        alongside: ((Database) throws -> Void)? = nil
    ) throws {
        try writer.write { db in
            try db.execute(
                sql: """
                    INSERT INTO pending_actions
                        (action_id, kind, entity_record_name, payload, wire_name, created_at, state)
                    VALUES (?, ?, ?, ?, ?, ?, 'pending')
                    """,
                arguments: [
                    action.id, action.kind.rawValue, entityRecordName,
                    sealed.payload, sealed.recordName, action.createdAt.timeIntervalSince1970
                ]
            )
            try alongside?(db)
        }
    }

    /// Records a non-terminal echo (`received`, `held`) on a still-pending
    /// row, with its reason (a held line's `agent_busy`, say; nil clears
    /// it). A failed row keeps its refusal, and unknown ids are a no-op.
    func markPendingActionEcho(id: String, status: ActionStatus, reason: ActionReason? = nil) throws {
        try writer.write { db in try Self.recordPendingActionEcho(db, id: id, status: status, reason: reason) }
    }

    static func recordPendingActionEcho(_ db: Database, id: String, status: ActionStatus, reason: ActionReason?) throws {
        try db.execute(
            sql: "UPDATE pending_actions SET echo_status = ?, reason = ? WHERE action_id = ? AND state = 'pending'",
            arguments: [status.rawValue, reason?.rawValue, id]
        )
    }

    /// Flips one overlay row to `failed` (desktop echo), keeping the echo's
    /// `reason` and `result` (a conflict's `current`, say). Unknown ids are a
    /// no-op: the echo may be a redelivery for a row the sweep already
    /// removed, or an action whose pending insert never happened.
    func markPendingActionFailed(
        id: String,
        errorMessage: String,
        reason: ActionReason? = nil,
        result: [String: JSONValue]? = nil
    ) throws {
        let resultData = try result.map { try JSONEncoder().encode($0) }
        try writer.write { db in
            try db.execute(
                sql: """
                    UPDATE pending_actions SET state = 'failed', error_message = ?, reason = ?, result = ?
                    WHERE action_id = ?
                    """,
                arguments: [errorMessage, reason?.rawValue, resultData, id]
            )
        }
    }

    /// Fails every still-pending legacy row created strictly before `cutoff`
    /// in one transaction; returns the affected ids (oldest first).
    /// Already-failed rows keep their (more informative) desktop error
    /// message. Ordered rows (`delivery` set) are skipped: they have their
    /// own 24 h rule in the outbox.
    func sweepPendingActions(before cutoff: Date, errorMessage: String) throws -> [String] {
        try writer.write { db in
            let predicate = "state = 'pending' AND delivery IS NULL AND created_at < ?"
            let ids = try String.fetchAll(
                db,
                sql: "SELECT action_id FROM pending_actions WHERE \(predicate) ORDER BY created_at, action_id",
                arguments: [cutoff.timeIntervalSince1970]
            )
            guard !ids.isEmpty else { return [] }
            try db.execute(
                sql: "UPDATE pending_actions SET state = 'failed', error_message = ? WHERE \(predicate)",
                arguments: [errorMessage, cutoff.timeIntervalSince1970]
            )
            return ids
        }
    }

    /// Maps rows to PendingAction, opening each sealed payload with the
    /// phone's own p2h key (`opener.openOwnRelay`). A locked keychain or keys
    /// not here throw (the whole read is "cannot tell now"); a row whose
    /// envelope does not open or whose payload no longer decodes is skipped
    /// and logged once, keyed by action_id. These blobs are written by this
    /// module from a just-sealed record, so a failure here is a programmer
    /// error (or a re-pair) — but one bad row must never take down the overlay.
    func decodePendingActions(_ rows: [Row]) throws -> [PendingAction] {
        let decoder = RelayCoder.makeDecoder()
        var decoded: [PendingAction] = []
        var badIDs: [String] = []
        for row in rows {
            let id: String = row["action_id"]
            guard let action = try openPendingAction(row, decoder: decoder),
                  let state = PendingAction.State(rawValue: row["state"]) else {
                badIDs.append(id)
                continue
            }
            decoded.append(PendingAction(
                id: id,
                action: action,
                entityRecordName: row["entity_record_name"],
                createdAt: Date(timeIntervalSince1970: row["created_at"]),
                state: state,
                errorMessage: row["error_message"],
                // A code this build does not know reads as nil, as on the wire.
                reason: (row["reason"] as String?).flatMap(ActionReason.init(rawValue:)),
                // An undecodable result reads as absent: the row still shows
                // its message.
                result: (row["result"] as Data?).flatMap { try? JSONDecoder().decode([String: JSONValue].self, from: $0) },
                echoStatus: (row["echo_status"] as String?).flatMap(ActionStatus.init(rawValue:)),
                actionSeq: (row["action_seq"] as Int64?).map { UInt64($0) },
                epoch: (row["epoch"] as Int64?).map { UInt32(truncatingIfNeeded: $0) },
                delivery: (row["delivery"] as String?).flatMap(Delivery.init(rawValue:)),
                undeliveredReason: (row["undelivered_reason"] as String?).flatMap(UndeliveredReason.init(rawValue:)),
                answeredAt: (row["answered_at"] as Double?).map(Date.init(timeIntervalSince1970:))
            ))
        }
        let newBadIDs = badIDs
        let firstSeen = corruptPending.withLock { seen -> [String] in
            newBadIDs.filter { seen.insert($0).inserted }
        }
        for id in firstSeen {
            logger.warning("undecodable pending_actions row skipped: \(id, privacy: .public)")
        }
        return decoded
    }
}

extension ReplicaStore {
    /// nil when the envelope does not open (another link's key, a damaged row)
    /// or the frame is not an action; throws on a locked keychain or missing keys.
    fileprivate func openPendingAction(_ row: Row, decoder: JSONDecoder) throws -> ActionRequestPayload? {
        guard let wireName: String = row["wire_name"] else { return nil }
        let frame: InnerFrame
        do {
            frame = try opener.openOwnRelay(wireName: wireName, envelope: row["payload"])
        } catch is EnvelopeError {
            return nil
        }
        guard frame.kind == RelayRecordKind.action.rawValue else { return nil }
        return try? decoder.decode(ActionRequestPayload.self, from: frame.payload)
    }
}

/// One optimistic-overlay row: an action the phone enqueued into the relay
/// that the desktop has not yet resolved. View models join these over the
/// slice models by `entityRecordName` (strike-through/pending chip, error
/// banner on `failed`).
///
/// `state` is the authoritative overlay state — the embedded `action` keeps
/// its as-enqueued `.pending` status even after a failed echo flips the row.
public struct PendingAction: Equatable, Identifiable {
    public enum State: String {
        case pending
        case failed
    }

    /// The `ActionRequestPayload.id` (also the row's primary key).
    public let id: String
    /// The request exactly as written to the relay zone.
    public let action: ActionRequestPayload
    /// Full recordName of the slice row this action targets (`target-42`);
    /// nil for entity-less kinds (`task_create`).
    public let entityRecordName: String?
    public let createdAt: Date
    public let state: State
    /// The desktop echo's message, or the silent-pending sweep text; nil
    /// while `state == .pending`.
    public let errorMessage: String?
    /// The echo's closed reason code (`conflict`, `not_found`, …, or a
    /// `held` echo's `agent_busy`, `needs_approval`, …); nil while pending
    /// without one, after the silent-pending sweep, or for a code this
    /// build does not know.
    public let reason: ActionReason?
    /// The echo's result object (a conflict carries `current`); nil when the
    /// echo had none.
    public let result: [String: JSONValue]?
    /// The last non-terminal echo the Mac wrote for a still-pending row
    /// (`received` once the hub dequeued it, `held`); nil before any echo.
    public let echoStatus: ActionStatus?
    /// The ordered path (relay client Phase 1): the row's gapless seq, the
    /// envelope epoch it was sealed in, where it stands on its way to the
    /// hub, and why it is listed as Not delivered. All nil on a legacy row;
    /// an undelivered row also reads `state == .failed`.
    public let actionSeq: UInt64?
    public let epoch: UInt32?
    public let delivery: Delivery?
    public let undeliveredReason: UndeliveredReason?
    /// The ordered path: when the hub's first `received` or `held` echo came (a reason-less `held` sets no
    /// `echoStatus`); nil before one and on a legacy row (#2583).
    public var answeredAt: Date?
}

public extension PendingAction {
    /// The hub has the action: it answered `received` or `held` (an automation run past the hub's deadline is
    /// answered `held` and runs on, #2572), so a still-pending row is no longer on its way (#2583).
    var hubAnswered: Bool {
        echoStatus != nil || answeredAt != nil
    }

    /// The phone gave the row up; no final answer came. A legacy row says so by its message only.
    package var isGivenUp: Bool {
        delivery == .undelivered || (delivery == nil && errorMessage == ActionOutbox.silentPendingMessage)
    }

    /// The hub's own sentence on a failed row; nil when the echo carried none (stored as
    /// `ActionOutbox.noMessageFallback`) or an empty one, so a screen shows its own text for the reason (#2570).
    var hubMessage: String? {
        guard let errorMessage, !errorMessage.isEmpty, errorMessage != ActionOutbox.noMessageFallback else { return nil }
        return errorMessage
    }

    /// A failed row's sentence: the hub's own, else its reason's `failureText`, else `fallback`.
    func failureText(fallback: String) -> String {
        hubMessage ?? reason?.failureText ?? fallback
    }
}

public extension ActionReason {
    /// The sentence of an action that failed for this reason when the hub sent none (the go hub's
    /// `actions.FallbackMessage`); nil for a reason each screen words itself.
    var failureText: String? {
        switch self {
        case .expired: "Your tower did not get this in time — send it again"
        case .unsupportedInPOC: "Your tower's Watchtower can't do this yet — update it"
        case .notSupported: "Your tower can't do this from the phone"
        case .writeFailed: "Your tower could not save this"
        case .outcomeUnknown: "Your tower may have done this — check it there"
        default: nil
        }
    }
}
