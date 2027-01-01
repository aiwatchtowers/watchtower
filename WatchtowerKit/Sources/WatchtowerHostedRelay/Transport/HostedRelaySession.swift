import Foundation
import os
import WatchtowerRelayProto

/// The one relay socket of the device (R2). The relay displaces an older socket of the same
/// device (`GoingAway`, close 1001), so two hubs, or a hub and a pairing slot, each with a
/// socket of its own would knock each other off in a loop. Every relay object of the process
/// attaches here instead:
/// - the socket is `client.connect(zones:)` with the union of the owners' zones, opened by the
///   first `attach` and closed by the last `detach`; an attach or detach in between is a
///   `setZones` (every reconnect subscribes the whole union);
/// - a zone event (`zoneChanged`, `zoneRefused`) goes to the owners of that zone only, each
///   once; `connected`, `disconnected` and `stopped` go to every owner; `stopped` also detaches
///   them all (an owner attaches again when it wants the socket again);
/// - account-level signals go to `events`, once per signal however many owners there are.
///
/// Each owner has its own ordered inbox, so a slow handler (a pull) never holds the others' events.
public actor HostedRelaySession {
    static let logger = Logger(subsystem: "WatchtowerKit", category: "HostedRelay")
    /// `events` keeps the newest this many while nobody reads.
    static let eventBuffer = 256
    /// The most record bytes (framed as the relay counts them, `recordBytes`) of zone events one owner's inbox holds unread: an event past it is
    /// delivered without its records, so its owner reads the zone (the relay's own lane bound, `MAX_LANE_BYTES`).
    static let inboxRecordBytes = 1 << 20

    nonisolated public let client: HostedRelayClient
    /// Account-level relay signals: socket controls (`ENTITLEMENT_EXPIRED`, `SUBSCRIPTION_MOVED`,
    /// `SLOT_REMOVED`; `PAIRING_OPENED` is never sent to a phone), `.entitlementInactive`,
    /// `.unsupportedVersion`, `.attestation(…)` and the socket's `.reachable(Bool)`. For one reader.
    /// Level-like: a latched case (`.entitlementInactive`, `.unsupportedVersion`, `.attestation`)
    /// is reported once per state, not once per transport or per reconnect; its repeat is dropped
    /// until `.reachable(true)` or another latched case comes. Controls are never dropped.
    nonisolated public let events: AsyncStream<HostedRelayEvent>
    nonisolated private let sink: AsyncStream<HostedRelayEvent>.Continuation
    /// A private session's transport (`HostedRelayTransport(client:…)`): every account-level
    /// signal but `.reachable` is also its `relayEvents`, Phase 2's one-transport shape.
    nonisolated private let mirror: AsyncStream<HostedRelayEvent>.Continuation?
    /// The latched case `events` last reported (nil after `.reachable(true)`).
    nonisolated private let latched = OSAllocatedUnfairLock<HostedRelayEvent?>(initialState: nil)

    private struct Owner {
        var zones: [String]
        let inbox: AsyncStream<HostedRelayClientEvent>.Continuation
        /// The record bytes of the zone events waiting in `inbox`.
        let waiting: OSAllocatedUnfairLock<Int>
        let reader: Task<Void, Never>
    }

    private var owners: [ObjectIdentifier: Owner] = [:]
    /// Owners in attach order: the order of the union.
    private var order: [ObjectIdentifier] = []
    private(set) var connection: HostedRelayConnection? {
        didSet {
            let connection = connection
            currentConnection.withLock { $0 = connection }
        }
    }
    /// `connection`, for a reader that cannot wait for the actor (`isSubscribed`).
    nonisolated private let currentConnection = OSAllocatedUnfairLock<HostedRelayConnection?>(initialState: nil)
    private var opening = false
    /// `end()` ran: no socket opens again.
    private var ended = false
    /// The ending of the session this one replaces: the first dial waits for it, so the old socket is closed first.
    private var previous: Task<Void, Never>?
    /// The dial in flight (`open`): `end()` waits for it, so a connection made as the session ends is closed first.
    private var dialing: Task<Void, Never>?
    /// The socket closes in flight, by connection: `end()` waits for them all, so a close a detach started has
    /// finished when `end()` returns.
    private var closing: [ObjectIdentifier: Task<Void, Never>] = [:]
    private var socketReader: Task<Void, Never>?
    private var accountRead: Task<Void, Never>?
    /// The zone set last handed to the connection, and whether a hand-over is in flight.
    private var sentZones: [String] = []
    private var syncingZones = false
    /// The socket's reachability last published (`reachabilityKnown` false before any).
    private var reachable = false
    private var reachabilityKnown = false
    /// The open connection's last `.connected` / `.disconnected`: nil before its first `connected`.
    private var socketState: HostedRelayClientEvent?
    /// The wake in flight on the open connection, fired when it ends: every hub's return to the foreground joins it.
    /// Cleared when that connection goes (`close`, `.stopped`), so a wake after a new attach probes the new socket.
    private var waking: WakeRun?
    /// How a wake probes a connection: `HostedRelayConnection.wake`; a test holds it to keep a wake in flight.
    private let probe: @Sendable (HostedRelayConnection) async -> RelayWakeVerdict

    /// One wake of one connection and, once it ended, what it found.
    private final class WakeRun: @unchecked Sendable {
        let connection: HostedRelayConnection
        let done = Latch()
        /// Set on the session's actor before `done` fires; read only after it fired.
        var verdict: RelayWakeVerdict?

        init(connection: HostedRelayConnection) {
            self.connection = connection
        }
    }

    public init(client: HostedRelayClient) {
        self.init(client: client, mirror: nil)
    }

    /// A session that replaces an ended one: it dials only once `previous` (the old session's `end()`) finished, so
    /// the device never has the old socket and the new one at once.
    public init(client: HostedRelayClient, after previous: Task<Void, Never>?) {
        self.init(client: client, mirror: nil, after: previous)
    }

    init(
        client: HostedRelayClient,
        mirror: AsyncStream<HostedRelayEvent>.Continuation?,
        after previous: Task<Void, Never>? = nil,
        probe: @escaping @Sendable (HostedRelayConnection) async -> RelayWakeVerdict = { await $0.wake() }
    ) {
        self.client = client
        self.previous = previous
        self.mirror = mirror
        self.probe = probe
        (events, sink) = AsyncStream.makeStream(bufferingPolicy: .bufferingNewest(Self.eventBuffer))
    }

    deinit {
        sink.finish()
        socketReader?.cancel()
        accountRead?.cancel()
        for owner in owners.values {
            owner.inbox.finish()
            owner.reader.cancel()
        }
        if let connection { Task { await connection.close() } }
    }

    // MARK: - Owners

    /// Adds `zones` for `owner` to the one connection and routes their events to `handler`
    /// (attaching again replaces the owner's zones and handler). Opens the socket on first use.
    func attach(
        owner id: ObjectIdentifier, zones: [String], handler: @escaping @Sendable (HostedRelayClientEvent) async -> Void
    ) async {
        if let old = owners[id] {
            old.inbox.finish()
            old.reader.cancel()
        } else {
            order.append(id)
        }
        let (stream, inbox) = AsyncStream.makeStream(of: HostedRelayClientEvent.self)
        let waiting = OSAllocatedUnfairLock(initialState: 0)
        let reader = Task {
            for await event in stream {
                let bytes = Self.recordBytes(event)
                if bytes > 0 { waiting.withLock { $0 -= bytes } }
                await handler(event)
            }
        }
        owners[id] = Owner(zones: zones, inbox: inbox, waiting: waiting, reader: reader)
        if ended { return stopOwners(.unreachable) }
        // A late owner learns the open socket's state at once.
        if connection != nil, let socketState { inbox.yield(socketState) }
        if connection == nil {
            await open()
        } else {
            await syncZones()
        }
    }

    /// Removes `owner`; the last owner gone closes the socket. Its zones stay subscribed on the
    /// relay until the next connect, their events unreported.
    func detach(owner id: ObjectIdentifier) async {
        guard let owner = owners.removeValue(forKey: id) else { return }
        order.removeAll { $0 == id }
        owner.inbox.finish()
        owner.reader.cancel()
        if owners.isEmpty {
            await close()
        } else {
            await syncZones()
        }
    }

    /// Ends the session for good (`SharedRelaySession.reset()` before the phone's account deletion wipes its identity):
    /// the socket closes, every owner gets `.stopped(.unreachable)` and is detached, and an owner attaching later is
    /// stopped the same way at once. No socket opens again; an op still goes over HTTPS on `client`.
    public func end() async {
        ended = true
        stopOwners(.unreachable)
        await dialing?.value
        await close()
        for close in closing.values { await close.value }
    }

    /// Subscribes `owner`'s `zones` again: a zone the socket refused (dropped from the union at the refusal) that
    /// its owner can read again, e.g. once the hub made the phone a reader (Phase 3 R5). An owner not attached is
    /// ignored; a zone refused again is dropped again.
    func resubscribe(owner id: ObjectIdentifier, zones: [String]) async {
        guard owners[id] != nil else { return }
        owners[id]?.zones = zones
        await syncZones()
    }

    // MARK: - Account-level signals

    /// Yields `event` on `events`, dropping a latched case's repeat (and on a private session's
    /// transport, which keeps Phase 2's one notice per call).
    nonisolated func publish(_ event: HostedRelayEvent) {
        let repeated = latched.withLock { last in
            switch event {
            case .reachable(true):
                last = nil
            case .entitlementInactive, .unsupportedVersion, .attestation:
                if last == event { return true }
                last = event
            default:
                break
            }
            return false
        }
        if !repeated { sink.yield(event) }
        if case .reachable = event { return }
        mirror?.yield(event)
    }

    /// Publishes an error that stops the relay (`.unsupportedVersion`, an App Attest
    /// `.notSupported`/`.updateRequired`, `ACCOUNT_DELETED`); false for any other.
    @discardableResult
    nonisolated func publishStop(_ error: HostedRelayError) -> Bool {
        switch error {
        case .unsupportedVersion:
            publish(.unsupportedVersion)
        case .server(code: .accountDeleted, _):
            publish(.accountDeleted)
        case .attestation(.notSupported), .attestation(.updateRequired):
            if case .attestation(let outcome) = error { publish(.attestation(outcome)) }
        default:
            return false
        }
        return true
    }

    /// `get_account_state`: an entitlement that does not pay is `.entitlementInactive`.
    func readAccountState() async {
        do {
            let state = try await accountState()
            let inactive: [Relay_V1_EntitlementKind] = [Relay_V1_EntitlementKind.none, .expired, .revoked]
            if inactive.contains(state.entitlement.state) { publish(.entitlementInactive) }
        } catch {
            if let error = error as? HostedRelayError, publishStop(error) { return }
            Self.logger.error("relay account state failed")
        }
    }

    // MARK: - Wake (live link R6)

    /// The app became active (`HostedRelayConnection.wake`): the socket is pinged; with no pong within
    /// `HostedRelayConnection.wakePingDeadline` it is dropped at once (the reads go over HTTPS) and a second socket is
    /// dialled in the background; a connection waiting out a reconnect backoff dials at once. Returns at most the ping
    /// deadline later; a wake already in flight is joined. Nothing without a connection (nobody wants the socket).
    ///
    /// Returns what the wake this call ran or joined found (board #3119): nil without a connection, or when this
    /// caller's wait was cancelled before it ended. Each caller gets its own wake's answer, never a later one's.
    /// Only a wake of the open connection is joined: one still running on a connection closed since (the last owner
    /// left, then a new one attached) answers only its own callers.
    @discardableResult
    public func wake() async -> RelayWakeVerdict? {
        guard let connection else { return nil }
        // Each caller's wait is cancellable on its own (the app left): the shared wake goes on for the others.
        if let waking, waking.connection === connection { return await Self.outcome(of: waking) }
        let run = WakeRun(connection: connection)
        waking = run
        let probe = probe
        Task {
            let verdict = await probe(connection)
            await self.wakeEnded(run, verdict)
        }
        return await Self.outcome(of: run)
    }

    private static func outcome(of run: WakeRun) async -> RelayWakeVerdict? {
        await run.done.wait()
        return Task.isCancelled ? nil : run.verdict
    }

    private func wakeEnded(_ run: WakeRun, _ verdict: RelayWakeVerdict) {
        run.verdict = verdict
        if waking === run { waking = nil }
        run.done.fire()
    }

    // MARK: - The socket

    /// Dials with the union; an attach while dialing only adds its zones, handed over after. Behind the ending of a
    /// session this one replaces, only the dial waits for it: the caller returns at once (its HTTPS work goes on).
    private func open() async {
        guard !opening else { return }
        opening = true
        let dial = Task { await self.dial() }
        dialing = dial
        if previous == nil { await dial.value }
    }

    private func dial() async {
        if let previous {
            await previous.value
            self.previous = nil
        }
        guard !ended, !owners.isEmpty else {
            opening = false
            return
        }
        let zones = union()
        let connection = await client.connect(zones: zones)
        opening = false
        guard !ended, !owners.isEmpty, self.connection == nil else {
            await closeTracked(connection)
            return
        }
        self.connection = connection
        socketState = nil
        sentZones = zones
        let events = connection.events
        socketReader = Task { [weak self] in
            for await event in events {
                await self?.route(event, from: connection)
            }
        }
        await syncZones()
    }

    /// Whether the session's socket has `zone` subscribed now.
    nonisolated func isSubscribed(_ zone: String) -> Bool {
        currentConnection.withLock { $0 }?.isSubscribed(zone) ?? false
    }

    private func close() async {
        socketReader?.cancel()
        socketReader = nil
        accountRead?.cancel()
        accountRead = nil
        sentZones = []
        socketState = nil
        waking = nil
        guard let connection else { return }
        self.connection = nil
        await closeTracked(connection)
    }

    /// Closes `connection`, listed in `closing` until it finished.
    private func closeTracked(_ connection: HostedRelayConnection) async {
        let id = ObjectIdentifier(connection)
        let close = Task { await connection.close() }
        closing[id] = close
        await close.value
        closing[id] = nil
    }

    /// Hands the union to the connection until it has the current one; one hand-over at a time,
    /// so an older union never lands after a newer one.
    private func syncZones() async {
        guard !syncingZones else { return }
        syncingZones = true
        while let connection, sentZones != union() {
            let zones = union()
            sentZones = zones
            await connection.setZones(zones)
        }
        syncingZones = false
    }

    private func union() -> [String] {
        var seen = Set<String>()
        return order.flatMap { owners[$0]?.zones ?? [] }.filter { seen.insert($0).inserted }
    }

    private func route(_ event: HostedRelayClientEvent, from source: HostedRelayConnection) async {
        guard source === connection else { return }
        switch event {
        case let .zoneChanged(zone, seq, _):
            let bytes = Self.recordBytes(event)
            for id in owners(of: zone) {
                guard let owner = owners[id] else { continue }
                // An owner busy with a pull holds what it has not read: bounded, the rest come record-less.
                let fits = bytes == 0 || owner.waiting.withLock { waiting in
                    guard waiting + bytes <= Self.inboxRecordBytes else { return false }
                    waiting += bytes
                    return true
                }
                owner.inbox.yield(fits ? event : .zoneChanged(zone: zone, seq: seq))
            }
        case .zoneRefused(let zone, _):
            deliver(event, to: owners(of: zone))
            // The connection dropped it from its set: so does the union.
            for id in order { owners[id]?.zones.removeAll { $0 == zone } }
            sentZones.removeAll { $0 == zone }
        case let .control(kind, detail):
            publish(.control(kind: kind, detail: detail))
        case .connected:
            socketState = event
            deliver(event, to: order)
            setReachable(true)
            accountRead?.cancel()
            accountRead = Task { await self.readAccountState() }
        case .disconnected:
            socketState = event
            deliver(event, to: order)
            setReachable(false)
        case .stopped(let error):
            socketReader = nil
            accountRead?.cancel()
            accountRead = nil
            self.connection = nil
            waking = nil
            socketState = nil
            sentZones = []
            setReachable(false)
            publishStop(error)
            stopOwners(error)
        }
    }

    /// Hands `.stopped(error)` to every owner, last, and detaches them all.
    private func stopOwners(_ error: HostedRelayError) {
        let stopped = order.compactMap { owners[$0] }
        owners = [:]
        order = []
        for owner in stopped {
            owner.inbox.yield(.stopped(error))
            owner.inbox.finish()
        }
    }

    private func owners(of zone: String) -> [ObjectIdentifier] {
        order.filter { owners[$0]?.zones.contains(zone) == true }
    }

    /// The record bytes waiting unread in `owner`'s inbox.
    func unreadRecordBytes(owner id: ObjectIdentifier) -> Int {
        owners[id]?.waiting.withLock { $0 } ?? 0
    }

    /// What a record costs in an event besides its strings (the relay's `RECORD_OVERHEAD_BYTES`).
    static let recordOverheadBytes = 32

    /// The bytes of a zone event's records as the relay frames them (its `recordFrameBytes`: envelope, name,
    /// zone and attachment id plus a fixed overhead, so many tiny records count too); 0 for any other event.
    private static func recordBytes(_ event: HostedRelayClientEvent) -> Int {
        guard case .zoneChanged(_, _, let records) = event else { return 0 }
        return records.reduce(0) { sum, record in
            sum + record.envelope.count + record.name.utf8.count + record.zone.utf8.count
                + record.attachmentID.utf8.count + recordOverheadBytes
        }
    }

    private func deliver(_ event: HostedRelayClientEvent, to ids: [ObjectIdentifier]) {
        for id in ids { owners[id]?.inbox.yield(event) }
    }

    private func setReachable(_ value: Bool) {
        guard !reachabilityKnown || reachable != value else { return }
        reachabilityKnown = true
        reachable = value
        publish(.reachable(value))
    }
}
