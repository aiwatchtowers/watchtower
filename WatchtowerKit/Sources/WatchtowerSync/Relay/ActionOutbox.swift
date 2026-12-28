import Foundation
import GRDB
import os

/// Why `ActionOutbox.enqueue` refused to ship an action.
public enum ActionOutboxError: Error, Equatable {
    /// No linked device id yet: the hub fails every record without one as
    /// `device_not_linked` (spec §5.2 rule 4), so nothing is sent.
    case notLinked
    /// The ordered path lost the race for the next `action_seq` three times in a row (other enqueues drew it while
    /// this one sealed): nothing was stored or sent; trying again is safe.
    case busy
    /// A `skip_to` needs the hub's id (`setHubID`) and none is set.
    case noHubID
    /// `retry(id:)` on a row that is unknown or not failed (still on its way, say).
    case notRetryable
    /// A control only an ordered hub reads (`transport_switch`) toward a hub on today's path: nothing is queued.
    case legacyPath
}

/// The phone's action producer: enqueues ActionRequests into the relay zone
/// and mirrors each into the replica DB's `pending_actions` overlay, so view
/// models can render optimistic state without ever mutating `slice_records`
/// (Plan 4 decision 4 — overlay, not mutation).
///
/// Mobile E2E: every action is sealed ONCE at enqueue (`SecureTransport.seal`,
/// a p2h envelope under the device's relay key); the same envelope is sent
/// (`saveSealed`) and kept as the overlay row's payload, which the replica
/// opens on read. No plaintext action is stored, and a locked keychain makes
/// enqueue throw `KeyStoreError.locked` before anything is sent.
///
/// Lifecycle of one action:
/// 1. `enqueue` — relay record saved, overlay row inserted (`pending`).
/// 2. Desktop applies it and rewrites the record with `applied`/`failed`;
///    `RelayFeed` routes that echo to `applyEcho`, which clears the overlay
///    row or flips it to `failed` with the desktop's message.
/// 3. No echo within ~24 h (Plan 3 notes: an undecodable payload can never
///    be echoed — the desktop has no addressable id) — `sweepSilentPending`
///    fails the row locally so the user learns instead of trusting a chip.
///
/// For a hub whose grant carries `ordered_actions` (the replica's sticky flag) over a conditional transport, the
/// outbox runs the ordered path instead (relay client Phase 1, `ActionOutbox+Ordered.swift`): gapless seqs, one
/// flush at a time, `resend_from`/`skip_to`, and Not delivered after a permanent refusal or 24 h without an answer.
public actor ActionOutbox {
    /// Overlay error text for actions the desktop never echoed.
    public static let silentPendingMessage =
        "No response from your Mac — the action may not have been applied."
    /// Overlay error text for a failed echo that carried no message.
    public static let noMessageFallback = "Failed on the desktop (no message)"

    /// Plain internet-date-time UTC ("2026-07-10T12:00:00Z"). Thread-safe
    /// per Apple's docs, so a shared instance is fine.
    private static let snoozeFormatter = ISO8601DateFormatter()

    let transport: SecureTransport
    let store: ReplicaStore
    let now: @Sendable () -> Date
    /// The linked phone's device id, stamped on every enqueued action. nil
    /// until linking finishes (or after an unlink): enqueue then refuses.
    /// An empty (or whitespace-only) id is stored as nil — no link.
    var deviceID: String?
    /// Told about each `applied` echo whose overlay row it removed.
    var appliedObserver: (@Sendable (ActionRequestPayload) -> Void)?
    /// Told about each flush pass that ran to its end (`ActionOutbox+Ordered.swift`).
    var flushReportObserver: (@Sendable (OutboxFlushReport) -> Void)?
    /// The ordered path's state (`ActionOutbox+Ordered.swift`): the hub's id (an ordered payload's and a control's
    /// `hub_id`), the route (a control's outer bound exists only on the hosted relay), and the one serial chain
    /// that flushes, `resend_from` handling and the 24 h withdrawal run on.
    var hubID: String?
    let route: HubRoute
    /// The last operation queued on the chain; the next one awaits it before it starts.
    var chainTail: Task<Void, Never>?
    /// A flush queued on the chain that has not started yet: a `flush()` meanwhile joins it.
    var queuedFlush: Task<OutboxFlushReport, Error>?
    /// The failed rows a `retry(id:)` is re-enqueueing now: a second Retry of one of them does nothing.
    var retrying: Set<String> = []
    /// The actions `sendNow` sent since launch whose final echo has not come.
    var sentNow: Set<String> = []
    /// The `sendNow` calls running now, each by an id of its own.
    var sendingNow: [UUID: Task<Bool, Error>] = [:]
    /// Tests only: awaited by `sendNow` right after the seal, so a test can start a hold there.
    var sendNowSealedHook: (@Sendable () async -> Void)?
    /// Set by `holdFlushes()` once the hub moved to another transport: this outbox writes nothing more (rule 13).
    var flushesHeld = false
    /// Set at init (`heldUntilListed`) for a session whose outbox still holds actions owed a listing (an app's route
    /// moved with no session to list them): nothing flushes until `releaseListedHold()`. Apart from `flushesHeld`, so a
    /// transport move's `releaseFlushes()` never lifts it.
    var heldUntilListed: Bool
    /// Tests only: awaited by `retry(id:)` right after it claims the row, so a test can hold one Retry there.
    var retryClaimedHook: (@Sendable () async -> Void)?
    let logger = Logger(subsystem: "WatchtowerKit", category: "ActionOutbox")

    public init(
        transport: SecureTransport,
        store: ReplicaStore,
        deviceID: String? = nil,
        route: HubRoute = .cloudKit(.private),
        heldUntilListed: Bool = false,
        now: @escaping @Sendable () -> Date = { Date() }
    ) {
        self.transport = transport
        self.store = store
        self.heldUntilListed = heldUntilListed
        self.deviceID = linkedDeviceID(deviceID)
        self.route = route
        self.now = now
    }

    /// Called by the link flow once the device is linked, and with nil on
    /// unlink. Actions already in flight keep the id they were sent with.
    public func setDeviceID(_ deviceID: String?) {
        self.deviceID = linkedDeviceID(deviceID)
    }

    /// The overlay row goes on `applied`, so this is how the app reads an
    /// applied echo's `result` (an ask answer's `delivery`). Called on this
    /// actor, once per row an `applied` echo removes: never for a
    /// redelivered echo or an unknown action id.
    public func setAppliedObserver(_ observer: (@Sendable (ActionRequestPayload) -> Void)?) {
        appliedObserver = observer
    }

    /// Every flush pass's report, called on this actor once the pass ends: an explicit `flush()`, the one an
    /// enqueue starts and the one a `resend_from` runs alike, so the app's "last flush stopped" never misses one.
    /// A pass that throws (a store error) reports nothing.
    public func setFlushReportObserver(_ observer: (@Sendable (OutboxFlushReport) -> Void)?) {
        flushReportObserver = observer
    }

    /// Tests only: see `retryClaimedHook`.
    func setRetryClaimedHook(_ hook: (@Sendable () async -> Void)?) {
        retryClaimedHook = hook
    }

    /// The `snooze_until` param in the wire's frozen form: plain ISO8601 UTC,
    /// second precision. The desktop parser accepts plain + fractional forms
    /// (pinned in Plan 2/3); mobile always sends plain.
    public static func snoozeParams(until date: Date) -> [String: JSONValue] {
        ["snooze_until": .string(snoozeFormatter.string(from: date))]
    }

    /// Builds and ships one ActionRequest stamped with the linked device id;
    /// returns its id. Throws `ActionOutboxError.notLinked` (sending
    /// nothing) while no device id is set.
    ///
    /// `entityRecordName` is the slice recordName the action targets
    /// (`target-42`) — the wire `entityID` is its id suffix ("42"), which the
    /// desktop resolves to a DB row. Pass nil for entity-less kinds
    /// (`task_create`).
    ///
    /// Ordering: transport save FIRST, overlay row second. A transport throw
    /// therefore leaves no phantom pending chip. The reverse failure (record
    /// saved, insert throws) means the desktop applies an action the overlay
    /// never knew about — harmless: its echo hits an unknown action_id, a
    /// no-op, and the result arrives with the next slice hydration anyway.
    /// The reentrancy variant of that orphan: an echo delivered while this
    /// actor is suspended in `save` also no-ops on the not-yet-inserted
    /// action_id, and the later insert then leaves a pending row for an
    /// already-applied action — which the 24 h sweep flips to a false
    /// failure. Self-heals (the authoritative row change arrives via
    /// hydration; the stale chip is dismissable) and is unreachable at real
    /// cadence: an echo takes seconds at minimum, the insert follows the
    /// save within the same call.
    /// `id`: the action's id, chosen by a caller that shows the action before it is queued (the phone's optimistic
    /// overlay); a fresh UUID by default.
    /// `alongside`: runs inside the transaction that inserts the row, so its writes commit with the row or not at
    /// all (the phone forgets the chat open numbers a request carries this way, board #3119). Not run when no row
    /// is inserted (a throw before the insert, or a lost seq race that reseals). Only the local row is covered: on
    /// the legacy path (no ordered flush) `saveSealed` has already sent the action before the transaction, so a
    /// throw from `alongside` or the insert rolls back the row and its writes while the relay may still carry the
    /// action (the orphan above).
    @discardableResult
    public func enqueue(
        kind: ActionKind,
        entityRecordName: String?,
        params: [String: JSONValue] = [:],
        id: String = UUID().uuidString,
        alongside: (@Sendable (Database) throws -> Void)? = nil
    ) async throws -> String {
        guard let deviceID else { throw ActionOutboxError.notLinked }
        if try orderedPath() {
            return try await enqueueOrdered(
                kind: kind, entityRecordName: entityRecordName, params: params, deviceID: deviceID, id: id,
                alongside: alongside)
        }
        let action = ActionRequestPayload(
            id: id,
            kind: kind,
            entityID: Self.entityID(from: entityRecordName),
            params: params,
            createdAt: now(),
            deviceID: deviceID
        )
        let sealed = try await transport.seal(try CloudRecordFactory.record(for: action, modifiedAt: action.createdAt))
        try await transport.saveSealed([sealed])
        try store.insertPendingAction(action, entityRecordName: entityRecordName, sealed: sealed, alongside: alongside)
        return action.id
    }

    /// Resolves the overlay from a desktop echo (called by `RelayFeed`):
    /// `applied` removes the pending row (the authoritative slice change
    /// arrives via hydration); `failed`, `expired` and `cancelled` flip it
    /// with the desktop's message, reason and result; `received` and `held`
    /// leave it pending, recorded as its `echoStatus` with the echo's reason
    /// (why a line is held).
    /// Echoes for unknown action_ids are no-ops — redelivery after a sweep
    /// removed the row, or the phantom case documented on `enqueue`. A
    /// still-`pending` payload is our own enqueue reflecting back: inert.
    ///
    /// An ordered echo (`actionSeq` set, or an ordered row) goes the ordered way (`applyOrderedEcho`). Returns
    /// whether it was the final echo of an ordered action, so the feed deletes it; a legacy echo returns false. The
    /// final echo of a `sendNow` action returns true too and changes nothing else.
    @discardableResult
    public func applyEcho(_ action: ActionRequestPayload) throws -> Bool {
        if sentNow.contains(action.id) {
            guard action.status.isFinal else { return false }
            sentNow.remove(action.id)
            return true
        }
        if try action.actionSeq != nil || store.isOrderedAction(id: action.id) {
            return try applyOrderedEcho(action)
        }
        switch action.status {
        case .pending:
            // Our own enqueue reflecting back.
            break
        case .received, .held:
            // Still in flight on the Mac: the overlay stays pending and
            // remembers how far the Mac got.
            try store.markPendingActionEcho(id: action.id, status: action.status, reason: action.reason)
        case .applied:
            if try store.dismissAction(id: action.id) {
                appliedObserver?(action)
            }
        case .failed, .expired, .cancelled:
            try store.markPendingActionFailed(
                id: action.id,
                errorMessage: action.errorMessage ?? Self.noMessageFallback,
                reason: action.reason,
                result: action.result
            )
        }
        return false
    }

    /// Fails (locally) every legacy row still `pending` after `age` — default
    /// 24 h, the Plan 3 notes' silent-pending rule — and withdraws every
    /// ordered row with no answer for as long (Ruling 5, `withdrawUnanswered`).
    /// Returns the swept and the withdrawn ids. Also prunes the relay rollback
    /// guard's rows older than 8 days (past the 7-day action age window, F3).
    /// Runs as one operation on the outbox's chain, so a withdrawal never
    /// overlaps a flush or a `resend_from`.
    @discardableResult
    public func sweepSilentPending(olderThan age: Duration = .seconds(86_400)) async throws -> [String] {
        try await onChain { try await self.sweep(olderThan: age) }.value
    }

    private func sweep(olderThan age: Duration) async throws -> [String] {
        let seconds = TimeInterval(age.components.seconds)
            + TimeInterval(age.components.attoseconds) / 1e18
        let swept = try store.sweepPendingActions(
            before: now().addingTimeInterval(-seconds),
            errorMessage: Self.silentPendingMessage
        )
        try store.pruneRelaySeen(before: now().addingTimeInterval(-Self.relaySeenRetention))
        guard transport.isConditional else { return swept }
        return swept + (try await withdrawUnanswered(before: now().addingTimeInterval(-seconds)))
    }

    /// How long the relay rollback guard remembers a record (F3).
    private static let relaySeenRetention: TimeInterval = 8 * 86_400

    /// `target-42` → "42", `inbox_item-7` → "7": SliceKind rawValues never
    /// contain hyphens (underscores only), so everything after the FIRST
    /// hyphen is the id — even if the id itself contains hyphens. A name
    /// without a hyphen passes through unchanged; the desktop rejects a
    /// non-numeric id with a `failed` echo, so a malformed name self-surfaces.
    static func entityID(from recordName: String?) -> String? {
        guard let recordName else { return nil }
        guard let hyphen = recordName.firstIndex(of: "-") else { return recordName }
        return String(recordName[recordName.index(after: hyphen)...])
    }
}

/// The link state a device id stands for: nil for a missing or blank id.
/// The hub's device gate rejects a phone write stamped "", so the outbox and
/// the recording uploader refuse (or wait) locally instead.
func linkedDeviceID(_ deviceID: String?) -> String? {
    guard let deviceID, !deviceID.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return nil }
    return deviceID
}
