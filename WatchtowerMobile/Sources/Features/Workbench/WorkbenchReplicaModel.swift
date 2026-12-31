import Foundation
import GRDB
import Observation
import os
import WatchtowerKit
import WatchtowerSync

/// Everything the Workbench tab and the Inbox root draw, decoded from the replica in
/// one database snapshot: the hub's resolved Workbench slices plus the
/// heartbeat. An undecodable record is skipped and counted in
/// `skippedRecords`, so a newer Mac's reshaped record never breaks a screen.
struct WorkbenchReplicaSnapshot: Equatable {
    var workbenches: [Workbench] = []
    var targets: [WorkbenchTarget] = []
    var sessions: [TerminalSessionState] = []
    var asks: [OwnerAsk] = []
    var comments: [WorkbenchComment] = []
    /// The Claude Code permission prompts live board sessions wait on
    /// (#517); the hub publishes only pending ones.
    var permissionRequests: [PermissionRequest] = []
    /// What Watchman has of each unfinished session; empty from a hub older than the slice.
    var watchmanSessions: [WatchmanSession] = []
    /// When the hub published each of them, by session id (the record's `modifiedAt`, the hub's clock).
    var watchmanPublishedAt: [Int64: Date] = [:]
    var heartbeat: HeartbeatPayload?
    /// The hub's `device_grant` records (spec §4.13); `grant(for:)` picks
    /// this phone's. An undecodable one is left out.
    var grants: [DeviceGrant] = []
    /// Why a stored `device_grant` record did not read (#2574); nil when none failed, while none has arrived, and
    /// while the keys are locked. The replica keeps only this phone's keybox, so a screen whose `grant(for:)` is
    /// nil shows `GrantProblem.text` instead of "not allowed".
    var grantProblem: GrantProblem?
    /// The outbox overlay: the phone's actions the Mac has not yet applied
    /// (pending) or refused (failed), oldest first.
    var pending: [PendingAction] = []
    /// The phone's optimistic writes shown over the replica (live link R5, `applying(_:)`); empty in a read.
    var overlays: [PendingOverlay] = []
    /// The phone's creates and comments whose records already show before their echo (action id → that record):
    /// their pending rows go where the record shows.
    var matchedRecords: [String: Int64] = [:]
    /// Undecodable records per kind in this read; kinds without any are
    /// absent.
    var skippedRecords: [SliceKind: Int] = [:]

    /// The slice kinds this snapshot decodes.
    static let kinds: [SliceKind] = [
        Workbench.sliceKind, WorkbenchTarget.sliceKind, TerminalSessionState.sliceKind,
        OwnerAsk.sliceKind, WorkbenchComment.sliceKind, PermissionRequest.sliceKind, WatchmanSession.sliceKind,
        .heartbeat, .deviceGrant
    ]

    /// Reads from an ALREADY-OPEN database, so it runs inside a
    /// ValueObservation fetch. A kind whose change stamp is unchanged comes
    /// from `cache` undecoded; the default fresh cache decodes everything.
    static func read(from db: Database, store: ReplicaStore, cache: ReplicaDecodeCache = ReplicaDecodeCache()) throws -> Self {
        let versions = try store.kindVersions(kinds, from: db)
        var snapshot = Self()
        snapshot.workbenches = try snapshot.decodeAll(Workbench.self, store: store, from: db, cache: cache, versions: versions)
        snapshot.targets = try snapshot.decodeAll(WorkbenchTarget.self, store: store, from: db, cache: cache, versions: versions)
        snapshot.sessions = try snapshot.decodeAll(TerminalSessionState.self, store: store, from: db, cache: cache, versions: versions)
        snapshot.asks = try snapshot.decodeAll(OwnerAsk.self, store: store, from: db, cache: cache, versions: versions)
        snapshot.comments = try snapshot.decodeAll(WorkbenchComment.self, store: store, from: db, cache: cache, versions: versions)
        snapshot.permissionRequests = try snapshot.decodeAll(
            PermissionRequest.self, store: store, from: db, cache: cache, versions: versions
        )
        snapshot.watchmanSessions = try snapshot.decodeAll(
            WatchmanSession.self, store: store, from: db, cache: cache, versions: versions
        )
        for record in snapshot.watchmanSessions {
            let name = WatchmanSession.sliceKind.recordName(id: String(record.sessionID))
            snapshot.watchmanPublishedAt[record.sessionID] = try store.modifiedAt(forRecordName: name, from: db)
        }
        snapshot.heartbeat = try cache.value(HeartbeatPayload.recordName, version: versions[.heartbeat] ?? 0) {
            try ReplicaStore.heartbeat(from: db, store: store)
        }
        (snapshot.grants, snapshot.grantProblem) = try cache.value(SliceKind.deviceGrant.rawValue, version: versions[.deviceGrant] ?? 0) {
            try readGrants(store: store, from: db)
        }
        snapshot.pending = try store.pendingActions(from: db)
        return snapshot
    }

    private static let logger = Logger(subsystem: "WatchtowerMobile", category: "WorkbenchReplicaSnapshot")

    /// The decoded `device_grant` records, and why a stored one did not read: an envelope that does not open
    /// (`EnvelopeError`, a newer format apart) or a grant that does not decode. Keys that are locked or not here
    /// yet are no problem of the record's (the store notes them) and leave it nil. Each problem is logged.
    private static func readGrants(store: ReplicaStore, from db: Database) throws -> (grants: [DeviceGrant], problem: GrantProblem?) {
        let decoder = RelayCoder.makeDecoder()
        var grants: [DeviceGrant] = []
        var problem: GrantProblem?
        for name in try store.recordSeqs(of: .deviceGrant, from: db).keys.sorted() {
            do {
                guard let payload = try store.payload(forRecordName: name, from: db) else { continue }
                grants.append(try decoder.decode(DeviceGrant.self, from: payload))
            } catch let error as EnvelopeError {
                logger.error("device_grant did not open: \(String(describing: error), privacy: .public)")
                problem = error.isNewerFormat ? .newerFormat : (problem ?? .unreadable)
            } catch is DecodingError {
                logger.error("device_grant did not decode")
                problem = problem ?? .unreadable
            } catch KeyStoreError.locked, SecureTransportError.keysUnavailable {
                // The record is fine, its answer just cannot be read now; the store counted the refusal, so the
                // decode cache keeps nothing from this read and the next one (unlocked) reads the grant.
            } catch let error as KeyStoreError {
                // A keychain item that cannot be read (corrupt, unexpected, no entitlement): this record's answer is
                // unknown, and the rest of the snapshot still reads.
                logger.error("device_grant keys unreadable: \(String(describing: error), privacy: .public)")
                problem = problem ?? .unreadable
            }
        }
        return (grants, problem)
    }

    /// One kind's decoded records and how many did not decode.
    private struct Decoded<T> {
        let records: [T]
        let skipped: Int
    }

    private mutating func decodeAll<T: SliceMirror>(
        _ type: T.Type,
        store: ReplicaStore,
        from db: Database,
        cache: ReplicaDecodeCache,
        versions: [SliceKind: Int64]
    ) throws -> [T] {
        let decoded = try cache.value(T.sliceKind.rawValue, version: versions[T.sliceKind] ?? 0) {
            var skipped = 0
            let records = try store.payloads(of: T.sliceKind, from: db).compactMap { payload -> T? in
                do {
                    return try T.decode(payload: payload)
                } catch {
                    skipped += 1
                    return nil
                }
            }
            return Decoded(records: records, skipped: skipped)
        }
        if decoded.skipped > 0 {
            skippedRecords[T.sliceKind] = decoded.skipped
        }
        return decoded.records
    }

    /// The Workbench list's order: latest session activity first (none
    /// last), then by name.
    var orderedWorkbenches: [Workbench] {
        workbenches.sorted { lhs, rhs in
            switch (lhs.lastSessionActivity, rhs.lastSessionActivity) {
            case let (left?, right?) where left != right: left > right
            case (.some, nil): true
            case (nil, .some): false
            default: lhs.name.localizedStandardCompare(rhs.name) == .orderedAscending
            }
        }
    }

    func workbench(_ id: Int64) -> Workbench? {
        workbenches.first { $0.id == id }
    }

    /// This phone's grant; nil while unlinked or before the hub wrote one.
    func grant(for deviceID: String?) -> DeviceGrant? {
        deviceID.flatMap { id in grants.first { $0.deviceID == id } }
    }

    func session(_ id: Int64) -> TerminalSessionState? {
        sessions.first { $0.id == id }
    }

    /// Open asks, newest first; all workbenches when `workbenchID` is nil.
    func openAsks(in workbenchID: Int64? = nil) -> [OwnerAsk] {
        asks
            .filter { $0.status == .open && (workbenchID == nil || $0.workbenchID == workbenchID) }
            .sorted(by: Self.newestFirst)
    }

    /// The pending permission requests, newest first (the hub closes a
    /// session's older one when the next opens: one per session).
    var pendingPermissions: [PermissionRequest] {
        permissionRequests.sorted { Self.olderRequest($1, $0) }
    }

    /// The prompt `sessionID` waits on; nil without one.
    func pendingPermission(for sessionID: Int64) -> PermissionRequest? {
        permissionRequests.filter { $0.sessionID == sessionID }.max(by: Self.olderRequest)
    }

    /// Open asks plus pending permission requests: the hub switcher's
    /// "+N questions on <Mac>" counts these only, never a failed session
    /// (it speaks of questions).
    var openAskCount: Int {
        openAsks().count + pendingPermissions.count
    }

    /// Failed sessions the owner can continue from this phone
    /// (`SessionInputModel.waitsToContinue`), unless an open ask of theirs
    /// already waits: one row per thing (ask #622).
    func sessionsToContinue(typing: PhoneTyping) -> [TerminalSessionState] {
        guard typing.allowed else { return [] }
        let asked = Set(openAsks().compactMap(\.sessionID))
        return sessions.filter { !asked.contains($0.id) && SessionInputModel.waitsToContinue($0, in: self, typing: typing) }
    }

    /// Everything Now's Waiting for you lists (#1788, #1785 follow-up): open
    /// asks, pending permission requests and failed sessions to continue
    /// (one on a Mac asleep still counts: its Continue queues for the wake).
    /// Now's part of the Inbox tab's badge; summed over the hubs, the app icon's.
    func waitingCount(typing: PhoneTyping) -> Int {
        openAskCount + sessionsToContinue(typing: typing).count
    }

    private static func olderRequest(_ lhs: PermissionRequest, _ rhs: PermissionRequest) -> Bool {
        lhs.createdAt != rhs.createdAt ? lhs.createdAt < rhs.createdAt : lhs.id < rhs.id
    }

    static func newestFirst(_ lhs: OwnerAsk, _ rhs: OwnerAsk) -> Bool {
        lhs.createdAt != rhs.createdAt ? lhs.createdAt > rhs.createdAt : lhs.id > rhs.id
    }
}

/// Live replica state for one tab root: one observation over the change
/// stamps of its kinds and the outbox overlay, with the hub's optimistic
/// overlays (live link R5) applied on top.
@MainActor
@Observable
final class WorkbenchReplicaModel {
    private(set) var snapshot = WorkbenchReplicaSnapshot()
    /// A read was delivered, an empty one too: until then an empty `snapshot` says nothing about what the tower has.
    private(set) var hasRead = false
    /// The last read, before overlays: what `OverlayBook.reconcile` checks.
    @ObservationIgnored private var replica = WorkbenchReplicaSnapshot()
    @ObservationIgnored private var overlays: OverlayBook?
    /// Re-applies the overlays when the next one runs out of time (no replica change needs to come first).
    @ObservationIgnored private var deadlineTask: Task<Void, Never>?
    /// `snapshot.waitingCount(typing:)` across all workbenches: Now's part
    /// of the Inbox tab's badge. Its own property, so the tab bar re-renders only when
    /// it changes.
    private(set) var waitingCount = 0
    /// What `start`'s `typing` read last: the device that may write to the
    /// hub (nil unlinked or frozen) and the owner's typing toggle.
    private var typingDevice: String?
    private var typingRequested = false
    @ObservationIgnored private var typingSource: TypingSource = { (nil, false) }
    /// Called with every published change of `snapshot`.
    @ObservationIgnored var onSnapshot: ((WorkbenchReplicaSnapshot) -> Void)?

    /// The phone's typing to this hub: the grant comes from the snapshot.
    var typing: PhoneTyping {
        PhoneTyping(grant: snapshot.grant(for: typingDevice), requested: typingRequested)
    }
    /// The decoded kinds between reads (and the tests' decode counter).
    @ObservationIgnored let decodeCache = ReplicaDecodeCache()
    @ObservationIgnored private var cancellable: ResilientObservation?
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "WorkbenchReplicaModel")

    /// Re-read when a stamp changes (any kind's write) or the overlay does;
    /// only this snapshot's changed kinds decode again, and a read that
    /// leaves it equal publishes nothing.
    nonisolated static func observation(
        store: ReplicaStore,
        cache: ReplicaDecodeCache = ReplicaDecodeCache()
    ) -> ValueObservation<ValueReducers.RemoveDuplicates<ValueReducers.Fetch<WorkbenchReplicaSnapshot>>> {
        ValueObservation.tracking(regions: [ReplicaStore.kindVersionsRegion, ReplicaStore.pendingActionsRegion]) { db in
            try WorkbenchReplicaSnapshot.read(from: db, store: store, cache: cache)
        }
        .removeDuplicates()
    }

    /// Reads the device that may write to the hub and the owner's typing toggle, from observable state: the badge
    /// re-counts whenever either changes.
    typealias TypingSource = @MainActor () -> (deviceID: String?, requested: Bool)

    /// `typing`: read under observation, so a toggle, a link change or a freeze re-counts the badge (the hub
    /// session passes its own; tests and the demo default to no typing).
    /// `overlays`: the hub's optimistic writes, shown over every read; a change in the book applies them again at
    /// once.
    func start(
        store: ReplicaStore,
        gate: ReplicaObservationGate? = nil,
        overlays: OverlayBook? = nil,
        typing: @escaping TypingSource = { (nil, false) }
    ) {
        guard cancellable == nil else { return }
        if let overlays {
            self.overlays = overlays
            overlays.onChange = { [weak self] in self?.publish() }
        }
        typingSource = typing
        observeTyping()
        let cache = decodeCache
        cancellable = ResilientObservation(
            name: "workbench",
            reader: store.reader,
            gate: gate,
            observation: { Self.observation(store: store, cache: cache) },
            onChange: { [weak self] value in self?.receive(value) }
        )
    }

    /// Logs the skipped records only when their count changes, not on
    /// every replica write.
    private func receive(_ value: WorkbenchReplicaSnapshot) {
        if value.skippedRecords != replica.skippedRecords {
            for (kind, count) in value.skippedRecords.sorted(by: { $0.key.rawValue < $1.key.rawValue }) {
                Self.logger.warning("\(count) undecodable \(kind.rawValue, privacy: .public) records skipped")
            }
        }
        replica = value
        publish()
        if !hasRead { hasRead = true }
    }

    /// The read with the live overlays applied; publishes only a change.
    private func publish(now: Date = Date()) {
        var next = replica
        if let overlays {
            next = replica.applying(overlays.reconcile(with: replica, now: now), matched: overlays.matched)
            scheduleDeadline(overlays.nextDeadline)
        }
        if next != snapshot {
            snapshot = next
            onSnapshot?(next)
        }
        recount()
    }

    private func scheduleDeadline(_ deadline: Date?) {
        deadlineTask?.cancel()
        guard let deadline else {
            deadlineTask = nil
            return
        }
        let delay = max(0, deadline.timeIntervalSinceNow)
        deadlineTask = Task { [weak self] in
            try? await Task.sleep(for: .seconds(delay))
            guard !Task.isCancelled else { return }
            self?.publish()
        }
    }

    /// Re-reads `typingSource` and observes it again for its next change.
    private func observeTyping() {
        let value = withObservationTracking {
            typingSource()
        } onChange: { [weak self] in
            Task { @MainActor in self?.observeTyping() }
        }
        if value.deviceID != typingDevice { typingDevice = value.deviceID }
        if value.requested != typingRequested { typingRequested = value.requested }
        recount()
    }

    private func recount() {
        let waiting = snapshot.waitingCount(typing: typing)
        if waiting != waitingCount {
            waitingCount = waiting
        }
    }
}
