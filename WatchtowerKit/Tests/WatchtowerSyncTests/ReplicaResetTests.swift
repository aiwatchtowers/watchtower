import GRDB
import WatchtowerE2ETesting
import XCTest
@_spi(DemoTransport) @testable import WatchtowerSync

/// `resetSyncTokens` and `payload(forRecordName:from:)`: a transport whose
/// cursor restarts (a new in-memory demo transport per launch) lands its
/// records on a persisted replica only after the reset. The reset is SPI
/// (`DemoTransport`): even this `@testable` import needs the SPI name, so a
/// caller without it does not compile — that is the guard (A-T11 N1).
final class ReplicaResetTests: XCTestCase {
    /// Seqs of the records this test seals, in creation order.
    private var nextSeq: UInt64 = 1

    /// A plain record sealed by the test hub (the replica no longer accepts plaintext).
    private func sealed(_ record: CloudRecord, wireName: String? = nil) throws -> CloudRecord {
        defer { nextSeq += 1 }
        return try TestE2E.sealedDataRecord(record, wireName: wireName, seq: nextSeq)
    }

    private func heartbeatRecord(at stamp: Date) throws -> CloudRecord {
        try sealed(
            CloudRecordFactory.record(for: HeartbeatFixtures.minimal(updatedAt: stamp), modifiedAt: stamp),
            wireName: HeartbeatPayload.recordName)
    }

    private func storedStamp(in store: ReplicaStore) throws -> Date? {
        let payload = try store.reader.read { db in
            try store.payload(forRecordName: HeartbeatPayload.recordName, from: db)
        }
        return try payload.map { try RelayCoder.makeDecoder().decode(HeartbeatPayload.self, from: $0).updatedAt }
    }

    func testARestartedTransportLandsOnlyAfterTheReset() async throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let first = Date().addingTimeInterval(-3_600).rounded()
        let second = Date().rounded()

        let launch1 = InMemoryCloudTransport()
        try await launch1.save([try heartbeatRecord(at: first)])
        _ = try await ReplicaHydrator(transport: launch1, store: store).hydrateOnce()
        XCTAssertEqual(try storedStamp(in: store), first)

        // A new transport restarts its cursor at the same token value.
        let launch2 = InMemoryCloudTransport()
        try await launch2.save([try heartbeatRecord(at: second)])
        _ = try await ReplicaHydrator(transport: launch2, store: store).hydrateOnce()
        XCTAssertEqual(try storedStamp(in: store), first, "without a reset the guard drops the batch")

        try store.resetSyncTokens()
        XCTAssertNil(try store.storedToken())
        _ = try await ReplicaHydrator(transport: launch2, store: store).hydrateOnce()
        XCTAssertEqual(try storedStamp(in: store), second)
    }

    func testModifiedAtIsTheWritersStampAndNilWhenAbsent() async throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let stamp = Date().addingTimeInterval(-600).rounded()
        let transport = InMemoryCloudTransport()
        try await transport.save([try heartbeatRecord(at: stamp)])
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()
        let stored = try await store.reader.read { db in try store.modifiedAt(forRecordName: HeartbeatPayload.recordName, from: db) }
        XCTAssertEqual(stored, stamp)
        let absent = try await store.reader.read { db in try store.modifiedAt(forRecordName: "session_chat-404", from: db) }
        XCTAssertNil(absent)
    }

    func testResetClearsTheRelayTokenAndKeepsTheWatermark() throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        try store.setRelayToken(CloudChangeToken(value: 7))
        let watermark = Date().rounded()
        try store.setLastAlertedWatermark(watermark)

        try store.resetSyncTokens()

        XCTAssertNil(try store.relayToken())
        XCTAssertEqual(try store.lastAlertedWatermark(), watermark)
    }

    /// Every stored payload of one kind, from an already-open database;
    /// other kinds are left out.
    func testPayloadsOfAKindListOnlyThatKind() async throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let transport = InMemoryCloudTransport()
        let stamp = Date().rounded()
        try await transport.save([
            try heartbeatRecord(at: stamp),
            sealed(CloudRecordFactory.record(for: SliceRecord(kind: .workbench, id: "1", modifiedAt: stamp, payload: Data("{\"id\":1}".utf8)))),
            sealed(CloudRecordFactory.record(for: SliceRecord(kind: .workbench, id: "2", modifiedAt: stamp, payload: Data("{\"id\":2}".utf8))))
        ])
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()

        let payloads = try await store.reader.read { db in try store.payloads(of: .workbench, from: db) }
        XCTAssertEqual(Set(payloads.compactMap { String(bytes: $0, encoding: .utf8) }), ["{\"id\":1}", "{\"id\":2}"])
        let none = try await store.reader.read { db in try store.payloads(of: .ownerAsk, from: db) }
        XCTAssertTrue(none.isEmpty)
    }

    /// The seqs of one kind's records by plain name; a rewrite moves its record's seq only.
    func testRecordSeqsMoveWithARewrite() async throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let transport = InMemoryCloudTransport()
        let stamp = Date().rounded()
        func record(_ id: String, _ body: String) throws -> CloudRecord {
            try sealed(CloudRecordFactory.record(for: SliceRecord(kind: .workbench, id: id, modifiedAt: stamp, payload: Data(body.utf8))))
        }
        try await transport.save([try heartbeatRecord(at: stamp), try record("1", "{\"id\":1}"), try record("2", "{\"id\":2}")])
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()
        let first = try await store.reader.read { db in try store.recordSeqs(of: .workbench, from: db) }
        XCTAssertEqual(Set(first.keys), ["workbench-1", "workbench-2"])

        try await transport.save([try record("2", "{\"id\":2,\"x\":1}")])
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()
        let second = try await store.reader.read { db in try store.recordSeqs(of: .workbench, from: db) }
        XCTAssertEqual(second["workbench-1"], first["workbench-1"])
        XCTAssertNotEqual(second["workbench-2"], first["workbench-2"])
        // One record's seq, as the phone's chat opening reads it (fix round 1 F8).
        let one = try await store.reader.read { db in
            (try store.seq(forRecordName: "workbench-2", from: db), try store.seq(forRecordName: "workbench-9", from: db))
        }
        XCTAssertEqual(one.0, second["workbench-2"])
        XCTAssertNil(one.1)
        let none = try await store.reader.read { db in try store.recordSeqs(of: .ownerAsk, from: db) }
        XCTAssertTrue(none.isEmpty)
    }

    func testPayloadForAnAbsentRecordIsNil() throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let payload = try store.reader.read { db in try store.payload(forRecordName: "heartbeat", from: db) }
        XCTAssertNil(payload)
    }
}

private extension Date {
    /// Whole seconds: RelayCoder dates are Unix seconds.
    func rounded() -> Date { Date(timeIntervalSince1970: timeIntervalSince1970.rounded()) }
}
