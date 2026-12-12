import Foundation
import os

/// One record surfaced by `ReplicaHydrator.onRecordsApplied`: the identity +
/// notification metadata of a data-zone record a hydration batch actually
/// persisted. Deliberately payload-free — the consumer that needs row content
/// (e.g. an alert snippet) reads it back from the store by recordName.
public struct AppliedSliceRecord: Equatable, Sendable {
    public let recordName: String
    public let kind: SliceKind
    /// Desktop-computed notification tag ("urgent"/"briefing"), nil for
    /// untagged records — see `SliceRecord.notifyLevel`.
    public let notifyLevel: String?
    public let modifiedAt: Date

    public init(recordName: String, kind: SliceKind, notifyLevel: String?, modifiedAt: Date) {
        self.recordName = recordName
        self.kind = kind
        self.notifyLevel = notifyLevel
        self.modifiedAt = modifiedAt
    }
}

/// Pulls DataZone changes from the transport into the local ReplicaStore —
/// the mobile counterpart of the desktop's SlicePublisher, with the same
/// Task-loop shape (start/stop, per-cycle error logging, sleep between
/// cycles).
public actor ReplicaHydrator {
    private let transport: any CloudSyncTransport
    private let store: ReplicaStore
    /// Wraps CloudKitTransport.pull() at composition time; nil in tests
    /// (InMemoryCloudTransport has no engine to nudge).
    private let pull: (@Sendable () async throws -> Void)?
    /// Fired once per cycle that indexed something, after persist, with the
    /// data-zone records of known kinds `ReplicaStore.indexPending` opened
    /// (F11): the plain record name, the kind and the frame's notify level
    /// (RelayFeed's `onActionApplied` precedent: fire-and-forget, never on
    /// the cycle's error path). Rows stored while the keys were locked are
    /// reported by the first cycle after unlock; a batch dropped by the
    /// store's monotonic guard adds nothing. Records of unknown kinds are
    /// stored but NOT surfaced: this build cannot render them, so it must not
    /// alert about them either. The closure is synchronous; consumers hop to
    /// their own actor/Task (AppEnvironment wires it to the
    /// NotificationCoordinator that way).
    private let onRecordsApplied: (@Sendable ([AppliedSliceRecord]) -> Void)?
    /// Handed the hub's transport marker (`TransportMarker`, relay client Phase 3) after every cycle in which the
    /// stored marker differs from the last one the handler decided: the first cycle of a hydrator hands the stored
    /// one, if any. Awaited, so a cycle ends once the follower decided; `false` (decide later: the paying check did
    /// not answer, say) hands the same marker again next cycle. The record is stored like any other.
    private let onTransportMarker: (@Sendable (TransportMarker) async -> Bool)?
    /// The marker the handler last decided (or that did not decode) in this hydrator.
    private var lastMarker: Data?
    /// The clock of the timing stamps; tests replace it.
    private var now: @Sendable () -> Date = { Date() }
    private var loopTask: Task<Void, Never>?
    /// The currently-running cycle, if any. Concurrent `hydrateOnce` callers
    /// await this instead of starting their own — see `hydrateOnce`.
    private var inFlight: Task<(applied: Int, deleted: Int), Error>?
    /// A cycle saved the token while a load still ran: the first cycle after the load compacts, new batch or not.
    private var compactionOwed = false
    /// Told when a caller joins the running cycle instead of starting one; tests replace it.
    private var onJoin: @Sendable () -> Void = {}
    /// Told when `hydrateFresh` waits out the running cycle instead of joining it; tests replace it.
    private var onWaitOut: @Sendable () -> Void = {}
    private let logger = Logger(subsystem: "WatchtowerKit", category: "ReplicaHydrator")

    public init(
        transport: any CloudSyncTransport,
        store: ReplicaStore,
        pull: (@Sendable () async throws -> Void)? = nil,
        onRecordsApplied: (@Sendable ([AppliedSliceRecord]) -> Void)? = nil,
        onTransportMarker: (@Sendable (TransportMarker) async -> Bool)? = nil
    ) {
        self.transport = transport
        self.store = store
        self.pull = pull
        self.onRecordsApplied = onRecordsApplied
        self.onTransportMarker = onTransportMarker
    }

    func useClock(_ now: @escaping @Sendable () -> Date) { self.now = now }

    func observeJoins(_ onJoin: @escaping @Sendable () -> Void) { self.onJoin = onJoin }
    func observeWaitOuts(_ onWaitOut: @escaping @Sendable () -> Void) { self.onWaitOut = onWaitOut }

    // MARK: - One cycle

    /// One hydration cycle: optional engine pull, read data-zone changes
    /// since the store's persisted token, apply them in one transaction,
    /// then index every row that opens (`ReplicaStore.indexPending`).
    ///
    /// Cycles are coalesced: actors are reentrant, so a caller arriving while
    /// a cycle is suspended (at `pull`/`changes`) would otherwise start a
    /// second overlapping cycle whose older batch could regress the token and
    /// overwrite fresher payloads. Concurrent callers instead await the
    /// running cycle's own result. (The store's monotonic `apply` guard is
    /// the belt to this suspenders.)
    @discardableResult
    public func hydrateOnce() async throws -> (applied: Int, deleted: Int) {
        if let inFlight {
            onJoin()
            return try await inFlight.value
        }
        // The cycle clears itself on the actor before it ends, so a caller resuming from its result never finds it
        // still in flight (`hydrateFresh`).
        let task = Task {
            defer { inFlight = nil }
            return try await self.performHydration()
        }
        inFlight = task
        return try await task.value
    }

    /// One cycle begun after this call: what was buffered before it is applied by the time it returns. A running cycle
    /// may have read its batch before that (a fetch's own pull buffered records the cycle never saw), so it is waited
    /// out, never joined; a cycle started after it ended began after this call and is joined. The counts include the
    /// waited-out cycle's, which may have applied what this call's caller pulled.
    @discardableResult
    public func hydrateFresh() async throws -> (applied: Int, deleted: Int) {
        var waitedOut = (applied: 0, deleted: 0)
        if let running = inFlight {
            onWaitOut()
            // Only its end matters here: the cycle's own caller gets and reports its error.
            waitedOut = (try? await running.value) ?? waitedOut
        }
        let own = try await hydrateOnce()
        return (own.applied + waitedOut.applied, own.deleted + waitedOut.deleted)
    }

    private func performHydration() async throws -> (applied: Int, deleted: Int) {
        try await pull?()
        // Asked before and after the read: whole only if no load was running at either end, so a load that starts
        // after the first answer cannot pass as complete.
        let reporting = transport as? any InitialLoadReporting
        let completeBefore = await reporting?.dataLoadComplete() ?? true
        let batch = try await transport.changes(in: .data, since: store.storedToken())
        let completeAfter = await reporting?.dataLoadComplete() ?? true
        let loadComplete = completeBefore && completeAfter
        // A locked keychain before the first unlock (or no link yet) throws
        // here: nothing of the batch is stored and the token is kept (F15).
        let applied = try store.applyCounting(batch, loadComplete: loadComplete)
        let stored = applied?.stored
        // Not while a load still runs (#2758): a later page may hold a newer version of a consumed record whose
        // download already replaced the same stash file but is not buffered yet, so the consumed path would look free.
        // Owed till then: per-page applies consume most pages mid-load, and the cycle after it may find nothing new.
        if applied?.tokenSaved == true { compactionOwed = true }
        if compactionOwed, loadComplete, let floor = try? store.storedToken() {
            // Consumer-driven compaction of the CONSUMED data-zone buffer (see
            // CompactingTransport's retention note): safe here because the
            // replica is the ONLY data-zone consumer on this device and its
            // floor is its own just-persisted token — desktop hygiene's aged
            // -record scan only touches the hub's .relay buffer (the phone's
            // .relay buffer is RelayFeed's to compact).
            // Hygiene only; a failure must not fail an already-applied cycle.
            if let compacting = transport as? any CompactingTransport {
                do {
                    try await compacting.compact(in: .data, keepSince: floor)
                    compactionOwed = false
                } catch {
                    logger.warning("data-zone compaction failed (will retry next cycle): \(error.localizedDescription, privacy: .public)")
                }
            }
        }

        // Every cycle, applied batch or not: rows stored while the keys were
        // locked open on the first cycle after unlock. Only what this pass
        // indexed is reported, so a dropped stale batch reports nothing new.
        let indexed = try store.indexPending()
        // The first slice of an effect kind ends an open action timing (relay client Phase 4).
        store.stampLatencyEffects(of: indexed, at: now())
        if let onRecordsApplied, !indexed.isEmpty {
            onRecordsApplied(indexed)
        }
        await handOverMarker()
        guard let stored else {
            // Dropped by the monotonic guard — a stale/overlapping batch whose
            // events are already behind our stored token. Nothing applied.
            return (applied: 0, deleted: 0)
        }
        // Only what the replica stored: relay records, signals, other phones'
        // keyboxes, refused, rolled-back and unchanged records are not counted.
        return (applied: stored, deleted: batch.deletedRecordNames.count)
    }

    /// Reads the stored transport marker (opened like any row; one that does not open yet waits) and hands it to
    /// `onTransportMarker` when it changed since the last one decided. A marker that does not decode is logged once
    /// per payload and never handed.
    private func handOverMarker() async {
        guard let onTransportMarker else { return }
        let payload: Data?
        do {
            payload = try await store.reader.read { [store] db in try store.payload(forRecordName: TransportMarker.recordName, from: db) }
        } catch {
            return
        }
        guard let payload, payload != lastMarker else { return }
        let marker: TransportMarker
        do {
            marker = try TransportMarker.decode(payload)
        } catch {
            lastMarker = payload
            logger.warning("transport marker not followed: \(String(describing: error), privacy: .public)")
            return
        }
        if await onTransportMarker(marker) {
            lastMarker = payload
        }
    }

    // MARK: - Poll loop

    public func start(interval: Duration = .seconds(30)) {
        loopTask?.cancel()
        loopTask = Task { [weak self] in
            while !Task.isCancelled {
                guard let self else { break }
                do {
                    _ = try await self.hydrateOnce()
                } catch {
                    self.logger.error("hydration cycle failed: \(error.localizedDescription, privacy: .public)")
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
