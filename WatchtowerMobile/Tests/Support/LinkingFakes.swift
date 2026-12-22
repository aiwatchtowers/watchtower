import Foundation
import WatchtowerSync
@testable import WatchtowerMobile

/// A clock the link flow's waits run against: `sleep` advances `now` at
/// once, so a 60 s grant wait takes no wall time. `parked` makes every
/// sleep wait until its task is cancelled (the app killed mid-wait).
final class FakeLinkClock: LinkClock, @unchecked Sendable {
    private let lock = NSLock()
    private var current: Date
    private var sleptTotal: TimeInterval = 0
    private var monotonic: TimeInterval = 0
    private var isParked = false
    private var parkedSleeps = 0

    init(now: Date) {
        current = now
    }

    var slept: TimeInterval { lock.withLock { sleptTotal } }

    var parked: Bool {
        get { lock.withLock { isParked } }
        set { lock.withLock { isParked = newValue } }
    }

    /// Sleeps that parked (each waits for its task's cancel).
    var parks: Int { lock.withLock { parkedSleeps } }

    func now() -> Date { lock.withLock { current } }

    func uptime() -> TimeInterval { lock.withLock { monotonic } }

    func advance(by seconds: TimeInterval) {
        lock.withLock {
            current = current.addingTimeInterval(seconds)
            monotonic += seconds
        }
    }

    /// A wall-clock jump (the owner sets the time, a network sync): `now()`
    /// moves, `uptime()` does not.
    func jumpWallClock(by seconds: TimeInterval) {
        lock.withLock { current = current.addingTimeInterval(seconds) }
    }

    func sleep(for duration: Duration) async throws {
        try Task.checkCancellation()
        if parked {
            lock.withLock { parkedSleeps += 1 }
            // Ends when the test cancels the task.
            try await sleepUntilCancelled()
        }
        let seconds = Double(duration.components.seconds) + Double(duration.components.attoseconds) / 1e18
        lock.withLock {
            current = current.addingTimeInterval(seconds)
            monotonic += seconds
            sleptTotal += seconds
        }
        await Task.yield()
    }
}

/// The order the fakes saw the flow's steps in.
@MainActor
final class LinkEventLog {
    private(set) var events: [String] = []

    func append(_ event: String) {
        events.append(event)
    }
}

/// The phone's iCloud identity and share accept, scripted.
@MainActor
final class FakeLinkAccess: LinkAccess {
    var status: CloudAvailability = .available
    var userRecordNameValue = "_owner-acme"
    /// Thrown by `identity()` when set: the account read failed.
    var identityError: (any Error)?
    var acceptError: (any Error)?
    var leaveError: (any Error)?
    private(set) var accepted: [[URL]] = []
    private(set) var left: [String] = []
    /// The hub of each `leave`, in call order.
    private(set) var leftHubIDs: [String] = []
    /// Runs inside `leave`, before it returns: what arrives while the
    /// Mac's zones go away.
    var onLeave: (@MainActor () async -> Void)?
    let log: LinkEventLog

    init(log: LinkEventLog) {
        self.log = log
    }

    /// How many times the iCloud account was asked (`availability` or `identity`).
    private(set) var accountAsks = 0

    func availability() async -> CloudAvailability {
        accountAsks += 1
        return status
    }

    /// Runs inside `identity`, before it answers: what happens while the account is read.
    var onIdentity: (@MainActor () -> Void)?

    func identity() async throws -> String {
        accountAsks += 1
        onIdentity?()
        if let identityError { throw identityError }
        return userRecordNameValue
    }

    func join(_ invitation: LinkInvitation, route: HubRoute, hubID: String) async throws {
        let urls = [invitation.dataShare, invitation.relayShare].compactMap { $0.flatMap(URL.init(string:)) }
        log.append("accept \(urls.count)")
        if let acceptError { throw acceptError }
        accepted.append(urls)
    }

    func leave(route: HubRoute, hubID: String) async throws {
        guard case let .cloudKit(.shared(ownerName)) = route else { return }
        log.append("leave \(ownerName)")
        if let leaveError { throw leaveError }
        left.append(ownerName)
        leftHubIDs.append(hubID)
        await onLeave?()
    }
}

/// A transport that keeps every save in order (the in-memory transport
/// coalesces rewrites of one record name), so tests count device writes.
/// With a sealer (the phone's `SecureTransport` for the prepared hub) each
/// record is also sealed as the app's link transport does, and kept in
/// `sealed`: a record that cannot be sealed throws, as on a device.
actor SaveLogTransport: CloudSyncTransport {
    private(set) var saved: [CloudRecord] = []
    private(set) var sealed: [CloudRecord] = []
    private var sealer: SecureTransport?

    func setSealer(_ sealer: SecureTransport?) {
        self.sealer = sealer
    }

    private var saveError: (any Error)?

    func setSaveError(_ error: (any Error)?) {
        saveError = error
    }

    /// Every hello saved, in write order.
    func hellos() throws -> [DeviceHello] {
        try saved.filter { $0.kind == RelayRecordKind.hello.rawValue }.map {
            try RelayCoder.makeDecoder().decode(DeviceHello.self, from: $0.payload)
        }
    }

    /// When true, the engine's queue (`save`) holds what it is given until `releaseQueue()`, as `CKSyncEngine` may
    /// hold a send behind a fresh replica's launch pull: the scripted Mac sees none of it meanwhile. A direct save
    /// (`saveDirectly`) is not held.
    private var holdsQueue = false
    private(set) var queued: [CloudRecord] = []

    func setHoldsQueue(_ holds: Bool) {
        holdsQueue = holds
    }

    /// The launch pull ended: the held saves go out.
    func releaseQueue() {
        holdsQueue = false
        saved += queued
        queued = []
    }

    func save(_ records: [CloudRecord]) async throws {
        if let saveError { throw saveError }
        try await seal(records)
        if holdsQueue { queued += records } else { saved += records }
    }

    /// The link flow's direct save (`LinkHost.sendDirectly`): never held.
    func saveDirectly(_ records: [CloudRecord]) async throws {
        try await seal(records)
        saved += records
    }

    private func seal(_ records: [CloudRecord]) async throws {
        guard let sealer else { return }
        var wire: [CloudRecord] = []
        for record in records { wire.append(try await sealer.seal(record)) }
        sealed += wire
    }

    func delete(recordNames: [String], in zone: CloudZoneID) async throws {}

    func changes(in zone: CloudZoneID, since token: CloudChangeToken?) async throws -> CloudChangeBatch {
        CloudChangeBatch(changed: [], deletedRecordNames: [], newToken: token ?? CloudChangeToken(value: 0))
    }

    /// Every device record saved (a hello's device record, or a plain
    /// `device` record), in write order.
    func deviceWrites() throws -> [DevicePayload] {
        try saved.compactMap { record in
            switch record.kind {
            case RelayRecordKind.device.rawValue:
                try RelayCoder.makeDecoder().decode(DevicePayload.self, from: record.payload)
            case RelayRecordKind.hello.rawValue:
                try RelayCoder.makeDecoder().decode(DeviceHello.self, from: record.payload).device
            default:
                nil
            }
        }
    }
}

/// The app side of the link flow over an in-memory list of hub rows: one
/// save-log transport per database scope, a scripted Mac answering the
/// device records written so far, and a record of every hub-addressed call.
@MainActor
final class FakeLinkHost: LinkHost {
    let log: LinkEventLog
    /// Keyed by `describe(scope)`: the scope type is not Hashable.
    private(set) var transports: [String: SaveLogTransport] = [:]
    private(set) var prepared: [HubRoute] = []
    /// The hub of each `prepare`, in call order.
    private(set) var preparedHubIDs: [String] = []
    /// The saved links, in order.
    private(set) var rows: [HubRow] = []
    /// The hub `linked` made active last.
    private(set) var activeHubID: String?
    /// Every `linked` call: the record and the device.
    private(set) var linkedCalls: [(record: LinkRecord, device: LinkedDevice)] = []
    /// Every `removeHub` call: the hub and whether its recordings were kept.
    private(set) var removals: [(hubID: String, keepRecordings: Bool)] = []
    /// Every `markRemovedByMac` call.
    private(set) var markedRemoved: [String] = []
    /// Every farewell a removal sent: the hub's scope and the hub.
    private(set) var farewells: [(route: HubRoute, hubID: String)] = []
    private(set) var permissionRequests = 0
    private(set) var openedInbox = 0
    /// What the next removal reports as not sent (once).
    var notSentCount = 0
    /// The Mac: answers from every device record written so far, both
    /// databases, in write order. nil = no grant in the replica.
    var mac: @MainActor (_ writes: [DevicePayload]) -> DeviceGrant? = { _ in nil }
    /// The keys a linked (unrevoked) grant's keybox carries.
    var keyboxKeys: KeyboxKeys? = TestPhone.keyboxKeys()
    /// The phone's key store: what is saved through a prepared transport is
    /// sealed with it for the prepared hub. nil: plain saves only.
    var keys: (any PhoneKeyStore)?
    /// `fresh` of each `prepare`, in call order.
    private(set) var preparedFresh: [Bool] = []

    init(log: LinkEventLog) {
        self.log = log
    }

    /// The hubs `removeHub` was called for, in call order.
    var removedHubIDs: [String] { removals.map(\.hubID) }

    /// Adds a saved link as an earlier launch left it.
    func seed(_ link: LinkRecord, state: HubRow.State = .linked, grantMissingSince: Date? = nil) {
        rows.append(HubRow(
            link: link, flavor: nil, sortOrder: rows.count, state: state,
            grantMissingSince: grantMissingSince, lastHeartbeatAt: nil, linkedOn: Date(timeIntervalSince1970: 0)
        ))
    }

    func row(_ hubID: String) -> HubRow? {
        rows.first { $0.hubID == hubID }
    }

    func linkedHubs() -> [HubRow] {
        rows
    }

    /// Registry rows that do not read (#222).
    var unreadable: [String] = []

    func unreadableHubIDs() -> [String] {
        unreadable
    }

    func moveHub(_ hubID: String, to index: Int) {}

    /// When true, `prepare` waits until its task is cancelled (the app
    /// killed while the sync stack restarts).
    var parksPrepare = false {
        didSet { unpark() }
    }
    /// Thrown by `prepare` (the sync stack could not restart).
    var prepareError: (any Error)?

    /// Calls held by a `parks…` flag; a flag set false resumes them all.
    private var parkWaiters: [CheckedContinuation<Void, Never>] = []

    /// Waits while `held` is true, re-checked each time a `parks…` flag changes; ends early when the task is
    /// cancelled (the app killed mid-call).
    private func park(while held: () -> Bool) async {
        await withTaskCancellationHandler {
            while held(), !Task.isCancelled {
                await withCheckedContinuation { parkWaiters.append($0) }
            }
        } onCancel: {
            Task { @MainActor in self.unpark() }
        }
    }

    private func unpark() {
        let waiters = parkWaiters
        parkWaiters = []
        waiters.forEach { $0.resume() }
    }

    func prepare(route: HubRoute, hubID: String, fresh: Bool) async throws -> any CloudSyncTransport {
        log.append("prepare \(Self.describe(route))")
        prepared.append(route)
        preparedHubIDs.append(hubID)
        preparedFresh.append(fresh)
        if parksPrepare {
            await park { self.parksPrepare }
            try Task.checkCancellation()
        }
        if let prepareError { throw prepareError }
        if case .cloudKit = route { cloudKitHubs.insert(hubID) } else { cloudKitHubs.remove(hubID) }
        fetchedHubs.remove(hubID)
        let transport = transport(for: route)
        if let keys {
            let provider = try PhoneKeyProvider(store: keys, hubID: hubID, seq: SeqAllocator(load: { 1 }, store: { _ in }))
            await transport.setSealer(SecureTransport(inner: InMemoryCloudTransport(), keys: provider, rollback: InMemoryRollbackGuard()))
        }
        return transport
    }

    /// When true, `fetchKeybox` and `serverKeybox` wait until it is set false again or their task
    /// is cancelled (a link flow held mid-check).
    var parksFetchGrant = false {
        didSet { unpark() }
    }
    /// The hub of each `fetchKeybox`, in call order.
    private(set) var grantHubIDs: [String] = []

    /// One keybox read of the link flow: a zone fetch (`fetchKeybox`, the full download on a fresh replica), a
    /// server read by record name (`serverKeybox`) or a read of the replica's stored copy alone (`storedKeybox`),
    /// with how many device records had been written when it began.
    struct ReadCall: Equatable {
        enum Kind: Equatable { case fetch, server, stored }
        let kind: Kind
        let writesBefore: Int
    }

    /// Every keybox read, in call order.
    private(set) var keyboxReads: [ReadCall] = []
    /// The hubs whose session reads keyboxes off the server and saves directly: the ones last prepared on CloudKit
    /// (`prepare`), not the relay's pairing ones (`preparePairing`), as `HubSession` on each transport.
    private var cloudKitHubs: Set<String> = []
    /// The hubs a fetch read since their last `prepare`: only then does `hubRunsOnRelay` see the zone's marker.
    private var fetchedHubs: Set<String> = []
    /// When true, every server read fails (`.unavailable`).
    var serverReadFails = false
    /// The next server reads that fail (`.unavailable`), one per read.
    var failingServerReads = 0
    /// When true, every fetch fails (`.unavailable`: `HubSession.refresh` false).
    var refreshFails = false
    /// When true, every direct save fails: the flow queues the hello on the engine instead.
    var directSaveFails = false
    /// The replica's view when it lags the server's (`mac`); nil: the same as the server's.
    var replicaMac: (@MainActor (_ writes: [DevicePayload]) -> DeviceGrant?)?
    /// When true, a keybox read begun after a device record was written waits as `parksFetchGrant` does (the app
    /// killed between the hello and the first answer).
    var parksReadsAfterWrite = false {
        didSet { unpark() }
    }

    /// A keybox on both sources that this phone cannot open (sealed to a key it no longer has): its fingerprint for
    /// the device records written so far; nil = none such, `mac` decides.
    var macOpaque: (@MainActor (_ writes: [DevicePayload]) -> String?)?

    /// Every `completionKeybox` (a fetch that also read the mailbox), by hub, in call order.
    private(set) var completionHubIDs: [String] = []

    /// When true, every `completionKeybox` fails (its pull did not complete).
    var completionFails = false
    /// When true, every fetch after one that returned a linked keybox fails (a throttle holding a second fetch).
    var failsFetchesAfterLinked = false
    private var returnedLinked = false

    /// When true, a completion fetch reads the data zone but not the mailbox (a `zoneBusy` on the relay zone).
    var mailboxUncovered = false
    /// When true, every fetch begun after a device record was written fails (the relay slot's pull failing after the
    /// answer was already applied to the replica).
    var failsFetchesAfterWrite = false

    func completionKeybox(hubID: String, deviceID: String) async -> (read: KeyboxRead, mailboxCovered: Bool) {
        completionHubIDs.append(hubID)
        if completionFails { return (.unavailable(reason: "completion fetch failed"), false) }
        return (await fetchKeybox(hubID: hubID, deviceID: deviceID), !mailboxUncovered)
    }

    func fetchKeybox(hubID: String, deviceID: String) async -> KeyboxRead {
        grantHubIDs.append(hubID)
        let writes = (try? await deviceWrites()) ?? []
        keyboxReads.append(ReadCall(kind: .fetch, writesBefore: writes.count))
        await park { self.parksFetchGrant || (self.parksReadsAfterWrite && !writes.isEmpty) }
        if refreshFails || Task.isCancelled || (failsFetchesAfterLinked && returnedLinked)
            || (failsFetchesAfterWrite && !writes.isEmpty) {
            return .unavailable(reason: "fetch failed")
        }
        fetchedHubs.insert(hubID)
        if let stored = replicaKeybox(writes), stored.grant.linked { returnedLinked = true }
        if let fingerprint = macOpaque?(writes) { return .opaque(fingerprint: fingerprint) }
        return .read(replicaKeybox(writes))
    }

    func serverKeybox(hubID: String, deviceID: String) async -> KeyboxRead {
        guard cloudKitHubs.contains(hubID) else { return .unavailable(reason: "no direct read on this route") }
        let writes = (try? await deviceWrites()) ?? []
        keyboxReads.append(ReadCall(kind: .server, writesBefore: writes.count))
        await park { self.parksFetchGrant || (self.parksReadsAfterWrite && !writes.isEmpty) }
        if serverReadFails || Task.isCancelled { return .unavailable(reason: "read failed") }
        if failingServerReads > 0 {
            failingServerReads -= 1
            return .unavailable(reason: "read failed")
        }
        if let fingerprint = macOpaque?(writes) { return .opaque(fingerprint: fingerprint) }
        return .read(keybox(mac(writes)))
    }

    /// Every direct save, in call order (the hub of each).
    private(set) var directSaves: [String] = []

    /// Every direct save begun, in call order (a parked or failed one included).
    private(set) var directSaveAttempts = 0
    /// When true, a direct save waits until it is set false again or its task is cancelled (the app killed while
    /// the request is in flight: nothing lands).
    var parksDirectSave = false {
        didSet { unpark() }
    }
    /// When true, a direct save lands on the server and then waits as `parksDirectSave` does (the app killed after
    /// CloudKit accepted the hello, before the flow marked it sent).
    var parksAfterDirectSave = false {
        didSet { unpark() }
    }

    func sendDirectly(_ record: CloudRecord, hubID: String) async -> Bool {
        guard cloudKitHubs.contains(hubID), let index = preparedHubIDs.lastIndex(of: hubID) else { return false }
        directSaveAttempts += 1
        await park { self.parksDirectSave }
        guard !directSaveFails, !Task.isCancelled else { return false }
        directSaves.append(hubID)
        do {
            try await transport(for: prepared[index]).saveDirectly([record])
        } catch {
            return false
        }
        await park { self.parksAfterDirectSave }
        return !Task.isCancelled
    }

    /// When true, a stored-keybox read waits (after it is recorded) until it is set false again.
    var parksStoredRead = false {
        didSet { unpark() }
    }

    func storedKeybox(hubID: String, deviceID: String) async -> Keybox? {
        let writes = (try? await deviceWrites()) ?? []
        keyboxReads.append(ReadCall(kind: .stored, writesBefore: writes.count))
        await park { self.parksStoredRead }
        return replicaKeybox(writes)
    }

    /// The replica's copy of the keybox for the device records written so far (a fetch's own read, not recorded).
    private func replicaKeybox(_ writes: [DevicePayload]) -> Keybox? {
        if macOpaque?(writes) != nil { return nil }
        return keybox((replicaMac ?? mac)(writes))
    }

    private func keybox(_ grant: DeviceGrant?) -> Keybox? {
        grant.map { Keybox(grant: $0, keys: $0.linked && $0.revoked != true ? keyboxKeys : nil) }
    }

    /// How many times the flow reported merged epoch keys.
    private(set) var keyMerges = 0
    /// The hub of each merge report, in call order.
    private(set) var keyMergeHubIDs: [String] = []
    /// Whether each merge raised the newest epoch, in call order.
    private(set) var keyMergeRaised: [Bool] = []
    /// Whether each merge dropped the newest epoch's relay pair, in call order.
    private(set) var keyMergeDropped: [Bool] = []
    /// How many keybox merges the flow asked for.
    private(set) var mergeCalls = 0
    /// When true, `mergeKeybox` waits until it is set false again or its task is cancelled, before it reads the link
    /// (a merge held mid-way; a cancelled merge goes on to its write, as a merge past its last suspension does).
    var parksMerge = false {
        didSet { unpark() }
    }

    /// As the session's merge on a link that does not reseal (`HubSession.mergeKeybox`): `merging` inside one
    /// `updateHubLink` of `keys`; nil when no link is stored.
    /// The reseal each merge asked for, in call order.
    private(set) var mergeReseals: [KeyboxMergeReseal] = []

    func mergeKeybox(
        _ keyboxKeys: KeyboxKeys, hubID: String, now: Date, reseal: KeyboxMergeReseal
    ) async throws -> KeyboxMerge? {
        mergeCalls += 1
        mergeReseals.append(reseal)
        await park { self.parksMerge }
        guard let keys, let hub = UUID(uuidString: hubID), let device = try keys.deviceID() else { return nil }
        let identity = try keys.identity()
        var merged: KeyboxMerge?
        guard try keys.updateHubLink(hubID, { current in
            let merge = try current.merging(keyboxKeys, identity: identity, hubID: hub, deviceID: device, now: now)
            merged = merge
            return merge.keys
        }) != nil else { return nil }
        return merged
    }

    func keysMerged(hubID: String, newestEpochRaised: Bool, droppedNewestPair: Bool) async {
        keyMerges += 1
        keyMergeHubIDs.append(hubID)
        keyMergeRaised.append(newestEpochRaised)
        keyMergeDropped.append(droppedNewestPair)
    }

    func linked(_ record: LinkRecord, device: LinkedDevice) async throws {
        if let index = rows.firstIndex(where: { $0.hubID == record.hubID }) {
            rows[index].link = record
            rows[index].state = .linked
            rows[index].grantMissingSince = nil
        } else {
            guard rows.count < HubRegistry.limit else { throw HubRegistryError.full }
            seed(record)
        }
        linkedCalls.append((record, device))
        activeHubID = record.hubID
        // As the real host: the new link supersedes a kept farewell.
        keptFarewells.removeAll { $0.hubID == record.hubID }
    }

    func devicePayload(hubID: String, for device: LinkedDevice, linkNonce: String?, unlinked: Bool, now: Date) -> DevicePayload {
        DevicePayload(
            deviceID: device.deviceID,
            name: device.name,
            model: device.model,
            appVersion: device.appVersion,
            scope: device.scope,
            userRecordName: device.userRecordName,
            linkNonce: linkNonce,
            unlinked: unlinked ? true : nil,
            typingRequested: false,
            startSessions: true,
            updatedAt: now
        )
    }

    /// The next removal reports a capture it stopped and kept (once; as the
    /// real host, never when the recordings are not kept).
    var stopsRecording = false
    /// The next removal reports a recording problem (once).
    var recordingProblem: String?
    /// The next removal's farewell does not go out and is kept (once).
    var keepsFarewell = false
    /// The kept farewells (#143), as the registry holds them.
    var keptFarewells: [PendingFarewell] = []
    /// Whether a resend goes out.
    var resendSucceeds = false

    /// As the real host: the row goes first, then the farewell through
    /// the hub's own transport (here its scope's), then the rest.
    func removeHub(_ hubID: String, keepRecordings: Bool, farewell: CloudRecord?) async -> LocalWipe {
        log.append("remove \(hubID)")
        removals.append((hubID, keepRecordings))
        let route = row(hubID)?.link.route
        rows.removeAll { $0.hubID == hubID }
        if let farewell, let route {
            log.append("farewell \(Self.describe(route))")
            farewells.append((route, hubID))
            try? await transport(for: route).save([farewell])
        }
        if activeHubID == hubID {
            activeHubID = rows.first?.hubID
        }
        // A second removal finds nothing left: what the first lost was counted.
        defer {
            stopsRecording = false
            recordingProblem = nil
            notSentCount = 0
            keepsFarewell = false
        }
        return LocalWipe(
            notSent: notSentCount, stoppedRecording: stopsRecording && keepRecordings, problem: recordingProblem,
            farewellKept: farewell != nil && keepsFarewell,
            farewellOut: farewell != nil && !keepsFarewell
        )
    }

    func pendingFarewells() -> [PendingFarewell] {
        keptFarewells
    }

    /// When true, the next resend waits for `releaseResend()` (a send
    /// still out when something else happens).
    var parksResend = false
    private var parkedResend: CheckedContinuation<Void, Never>?
    /// A resend is waiting for `releaseResend()`.
    var resendParked: Bool { parkedResend != nil }

    func releaseResend() {
        parksResend = false
        parkedResend?.resume()
        parkedResend = nil
    }

    func resendFarewell(_ farewell: PendingFarewell) async -> Bool {
        log.append("resend \(farewell.hubID)")
        if parksResend {
            await withCheckedContinuation { parkedResend = $0 }
        }
        if resendSucceeds {
            keptFarewells.removeAll { $0.isSame(as: farewell) }
        }
        return resendSucceeds
    }

    func dropFarewell(_ hubID: String) {
        log.append("drop farewell \(hubID)")
        keptFarewells.removeAll { $0.hubID == hubID }
    }

    // MARK: Relay (relay client Phase 3 Task 10)

    /// Every pairing transport prepared, in call order: the Mac and the slot.
    private(set) var pairings: [(mac: String, slot: String, hubID: String)] = []
    /// Thrown by `preparePairing`.
    var pairingError: (any Error)?
    /// The pairing transport of each slot: what a hello wrote into `pair/<slot>`.
    private(set) var pairZones: [String: SaveLogTransport] = [:]
    /// Thrown by a hello's save into a pair zone.
    var pairSaveError: (any Error)?

    func preparePairing(macDeviceID: String, slot: String, hubID: String) async throws -> any CloudSyncTransport {
        log.append("pair \(slot)")
        pairings.append((macDeviceID, slot, hubID))
        cloudKitHubs.remove(hubID)
        fetchedHubs.remove(hubID)
        if let pairingError { throw pairingError }
        let transport = pairZones[slot] ?? SaveLogTransport()
        pairZones[slot] = transport
        await transport.setSaveError(pairSaveError)
        transports[Self.describe(.hostedRelay(macDeviceID: macDeviceID))] = transport
        if let keys {
            let provider = try PhoneKeyProvider(store: keys, hubID: hubID, seq: SeqAllocator(load: { 1 }, store: { _ in }))
            await transport.setSealer(SecureTransport(inner: InMemoryCloudTransport(), keys: provider, rollback: InMemoryRollbackGuard()))
        }
        return transport
    }

    /// Every hello written into any pair zone.
    func pairHellos() async throws -> [DeviceHello] {
        var all: [DeviceHello] = []
        for transport in pairZones.values {
            all += try await transport.hellos()
        }
        return all
    }

    func keepFarewell(_ farewell: PendingFarewell) -> Bool {
        log.append("keep farewell \(farewell.hubID)")
        keptFarewells.removeAll { $0.hubID == farewell.hubID }
        keptFarewells.append(farewell)
        return true
    }

    /// Whether a farewell can be sealed (the hub's keys are there).
    var sealsFarewells = true

    func sealFarewell(hubID: String, route: HubRoute, record: CloudRecord) async -> CloudRecord? {
        log.append("seal farewell \(hubID)")
        return sealsFarewells ? record : nil
    }

    /// The kept slot removals, by Mac.
    var slotRemovals: [String] = []

    func pendingSlotRemovals() -> [String] {
        slotRemovals
    }

    func keepSlotRemoval(_ macDeviceID: String) {
        log.append("keep slot removal \(macDeviceID)")
        if !slotRemovals.contains(macDeviceID) { slotRemovals.append(macDeviceID) }
    }

    func forgetSlotRemoval(_ macDeviceID: String) {
        slotRemovals.removeAll { $0 == macDeviceID }
    }

    /// The hubs whose session saw them run over Relay (a relay marker or `hub_on_relay`).
    var onRelay: Set<String> = []

    func hubRunsOnRelay(_ hubID: String) -> Bool {
        onRelay.contains(hubID) && fetchedHubs.contains(hubID)
    }

    /// Sets a row's last heartbeat (a link that came alive).
    func noteHeartbeat(_ date: Date, hubID: String) {
        if let index = rows.firstIndex(where: { $0.hubID == hubID }) {
            rows[index].lastHeartbeatAt = date
        }
    }

    /// When true, `markRemovedByMac` waits (its hub still linked, the removal running) until it is set false again.
    var parksMarkRemoved = false {
        didSet { unpark() }
    }

    func markRemovedByMac(_ hubID: String) async {
        log.append("frozen \(hubID)")
        markedRemoved.append(hubID)
        await park { self.parksMarkRemoved }
        if let index = rows.firstIndex(where: { $0.hubID == hubID }) {
            rows[index].state = .unlinkedByMac
        }
    }

    func setGrantMissingSince(_ date: Date?, hubID: String) {
        if let index = rows.firstIndex(where: { $0.hubID == hubID }) {
            rows[index].grantMissingSince = date
        }
    }

    /// While set, every route write fails (`persistRoute` answers false and writes nothing).
    var routeWritesFail = false

    func persistRoute(_ link: LinkRecord) -> Bool {
        guard !routeWritesFail else { return false }
        guard let index = rows.firstIndex(where: { $0.hubID == link.hubID }) else { return false }
        rows[index].link = link
        return true
    }

    func requestNotificationPermission() async {
        permissionRequests += 1
    }

    func openInbox() {
        openedInbox += 1
    }

    func transport(for route: HubRoute) -> SaveLogTransport {
        if let existing = transports[Self.describe(route)] { return existing }
        let created = SaveLogTransport()
        transports[Self.describe(route)] = created
        return created
    }

    /// Every `device` record written to one database, in write order.
    func deviceWrites(in route: HubRoute) async throws -> [DevicePayload] {
        guard let transport = transports[Self.describe(route)] else { return [] }
        return try await transport.deviceWrites()
    }

    /// Every `device` record written, both databases (private first).
    func deviceWrites() async throws -> [DevicePayload] {
        var all: [DevicePayload] = []
        for key in transports.keys.sorted() {
            all += try await transports[key]?.deviceWrites() ?? []
        }
        return all
    }

    static func describe(_ route: HubRoute) -> String {
        switch route {
        case .cloudKit(.private): "private"
        case let .cloudKit(.shared(ownerName)): "shared(\(ownerName))"
        case let .hostedRelay(macDeviceID): "hostedRelay(\(macDeviceID))"
        }
    }
}

/// A link clock whose sleeps wait for `release()` and whose `now` stands
/// still: the grant wait polls once, then the test answers for the Mac.
/// A test waits for the poll with `untilParked()`, a signal rather than a
/// deadline: a release goes only to a sleep already parked, so a test that
/// gave up on a timed check before a slow flow parked would release
/// nothing and leave the flow parked for good (#683).
final class GateLinkClock: LinkClock, @unchecked Sendable {
    let start = Date()
    private let lock = NSLock()
    private var waiters: [CheckedContinuation<Void, Never>] = []
    private var parkWatchers: [UUID: CheckedContinuation<Void, Never>] = [:]

    var waiting: Int { lock.withLock { waiters.count } }
    /// `untilParked` calls waiting for a park.
    var watching: Int { lock.withLock { parkWatchers.count } }

    func now() -> Date { start }

    func sleep(for duration: Duration) async throws {
        await withCheckedContinuation { continuation in
            let watchers = lock.withLock {
                waiters.append(continuation)
                let parked = parkWatchers.values
                parkWatchers = [:]
                return parked
            }
            watchers.forEach { $0.resume() }
        }
        try Task.checkCancellation()
    }

    /// Returns once a sleep is parked: at once if one already is, else at
    /// the next one (after a `release()`, the flow's next poll). A cancelled
    /// call returns at once and leaves no watcher behind.
    func untilParked() async {
        let id = UUID()
        await withTaskCancellationHandler {
            await withCheckedContinuation { continuation in
                let resumeNow = lock.withLock {
                    if !waiters.isEmpty || Task.isCancelled { return true }
                    parkWatchers[id] = continuation
                    return false
                }
                if resumeNow { continuation.resume() }
            }
        } onCancel: {
            lock.withLock { parkWatchers.removeValue(forKey: id) }?.resume()
        }
    }

    func release() {
        let all = lock.withLock {
            let parked = waiters
            waiters = []
            return parked
        }
        all.forEach { $0.resume() }
    }
}
