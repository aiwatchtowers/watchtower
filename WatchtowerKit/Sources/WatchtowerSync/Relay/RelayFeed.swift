import Foundation
import os

/// What the phone can say about the Mac from the DataZone heartbeat.
public enum DesktopReachability: Equatable, Sendable {
    /// The heartbeat is under `RelayFeed.heartbeatStaleAfter` old.
    case reachable
    /// No heartbeat, an old one, or one that does not read.
    case unreachable
    /// The heartbeat is sealed and cannot be opened now: the keychain is
    /// locked, or the keys for its epoch have not arrived. Never "offline".
    case keysUnavailable
}

/// The phone's SINGLE relay consumer (Plan 4 decision 3): owns the persisted
/// relay-zone change token (`replica_meta`, key `relay_change_token`) and
/// fans records out in-process —
/// - `action` echoes → `ActionOutbox.applyEcho` (own still-`pending`
///   enqueues reflecting back are skipped),
/// - `recording_upload` echoes → the `RecordingUploadAcking` seam, `chat_attachment` echoes → `ChatAttachmentAcking`,
/// - hub `control` records (relay client Phase 1) → `resend_from` to
///   `ActionOutbox.resendFrom`, `transport_switch_rejected` to the rejection
///   handler (relay client Phase 3b: the session's upgrade to the relay; with
///   none set it is only logged); both read once (`handled_controls`) and
///   deleted, a rejection only once its handler returned true (else it stays
///   and is handed again at every later cycle, as a transport control). `transport_switched` and
///   `hub_on_relay` go to the transport handler (relay client Phase 3, which
///   ends Phase 1 Ruling 9): marked handled and deleted only once it returns
///   true, else left in the mailbox and handed again at every later cycle
///   of this feed (in memory: after a relaunch the hub's transport marker
///   leads instead); with no handler set they stay too. Unknown kinds stay in the mailbox. One naming
///   another phone or hub is dropped and deleted; the phone's own controls
///   reflecting back are left for the hub. Controls are read whatever path the
///   actions take (ordered or legacy, contract point 6a),
/// - `heartbeat` (the hub's copy, sealed hub → phone, #2771) → its stamp to
///   `ReplicaStore.noteMailboxHeartbeat`; never deleted (the hub upserts it),
/// - `device` → ignored (the phone's own link record; the Mac consumes it),
/// - unknown kinds → logged once per kind and ignored.
///
/// Nothing else on the phone may call `changes(in: .relay, …)` — a second
/// consumer would need its own token and would race this one's routing (the
/// Plan 2 Task 6 lesson). The mailbox on the hub's other transport is read
/// through this feed too (relay client Phase 3 Task 12): `readControls(over:)`
/// during a relay outage (sim rule 12) and `drainMailbox(over:)` after a switch
/// (sim rule 15), each a full read of that transport with no token, sharing
/// this feed's read-once control ledger.
///
/// Token discipline: the token is persisted at batch END, so a mid-batch
/// throw replays the batch next cycle (all routing is idempotent), while an
/// undecodable payload never wedges the feed — it is logged, skipped, and
/// left behind by the advancing token.
///
/// Deletes (Rulings 8/9): a final ordered echo and a read hub control are
/// deleted under the version read, in one `deleteSealed` call after the token
/// is stored. Best effort: one try per read, the outcome logged by class, and
/// a delete never fails the cycle; the hub's hygiene and the relay TTL are the
/// fallbacks.
///
/// Buffer retention: once the token advances, the consumed relay events are
/// compacted through `SecureTransport`'s `CompactingTransport` conformance
/// (best-effort, logged) — without it every hub echo would stay in the
/// phone's transport store forever.
///
/// Mobile E2E: the feed reads through `SecureTransport`, which opens the
/// hub's h2p echoes (and the phone's own p2h records) and drops anything
/// else before routing. A locked keychain makes `changes` throw
/// `SecureTransportError.keysUnavailable`: the cycle fails with the token
/// untouched, so the same batch replays after unlock (Review Focus 1). An
/// older version of an echo already seen is dropped by the rollback guard.
///
/// Weekly key rotation (relay client Phase 5, "The phone's rule for a relay
/// key"): a record in an epoch above the phone's newest (`epochKeysPending`)
/// is waited for as a lock is (the cycle throws `keysUnavailable`, the token
/// stays), for at most `SecureTransport.keyboxWaitCap` from the first sighting
/// (`relay_wait_since`); then the feed parks: no fetch until
/// `resumeIfParked()` (a merge, a foreground) or a new feed (a launch), and
/// `relay_feed_parked_since` tells Now. Nothing is skipped: every record is read
/// in order once the keys come. While `SecureTransport.waitsForKeybox` is false
/// (no key source) it stops at once, with no mark. A batch read with no pending
/// record ends the wait and the mark; a resume alone keeps the mark. Hours the
/// keychain stays locked count toward the cap, as the plan's hour from the first
/// sighting does (F26: a phone locked between uses still parks and Now says so). A hub record in an epoch the phone will
/// never hold is dropped (`epochGone`) and, once per batch, every unechoed
/// action is queued again (`requeueUnechoedAfterDrop`), so a lost echo or a
/// lost `resend_from` is recovered.
public actor RelayFeed {
    /// The desktop refreshes its heartbeat every 15 min; the phone shows the
    /// Mac online while the heartbeat is UNDER 35 min (2100 s) old — one
    /// missed write still reads online (mobile POC spec §3, board #724
    /// owner decision Q2; was 300 s / 720 s).
    public static let heartbeatStaleAfter: Duration = .seconds(35 * 60)

    private let transport: SecureTransport
    private let store: ReplicaStore
    private let outbox: ActionOutbox
    /// `RecordingUploader` in the app (wired by AppEnvironment); nil in
    /// environments without phone recording. Missing-uploader echoes are
    /// harmless to skip: the ledger row simply
    /// stays `uploading` until a build with the uploader wired polls again
    /// (hub echoes are re-read from scratch only via token reset) — so the
    /// uploader must ship wired wherever the Record UI ships.
    private let uploads: (any RecordingUploadAcking)?
    /// Receives `chat_attachment` echoes (`applied` / `failed`); nil drops them with a log line.
    private let chatUploads: (any ChatAttachmentAcking)?
    /// Receives `workbench_upload` echoes (`applied` / `failed`); nil drops them with a log line.
    private let workbenchUploads: (any WorkbenchUploadAcking)?
    /// Wraps CloudKitTransport.pull() at composition time; nil in tests
    /// (InMemoryCloudTransport has no engine to nudge).
    private let pull: (@Sendable () async throws -> Void)?
    /// Fired (fire-and-forget, once per batch) after routing at least one
    /// `applied` echo AND persisting the token. AppEnvironment wires it to
    /// `hydrator.hydrateOnce()` (Task 6) so the authoritative slice change
    /// lands right as the optimistic overlay disappears — collapsing the
    /// flicker window. Because it is detached, a slow or hung hook can never
    /// delay `pollOnce`'s return or the next cycle. The fire-and-forget Task
    /// is untracked: `stop()` does not cancel it and it may outlive the feed
    /// — harmless for the hydrate-nudge purpose (a spurious re-hydration is
    /// an idempotent no-op).
    private let onActionApplied: (@Sendable () async -> Void)?
    /// Called for each well-formed `hub_on_relay` control this phone reads (relay client Phase 3 Task 10: an
    /// iCloud link to a Mac on Relay ends on a phone that cannot use Relay). The control stays in the mailbox.
    private let onHubOnRelay: (@Sendable () async -> Void)?
    /// Decides a `transport_switched` or `hub_on_relay` control (the session's transport follower); true = handled.
    private var transportHandler: (@Sendable (ControlPayload) async -> Bool)?
    /// Decides a `transport_switch_rejected` (the session's upgrade to the relay); true = handled. With none set, a
    /// rejection is read, logged and deleted (no switch was asked).
    private var rejectionHandler: (@Sendable (ControlPayload) async -> Bool)?
    /// Transport controls and rejections a handler has not decided yet, by control id, with their record: handed
    /// again each cycle.
    private var undecided: [String: (control: ControlPayload, record: CloudRecord)] = [:]
    /// When a hub control is marked handled (its id is kept 15 days).
    private let now: @Sendable () -> Date
    private var loopTask: Task<Void, Never>?
    /// The currently-running cycle, if any. Concurrent `pollOnce` callers
    /// await this instead of starting their own — see `pollOnce`.
    private var inFlight: Task<Int, Error>?
    /// Told when a caller joins the running cycle instead of starting one; tests replace it.
    private var onJoin: @Sendable () -> Void = {}
    /// Told when `pollFresh` waits out the running cycle instead of joining it; tests replace it.
    private var onWaitOut: @Sendable () -> Void = {}
    /// No fetch until `resumeIfParked()`: the feed waited its cap for a keybox, or has no key source (relay client
    /// Phase 5). In memory only, so a launch reads again.
    private var parked = false
    /// Counts `resumeIfParked()` calls: a cycle parks only when none came while it read, so a merge's resume is never
    /// undone by a read that started before the keys were there.
    private var resumes = 0
    /// Unknown record kinds already warned about — log once per kind per feed
    /// instance (a newer desktop may ship kinds this build does not know).
    private(set) var loggedUnknownKinds: Set<String> = []
    /// Hub control kinds left in the mailbox, logged once per kind per feed instance (Ruling 9).
    private(set) var loggedControlKinds: Set<String> = []
    private let logger = Logger(subsystem: "WatchtowerKit", category: "RelayFeed")
    private static let staticLogger = Logger(subsystem: "WatchtowerKit", category: "RelayFeed")

    public init(
        transport: SecureTransport,
        store: ReplicaStore,
        outbox: ActionOutbox,
        uploads: (any RecordingUploadAcking)? = nil,
        chatUploads: (any ChatAttachmentAcking)? = nil,
        workbenchUploads: (any WorkbenchUploadAcking)? = nil,
        pull: (@Sendable () async throws -> Void)? = nil,
        onActionApplied: (@Sendable () async -> Void)? = nil,
        onHubOnRelay: (@Sendable () async -> Void)? = nil,
        now: @escaping @Sendable () -> Date = { Date() }
    ) {
        self.transport = transport
        self.store = store
        self.outbox = outbox
        self.uploads = uploads
        self.chatUploads = chatUploads
        self.workbenchUploads = workbenchUploads
        self.pull = pull
        self.onActionApplied = onActionApplied
        self.onHubOnRelay = onHubOnRelay
        self.now = now
    }

    /// Sets (or clears) the transport handler: the session's `TransportFollower`.
    public func setTransportHandler(_ handler: (@Sendable (ControlPayload) async -> Bool)?) {
        transportHandler = handler
    }

    /// Sets (or clears) the rejection handler: the session's upgrade to the relay (relay client Phase 3b Task 19).
    public func setRejectionHandler(_ handler: (@Sendable (ControlPayload) async -> Bool)?) {
        rejectionHandler = handler
    }

    // MARK: - One cycle

    func observeJoins(_ onJoin: @escaping @Sendable () -> Void) { self.onJoin = onJoin }
    func observeWaitOuts(_ onWaitOut: @escaping @Sendable () -> Void) { self.onWaitOut = onWaitOut }

    /// One relay cycle: optional engine pull, read relay-zone changes since
    /// the persisted relay token, route every record, persist the new token.
    /// Returns how many desktop echoes were routed.
    ///
    /// Cycles are coalesced exactly like `ReplicaHydrator.hydrateOnce`:
    /// actors are reentrant, so a caller arriving while a cycle is suspended
    /// (at `pull`/`changes`) would otherwise start a second overlapping cycle
    /// that re-routes records and races the token. Concurrent callers await
    /// the running cycle's own result instead. (The store's monotonic
    /// `setRelayToken` guard is the belt to this suspenders.)
    @discardableResult
    public func pollOnce() async throws -> Int {
        if let inFlight {
            onJoin()
            return try await inFlight.value
        }
        // The cycle clears itself on the actor before it ends, so a caller resuming from its result never finds it
        // still in flight (`pollFresh`).
        let task = Task {
            defer { inFlight = nil }
            return try await self.performPoll()
        }
        inFlight = task
        return try await task.value
    }

    /// One cycle begun after this call: what was buffered before it is routed by the time it returns. A running cycle
    /// may have read its batch before that (a fetch's own pull buffered a control the cycle never saw), so it is waited
    /// out, never joined; a cycle started after it ended began after this call and is joined. The count includes the
    /// waited-out cycle's, which may have routed what this call's caller pulled.
    @discardableResult
    public func pollFresh() async throws -> Int {
        var waitedOut = 0
        if let running = inFlight {
            onWaitOut()
            // Only its end matters here: the cycle's own caller gets and reports its error.
            waitedOut = (try? await running.value) ?? 0
        }
        return try await pollOnce() + waitedOut
    }

    private func performPoll() async throws -> Int {
        guard !parked else { return 0 }
        let resumesAtStart = resumes
        try await pull?()
        let since = try store.relayToken()
        let batch: CloudChangeBatch
        let epochGone: Int
        do {
            (batch, epochGone) = try await transport.relayChanges(since: since)
        } catch SecureTransportError.epochKeysPending {
            try waitForKeybox(resumesAtStart: resumesAtStart)
            throw SecureTransportError.keysUnavailable
        }
        try store.endRelayWait()
        // Before the batch: a control the handler left undecided is handed again (the paying check answers now).
        await deleteRead(try await retryUndecided())
        // Monotonic stale-batch drop, mirroring ReplicaStore.apply — but
        // checked BEFORE routing, because routing has side effects (echo
        // resolution, upload acks) that a replayed stale batch must not
        // re-fire. Also short-circuits the common empty poll (newToken ==
        // since). Unreachable for genuinely overlapping cycles while
        // pollOnce coalesces; kept as defense in depth.
        if let since, batch.newToken.value <= since.value {
            return 0
        }

        var echoes = 0
        var appliedEchoRouted = false
        var deletes: [ConditionalDelete] = []
        for record in batch.changed {
            let outcome = try await route(record)
            echoes += outcome.echoes
            if outcome.appliedEcho { appliedEchoRouted = true }
            if let delete = outcome.delete { deletes.append(delete) }
        }

        // Before the token moves: a requeue that fails replays the batch, so the drop is never lost.
        if epochGone > 0 { try await outbox.requeueUnechoedAfterDrop() }
        if try store.setRelayToken(batch.newToken) {
            await deleteRead(deletes)
            await compactConsumedRelay(keepSince: batch.newToken)
        }
        if appliedEchoRouted, let onActionApplied {
            // Fire-and-forget AFTER the token is persisted: the hook exists
            // to trigger re-hydration, and it must observe post-batch state —
            // while its execution (however slow) stays off this cycle's and
            // the next cycle's critical path. One fire per batch is enough:
            // the consumer re-hydrates everything anyway.
            Task { await onActionApplied() }
        }
        return echoes
    }

    // MARK: - Mid-pull heartbeat (#2771)

    /// Takes the stamp of the hub's heartbeat copy from the relay changes already buffered past this feed's token,
    /// before the fetch ends, so the phone sees the Mac alive while a long data-zone load still runs. Opens only the
    /// copy (by its wire name) and moves no token: echoes, controls and uploads wait for the fetch's end
    /// (`pollFresh`), which reads the copy again (an older stamp is a no-op). Any error — a locked keychain, a copy
    /// in a pending or gone epoch, an undecodable stamp — ends the peek quietly: no wait mark, no park.
    public func peekHeartbeat() async {
        do {
            guard let record = try await transport.heartbeatCopy(since: try store.relayToken()),
                  let stamp = decode(ReplicaStore.HeartbeatStamp.self, from: record) else { return }
            try noteHeartbeatCopy(stamp)
        } catch {
            logger.debug("heartbeat peek skipped: \(String(describing: error), privacy: .public)")
        }
    }

    /// Stores what the hub's heartbeat copy carries: the stamp and, during a first load, the hint (#3549). Apart: an
    /// equal or refused stamp does not lose the hint, and neither one's failure stops the other's write. Throws a
    /// failure once both were tried, so the fetch end reads the copy again: the stamp's when both failed, the hint's
    /// then only logged.
    private func noteHeartbeatCopy(_ stamp: ReplicaStore.HeartbeatStamp) throws {
        let hintNoted = Result { try stamp.firstLoad.map(store.noteFirstLoadHint) }
        do {
            try store.noteMailboxHeartbeat(updatedAt: stamp.updatedAt, now: now())
        } catch {
            if case .failure(let hintError) = hintNoted {
                logger.warning("first-load hint not stored: \(String(describing: hintError), privacy: .public)")
            }
            throw error
        }
        _ = try hintNoted.get()
    }

    // MARK: - Waiting for a keybox (relay client Phase 5)

    /// A record of the batch waits for a keybox: the first sighting is recorded; past `keyboxWaitCap` the feed parks
    /// and marks it. With no key source it parks at once, with no mark and no sighting. Never parks when a resume came
    /// since this cycle started (`resumesAtStart`): the next cycle reads again. Synchronous on purpose: no suspension
    /// between the check and the park, so a resume cannot land in between.
    private func waitForKeybox(resumesAtStart: Int) throws {
        guard resumes == resumesAtStart else { return }
        guard transport.waitsForKeybox() else {
            parked = true
            logger.notice("relay feed stopped: a record waits for a keybox and none can come")
            return
        }
        let since = try store.startRelayWait(at: now())
        guard now().timeIntervalSince(since) >= SecureTransport.keyboxWaitCap else { return }
        try store.markRelayFeedParked(at: now())
        parked = true
        logger.notice("relay feed parked: no keybox for a newer epoch within the wait cap")
    }

    /// Reads again after a park: the next cycle fetches. Called on a merge, a return to the foreground and when a
    /// key source comes back. The parked mark and the wait's first sighting stay: a read with no pending record ends
    /// both (`endRelayWait`); if the record still waits, the feed parks again after one read, the mark unchanged.
    public func resumeIfParked() {
        resumes += 1
        parked = false
    }

    /// The phone's key source is gone (relay client Phase 5: a lapse, a lost slot, the hub's word that it runs without
    /// this phone): the parked mark and the wait's first sighting go, so Now shows no parked row; with
    /// `waitsForKeybox` false the feed then stops at a pending record with no mark (`waitForKeybox`).
    public func keySourceGone() throws {
        try store.endRelayWait()
    }

    /// Drops the consumed relay buffer (events at or below the token just
    /// persisted) from a buffering transport. Safe on the phone: this feed is
    /// its only relay consumer, and the relay hygiene that needs full relay
    /// history (`changes(in: .relay, since: nil)`) runs on the desktop hub
    /// against the hub's own buffer. Hygiene only — a failure is logged and
    /// retried at the next advancing cycle; it never fails this one.
    private func compactConsumedRelay(keepSince token: CloudChangeToken) async {
        do {
            try await transport.compact(in: .relay, keepSince: token)
        } catch {
            logger.warning("relay-zone compaction failed (will retry next cycle): \(error.localizedDescription, privacy: .public)")
        }
    }

    /// Deletes the records this cycle read and settled (Rulings 8/9): one call, one try, never failing the cycle.
    /// `target` is the transport they were read on (this feed's own when nil).
    private func deleteRead(_ items: [ConditionalDelete], over target: SecureTransport? = nil) async {
        guard !items.isEmpty else { return }
        let outcomes: [DeleteOutcome]
        do {
            outcomes = try await (target ?? transport).deleteSealed(items)
        } catch {
            logger.warning(
                "relay deletes failed (\(items.count, privacy: .public) records, left to hygiene): \(error.localizedDescription, privacy: .public)")
            return
        }
        for (item, outcome) in zip(items, outcomes) {
            switch outcome {
            case .deleted:
                break
            case .conflict:
                logger.notice("relay record \(item.recordName, privacy: .public) changed since read, not deleted")
            case .refused(let refusal):
                let reason = String(describing: refusal)
                logger.notice(
                    "relay record \(item.recordName, privacy: .public) not deleted (\(reason, privacy: .public)), left to hygiene")
            }
        }
    }

    /// What routing one record did. `delete` is the record's own conditional delete, sent after the token is stored.
    private struct Routed {
        var echoes = 0
        var appliedEcho = false
        var delete: ConditionalDelete?
    }

    /// Routes ONE relay record to its consumer; every path is idempotent
    /// (the batch replays on a mid-batch throw — see `performPoll`).
    /// `appliedEcho` is true only for a desktop `applied` action verdict —
    /// the trigger for the post-batch hydrate nudge.
    private func route(_ record: CloudRecord) async throws -> Routed {
        switch RelayRecordKind(rawValue: record.kind) {
        case .action:
            guard let action = decode(ActionRequestPayload.self, from: record) else { break }
            // A still-pending record is our OWN enqueue reflecting back
            // through the shared zone — not a desktop verdict. Skip.
            guard action.status != .pending else { break }
            // A final echo of an ordered or a `sendNow` action is deleted under the version read; a legacy echo never is.
            let final = try await outbox.applyEcho(action)
            return Routed(echoes: 1, appliedEcho: action.status == .applied, delete: final ? Self.delete(record) : nil)
        case .heartbeat:
            // The hub's copy of its stamp (#2771). It reaches here only sealed hub → phone under this phone's key
            // (SecureTransport drops a plaintext one), so no share participant can write it. Only the stamp and the
            // first-load hint are taken; the record stays in the mailbox (the hub upserts it).
            guard let stamp = decode(ReplicaStore.HeartbeatStamp.self, from: record) else { break }
            try noteHeartbeatCopy(stamp)
        case .device, .hello:
            // The phone's own link record (or its sealed hello) reflecting back; the Mac is its
            // consumer and answers through the `device_grant` slice / the keybox.
            break
        case .control:
            guard let control = decode(ControlPayload.self, from: record) else { break }
            return Routed(delete: try await read(control, record: record))
        case .recordingUpload:
            return try await routeRecordingUpload(record)
        case .chatAttachment:
            return try await routeChatAttachment(record)
        case .workbenchUpload:
            return try await routeWorkbenchUpload(record)
        case nil:
            if loggedUnknownKinds.insert(record.kind).inserted {
                logger.warning("unknown relay record kind ignored: \(record.kind, privacy: .public)")
            }
        }
        return Routed()
    }

    /// A `recording_upload` record: the hub's verdict flips the ledger; a still-pending one is our OWN upload
    /// reflecting back.
    private func routeRecordingUpload(_ record: CloudRecord) async throws -> Routed {
        guard let upload = decode(RecordingUploadPayload.self, from: record), upload.status != .pending else {
            return Routed()
        }
        guard let uploads else {
            logger.warning("recording upload echo skipped, no uploader wired: \(record.recordName, privacy: .public)")
            return Routed()
        }
        try await uploads.applyEcho(upload)
        return Routed(echoes: 1)
    }

    /// A `chat_attachment` record: the hub's verdict goes to `chatUploads`; a pending one is our own upload
    /// reflecting back.
    private func routeChatAttachment(_ record: CloudRecord) async throws -> Routed {
        guard let upload = decode(ChatAttachmentUploadPayload.self, from: record), upload.status != .pending else {
            return Routed()
        }
        guard let chatUploads else {
            logger.warning("chat attachment echo skipped, no consumer wired: \(record.recordName, privacy: .public)")
            return Routed()
        }
        try await chatUploads.applyEcho(upload)
        return Routed(echoes: 1)
    }

    /// A `workbench_upload` record: the hub's verdict goes to `workbenchUploads`; a pending one is our own upload
    /// reflecting back.
    private func routeWorkbenchUpload(_ record: CloudRecord) async throws -> Routed {
        guard let upload = decode(WorkbenchUploadPayload.self, from: record), upload.status != .pending else {
            return Routed()
        }
        guard let workbenchUploads else {
            logger.warning("workbench upload echo skipped, no consumer wired: \(record.recordName, privacy: .public)")
            return Routed()
        }
        try await workbenchUploads.applyEcho(upload)
        return Routed(echoes: 1)
    }

    /// Hands every undecided transport control to the handler again; returns the deletes of the ones it decided.
    private func retryUndecided() async throws -> [ConditionalDelete] {
        var deletes: [ConditionalDelete] = []
        for (id, parked) in undecided {
            undecided[id] = nil
            if let delete = try await decideTransport(parked.control, record: parked.record) { deletes.append(delete) }
        }
        return deletes
    }

    /// Which mailbox a control was read in: this feed's own (undecided transport controls are parked and handed again
    /// each cycle), or another transport's, whose pass hands them to `handler` and leaves an undecided one where it is.
    private enum Reading {
        case own
        case other(handler: SideHandler)
    }

    /// One `transport_switched` or `hub_on_relay` to the transport handler (a `transport_switch_rejected` to the
    /// rejection handler, wherever it was read): marked handled and its delete returned once it decided; else kept
    /// for the next cycle (nil).
    private func decideTransport(
        _ control: ControlPayload, record: CloudRecord, reading: Reading = .own
    ) async throws -> ConditionalDelete? {
        let decided: Bool
        switch reading {
        case _ where control.kind == .transportSwitchRejected:
            decided = await rejectionHandler?(control) ?? false
            if !decided, case .own = reading { undecided[control.id] = (control, record) }
        case .own:
            decided = await transportHandler?(control) ?? false
            if !decided { undecided[control.id] = (control, record) }
        case .other(let handler):
            decided = await handler(control)
        }
        guard decided else {
            if loggedControlKinds.insert(control.kind.rawValue).inserted {
                logger.notice("control kind \(control.kind.rawValue, privacy: .public) left in the mailbox")
            }
            return nil
        }
        _ = try store.markControlHandled(id: control.id, at: now())
        return Self.delete(record)
    }

    /// Handles one control record; returns its delete, or nil to leave it in the mailbox.
    ///
    /// Read once: the handled id is checked first and marked only after the handling, so a `resend_from` whose
    /// handling throws (`notLinked`, `noHubID`, a store error) fails the cycle unmarked and the token stays — the
    /// hub writes one per gap, and a lost one would stall the order.
    private func read(_ control: ControlPayload, record: CloudRecord, reading: Reading = .own) async throws -> ConditionalDelete? {
        // The phone's own controls (`skip_to`) reflect back through the shared zone: the hub reads and deletes them.
        guard record.sealed?.envelopeClass == .relayToPhone else { return nil }
        let ids = await outbox.linkIDs()
        // As Go's `readControl`: an empty id, a frame id other than `c-<id>`, or ids naming another phone or hub.
        guard !control.id.isEmpty, record.recordName == control.recordName,
              Self.names(control.deviceID, ids.deviceID), Self.names(control.hubID, ids.hubID) else {
            logger.warning(
                "control \(control.id, privacy: .public) (\(control.kind.rawValue, privacy: .public)) malformed or for another phone or hub, dropped")
            return Self.delete(record)
        }
        switch control.kind {
        case .transportSwitchRejected where rejectionHandler != nil:
            // A second copy (the other mailbox's, a re-read) is deleted unread.
            if try store.isControlHandled(id: control.id) { return Self.delete(record) }
            return try await decideTransport(control, record: record, reading: reading)
        case .resendFrom, .transportSwitchRejected:
            // A second copy of a control already handled is deleted unread.
            if try store.isControlHandled(id: control.id) { return Self.delete(record) }
            if control.kind == .resendFrom {
                if let seq = control.seq {
                    // Assumption: a `resend_from` arrives only after an ordered action stamped with `hub_id`, so
                    // both ids are known here and `notLinked`/`noHubID` cannot happen in practice. An unlink drops
                    // the hub's replica and its feed, so a stall on such a throw cannot outlive the link.
                    try await outbox.resendFrom(seq)
                } else {
                    logger.warning("resend_from \(control.id, privacy: .public) without a seq dropped")
                }
            } else {
                // No rejection handler: nothing on this phone asks for a switch, so there is nothing to stop waiting for.
                logger.notice("transport_switch_rejected \(control.id, privacy: .public) read; no switch was asked")
            }
            _ = try store.markControlHandled(id: control.id, at: now())
            return Self.delete(record)
        case .transportSwitched, .hubOnRelay:
            if try store.isControlHandled(id: control.id) { return Self.delete(record) }
            // `hub_on_relay` is told to the link flow too (a link that never came alive ends on it).
            if control.kind == .hubOnRelay { await onHubOnRelay?() }
            // Marked only after the handler returned: a move it persisted is never lost to a delete.
            return try await decideTransport(control, record: record, reading: reading)
        default:
            // Kinds this build does not know: left in the mailbox.
            if loggedControlKinds.insert(control.kind.rawValue).inserted {
                logger.notice("control kind \(control.kind.rawValue, privacy: .public) left in the mailbox")
            }
            return nil
        }
    }

    // MARK: - Another transport's mailbox (sim rules 12 and 15)

    /// Decides a `transport_switched` or `hub_on_relay` read on another transport: the session's follower, told
    /// which transport it was read on; true = handled.
    public typealias SideHandler = @Sendable (ControlPayload) async -> Bool

    /// What one drain of a left transport's mailbox did (`drainMailbox`).
    public enum DrainOutcome: Equatable, Sendable {
        /// Every hub record was handled and everything left was deleted.
        case drained
        /// Something stays (a transport control the follower left undecided, a record that changed since it was
        /// read, one without a known wire name, one waiting for its keybox): drained again on a later pass.
        case incomplete
        /// The transport refused the deletes (sim rule 16: a lapsed or forbidden relay account).
        case refused(TransportRefusal)
    }

    /// Rule 12: one controls-only pass over another transport's mailbox (`side`, already pulled by the caller):
    /// every `transport_switched` and `hub_on_relay` there goes to `handler`, and every `transport_switch_rejected`
    /// to the rejection handler while one is set (an upgrade's request is answered in the mailbox the hub read it
    /// in), through the same read-once ledger as this feed's own controls, and is deleted there once decided. Nothing else is read, written or deleted, and no
    /// change token is kept (each pass reads the whole mailbox; the ledger makes it idempotent). `mayRead` is asked
    /// before each control, whichever handler it goes to: false ends the pass there, the rest left for the next one.
    /// Returns how many controls it deleted.
    @discardableResult
    public func readControls(
        over side: SecureTransport,
        mayRead: @escaping @Sendable () async -> Bool = { true },
        handler: @escaping SideHandler
    ) async throws -> Int {
        var deletes: [ConditionalDelete] = []
        // A record waiting for its epoch's keybox holds nothing back (relay client Phase 5): the controls behind it are
        // read now, and it stays for a later pass, once its keys come (no token: each pass reads the whole mailbox).
        for record in try await side.relayHygieneScan().opened where record.kind == RelayRecordKind.control.rawValue {
            guard let control = decode(ControlPayload.self, from: record),
                  control.kind == .transportSwitched || control.kind == .hubOnRelay
                    || (control.kind == .transportSwitchRejected && rejectionHandler != nil) else { continue }
            guard await mayRead() else { break }
            if let delete = try await read(control, record: record, reading: .other(handler: handler)) {
                deletes.append(delete)
            }
        }
        await deleteRead(deletes, over: side)
        return deletes.count
    }

    /// Rule 15: empties this phone's mailbox on a transport it left (`side`, already pulled by the caller). The hub's
    /// records this feed never read are handled first, as the feed handles them (echoes settle their rows, controls go
    /// through the read-once ledger, transport controls to `handler`); then everything that opened is deleted, the
    /// phone's own leftovers included, except its `device` record when `keepingDeviceRecord` (CloudKit: both hubs'
    /// cleanup keeps that lane). Nothing is written there: a `resend_from` read there resends on this feed's own
    /// outbox, never on `side`. A record that does not open (another phone's on a shared CloudKit zone, a hello, or
    /// one sealed in an epoch whose keys are gone) is counted in the log and skipped. One sealed in an epoch whose keybox
    /// has not come stays, unhandled, and keeps the drain `incomplete`. A throw (a locked keychain, the
    /// transport unreachable) leaves the rest for a later pass. An `applied` echo settled here fires
    /// `onActionApplied` once, after the deletes, as a poll does. The hub's heartbeat copy (#2771) is never handled
    /// nor deleted (the hub overwrites it; a delete would race its next upsert) and, opened or not, never holds the
    /// drain.
    public func drainMailbox(
        over side: SecureTransport, keepingDeviceRecord: Bool = false, handler: @escaping SideHandler
    ) async throws -> DrainOutcome {
        let scan = try await side.relayHygieneScan()
        if !scan.unopenable.isEmpty {
            logger.notice("left mailbox: \(scan.unopenable.count, privacy: .public) records do not open, skipped")
        }
        if scan.pending > 0 {
            logger.notice("left mailbox: \(scan.pending, privacy: .public) records wait for their keybox, kept")
        }
        var deletes: [ConditionalDelete] = []
        // A record waiting for its keybox stays, unhandled: the mailbox is not drained while it is there.
        var complete = scan.pending == 0
        var appliedEcho = false
        for record in scan.opened {
            // Only the hub's h2p copy opens as `heartbeat` (SecureTransport).
            if record.kind == RelayRecordKind.heartbeat.rawValue { continue }
            if record.sealed?.envelopeClass == .relayToPhone {
                let handled = try await handleLeft(record, handler: handler)
                appliedEcho = appliedEcho || handled.appliedEcho
                guard handled.done else {
                    complete = false
                    continue
                }
            } else if keepingDeviceRecord, record.kind == RelayRecordKind.device.rawValue {
                continue
            }
            guard let wireName = record.sealed?.wireName else {
                complete = false
                continue
            }
            deletes.append(ConditionalDelete(recordName: wireName, zone: .relay, expect: record.recordSeq.map { .seq($0) } ?? .none))
        }
        defer {
            if appliedEcho, let onActionApplied { Task { await onActionApplied() } }
        }
        guard !deletes.isEmpty else { return complete ? .drained : .incomplete }
        for outcome in try await side.deleteSealed(deletes) {
            switch outcome {
            case .deleted:
                break
            case .conflict:
                complete = false
            case .refused(let refusal):
                return .refused(refusal)
            }
        }
        logger.notice("left mailbox: \(deletes.count, privacy: .public) records deleted")
        return complete ? .drained : .incomplete
    }

    /// One hub record of a left mailbox, handled as `route` would: `done` is false only for a transport control
    /// `handler` left undecided (it stays); `appliedEcho` for an `applied` action echo. Controls this build does not
    /// know are dropped with the mailbox.
    private func handleLeft(
        _ record: CloudRecord, handler: @escaping SideHandler
    ) async throws -> (done: Bool, appliedEcho: Bool) {
        guard RelayRecordKind(rawValue: record.kind) == .control else {
            return (true, try await route(record).appliedEcho)
        }
        guard let control = decode(ControlPayload.self, from: record) else { return (true, false) }
        let delete = try await read(control, record: record, reading: .other(handler: handler))
        let decides = control.kind == .transportSwitched || control.kind == .hubOnRelay
            || (control.kind == .transportSwitchRejected && rejectionHandler != nil)
        return (delete != nil || !decides, false)
    }

    /// The control names `ours`: an absent id names nobody; while ours is unknown it cannot be told apart, so the
    /// handling decides (and `resendFrom` throws until the link is set).
    private static func names(_ theirs: String?, _ ours: String?) -> Bool {
        guard let theirs, let id = UUID(uuidString: theirs) else { return false }
        guard let ours else { return true }
        return UUID(uuidString: ours) == id
    }

    /// The conditional delete of an opened record under the version read; nil when either is unknown.
    private static func delete(_ record: CloudRecord) -> ConditionalDelete? {
        guard let wireName = record.sealed?.wireName, let version = record.recordSeq else { return nil }
        return ConditionalDelete(recordName: wireName, zone: .relay, expect: .seq(version))
    }

    /// Decodes a relay payload of a KNOWN kind; a failure is logged and
    /// returns nil so the caller skips the record (the token still advances —
    /// an undecodable record must never wedge the feed).
    private func decode<P: Decodable>(_ type: P.Type, from record: CloudRecord) -> P? {
        do {
            return try RelayCoder.makeDecoder().decode(type, from: record.payload)
        } catch {
            logger.warning("undecodable \(record.kind, privacy: .public) relay payload skipped: \(record.recordName, privacy: .public)")
            return nil
        }
    }

    // MARK: - Liveness

    /// `.reachable` while the last desktop heartbeat is under 2100 s old
    /// (spec §3); `.unreachable` when none was ever seen or it is older;
    /// `.keysUnavailable` while the sealed heartbeat cannot be opened (a
    /// locked keychain is not an offline Mac). `now` is injectable for tests
    /// and for view models that batch-evaluate against one timestamp.
    nonisolated public func desktopReachability(now: Date = Date()) -> DesktopReachability {
        Self.desktopReachability(store: store, now: now)
    }

    /// The same check over `store`, for a reader without a feed (the
    /// recording uploader's relaunch re-save).
    public static func desktopReachability(store: ReplicaStore, now: Date = Date()) -> DesktopReachability {
        let age: Duration?
        do {
            age = try store.heartbeatAge(now: now)
        } catch KeyStoreError.locked, SecureTransportError.keysUnavailable {
            return .keysUnavailable
        } catch {
            // Any other read error: liveness cannot be proven.
            staticLogger.warning(
                "heartbeat unreadable, the Mac reads as offline: \(String(describing: error), privacy: .public)")
            return .unreachable
        }
        guard let age else { return .unreachable }
        return age < heartbeatStaleAfter ? .reachable : .unreachable
    }

    /// True only while `desktopReachability` is `.reachable` (a locked
    /// keychain cannot prove the Mac online).
    nonisolated public func isDesktopReachable(now: Date = Date()) -> Bool {
        desktopReachability(now: now) == .reachable
    }

    /// `isDesktopReachable` over `store`.
    public static func isDesktopReachable(store: ReplicaStore, now: Date = Date()) -> Bool {
        desktopReachability(store: store, now: now) == .reachable
    }

    // MARK: - Poll loop

    /// Echoes need snappier polling than the hydrator's 30 s, and 5 s against
    /// the in-process demo transport is free. Real-CloudKit cadence tuning
    /// (push nudges, backoff, battery budget) belongs to the packaging plan.
    public func start(interval: Duration = .seconds(5)) {
        loopTask?.cancel()
        loopTask = Task { [weak self] in
            while !Task.isCancelled {
                guard let self else { break }
                do {
                    _ = try await self.pollOnce()
                } catch SecureTransportError.keysUnavailable {
                    // Expected while the phone is locked: the batch replays after unlock.
                    self.logger.notice("relay poll waits for the keychain")
                } catch {
                    self.logger.error("relay poll cycle failed: \(error.localizedDescription, privacy: .public)")
                }
                try? await Task.sleep(for: interval)
            }
        }
    }

    public func stop() {
        loopTask?.cancel()
        loopTask = nil
    }
}
