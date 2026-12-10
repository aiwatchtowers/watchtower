import GRDB
import WatchtowerE2ETesting
import XCTest
@testable import WatchtowerSync

/// The phone's one heartbeat read (#2771): the data-zone heartbeat with `updatedAt` taken as the newer of its own
/// stamp and the hub's mailbox copy (`mailbox_heartbeat_at`). Every other field is the data zone's; a mailbox stamp
/// alone never invents a heartbeat.
final class ReplicaStoreHeartbeatTests: XCTestCase {

    private let base = Date(timeIntervalSince1970: 1_700_000_000)
    /// The phone's clock for the stamps below: past every one of them, so none is refused as a future stamp.
    private var late: Date { base.addingTimeInterval(3600) }

    private func hydrateHeartbeat(_ store: ReplicaStore, _ heartbeat: HeartbeatPayload, token: Int = 1) throws {
        let record = try CloudRecordFactory.record(for: heartbeat, modifiedAt: heartbeat.updatedAt)
        let sealed = try TestE2E.sealedDataRecord(record, wireName: HeartbeatPayload.recordName, seq: UInt64(token))
        try store.apply(CloudChangeBatch(changed: [sealed], deletedRecordNames: [], newToken: CloudChangeToken(value: token)))
    }

    private func merged(_ store: ReplicaStore) throws -> HeartbeatPayload? {
        try store.reader.read { db in try ReplicaStore.heartbeat(from: db, store: store) }
    }

    private func heartbeatVersion(_ store: ReplicaStore) throws -> Int64 {
        try store.reader.read { db in try store.kindVersions([.heartbeat], from: db)[.heartbeat] ?? 0 }
    }

    private func tempDirectory() throws -> URL {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("replica-heartbeat-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        return dir
    }

    /// The newer of the two stamps is `updatedAt`; the data zone's own stays in `dataUpdatedAt`, and every other
    /// field is the data zone's. The stamp is on disk, so a relaunch (a reopened replica) reads the same.
    func testMergedHeartbeatTakesTheNewerStamp() throws {
        let path = try tempDirectory().appendingPathComponent("replica.sqlite").path
        let data = HeartbeatPayload(
            updatedAt: base, appVersion: "2.0.0", hubID: "hub-1", macName: "Acme Mac", flavor: .default,
            lastPublishAt: base.addingTimeInterval(-60), lastRelayAt: nil, relayBacklog: 3, accounts: [],
            enabledAt: base.addingTimeInterval(-3600), ownerUser: "_owner", sharing: .available,
            capabilities: HeartbeatCapabilities(chat: "on"), stuckSince: base.addingTimeInterval(-120),
            backgroundAI: .allowed)
        do {
            let store = try ReplicaStore(path: path, opener: TestE2E.opener())
            try hydrateHeartbeat(store, data)
            try store.noteMailboxHeartbeat(updatedAt: base.addingTimeInterval(600), now: late)

            let heartbeat = try XCTUnwrap(try merged(store))
            XCTAssertEqual(heartbeat.updatedAt, base.addingTimeInterval(600), "the mailbox stamp is newer")
            XCTAssertEqual(heartbeat.dataUpdatedAt, base, "the data zone's own stamp is kept")
            XCTAssertEqual(heartbeat.appVersion, "2.0.0")
            XCTAssertEqual(heartbeat.relayBacklog, 3)
            XCTAssertEqual(heartbeat.lastPublishAt, data.lastPublishAt)
            XCTAssertEqual(heartbeat.stuckSince, data.stuckSince)
            XCTAssertEqual(heartbeat.capabilities, data.capabilities)
            XCTAssertEqual(heartbeat.backgroundAI, .allowed)
            XCTAssertEqual(heartbeat.sharing, .available)
        }

        let reopened = try ReplicaStore(path: path, opener: TestE2E.opener())
        XCTAssertEqual(try merged(reopened)?.updatedAt, base.addingTimeInterval(600), "the stamp survives a relaunch")

        // A newer data-zone heartbeat wins over an older mailbox stamp.
        try hydrateHeartbeat(reopened, HeartbeatFixtures.minimal(updatedAt: base.addingTimeInterval(900)), token: 2)
        let newer = try XCTUnwrap(try merged(reopened))
        XCTAssertEqual(newer.updatedAt, base.addingTimeInterval(900))
        XCTAssertEqual(newer.dataUpdatedAt, base.addingTimeInterval(900))
    }

    /// First link: the mailbox copy arrived before the data zone's heartbeat. No heartbeat yet, as before #2771.
    func testMailboxStampAloneIsNoHeartbeat() throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        try store.noteMailboxHeartbeat(updatedAt: base, now: late)

        XCTAssertNil(try merged(store))
        XCTAssertNil(try store.heartbeatAge(now: base))
        XCTAssertFalse(RelayFeed.isDesktopReachable(store: store, now: base))
    }

    /// Two writers (the fetch end and the mid-pull peek) may store stamps out of order: an older one changes
    /// nothing and bumps nothing.
    func testOlderMailboxStampIsANoOp() throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        try hydrateHeartbeat(store, HeartbeatFixtures.minimal(updatedAt: base))
        try store.noteMailboxHeartbeat(updatedAt: base.addingTimeInterval(600), now: late)
        let version = try heartbeatVersion(store)

        try store.noteMailboxHeartbeat(updatedAt: base.addingTimeInterval(300), now: late)
        try store.noteMailboxHeartbeat(updatedAt: base.addingTimeInterval(600), now: late)

        XCTAssertEqual(try merged(store)?.updatedAt, base.addingTimeInterval(600))
        XCTAssertEqual(try store.heartbeatAge(now: base.addingTimeInterval(660)), .seconds(60))
        XCTAssertEqual(try heartbeatVersion(store), version, "a stamp not newer bumps no kind version")
    }

    /// Every screen observing the heartbeat kind re-reads when a newer mailbox stamp lands.
    func testNoteMailboxHeartbeatBumpsTheKindVersion() throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        try hydrateHeartbeat(store, HeartbeatFixtures.minimal(updatedAt: base))
        let before = try heartbeatVersion(store)

        try store.noteMailboxHeartbeat(updatedAt: base.addingTimeInterval(60), now: late)
        XCTAssertEqual(try heartbeatVersion(store), before + 1)

        try store.noteMailboxHeartbeat(updatedAt: base.addingTimeInterval(120), now: late)
        XCTAssertEqual(try heartbeatVersion(store), before + 2)
    }

    /// Liveness takes the newer stamp too, through its narrow `updated_at`-only read.
    func testHeartbeatAgeTakesTheNewerStamp() throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        try hydrateHeartbeat(store, HeartbeatFixtures.minimal(updatedAt: base))
        let now = base.addingTimeInterval(40 * 60)
        XCTAssertEqual(try store.heartbeatAge(now: now), .seconds(40 * 60))
        XCTAssertFalse(RelayFeed.isDesktopReachable(store: store, now: now))

        try store.noteMailboxHeartbeat(updatedAt: base.addingTimeInterval(38 * 60), now: late)
        XCTAssertEqual(try store.heartbeatAge(now: now), .seconds(2 * 60))
        XCTAssertTrue(RelayFeed.isDesktopReachable(store: store, now: now))

        // An older mailbox stamp never makes the age older than the data zone's.
        let fresh = try ReplicaStore.inMemory(opener: TestE2E.opener())
        try hydrateHeartbeat(fresh, HeartbeatFixtures.minimal(updatedAt: base))
        try fresh.noteMailboxHeartbeat(updatedAt: base.addingTimeInterval(-600), now: late)
        XCTAssertEqual(try fresh.heartbeatAge(now: base.addingTimeInterval(60)), .seconds(60))
    }

    /// A Mac clock ahead of the phone: a mailbox stamp more than `ReplicaStore.mailboxStampFutureLimit` past the
    /// phone's clock is refused — not stored, no kind bump — so it can never outshine the corrected stamps after it.
    func testFutureMailboxStampIsRefused() throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        try hydrateHeartbeat(store, HeartbeatFixtures.minimal(updatedAt: base))
        let before = try heartbeatVersion(store)

        try store.noteMailboxHeartbeat(updatedAt: base.addingTimeInterval(10 * 60), now: base)

        XCTAssertEqual(try merged(store)?.updatedAt, base, "the future stamp is not stored")
        XCTAssertEqual(try heartbeatVersion(store), before, "a refused stamp bumps nothing")
        XCTAssertEqual(try store.heartbeatAge(now: base), .seconds(0))
    }

    /// A Mac clock ahead of the phone, within the limit: its stamp is stored, and once the Mac goes quiet the phone
    /// reads it offline no later than `heartbeatStaleAfter` + the limit after the Mac's last real stamp.
    func testSkewedMacClockCorrectionIsNotMasked() throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        try hydrateHeartbeat(store, HeartbeatFixtures.minimal(updatedAt: base))

        // The Mac's last real stamp is at `base` on the phone's clock; its own clock reads one minute ahead.
        try store.noteMailboxHeartbeat(updatedAt: base.addingTimeInterval(60), now: base)
        XCTAssertEqual(try merged(store)?.updatedAt, base.addingTimeInterval(60), "within the limit: stored")
        // A stamp from further ahead (the skew grew before the correction) never stretches the window.
        try store.noteMailboxHeartbeat(updatedAt: base.addingTimeInterval(10 * 60), now: base)

        let stale = TimeInterval(RelayFeed.heartbeatStaleAfter.components.seconds)
        let limit = ReplicaStore.mailboxStampFutureLimit
        XCTAssertFalse(RelayFeed.isDesktopReachable(store: store, now: base.addingTimeInterval(stale + limit)),
                       "the false-online window is at most the limit")
        XCTAssertLessThanOrEqual(limit, 120)
    }
}
