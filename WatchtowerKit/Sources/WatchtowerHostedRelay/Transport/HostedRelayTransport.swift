import Foundation
import os
import WatchtowerRelayProto
import WatchtowerSync

/// The phone's transport over the hosted relay (spec §7; R4–R11): `.data` is the paired Mac's
/// data zone (`data/<mac>`, read only), `.relay` the phone's mailbox with that Mac
/// (`relay/<mac>/<phone>`). Server pages are buffered into `TransportStore` (R5), so consumers
/// keep local change tokens, compaction and the asset stash. Plain `save`/`delete` queue durably
/// and go out on a flush; `ConditionalTransport` calls go straight to the relay after the queue
/// (R8). Mirrors the Go hub's `internal/hub/transport/relay` (same relay commit). In
/// `.pairing(slot:)` mode both lanes are `pair/<slot>` (R3 of Phase 3; `HostedRelayTransportMode`).
///
/// After an App Attest `.notSupported`/`.updateRequired` the transport is stopped until
/// `start()`: no login, register or request; queued writes stay queued. After `.retryLater`
/// every call answers without the attestor or the network until the deadline.
///
/// The socket is the device's one `HostedRelaySession` (R2): `init(session:…)` shares it with
/// every other relay object of the process, and account-level signals go to `session.events`;
/// `init(client:…)` builds a private session whose account-level signals are also `relayEvents`.
public actor HostedRelayTransport: LiveTransport, ConditionalTransport, CompactingTransport, InitialLoadReporting {
    static let logger = Logger(subsystem: "WatchtowerKit", category: "HostedRelay")
    /// How long a resync the relay refused partway waits before it starts again (`start()` ends
    /// the wait at once).
    static let resyncStallHold: TimeInterval = 3_600
    /// Records asked for per `changes` page: the relay's own cap.
    static let pageLimit: UInt32 = 500
    /// `relayEvents` keeps the newest this many while nobody reads (the client's event buffer).
    static let eventBuffer = 256

    let client: HostedRelayClient
    let session: HostedRelaySession
    let store: TransportStore
    let energy: EnergyCounter?
    let maxAttachmentBytes: Int64
    let clock: any RelayClock
    nonisolated let mode: HostedRelayTransportMode
    nonisolated let dataZone: String
    nonisolated let mailboxZone: String

    /// Relay-only signals (R11), for one reader: `.forbidden(zone:)` and `.reachable`, plus the
    /// account-level ones when the session is private (`init(client:…)`).
    nonisolated public let relayEvents: AsyncStream<HostedRelayEvent>
    let relayEventSink: AsyncStream<HostedRelayEvent>.Continuation

    /// This transport's owner identity on the session; kept alive by the deinit's detach.
    let owner = SessionOwner()
    /// Attached to the session (its socket wanted); cleared by `stop()` and by a `.stopped` socket.
    var attached = false
    /// Counts this transport's attaches: a `.stopped` routed to an earlier one is stale.
    var attachGeneration = 0
    /// The relay zones the socket refused for the current attach (the session dropped them from its union):
    /// subscribed again after the next successful pull of their lane (`resubscribeIfRefused`).
    var refusedZones: Set<String> = []
    /// Set by an App Attest `.notSupported`/`.updateRequired`; cleared by `start()`.
    var stoppedBy: HostedRelayAttestError?
    /// Set by an App Attest `.retryLater`; cleared by `start()` and by an op that reached the relay.
    var loginNotBefore: Date?
    /// Whether the last op reached the relay (`reachabilityKnown` false before any).
    var reachable = false
    /// The debug meter of this transport's relay traffic and wakes (a no-op in Release).
    var traffic = RelayTrafficMeter()
    var reachabilityKnown = false

    /// The pull in flight and the zones it still owes (`HostedRelayTransport+Pull.swift`).
    var pullTask: Task<Void, any Error>?
    /// Fired once a caller asked the pull in flight to read over HTTPS (`pull(only:overHTTPS:)`); a new one per pull.
    var pullOverHTTPS = Latch()
    var zonesToPull: Set<CloudZoneID> = []
    /// The pull's waker, waiting for a zone owed mid-pull, and a wake that came before it waited (`runLanes`).
    var laneWake: CheckedContinuation<Void, Never>?
    var laneWakeOwed = false
    /// The pulls socket events started or joined, each with its watcher (`pullForEvent`), and the zones owed by
    /// events that came while a cancelled pull was still ending.
    var eventPullWatchers: [Task<Void, any Error>: Task<Void, Never>] = [:]
    var zonesAfterCancelledPull: Set<CloudZoneID> = []
    var afterCancelledPullWatcher: Task<Void, Never>?
    /// The current after-cancel watcher's token: the attach's end moves it on, so a stale watcher touches nothing.
    var afterCancelledPullToken = 0
    /// Zones an event of the live attach owes whose lane has not started since (`runLanes` removes a zone as its lane
    /// starts, `endAttach` all of them): after a failure they start beside a lane still running, or are read once more
    /// when the pull has ended (`drainPulls`); the failed lane itself never.
    var eventOwedZones: Set<CloudZoneID> = []
    /// Since when a socket event has owed each zone a read not yet started (board #3119: a lane that ends a second or
    /// more after its event logs the wait). Set by `pullForEvent` (the earliest event wins), taken when the zone's lane
    /// starts; kept through a failed pull's rescue and while the zone waits for a cancelled pull to end.
    var eventOwedSince: [CloudZoneID: ContinuousClock.Instant] = [:]
    /// Tests: a lane started for a zone an event owed, with that event's time.
    var laneTookEvent: (@Sendable (CloudZoneID, ContinuousClock.Instant) -> Void)?
    /// Until when a stalled resync of a zone waits (`HostedRelayTransport+Pull.swift`).
    var resyncHolds: [CloudZoneID: Date] = [:]
    /// `pullZone`'s runs, counted as they begin; and each zone's latest run and whether it read the zone (false: a
    /// resync on hold skipped it). `pullReporting` judges its own pull from the runs begun after it owed the zones
    /// (board #3119), never from a later look at the hold.
    var zoneRuns = 0
    var zoneRunOutcomes: [CloudZoneID: (run: Int, read: Bool)] = [:]
    /// The flush in flight and how many flushes have started (`HostedRelayTransport+Save.swift`).
    var flushTask: Task<FlushStop?, any Error>?
    var flushStarts = 0
    /// `start()` asked for the socket and `stop()` has not: a socket that could not be dialed
    /// then (an attestation backoff) is dialed after the next successful pull or flush.
    var wantsSocket = false

    var eventHandler: (@Sendable (TransportEvent) -> Void)?
    var accountResetHandler: (@Sendable () -> Void)?
    var engineFetchedHandler: (@Sendable () -> Void)?
    var pageBufferedHandler: (@Sendable (CloudZoneID) -> Void)?
    var progressHandler: (@Sendable () -> Void)?
    /// Per zone, the highest `recordSeq` whose attachment download was reported as progress, under the store's resync
    /// generation it was reached in (`HostedRelayTransport+Pull.swift`, #2771). In memory: a new process starts over,
    /// as the store's generations do.
    var progressMarks: [CloudZoneID: (generation: UInt64, seq: UInt64)] = [:]

    /// Binds `store` to the relay Mac `macDeviceID` first: a store bound to CloudKit or to
    /// another Mac throws `TransportStoreError.boundToAnotherRoute` before any request.
    /// `maxAttachmentBytes`: the largest attachment a pull downloads (the relay's default cap,
    /// Go `MaxAttachmentBytes`).
    /// With a private session: the socket is this transport's alone (Phase 2's shape).
    public init(
        client: HostedRelayClient,
        store: TransportStore,
        macDeviceID: String,
        energy: EnergyCounter? = nil,
        maxAttachmentBytes: Int64 = 100 << 20
    ) throws {
        let events = AsyncStream.makeStream(of: HostedRelayEvent.self, bufferingPolicy: .bufferingNewest(Self.eventBuffer))
        try self.init(
            session: HostedRelaySession(client: client, mirror: events.continuation), events: events, store: store,
            macDeviceID: macDeviceID, mode: .hub, energy: energy, maxAttachmentBytes: maxAttachmentBytes)
    }

    /// On the device's shared `session` (R2): its socket carries this transport's zones.
    /// `mode` `.pairing(slot:)`: both lanes are `pair/<slot>` (R3), on the same store binding (the
    /// Mac), so after `promote_pairing` a `.hub` transport goes on with the same store; a lane whose
    /// relay zone changed starts the new zone from 0 (`TransportStore.adoptRelayZones`: a hello
    /// still queued for a pair zone is dropped; writes queued for another old zone throw
    /// `TransportStoreError.queuedWritesForAnotherZone` before any request).
    public init(
        session: HostedRelaySession,
        store: TransportStore,
        macDeviceID: String,
        mode: HostedRelayTransportMode = .hub,
        energy: EnergyCounter? = nil,
        maxAttachmentBytes: Int64 = 100 << 20
    ) throws {
        try self.init(
            session: session,
            events: AsyncStream.makeStream(of: HostedRelayEvent.self, bufferingPolicy: .bufferingNewest(Self.eventBuffer)),
            store: store, macDeviceID: macDeviceID, mode: mode, energy: energy, maxAttachmentBytes: maxAttachmentBytes)
    }

    private init(
        session: HostedRelaySession,
        events: (stream: AsyncStream<HostedRelayEvent>, continuation: AsyncStream<HostedRelayEvent>.Continuation),
        store: TransportStore,
        macDeviceID: String,
        mode: HostedRelayTransportMode,
        energy: EnergyCounter?,
        maxAttachmentBytes: Int64
    ) throws {
        let zones: (data: String, mailbox: String)
        switch mode {
        case .hub:
            zones = (HostedRelayZones.data(mac: macDeviceID), HostedRelayZones.mailbox(mac: macDeviceID, phone: session.client.deviceID))
        case .pairing(let slot):
            zones = (HostedRelayZones.pair(slot: slot), HostedRelayZones.pair(slot: slot))
        }
        _ = try store.adoptRelayBinding(macDeviceID: macDeviceID, hubID: nil)
        try store.adoptRelayZones([.data: zones.data, .relay: zones.mailbox])
        self.client = session.client
        self.session = session
        self.store = store
        self.energy = energy
        self.maxAttachmentBytes = maxAttachmentBytes
        self.clock = session.client.clock
        self.mode = mode
        (self.dataZone, self.mailboxZone) = zones
        (relayEvents, relayEventSink) = events
    }

    deinit {
        relayEventSink.finish()
        // `owner` rides along, so its identifier is not reused before the detach.
        Task { [session, owner] in await session.detach(owner: ObjectIdentifier(owner)) }
    }

    // MARK: - CloudSyncTransport

    /// Queues `records` for the next flush (R8). Only the mailbox is writable: a `.data` record
    /// throws `HostedRelayError.server(code: .forbidden, …)` and nothing is queued.
    public func save(_ records: [CloudRecord]) async throws {
        guard records.allSatisfy({ $0.zone == .relay }) else { throw Self.forbidden }
        try store.enqueueSave(records)
    }

    public func delete(recordNames: [String], in zone: CloudZoneID) async throws {
        guard zone == .relay else { throw Self.forbidden }
        try store.enqueueDelete(recordNames: recordNames, zone: zone)
    }

    /// Served from the local buffer (R5).
    public func changes(in zone: CloudZoneID, since token: CloudChangeToken?) async throws -> CloudChangeBatch {
        try store.changes(in: zone, since: token)
    }

    /// False while a pull is paging or the data zone's first pull / a resync has pages left (that state is
    /// persisted, so a pull that failed midway or an app restart still reads as loading); the buffer is whole
    /// only after the load's last page.
    public func dataLoadComplete() async -> Bool {
        guard pullTask == nil else { return false }
        // Cursor 0 and no marker: the first pull has not started, so what the buffer holds is not a load.
        guard let cursor = try? store.relayCursor(zone: .data), cursor > 0 else { return false }
        return !((try? store.relayResyncPending(.data)) ?? true)
    }

    public func compact(in zone: CloudZoneID, keepSince token: CloudChangeToken) async throws {
        try store.compactEvents(in: zone, keepSince: token)
    }

    // MARK: - LiveTransport

    /// Registers when this client has not yet, connects with both zones, flushes and pulls.
    /// Clears an attestation stop and backoff (the app came to the foreground).
    public func start() async {
        stoppedBy = nil
        loginNotBefore = nil
        wantsSocket = true
        for zone in CloudZoneID.allCases { resyncHolds[zone] = .distantPast }
        // Only a register that went out counts as a call: an id the client reuses contacts nothing, so says nothing
        // about reachability (the client alone decides reuse).
        if !attached {
            do {
                if try await client.registerIfNeeded().contacted { setReachable(true) }
            } catch {
                await note(error, zone: nil)
                Self.logger.error("relay start: register failed")
            }
        }
        guard held() == nil else { return }
        await connectIfWanted()
        await sendNow()
        do {
            try await pull()
        } catch {
            Self.logger.error("relay start: pull failed")
        }
    }

    /// Detaches from the session (the last owner's detach closes the socket). Queued writes stay queued.
    public func stop() async {
        wantsSocket = false
        await detachFromSession()
    }

    /// The device's one socket is checked before the return's fetch (live link R6, `HostedRelaySession.wake`);
    /// nothing while this transport does not want the socket.
    public func wake() async {
        await wakeReporting()
    }

    /// `wake`, returning what this wake found (board #3119): nil while this transport does not want the socket, with
    /// no connection, or when the caller was cancelled before the wake ended.
    @discardableResult
    public func wakeReporting() async -> RelayWakeVerdict? {
        guard wantsSocket else { return nil }
        return await session.wake()
    }

    /// Flushes the plain queue; a stopped flush re-reads its zone.
    public func sendNow() async {
        guard held() == nil else { return }
        do {
            if let stop = try await flush() {
                await reread(stop.zone)
            } else {
                await connectIfWanted()
            }
        } catch {
            Self.logger.error("relay flush: the send queue could not be read")
        }
    }

    /// Flushes the plain queue, then pulls both zones over HTTPS. Throws `HostedRelayError` as
    /// the client does (a held or stopped transport throws `.attestation`).
    public func pull() async throws {
        _ = try await pullReporting()
    }

    /// `pull`, `.read` only when every zone's run begun for it read the zone (board #3119): a zone a stalled
    /// resync's hold skipped is `.held`, even when the hold ran out before the pull ended. The outcomes are read
    /// after this pull's awaits, so the verdict means "every zone was read by a run that began after this pull
    /// began and ended before it returned" — not necessarily this pull's own run. On purpose: a later pull's run
    /// that reads a zone this one skipped makes it `.read`, which is true (the zone's data is in the store when the
    /// verdict is given); a later run that stalls makes a zone this one read `.held`, which is conservative.
    public func pullReporting() async throws -> PullReach {
        try gate()
        _ = try await flush()
        let owedAfter = zoneRuns
        try await pullZones(Set(CloudZoneID.allCases))
        await connectIfWanted()
        let read = CloudZoneID.allCases.allSatisfy { zone in
            zoneRunOutcomes[zone].map { $0.run > owedAfter && $0.read } ?? false
        }
        return read ? .read : .held
    }

    /// One HTTPS `pull()` of both zones: a pull in flight (a socket's one-zone pull) is joined
    /// with both zones owed, never just awaited. A held transport does nothing (as CloudKit's
    /// throttle does).
    public func fetchForPush(since: Date, grace: TimeInterval, pollOnFallback: Bool) async throws {
        guard held() == nil else { return }
        traffic.recordWake()
        defer { traffic.logPass(to: Self.logger) }
        try await pull()
    }

    /// `.available` once the last op reached the relay, else `.unavailable("relay")`.
    public func availability() async -> CloudAvailability {
        reachable && stoppedBy == nil ? .available : .unavailable("relay")
    }

    /// `MAILBOX_QUOTA_EXCEEDED` → `.quotaExceeded` (R11).
    public func setEventHandler(_ handler: (@Sendable (TransportEvent) -> Void)?) async {
        eventHandler = handler
    }

    /// Kept, never fired: the relay has no account reset the phone must wipe for.
    public func setAccountResetHandler(_ handler: (@Sendable () -> Void)?) async {
        accountResetHandler = handler
    }

    /// Fired after a pull that buffered anything.
    /// Tests: sees each lane started for an event's zone, with the event's time.
    func observeLaneEvents(_ observer: (@Sendable (CloudZoneID, ContinuousClock.Instant) -> Void)?) {
        laneTookEvent = observer
    }

    public func setEngineFetchedHandler(_ handler: (@Sendable () -> Void)?) async {
        engineFetchedHandler = handler
    }

    /// Fired after each page a pull stored that changed or deleted anything (#2758), with the page's zone (#2771).
    public func setPageBufferedHandler(_ handler: (@Sendable (CloudZoneID) -> Void)?) async {
        pageBufferedHandler = handler
    }

    /// Fired after each attachment a pull downloaded past the zone's progress mark (#2771).
    public func setProgressHandler(_ handler: (@Sendable () -> Void)?) async {
        progressHandler = handler
    }

    // MARK: - The socket

    /// A socket event the session routed here: a zone change whose records continue the zone's
    /// cursor is buffered from the event (`inlineRefusal`), any other is a pull of that zone (R9; the
    /// connection sends a record-less one per zone after every connect, so a reconnect pulls
    /// both), a connect flushes the plain queue, a refusal goes to `relayEvents`. Controls and the
    /// account state are the session's (`session.events`).
    /// `generation`: the attach the event was routed to (nil: the current one).
    func handle(_ event: HostedRelayClientEvent, generation: Int? = nil) async {
        switch event {
        case let .zoneChanged(zone, seq, records):
            // An event of an earlier attach, or one a reader dequeued before this transport detached (`stop()`),
            // starts no read: nothing would cancel it. Nil is a direct call, the current attach.
            if let generation, generation != attachGeneration || !attached { return }
            // The lanes the event's own records do not bring up to date are read (live link R1).
            var refusals: [String] = []
            let lanes = cloudZones(zone).filter { lane in
                guard let refusal = inlineRefusal(zone: lane, seq: seq, records: records) else { return false }
                refusals.append("\(Self.kind(lane)) \(refusal.rawValue)")
                return true
            }
            guard !lanes.isEmpty else { return }
            // One line per event that costs a read, never per record (board #3119).
            Self.logger.info("relay event read, not applied inline: \(refusals.joined(separator: ", "), privacy: .public)")
            // Never awaits the pull: the session delivers this owner's events one at a time, and a mailbox event
            // (the Mac's heartbeat copy) must reach the running pull while a long data-zone read goes on (#2771).
            pullForEvent(lanes)
        case let .zoneRefused(zone, error):
            if generation == nil || generation == attachGeneration { refusedZones.insert(zone) }
            // A pair zone is both lanes: the refusal is noted once, for the relay lane (the hello's).
            await note(error, zone: cloudZones(zone).last)
        case .control:
            break
        case .connected:
            setReachable(true)
            // Rows queued while the socket was down go out now (the flush is single-flight).
            await sendNow()
        case .disconnected:
            setReachable(false)
        case .stopped(let error):
            // A stop of an earlier attach: the current one is still attached.
            if let generation, generation != attachGeneration { return }
            // The session detached every owner and reported the stop on `session.events`.
            endAttach()
            stopped(by: error)
        }
    }

    /// `get_account_state` (the session reads it after every connect): an entitlement that does
    /// not pay is reported.
    func readAccountState() async {
        guard held() == nil else { return }
        await session.readAccountState()
    }

    /// Attaches to the session when `start()` wants the socket, unless stopped or held.
    func connectIfWanted() async {
        guard wantsSocket, !attached, held() == nil else { return }
        attached = true
        attachGeneration += 1
        refusedZones = []
        let generation = attachGeneration
        let id = ObjectIdentifier(owner)
        await session.attach(owner: id, zones: socketZones) { [weak self] event in
            await self?.handle(event, generation: generation)
        }
        // A `stop()` while attaching.
        if !wantsSocket || !attached { await session.detach(owner: id) }
    }

    func detachFromSession() async {
        guard attached else { return }
        endAttach()
        await session.detach(owner: ObjectIdentifier(owner))
    }

    /// The one end of an attach, by this side (`detachFromSession`) or by a stopped socket, in one step on the actor.
    /// The pulls its events started or joined are cancelled, and every zone its events still owe is dropped: what a
    /// pull reads for an event after it ends (`drainPulls`, `pullAfterCancelledPull`) is always the live attach's,
    /// never an earlier one's.
    private func endAttach() {
        attached = false
        // The pull itself, not its watcher: a watcher not started yet would cancel it late, under the next attach.
        for pull in eventPullWatchers.keys { pull.cancel() }
        eventOwedZones = []
        eventOwedSince = [:]
        afterCancelledPullWatcher?.cancel()
        afterCancelledPullWatcher = nil
        afterCancelledPullToken += 1
        zonesAfterCancelledPull = []
    }

    /// The relay zones this transport's socket subscribes (one for a pair zone).
    nonisolated var socketZones: [String] {
        dataZone == mailboxZone ? [dataZone] : [dataZone, mailboxZone]
    }

    /// After a successful pull of `zone`'s lane: a relay zone the socket refused for this attach is readable again
    /// (the HTTPS read passed the same check), so the socket subscribes it again, with no stop and start.
    func resubscribeIfRefused(_ zone: CloudZoneID) async {
        guard attached, refusedZones.remove(zoneName(zone)) != nil else { return }
        Self.logger.info("relay socket: subscribing a refused zone again, \(Self.kind(zone), privacy: .public)")
        await session.resubscribe(owner: ObjectIdentifier(owner), zones: socketZones)
    }

    /// The socket of this transport, when attached (the sim's `isLive`).
    var connection: HostedRelayConnection? {
        get async { attached ? await session.connection : nil }
    }

    // MARK: - Zones

    nonisolated func zoneName(_ zone: CloudZoneID) -> String {
        zone == .data ? dataZone : mailboxZone
    }

    /// The lanes reading relay zone `name`, in `CloudZoneID.allCases` order: both for a pair zone.
    nonisolated func cloudZones(_ name: String) -> [CloudZoneID] {
        CloudZoneID.allCases.filter { zoneName($0) == name }
    }

    /// The first lane reading relay zone `name` (in hub mode, the one).
    nonisolated func cloudZone(_ name: String) -> CloudZoneID? {
        cloudZones(name).first
    }

    /// A zone's kind for logs (never the device ids in its name).
    static func kind(_ zone: CloudZoneID) -> String {
        zone == .data ? "data" : "mailbox"
    }

    static let forbidden = HostedRelayError.server(code: .forbidden, retryAfter: nil)
}

/// A transport's identity as a session owner (`HostedRelaySession.attach`).
final class SessionOwner: Sendable {}
