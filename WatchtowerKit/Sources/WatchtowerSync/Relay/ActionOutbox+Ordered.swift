import Foundation
import GRDB
import os

/// What one flush pass did: records written (controls and actions), the refusal it stopped on (the next pass starts
/// again from that record), and the actions it listed as Not delivered.
public struct OutboxFlushReport: Equatable, Sendable {
    public var written: Int
    public var stoppedOn: TransportRefusal?
    public var undelivered: Int

    public init(written: Int = 0, stoppedOn: TransportRefusal? = nil, undelivered: Int = 0) {
        self.written = written
        self.stoppedOn = stoppedOn
        self.undelivered = undelivered
    }
}

// MARK: - The ordered path (relay client Phase 1)
//
// For a hub whose grant carries `ordered_actions` (the replica's sticky flag) over a conditional transport. Each
// action gets the next gapless `action_seq` and is written as `a-<DEVICE_ID>-<seq>`; a flush writes the queued
// controls, then the queued actions by seq, one record per call, and stops at the first non-permanent refusal (sim
// rules 1, 3, 7a). Flushes, `resend_from` handling and the 24 h withdrawal run as operations on one serial chain,
// so actor reentrancy never interleaves them. Echoes (`applyEcho`, from the feed) are not on the chain: their store
// writes are guarded by the row's delivery state, so they compose with a flush in flight.
extension ActionOutbox {
    static let refusedMessage = "Not delivered to your Mac."
    static let noAnswerMessage = "No answer from your Mac for 24 hours."
    static let hubOnRelayMessage = "Your Mac runs over Relay now."
    /// The hosted relay's mailbox TTL: a control unwritten this long is dropped there (sim "Bounded state").
    static let hostedRelayControlTTL: TimeInterval = 14 * 86_400
    /// Seals per enqueue when other enqueues keep drawing the seq (Ruling 2).
    static let sealAttempts = 3
    /// The refusal of a `.seq` write whose record no longer exists.
    static let goneCode = "gone"

    /// The hub's id, stamped as `hub_id` on ordered payloads and on the phone's controls; a blank id is nil.
    public func setHubID(_ hubID: String?) {
        self.hubID = linkedDeviceID(hubID)
    }

    /// The phone's and the hub's ids as set now (nil until linked / set): the feed checks a hub control against them.
    func linkIDs() -> (deviceID: String?, hubID: String?) {
        (deviceID, hubID)
    }

    /// The replica's sticky `ordered_actions` flag (Ruling 3).
    public func orderedActions() throws -> Bool {
        try store.orderedActionsEnabled()
    }

    /// Turns the ordered path on for good (a linked grant carried `ordered_actions`).
    public func enableOrderedActions() throws {
        try store.enableOrderedActions()
    }

    /// The ordered path runs when the flag is on and the transport takes conditional writes.
    func orderedPath() throws -> Bool {
        guard transport.isConditional else { return false }
        return try store.orderedActionsEnabled()
    }

    // MARK: Enqueue

    /// Seals the action under the next seq and stores it `queued` if that seq is still the next one; otherwise
    /// reseals under the new next seq (at most `sealAttempts` seals, then `busy`). Then asks for a flush without
    /// awaiting it: a refused flush never fails the enqueue, the row waits in the queue.
    func enqueueOrdered(
        kind: ActionKind,
        entityRecordName: String?,
        params: [String: JSONValue],
        deviceID: String,
        id: String = UUID().uuidString,
        alongside: (@Sendable (Database) throws -> Void)? = nil
    ) async throws -> String {
        guard let device = UUID(uuidString: deviceID) else { throw ActionOutboxError.notLinked }
        let action = ActionRequestPayload(
            id: id,
            kind: kind,
            entityID: Self.entityID(from: entityRecordName),
            params: params,
            createdAt: now(),
            deviceID: device.uuidString,
            hubID: hubID
        )
        for _ in 0..<Self.sealAttempts {
            let seq = try store.nextActionSeq()
            let sealed = try await transport.seal(try CloudRecordFactory.orderedRecord(
                for: action, actionSeq: seq, deviceID: device, modifiedAt: action.createdAt))
            let epoch = try Envelope.parse(sealed.payload).header.epoch
            if try store.insertOrderedAction(
                action, entityRecordName: entityRecordName, sealed: sealed, epoch: epoch, seq: seq, alongside: alongside) {
                requestFlush()
                return action.id
            }
        }
        throw ActionOutboxError.busy
    }

    // MARK: The chain

    /// Queues `body` behind every operation already on the chain.
    func onChain<T: Sendable>(_ body: @escaping @Sendable () async throws -> T) -> Task<T, Error> {
        let previous = chainTail
        let task = Task {
            await previous?.value
            return try await body()
        }
        chainTail = Task { _ = await task.result }
        return task
    }

    /// Returns once every operation on the chain has ended, including ones queued while it waited (a shutdown's
    /// last wait: no write runs after the transport stops).
    public func drain() async {
        while let tail = chainTail {
            await tail.value
            if chainTail == tail { return }
        }
    }

    /// One flush pass on the chain. A call while a flush is queued joins it; a call while one runs queues one more
    /// after it (or joins the one already queued), so at most one waits and every caller's rows are attempted.
    public func flush() async throws -> OutboxFlushReport {
        try await requestFlush().value
    }

    @discardableResult
    func requestFlush() -> Task<OutboxFlushReport, Error> {
        if let queuedFlush { return queuedFlush }
        let task = onChain { try await self.startQueuedFlush() }
        queuedFlush = task
        return task
    }

    private func startQueuedFlush() async throws -> OutboxFlushReport {
        // This is the queued flush starting: a request from now on queues the next one.
        queuedFlush = nil
        do {
            return try await reportedFlush()
        } catch {
            logger.error("outbox flush failed: \(String(describing: error), privacy: .public)")
            throw error
        }
    }

    // MARK: resend_from

    /// The hub asked for every action from `seq` on (sim rules 5–6), run on the chain after any flush in flight:
    /// `sent` rows at or above it go back to `queued` and are written again as new versions (never listed), then a
    /// flush. The ask is kept until it is answered (`closeAskedGap`), so a row refused for good on the way gets its
    /// `skip_to` too, after a kill as well: the hub asks once per gap.
    public func resendFrom(_ seq: UInt64) async throws {
        _ = try await onChain { try await self.performResend(from: seq) }.value
    }

    private func performResend(from seq: UInt64) async throws -> OutboxFlushReport {
        // Checked before anything moves: a lost skip would stall the order (the hub asks once per gap).
        guard let device = deviceID.flatMap(UUID.init(uuidString:)) else { throw ActionOutboxError.notLinked }
        guard let hub = hubID.flatMap(UUID.init(uuidString:)) else { throw ActionOutboxError.noHubID }
        try store.raiseResendFloor(seq)
        _ = try store.requeue(fromSeq: seq)
        // A rewrite is not a first save: the rows put back leave no timing, whatever the pass ends in.
        for row in try store.outboxRows([.queued]) where row.actionSeq >= seq {
            stampLatency { try self.store.latencyDrop(actionID: row.actionID) }
        }
        // Before the flush: a row of an older epoch that does not open is listed here, so the skip covers it.
        try await resealOlderEpochs(from: seq)
        return try await reportedFlush()
    }

    /// Answers the ask the store still holds once its first seq has no row left to send: `skip_to(first)`, where
    /// `first` is the lowest row at or above the ask still `queued` or `sent`, else the next seq, so nothing live is
    /// ever passed. Seqs below `first` are settled, Not delivered (each keeps its first reason) or gone (an `applied`
    /// echo or the owner's Dismiss): nothing to list (Ruling 1). A failure leaves the ask for the next pass: a locked
    /// keychain must not stop rows that are already sealed.
    private func closeAskedGap() async {
        do {
            guard let asked = try store.resendFloor() else { return }
            let first = try store.outboxRows([.queued, .sent]).first { $0.actionSeq >= asked }?.actionSeq
                ?? store.nextActionSeq()
            guard first > asked else { return }
            guard let device = deviceID.flatMap(UUID.init(uuidString:)) else { throw ActionOutboxError.notLinked }
            guard let hub = hubID.flatMap(UUID.init(uuidString:)) else { throw ActionOutboxError.noHubID }
            let control = ControlPayload.skipTo(first, deviceID: device, hubID: hub)
            let at = now()
            let sealed = try await transport.seal(try CloudRecordFactory.record(for: control, modifiedAt: at))
            try store.queueSkip(QueuedControl(
                id: control.id, kind: control.kind, wireName: sealed.recordName, envelope: sealed.payload, queuedAt: at))
        } catch {
            logger.error("skip_to not queued, next pass: \(String(describing: type(of: error)), privacy: .public)")
        }
    }

    /// Sim rule 14 (the hub asks again for what it can no longer open), after the requeue and before the skip is
    /// decided: every queued row from `seq` on that was
    /// sealed in an epoch below the current one is resealed under the current epoch, the same `action_seq` and wire
    /// name, a fresh envelope seq; the flush then overwrites its record under the version of its last write. Rows
    /// already in the current epoch keep their bytes. A row whose own envelope does not open is Not delivered.
    private func resealOlderEpochs(from seq: UInt64) async throws {
        let current = try transport.currentEpoch()
        for row in try store.outboxRows([.queued]) where row.actionSeq >= seq && row.epoch < current {
            guard let resealed = try await transport.reseal(
                ownEnvelope: row.envelope, wireName: row.wireName, modifiedAt: row.createdAt)
            else {
                logger.error(
                    "action \(row.actionSeq, privacy: .public) of epoch \(row.epoch, privacy: .public) does not open: not delivered")
                try store.markUndelivered(actionIDs: [row.actionID], reason: .refused, message: Self.refusedMessage)
                continue
            }
            let epoch = try Envelope.parse(resealed.payload).header.epoch
            if try !store.replaceOutboxEnvelope(actionID: row.actionID, envelope: resealed.payload, epoch: epoch) {
                logger.error("resealed action \(row.actionSeq, privacy: .public) is no longer queued: envelope not replaced")
            }
        }
    }

    // MARK: epoch_ack

    /// Confirms the phone's newest epoch to an ordered hub (sim rule 13): an `epoch_ack{epoch, next_kx}` queued once
    /// per raise, never for an epoch below one already acknowledged, in place of an unsent ack, then a flush.
    /// `nextKX` is the phone's offered ephemeral public key (relay client Phase 5; nil off the relay route), carried
    /// as base64url: the same epoch is due again with an offer it has not carried (`epochAckDue`). The ack is sealed
    /// like any phone record, under the newest epoch's key; the hub retains that epoch. A hub on today's path gets
    /// none. Returns whether an ack was queued.
    @discardableResult
    public func enqueueEpochAck(epoch: UInt32, nextKX: Data?) async throws -> Bool {
        let queued = try await onChain { try await self.queueEpochAck(epoch, nextKX: nextKX) }.value
        if queued { requestFlush() }
        return queued
    }

    /// A keybox dropped this phone's stored pair for its newest epoch (the hub cleared its offer): the offer the last
    /// ack carried is forgotten, so the next `enqueueEpochAck` sends it once more for the same epoch.
    public func offerAgain() async throws {
        try await onChain { try await self.forgetAckedOffer() }.value
    }

    private func forgetAckedOffer() throws {
        try store.clearEpochAckOffer()
    }

    private func queueEpochAck(_ epoch: UInt32, nextKX: Data?) async throws -> Bool {
        guard try orderedPath(), try store.epochAckDue(epoch, nextKX: nextKX) else { return false }
        guard let device = deviceID.flatMap(UUID.init(uuidString:)) else { throw ActionOutboxError.notLinked }
        guard let hub = hubID.flatMap(UUID.init(uuidString:)) else { throw ActionOutboxError.noHubID }
        let control = ControlPayload(
            id: UUID().uuidString, kind: .epochAck, deviceID: device.uuidString, hubID: hub.uuidString, epoch: epoch,
            nextKX: nextKX.map(WireBytes.base64URL))
        let at = now()
        let sealed = try await transport.seal(try CloudRecordFactory.record(for: control, modifiedAt: at))
        let queued = try store.queueEpochAck(
            QueuedControl(id: control.id, kind: control.kind, wireName: sealed.recordName, envelope: sealed.payload, queuedAt: at),
            epoch: epoch, nextKX: nextKX)
        if queued {
            logger.notice("epoch_ack for epoch \(epoch, privacy: .public) queued, offer: \(nextKX != nil, privacy: .public)")
        }
        return queued
    }

    // MARK: A record dropped in a gone epoch (relay client Phase 5)

    /// The feed dropped a hub record sealed in an epoch whose keys this phone will never hold (an echo, a
    /// `resend_from`, a control): every ordered action without a final echo (`queued` or `sent`) is queued again, in
    /// order, on the chain after any flush in flight, then a flush. Each goes out as a new version of its record
    /// (sim rule 3); the hub applies a missing seq and answers the rest as repeats (rule 4), so a lost echo or a lost
    /// `resend_from` is recovered with no hub write. The feed calls it once per batch. Legacy rows are not touched.
    /// Returns how many rows are queued.
    @discardableResult
    public func requeueUnechoedAfterDrop() async throws -> Int {
        let count = try await onChain { try await self.requeueUnechoed() }.value
        if count > 0 {
            logger.notice("\(count, privacy: .public) unechoed actions queued again after a dropped record")
            requestFlush()
        }
        return count
    }

    private func requeueUnechoed() throws -> Int {
        guard try orderedPath() else { return 0 }
        let rows = try store.outboxRows([.queued, .sent])
        guard let first = rows.first?.actionSeq else { return 0 }
        // A rewrite is not a first save: the rows put back leave no timing.
        for row in rows { stampLatency { try self.store.latencyDrop(actionID: row.actionID) } }
        _ = try store.requeue(fromSeq: first)
        return rows.count
    }

    // MARK: transport_switch (relay client Phase 3b Task 19)

    /// Asks the ordered hub to move to `target`: a `transport_switch{target}` control queued behind the others, then
    /// a flush. Returns the control id (`id`, minted by the caller so it can name the request before it leaves), which
    /// the caller writes into the other transport's mailbox too (rule 9's initiator write); an id already queued is a
    /// no-op. A hub on today's path reads no controls: `ActionOutboxError.legacyPath`, nothing queued.
    @discardableResult
    public func enqueueSwitchRequest(
        target: TransportKind, id: String = UUID().uuidString, reason: String? = nil
    ) async throws -> String {
        let id = try await onChain { try await self.queueSwitchRequest(target, id: id, reason: reason) }.value
        requestFlush()
        return id
    }

    private func queueSwitchRequest(_ target: TransportKind, id: String, reason: String?) async throws -> String {
        guard try orderedPath() else { throw ActionOutboxError.legacyPath }
        let control = try switchRequest(target: target, id: id, reason: reason)
        let at = now()
        let sealed = try await transport.seal(try CloudRecordFactory.record(for: control, modifiedAt: at))
        try store.enqueueControl(QueuedControl(
            id: control.id, kind: control.kind, wireName: sealed.recordName, envelope: sealed.payload, queuedAt: at))
        logger.notice("transport_switch to \(target.rawValue, privacy: .public) queued")
        return control.id
    }

    /// The `transport_switch{target}` control with id `id`, for this phone and hub.
    /// `reason` (the hub's own word for a move that spares its other phones) is absent on the wire when nil.
    public func switchRequest(target: TransportKind, id: String, reason: String? = nil) throws -> ControlPayload {
        guard let device = deviceID.flatMap(UUID.init(uuidString:)) else { throw ActionOutboxError.notLinked }
        guard let hub = hubID.flatMap(UUID.init(uuidString:)) else { throw ActionOutboxError.noHubID }
        return ControlPayload(
            id: id, kind: .transportSwitch, deviceID: device.uuidString, hubID: hub.uuidString, target: target.rawValue,
            reason: reason)
    }

    /// Takes the queued control `id` out of the queue (a request the owner's side gave up on); one already written is
    /// not touched. No-op for an id not queued.
    public func withdrawControl(id: String) async throws {
        try await onChain { try await self.dropControl(id) }.value
    }

    private func dropControl(_ id: String) throws {
        try store.controlWritten(id: id)
    }

    // MARK: A transport switch (relay client Phase 3)

    /// The hub moved to another transport: once the operation in flight on the chain ends, this outbox writes
    /// nothing more (every later pass returns an empty report), so no action reaches the transport the hub left.
    /// The session on the new transport flushes the same rows. A held outbox belongs to a session that is being
    /// replaced; `releaseFlushes()` undoes the hold only when the move fails before anything moved.
    public func holdFlushes() async {
        _ = try? await onChain { await self.setFlushesHeld() }.value
    }

    private func setFlushesHeld() {
        flushesHeld = true
    }

    /// Undoes `holdFlushes()` when the move it was for did not happen (its route could not be written): the session
    /// goes on on its route, and this outbox writes there again, after the operation in flight on the chain.
    public func releaseFlushes() async {
        _ = try? await onChain { await self.clearFlushesHeld() }.value
    }

    private func clearFlushesHeld() {
        flushesHeld = false
    }

    /// Lifts the hold this outbox started with (`heldUntilListed`) once its owed actions were listed, after the operation
    /// in flight on the chain. A `holdFlushes()` hold stays.
    public func releaseListedHold() async {
        _ = try? await onChain { await self.clearHeldUntilListed() }.value
    }

    private func clearHeldUntilListed() {
        heldUntilListed = false
    }

    /// Starts the hold `releaseListedHold()` lifts, for an outbox whose actions became owed a listing after it was made.
    public func holdUntilListed() async {
        _ = try? await onChain { await self.setHeldUntilListed() }.value
    }

    private func setHeldUntilListed() {
        heldUntilListed = true
    }

    /// Rule 13: every ordered action without a final echo (`queued` or `sent`) is `queued` again with no known
    /// version, on the chain after any flush in flight: the next flush, on the session of `onNewTransport`, writes
    /// the same envelope bytes, in order, with `.absent` (a resend: never resealed). Legacy rows are not touched.
    /// Returns how many rows it put back.
    @discardableResult
    public func resendUnechoed(onNewTransport transport: TransportKind) async throws -> Int {
        let count = try await onChain { try await self.requeueForNewTransport() }.value
        logger.notice("\(count, privacy: .public) unechoed actions queued again for \(transport.rawValue, privacy: .public)")
        return count
    }

    /// R32: every ordered action without a final echo (`queued` or `sent`) is listed as Not delivered with `reason`,
    /// on the chain after any flush in flight; with `below`, only those whose `action_seq` is lower (the ones queued
    /// before a cutoff). Legacy rows are not touched. Returns how many rows it listed.
    @discardableResult
    public func listUnechoedAsUndelivered(reason: UndeliveredReason, below: UInt64? = nil) async throws -> Int {
        try await onChain { try await self.listUnechoed(reason: reason, below: below) }.value
    }

    private func requeueForNewTransport() throws -> Int {
        for row in try store.outboxRows([.queued, .sent]) {
            stampLatency { try self.store.latencyDrop(actionID: row.actionID) }
        }
        return try store.requeueForNewTransport()
    }

    private func listUnechoed(reason: UndeliveredReason, below: UInt64?) throws -> Int {
        let rows = try store.outboxRows([.queued, .sent])
        let ids = rows.filter { row in below.map { row.actionSeq < $0 } ?? true }.map(\.actionID)
        for id in ids { stampLatency { try self.store.latencyDrop(actionID: id) } }
        try store.markUndelivered(actionIDs: ids, reason: reason, message: Self.message(for: reason))
        return ids.count
    }

    static func message(for reason: UndeliveredReason) -> String {
        switch reason {
        case .refused: refusedMessage
        case .noAnswer: noAnswerMessage
        case .hubOnRelay: hubOnRelayMessage
        }
    }

    // MARK: Retry and Dismiss All

    /// A new action with the failed row's kind, entity and params at the end of the queue (new id, now, next seq,
    /// current epoch), then the old row's Dismiss. Only a failed row (settled, Not delivered, or a legacy failed
    /// row) can be retried. A locked keychain throws before anything changes. nil: a Retry of this row is already
    /// running (pressed on another screen), so this one does nothing. A `watchman_start` whose session may run is refused
    /// (#3675): a Retry would start a second one. It is checked again as the new row goes in, for an answer that landed
    /// while it was sealed; then nothing goes in and the old row stays.
    public func retry(id: String) async throws -> String? {
        guard retrying.insert(id).inserted else { return nil }
        defer { retrying.remove(id) }
        await retryClaimedHook?()
        guard let old = try store.pendingActions().first(where: { $0.id == id }), old.state == .failed else {
            throw ActionOutboxError.notRetryable
        }
        guard !Self.mayHaveStartedWatchman(old) else { throw ActionOutboxError.notRetryable }
        var recheck: (@Sendable (Database) throws -> Void)?
        if old.action.kind == .watchmanStart {
            recheck = { [store] db in
                // Gone: applied meanwhile, or dismissed on another screen.
                guard let row = try store.pendingActions(from: db).first(where: { $0.id == id }),
                      !Self.mayHaveStartedWatchman(row) else { throw ActionOutboxError.notRetryable }
            }
        }
        let newID = try await enqueue(
            kind: old.action.kind, entityRecordName: old.entityRecordName, params: old.action.params, alongside: recheck)
        try store.dismissAction(id: id)
        return newID
    }

    /// A failed `watchman_start` whose session runs or may run: it named one, the hub lost track of it, or the hub took
    /// it and gave no final answer. One the hub finally refused without a session started nothing.
    private static func mayHaveStartedWatchman(_ row: PendingAction) -> Bool {
        guard row.action.kind == .watchmanStart else { return false }
        return row.result?["session_id"] != nil || row.reason == .outcomeUnknown || (row.hubAnswered && row.isGivenUp)
    }

    /// Dismiss All on the Not delivered list; returns how many rows went. A later `resend_from` skips their seqs.
    public func dismissAllUndelivered() throws -> Int {
        try store.dismissAllUndelivered()
    }

    // MARK: Echoes

    /// An ordered echo: any echo moves a `queued` row to `sent`; `held` without a reason changes no overlay (the row
    /// stays pending: "ahead of a gap", Ruling 4, or work running past the hub's deadline whose own echo follows,
    /// #2572) beyond `answeredAt`, which every `received` or `held` stamps in the same write (#2583); `held` with a
    /// reason and `received` are recorded as on the legacy path; a `held` echo's `result` is kept on the row (#3675);
    /// `applied` removes the row in any delivery state (observer fired); `failed`, `expired` and `cancelled` mark
    /// it failed and `settled`, which also takes a Not delivered row off the list. Returns whether it was final.
    @discardableResult
    func applyOrderedEcho(_ action: ActionRequestPayload) throws -> Bool {
        guard action.status != .pending else { return false }
        if action.status.isFinal, let seq = action.actionSeq { try store.closeResendFloor(atOrBelow: seq) }
        // Only a `queued` row moves to `sent`; the echo carries no version of the phone's write, so none is kept.
        switch action.status {
        case .pending:
            return false
        case .received, .held:
            try store.markAnswered(
                actionID: action.id, status: action.status, reason: action.reason,
                result: action.status == .held ? action.result : nil, at: now())
            return false
        case .applied:
            try store.markSent(actionID: action.id, recordSeq: nil, at: now())
            if try store.removeAppliedAction(id: action.id) {
                appliedObserver?(action)
            }
            stampLatency { try self.store.latencyAnswered(actionID: action.id, applied: true, at: self.now()) }
            return true
        case .failed, .expired, .cancelled:
            try store.markSent(actionID: action.id, recordSeq: nil, at: now())
            try store.settleFailedAction(
                id: action.id, errorMessage: action.errorMessage ?? Self.noMessageFallback, reason: action.reason,
                result: action.result)
            stampLatency { try self.store.latencyAnswered(actionID: action.id, applied: false, at: self.now()) }
            return true
        }
    }

    /// The hub's echo of this row (an `action` frame with the row's id and seq, any status but `pending`), or nil.
    private func hubEcho(_ opened: CloudRecord, of row: OutboxRow) -> ActionRequestPayload? {
        guard opened.kind == RelayRecordKind.action.rawValue,
              let echo = try? RelayCoder.makeDecoder().decode(ActionRequestPayload.self, from: opened.payload),
              echo.id == row.actionID, echo.actionSeq == row.actionSeq, echo.status != .pending
        else { return nil }
        return echo
    }

    // MARK: The flush pass

    /// One pass, then its report to the observer.
    private func reportedFlush() async throws -> OutboxFlushReport {
        let report = try await performFlush()
        flushReportObserver?(report)
        return report
    }

    /// One pass (sim rules 1, 3, 7a): queued controls in order, then queued actions by seq, one record per call.
    /// The first non-permanent refusal stops the pass. A permanent refusal never does: the control stays queued for
    /// the next pass, the action is listed as Not delivered, and the records after it go on. A row listed in a gap the
    /// hub asked for gets its `skip_to` in the same pass.
    func performFlush() async throws -> OutboxFlushReport {
        var report = OutboxFlushReport()
        guard transport.isConditional, !flushesHeld, !heldUntilListed else { return report }
        await closeAskedGap()
        guard try await writeQueuedControls(&report) else { return report }
        for row in try store.outboxRows([.queued]) {
            switch try await deliver(row) {
            case .written:
                report.written += 1
            case .undelivered:
                report.undelivered += 1
            case .left:
                break
            case .stopped(let refusal):
                report.stoppedOn = refusal
                return report
            }
        }
        if report.undelivered > 0 {
            await closeAskedGap()
            _ = try await writeQueuedControls(&report)
        }
        return report
    }

    /// Writes the queued controls in order; false when a non-permanent refusal stopped the pass.
    private func writeQueuedControls(_ report: inout OutboxFlushReport) async throws -> Bool {
        for control in try store.queuedControls() {
            if case .hostedRelay = route, now().timeIntervalSince(control.queuedAt) >= Self.hostedRelayControlTTL {
                // The relay would have purged any copy by now. On CloudKit there is no such TTL and a control is
                // never dropped. A `skip_to` dropped here is the hub's to ask for again (`ResendAskAgainAfter`).
                try store.controlWritten(id: control.id)
                logger.error(
                    "control \(control.id, privacy: .public) (\(control.kind.rawValue, privacy: .public)) unwritten for 14 days, dropped")
                continue
            }
            let record = CloudRecord(
                recordName: control.wireName, zone: .relay, kind: WireKind.envelope, modifiedAt: control.queuedAt,
                payload: control.envelope)
            switch try await saveOne(record, expect: .absent) {
            case .saved, .conflict:
                // A conflict is the control itself: it sits under its unique `c-<uuid>` name already.
                try store.controlWritten(id: control.id)
                report.written += 1
            case .refused(let refusal) where refusal.isPermanent:
                logger.warning("control \(control.id, privacy: .public) refused for good, kept for the next pass")
            case .refused(let refusal):
                report.stoppedOn = refusal
                return false
            }
        }
        return true
    }

    private enum Delivered {
        case written
        case undelivered
        /// Left for the next pass, the feed, the next `resend_from` or the 24 h rule.
        case left
        case stopped(TransportRefusal)
    }

    /// Writes one queued row with `.seq(record_seq)`, or `.absent` when no version is known. A row `resend_from`
    /// put back is a resend: the same envelope must land as a new version, so the hub's `changes` lists it again;
    /// when its conflict holds our own bytes at another version or a non-final echo, it is overwritten once under
    /// that version, whatever `record_seq` held. At most two writes per row (Task 6 point 2): the second one's
    /// conflict is read, never written over.
    private func deliver(_ row: OutboxRow) async throws -> Delivered {
        let record = CloudRecord(
            recordName: row.wireName, zone: .relay, kind: WireKind.envelope, modifiedAt: row.createdAt,
            payload: row.envelope)
        // A queued row with a `sent_at` was written before and put back by `requeue` (nothing else moves a row
        // back to `queued`): the requeue is what makes it a resend, not whether a version is known.
        let isResend = row.sentAt != nil
        var expect: WriteExpectation = row.recordSeq.map { .seq($0) } ?? .absent
        var rewritingEcho = false
        for attempt in 0..<2 {
            let canWriteAgain = attempt == 0
            let started = now()
            switch try await saveOne(record, expect: expect) {
            case .saved(let version):
                try written(row, version: version, rewritingEcho: rewritingEcho)
                stampWritten(row, isResend: isResend, at: started)
                return .written
            case .refused(.permanent(let code)) where code == Self.goneCode && canWriteAgain && expect != .absent:
                // The record is gone (the hub or hygiene deleted it, the TTL purged it): written again as new.
                expect = .absent
            case .refused(let refusal) where refusal.isPermanent:
                // This record alone: the hub's gap rule asks for it and `closeAskedGap` skips it.
                stampLatency { try self.store.latencyDrop(actionID: row.actionID) }
                try store.markUndelivered(actionIDs: [row.actionID], reason: .refused, message: Self.refusedMessage)
                return .undelivered
            case .refused(let refusal):
                return .stopped(refusal)
            case .conflict(let current):
                if current.payload == row.envelope {
                    if isResend, canWriteAgain, let version = current.recordSeq {
                        // Our own bytes at another version: a resend writes them again as a new one.
                        expect = .seq(version)
                        continue
                    }
                    // Our own bytes are there: written (CloudKit's reply was lost, say).
                    try written(row, version: current.recordSeq, rewritingEcho: rewritingEcho)
                    return .written
                }
                // Cannot tell what is there (rolled back, garbage, not a RelayZone record): never written over.
                let read = try await readConflict(current)
                guard read.overwritable else { return .left }
                if let opened = read.opened, let echo = hubEcho(opened, of: row) {
                    if echo.status.isFinal {
                        if !rewritingEcho { try store.markSent(actionID: row.actionID, recordSeq: current.recordSeq, at: now()) }
                        try applyOrderedEcho(echo)
                        return .written
                    }
                    // A non-final echo (`held`, `received`) never settles the row.
                    if isResend, canWriteAgain, let version = current.recordSeq {
                        // A resend overwrites it once with the action (a hub that lost its held rows reads it again).
                        try applyOrderedEcho(echo)
                        expect = .seq(version)
                        rewritingEcho = true
                        continue
                    }
                    // Sent at the echo's version first, so the next resend rewrites the echo under it.
                    if !rewritingEcho { try store.markSent(actionID: row.actionID, recordSeq: current.recordSeq, at: now()) }
                    try applyOrderedEcho(echo)
                    return .left
                }
                // Anything else (our own earlier copy, an older version): one overwrite of the same bytes.
                guard canWriteAgain, let version = current.recordSeq else { return .left }
                expect = .seq(version)
            }
        }
        return .left
    }

    /// A conflict's current record, opened when it opens; `overwritable` when it opened, or when it is the hub's or
    /// this phone's own older copy in an epoch this phone will never hold (relay client Phase 5: nothing can read it
    /// again, so it is written over as sim rule 3 writes over anything else; the hub answers the action as a repeat).
    private func readConflict(_ current: CloudRecord) async throws -> (opened: CloudRecord?, overwritable: Bool) {
        if let opened = try await transport.openConflict(current) { return (opened, true) }
        return (nil, try await transport.isRecordInGoneEpoch(current))
    }

    /// The row's write landed (or its own bytes were found) at `version`.
    private func written(_ row: OutboxRow, version: UInt64?, rewritingEcho: Bool) throws {
        if rewritingEcho, let version {
            try store.markRewritten(actionID: row.actionID, recordSeq: version, at: now())
        } else {
            try store.markSent(actionID: row.actionID, recordSeq: version, at: now())
        }
    }

    // MARK: Timing stamps (relay client Phase 4)

    /// The save that landed started at `started`. A rewrite (`resend_from`, a new transport) is not a first save:
    /// its row is dropped, and the legacy path never gets here.
    private func stampWritten(_ row: OutboxRow, isResend: Bool, at started: Date) {
        let transport: TransportKind
        switch route {
        case .cloudKit: transport = .cloudKit
        case .hostedRelay: transport = .relay
        }
        stampLatency {
            if isResend {
                try self.store.latencyDrop(actionID: row.actionID)
            } else if let kind = try self.store.actionKindForLatency(id: row.actionID) {
                try self.store.latencyWritten(actionID: row.actionID, kind: kind, transport: transport, at: started)
            }
        }
    }

    /// A failed stamp logs its error type and never fails the action: the timing sits outside the action's path.
    func stampLatency(_ body: () throws -> Void) {
        do {
            try body()
        } catch {
            logger.error("latency stamp failed: \(String(describing: type(of: error)), privacy: .public)")
        }
    }

    private func saveOne(_ record: CloudRecord, expect: WriteExpectation) async throws -> SaveOutcome {
        let outcomes = try await transport.saveSealed([ConditionalSave(record: record, expect: expect)])
        // One item, one outcome (`ConditionalTransport`); a short answer is a transport fault worth a retry.
        return outcomes.first ?? .refused(.transient(code: "noOutcome"))
    }

    // MARK: 24 h without an answer (Ruling 5)

    /// Every ordered row `queued` or `sent` since before `cutoff` (by its first write's `sent_at`, else `created_at`) is withdrawn and
    /// listed as Not delivered with `reason` (the 24 h sweep's `no_answer`). A never-written row is listed at once; a
    /// written one first has its own record deleted under the version it wrote, so a later Retry cannot apply the
    /// action twice. An echo met on the way is applied instead (not listed); a refusal leaves the row for the next
    /// sweep or event. One exception, in the 24 h sweep only: a `watchman_start` the hub answered without a final echo is
    /// listed too, its record left alone (#3675): its session may run, and the owner has to be told. One known to be
    /// answered is not withdrawn at all: its version may be the echo's, and the delete would take the echo away.
    func withdrawUnanswered(before cutoff: Date, reason: UndeliveredReason = .noAnswer) async throws -> [String] {
        var listed: [String] = []
        for row in try store.outboxRows([.queued, .sent]) where (row.sentAt ?? row.createdAt) < cutoff {
            var isListed = try reason == .noAnswer && isAnsweredWatchmanStart(row.actionID)
            if !isListed {
                let withdrawn = try await withdraw(row)
                isListed = try withdrawn || (reason == .noAnswer && isAnsweredWatchmanStart(row.actionID))
            }
            guard isListed else { continue }
            try store.markUndelivered(actionIDs: [row.actionID], reason: reason, message: Self.message(for: reason))
            listed.append(row.actionID)
        }
        return listed
    }

    /// The row as it is now: a start still without a final echo that the hub has.
    private func isAnsweredWatchmanStart(_ id: String) throws -> Bool {
        try store.pendingActions().contains {
            $0.id == id && $0.action.kind == .watchmanStart && $0.state == .pending && $0.hubAnswered
        }
    }

    /// Relay client Phase 5: the relay refused this phone (a lapse with no other route, its Mac gone from its
    /// slots): every unechoed ordered row is withdrawn now and listed with `refused`, on the chain after any flush
    /// in flight (`withdrawUnanswered`). Returns the listed ids. A conditional transport only (the relay route).
    @discardableResult
    public func withdrawUnechoed() async throws -> [String] {
        try await onChain {
            guard self.transport.isConditional else { return [] }
            return try await self.withdrawUnanswered(before: .distantFuture, reason: .refused)
        }.value
    }

    /// Takes back one ordered action that has no answer yet, on the chain after any flush in flight: a row never
    /// written goes at once; a written one only when its own record can still be deleted under the version this
    /// phone wrote (the 24 h sweep's rule, so a late apply is impossible). A chat send that waited too long uses it
    /// before it gives the owner's text back (iPhone chat spec §6.3, CHAT-01).
    public func withdraw(actionID: String) async throws -> OutboxWithdrawal {
        try await onChain {
            guard let row = try self.store.outboxRows([.queued, .sent]).first(where: { $0.actionID == actionID }) else {
                return .notWaiting
            }
            guard self.transport.isConditional || (row.delivery == .queued && row.recordSeq == nil) else { return .onItsWay }
            guard try await self.withdraw(row) else { return .onItsWay }
            try self.store.markUndelivered(actionIDs: [actionID], reason: .refused, message: Self.message(for: .refused))
            _ = try self.store.dismissAction(id: actionID)
            return .withdrawn
        }.value
    }

    /// true once the row's record is gone (or was never written).
    private func withdraw(_ row: OutboxRow) async throws -> Bool {
        if row.delivery == .queued && row.recordSeq == nil { return true }
        // A sent row with no known version (its conflict's record carried none) goes by the first-write rules.
        var expect: WriteExpectation = row.recordSeq.map { .seq($0) } ?? .absent
        for attempt in 0..<2 {
            let outcomes = try await transport.deleteSealed([
                ConditionalDelete(recordName: row.wireName, zone: .relay, expect: expect)
            ])
            switch outcomes.first ?? .refused(.transient(code: "noOutcome")) {
            case .deleted:
                return true
            case .refused(let refusal):
                logger.notice(
                    "withdrawal of action \(row.actionSeq, privacy: .public) refused (\(String(describing: refusal), privacy: .public)), next sweep")
                return false
            case .conflict(let current):
                if attempt == 0, current.payload == row.envelope, let version = current.recordSeq {
                    expect = .seq(version)
                    continue
                }
                if let opened = try await transport.openConflict(current), let echo = hubEcho(opened, of: row) {
                    try applyOrderedEcho(echo)
                }
                return false
            }
        }
        return false
    }
}

/// What withdrawing one action came to (`ActionOutbox.withdraw(actionID:)`).
public enum OutboxWithdrawal: Equatable, Sendable {
    /// Its record is gone (or was never written): the hub can never apply it. Its overlay row is removed.
    case withdrawn
    /// The hub may have it (an echo moved its record, the delete was refused, or the route cannot delete under a
    /// version): it stays, and its echo settles it.
    case onItsWay
    /// No ordered row of that id is waiting (settled already, or a legacy row).
    case notWaiting
}

extension ActionStatus {
    /// The hub's last word on an action: only such an echo settles an ordered row.
    var isFinal: Bool {
        switch self {
        case .applied, .failed, .expired, .cancelled: return true
        case .pending, .received, .held: return false
        }
    }
}
