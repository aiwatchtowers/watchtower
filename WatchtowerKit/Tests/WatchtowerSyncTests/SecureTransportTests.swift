import CryptoKit
import WatchtowerE2ETesting
import XCTest
@testable import WatchtowerSync

final class SecureTransportTests: XCTestCase {
    private let stamp = Date(timeIntervalSince1970: 1_700_000_000)

    // MARK: - Builders

    private func slice(_ kind: SliceKind = .target, id: String = "1", notifyLevel: String? = nil) -> CloudRecord {
        CloudRecord(
            recordName: kind.recordName(id: id), zone: .data, kind: kind.rawValue, modifiedAt: stamp,
            payload: Data("{\"id\":\"\(id)\"}".utf8), notifyLevel: notifyLevel)
    }

    private func action(_ id: String = "a1", deviceID: UUID = TestE2E.deviceID, status: String = "pending") -> CloudRecord {
        CloudRecord(
            recordName: "action-\(id)", zone: .relay, kind: RelayRecordKind.action.rawValue, modifiedAt: stamp,
            payload: Data("{\"device_id\":\"\(deviceID.uuidString)\",\"id\":\"\(id)\",\"status\":\"\(status)\"}".utf8))
    }

    /// The record as the in-memory transport stores it: the same fields plus the version it was stored under.
    private func stored(_ record: CloudRecord, recordSeq: UInt64) -> CloudRecord {
        CloudRecord(
            recordName: record.recordName, zone: record.zone, kind: record.kind, modifiedAt: record.modifiedAt,
            payload: record.payload, notifyLevel: record.notifyLevel, assetFileURL: record.assetFileURL,
            origin: record.origin, asset: record.asset, sealed: record.sealed, recordSeq: recordSeq)
    }

    /// Stamps every fetched record with a fixed origin, as a server-backed transport would.
    private struct OriginStampingTransport: CloudSyncTransport, Sendable {
        let base: InMemoryCloudTransport
        let origin: RecordOrigin

        func save(_ records: [CloudRecord]) async throws { try await base.save(records) }
        func delete(recordNames: [String], in zone: CloudZoneID) async throws {
            try await base.delete(recordNames: recordNames, in: zone)
        }
        func changes(in zone: CloudZoneID, since token: CloudChangeToken?) async throws -> CloudChangeBatch {
            let batch = try await base.changes(in: zone, since: token)
            let stamped = batch.changed.map {
                CloudRecord(
                    recordName: $0.recordName, zone: $0.zone, kind: $0.kind, modifiedAt: $0.modifiedAt,
                    payload: $0.payload, notifyLevel: $0.notifyLevel, assetFileURL: $0.assetFileURL, origin: origin)
            }
            return CloudChangeBatch(changed: stamped, deletedRecordNames: batch.deletedRecordNames, newToken: batch.newToken)
        }
    }

    private final class Rejections: @unchecked Sendable {
        private let lock = NSLock()
        private var items: [(wireName: String, reason: String)] = []
        var values: [(wireName: String, reason: String)] { lock.withLock { items } }
        func append(_ name: String, _ reason: String) { lock.withLock { items.append((name, reason)) } }
    }

    private func hubTransport(
        inner: any CloudSyncTransport & Sendable,
        keys: TestHubKeyProvider = TestE2E.hub(),
        names: (any WireNameIndex)? = nil,
        rejections: Rejections? = nil
    ) -> SecureTransport {
        SecureTransport(
            inner: inner, keys: keys, rollback: InMemoryRollbackGuard(), names: names,
            onRejected: rejections.map { box in { name, reason in box.append(name, reason) } })
    }

    private func phoneTransport(
        inner: any CloudSyncTransport & Sendable,
        keys: PhoneKeyProvider? = nil,
        rejections: Rejections? = nil
    ) throws -> SecureTransport {
        SecureTransport(
            inner: inner, keys: try keys ?? TestE2E.phone(), rollback: InMemoryRollbackGuard(),
            onRejected: rejections.map { box in { name, reason in box.append(name, reason) } })
    }

    private func isBase32Name(_ name: String) -> Bool {
        name.count == 26 && name.allSatisfy { "abcdefghijklmnopqrstuvwxyz234567".contains($0) }
    }

    // MARK: - Sealing and naming

    func testHubSealsDataRecordsUnderOpaqueNamesWithAConstantWireKind() async throws {
        let inner = InMemoryCloudTransport()
        let hub = hubTransport(inner: inner)

        try await hub.save([slice(.ownerAsk, id: "42", notifyLevel: "urgent")])

        let wire = try await inner.changes(in: .data, since: nil).changed
        XCTAssertEqual(wire.count, 1)
        let record = try XCTUnwrap(wire.first)
        XCTAssertTrue(isBase32Name(record.recordName), record.recordName)
        XCTAssertEqual(record.kind, WireKind.envelope)
        XCTAssertNil(record.notifyLevel, "F28: the level rides in the frame, never on the wire record")
        XCTAssertEqual(record.modifiedAt, stamp, "spec §5: modifiedAt stays plaintext")
        XCTAssertNil(record.sealed)
        XCTAssertNil(record.asset)
        let envelope = try Envelope.parse(record.payload)
        XCTAssertEqual(envelope.header.envelopeClass, .data)
        XCTAssertTrue(envelope.header.flags.contains(.signed))
        XCTAssertEqual(envelope.header.senderID, TestE2E.hubID)

        // The replica's read path: the hub signature verifies and the frame carries kind, plain name and level.
        let opened = try EnvelopeSealer.openSymmetric(
            record.payload, accepting: [.data], context: EnvelopeContext(zone: .data, wireName: record.recordName),
            verifier: TestE2E.hubSigningKey.publicKey) { _ in TestE2E.dataKey(epoch: 1) }
        XCTAssertEqual(opened.frame.kind, "owner_ask")
        XCTAssertEqual(opened.frame.id, "owner_ask-42")
        XCTAssertEqual(opened.frame.notifyLevel, "urgent")
        XCTAssertEqual(record.recordName, try hub.wireName(plain: "owner_ask-42", zone: .data))
    }

    func testHeartbeatKeyboxAndHelloKeepKeyFreeNames() async throws {
        let inner = InMemoryCloudTransport()
        let hubKeys = TestE2E.hub()
        let hub = hubTransport(inner: inner, keys: hubKeys)
        let heartbeat = CloudRecord(
            recordName: HeartbeatPayload.recordName, zone: .data, kind: SliceKind.heartbeat.rawValue,
            modifiedAt: stamp, payload: Data("{}".utf8))
        let grant = CloudRecord(
            recordName: SliceKind.deviceGrant.recordName(id: TestE2E.deviceID.uuidString), zone: .data,
            kind: SliceKind.deviceGrant.rawValue, modifiedAt: stamp, payload: Data("{}".utf8))
        try await hub.save([heartbeat, grant])

        let names = try await inner.changes(in: .data, since: nil).changed.map(\.recordName)
        XCTAssertEqual(names, ["heartbeat", "keybox-\(TestE2E.deviceID.uuidString)"])
        let keybox = try await inner.changes(in: .data, since: nil).changed[1]
        XCTAssertEqual(try Envelope.parse(keybox.payload).header.envelopeClass, .keybox)
        let heartbeatWire = try await inner.changes(in: .data, since: nil).changed[0]
        XCTAssertEqual(try Envelope.parse(heartbeatWire.payload).header.envelopeClass, .data)

        let phoneInner = InMemoryCloudTransport()
        let phone = try phoneTransport(inner: phoneInner)
        let helloRecord = CloudRecord(
            recordName: "hello-\(TestE2E.deviceID.uuidString)", zone: .relay, kind: RelayRecordKind.hello.rawValue,
            modifiedAt: stamp, payload: Data("{}".utf8))
        try await phone.save([helloRecord])
        let helloBatch = try await phoneInner.changes(in: .relay, since: nil)
        let hello = try XCTUnwrap(helloBatch.changed.first)
        XCTAssertEqual(hello.recordName, "hello-\(TestE2E.deviceID.uuidString)")
        XCTAssertEqual(try Envelope.parse(hello.payload).header.envelopeClass, .hello)

        XCTAssertEqual(try hub.wireName(plain: "heartbeat", zone: .data), "heartbeat")
        let grantName = await hub.plainName(forWire: "keybox-\(TestE2E.deviceID.uuidString)")
        XCTAssertEqual(grantName, "device_grant-\(TestE2E.deviceID.uuidString)")
    }

    func testAKeyboxForADeviceWithoutARecipientThrows() async throws {
        let hub = hubTransport(inner: InMemoryCloudTransport())
        let stranger = UUID()
        let grant = CloudRecord(
            recordName: SliceKind.deviceGrant.recordName(id: stranger.uuidString), zone: .data,
            kind: SliceKind.deviceGrant.rawValue, modifiedAt: stamp, payload: Data("{}".utf8))
        do {
            try await hub.save([grant])
            XCTFail("expected noKeyboxRecipient")
        } catch let error as SecureTransportError {
            XCTAssertEqual(error, .noKeyboxRecipient("device_grant-\(stranger.uuidString)"))
        }
    }

    func testDataZoneReadsPassThroughUntouched() async throws {
        let inner = InMemoryCloudTransport()
        let hub = hubTransport(inner: inner)
        try await hub.save([slice(.target, id: "7")])
        let raw = try await inner.changes(in: .data, since: nil)

        let phone = try phoneTransport(inner: inner)
        let read = try await phone.changes(in: .data, since: nil)

        XCTAssertEqual(read, raw, "the replica opens DataZone envelopes on read; the transport hands them over as is")
    }

    func testDeleteMapsPlainNamesToWireNames() async throws {
        let inner = InMemoryCloudTransport()
        let hub = hubTransport(inner: inner)
        try await hub.save([slice(.target, id: "7")])
        let wire = try hub.wireName(plain: "target-7", zone: .data)

        try await hub.delete(recordNames: ["target-7", "heartbeat"], in: .data)

        let batch = try await inner.changes(in: .data, since: nil)
        XCTAssertTrue(batch.changed.isEmpty)
        XCTAssertEqual(batch.deletedRecordNames, [wire, "heartbeat"])
    }

    func testSaveSealedSendsStoredBytesUnchanged() async throws {
        let inner = InMemoryCloudTransport()
        let phone = try phoneTransport(inner: inner)
        let sealed = try await phone.seal(action())

        try await phone.saveSealed([sealed])
        try await phone.saveSealed([sealed])

        // Event 1 is the first send, event 2 the re-send: both carry the stored bytes.
        let latest = try await inner.changes(in: .relay, since: nil).changed
        let second = try await inner.changes(in: .relay, since: CloudChangeToken(value: 1)).changed
        XCTAssertEqual(latest, [stored(sealed, recordSeq: 2)])
        XCTAssertEqual(second.map(\.payload), [sealed.payload], "byte for byte: a deliberate re-send is not a new envelope")
    }

    func testSignalRecordsPassThroughUnsealed() async throws {
        let inner = InMemoryCloudTransport()
        let hub = hubTransport(inner: inner)
        let signal = CloudRecord(
            recordName: "sig-abcdefghijklmnopqrstuvwxyz", zone: .data, kind: WireKind.signal,
            modifiedAt: stamp, payload: Data())

        try await hub.save([signal])
        let saved = try await inner.changes(in: .data, since: nil).changed
        XCTAssertEqual(saved, [stored(signal, recordSeq: 1)])
        let read = try await hub.changes(in: .data, since: nil).changed
        XCTAssertEqual(read, [stored(signal, recordSeq: 1)])

        try await hub.delete(recordNames: [signal.recordName], in: .data)
        let deleted = try await inner.changes(in: .data, since: nil).deletedRecordNames
        XCTAssertEqual(deleted, [signal.recordName])
    }

    func testPlainNameForWireConsultsThePersistedIndexFirst() async throws {
        struct Index: WireNameIndex {
            func plainName(forWire wireName: String) -> String? { wireName == "persisted" ? "target-earlier" : nil }
        }
        let hub = hubTransport(inner: InMemoryCloudTransport(), names: Index())
        try await hub.save([slice(.target, id: "9")])
        let wire = try hub.wireName(plain: "target-9", zone: .data)

        let persisted = await hub.plainName(forWire: "persisted")
        let sealedHere = await hub.plainName(forWire: wire)
        let unknown = await hub.plainName(forWire: "neverseen")
        XCTAssertEqual(persisted, "target-earlier")
        XCTAssertEqual(sealedHere, "target-9", "sealed in this process")
        XCTAssertNil(unknown)
    }

    // MARK: - Relay round trip

    func testPhoneActionRoundTripsToTheHubAndTheEchoBack() async throws {
        let inner = InMemoryCloudTransport()
        let phone = try phoneTransport(inner: inner)
        let hub = hubTransport(inner: inner)
        let request = action()

        try await phone.save([request])
        let wireName = try phone.wireName(for: request)
        XCTAssertTrue(isBase32Name(wireName))

        let received = try await hub.changes(in: .relay, since: nil)
        XCTAssertEqual(received.changed.count, 1)
        let opened = try XCTUnwrap(received.changed.first)
        XCTAssertEqual(opened.recordName, "action-a1")
        XCTAssertEqual(opened.kind, "action")
        XCTAssertEqual(opened.payload, request.payload)
        XCTAssertEqual(opened.sealed?.senderID, TestE2E.deviceID)
        XCTAssertEqual(opened.sealed?.wireName, wireName)
        XCTAssertEqual(opened.sealed?.envelopeClass, .relayToHub)

        let echo = CloudRecord(
            recordName: opened.recordName, zone: .relay, kind: opened.kind, modifiedAt: stamp.addingTimeInterval(5),
            payload: action(status: "applied").payload, sealed: opened.sealed)
        try await hub.save([echo])

        let back = try await phone.changes(in: .relay, since: received.newToken)
        XCTAssertEqual(back.changed.count, 1)
        let echoed = try XCTUnwrap(back.changed.first)
        XCTAssertEqual(echoed.recordName, "action-a1")
        XCTAssertEqual(echoed.payload, echo.payload)
        XCTAssertEqual(echoed.sealed?.senderID, TestE2E.hubID)
        XCTAssertEqual(echoed.sealed?.envelopeClass, .relayToPhone)
    }

    func testThePhoneOpensItsOwnRelayRecords() async throws {
        let inner = InMemoryCloudTransport()
        let phone = try phoneTransport(inner: inner)
        try await phone.save([action()])

        let mine = try await phone.changes(in: .relay, since: nil).changed
        XCTAssertEqual(mine.map(\.recordName), ["action-a1"])
        XCTAssertEqual(mine.first?.sealed?.senderID, TestE2E.deviceID)
    }

    func testOpeningKeepsTheRecordOrigin() async throws {
        let base = InMemoryCloudTransport()
        let origin = RecordOrigin(author: "_owner-acme", serverAt: stamp.addingTimeInterval(5))
        let inner = OriginStampingTransport(base: base, origin: origin)
        let phone = try phoneTransport(inner: inner)
        try await phone.save([action()])

        let opened = try await phone.changes(in: .relay, since: nil).changed
        XCTAssertEqual(opened.map(\.origin), [origin])
    }

    func testTheHygieneScanCarriesTheOriginOfUnopenableRecords() async throws {
        let base = InMemoryCloudTransport()
        let stranger = try phoneTransport(inner: base, keys: TestE2E.stranger())
        try await stranger.save([action("s1", deviceID: TestE2E.strangerDeviceID)])
        let origin = RecordOrigin(author: "_colleague-a", serverAt: stamp.addingTimeInterval(7))
        let hub = hubTransport(inner: OriginStampingTransport(base: base, origin: origin))

        let scan = try await hub.relayHygieneScan()

        XCTAssertEqual(scan.unopenable.map(\.origin), [origin])
        XCTAssertEqual(scan.unopenable.first?.reason, "noRelayKey")
    }

    func testAnUnknownSendersRelayRecordIsDroppedAndReported() async throws {
        let inner = InMemoryCloudTransport()
        let stranger = try phoneTransport(inner: inner, keys: TestE2E.stranger())
        try await stranger.save([action("x1", deviceID: TestE2E.strangerDeviceID)])
        let rejections = Rejections()
        let hub = hubTransport(inner: inner, rejections: rejections)

        let batch = try await hub.changes(in: .relay, since: nil)
        _ = try await hub.changes(in: .relay, since: nil)

        XCTAssertTrue(batch.changed.isEmpty)
        XCTAssertEqual(rejections.values.count, 1, "reported once per wire name")
        XCTAssertEqual(batch.newToken.value, 1, "the token still advances past a dropped record")
    }

    func testARolledBackRelayRecordIsIgnoredAndAnIdenticalRedeliveryPasses() async throws {
        let inner = InMemoryCloudTransport()
        let phone = try phoneTransport(inner: inner, keys: TestE2E.phone(firstSeq: 5))
        let hub = hubTransport(inner: inner)
        let version1 = try await phone.seal(action(status: "pending"))
        let version2 = try await phone.seal(action(status: "cancelled"))
        XCTAssertEqual(try Envelope.parse(version1.payload).header.seq, 5)
        XCTAssertEqual(try Envelope.parse(version2.payload).header.seq, 6)

        try await inner.save([version1, version2])
        let first = try await hub.changes(in: .relay, since: nil)
        XCTAssertEqual(first.changed.map(\.payload), [action(status: "cancelled").payload])

        try await inner.save([version1])
        let rolledBack = try await hub.changes(in: .relay, since: first.newToken)
        XCTAssertTrue(rolledBack.changed.isEmpty, "an older (epoch, seq) of the same record is ignored")

        try await inner.save([version2])
        let redelivered = try await hub.changes(in: .relay, since: rolledBack.newToken)
        XCTAssertEqual(redelivered.changed.map(\.payload), [action(status: "cancelled").payload], ".same passes")
    }

    func testLockedKeysMakeChangesThrowSoTheTokenIsKept() async throws {
        let inner = InMemoryCloudTransport()
        let hub = hubTransport(inner: inner)
        try await hub.save([action()])
        let store = try TestE2E.phoneStore()
        let phone = try phoneTransport(inner: inner, keys: TestE2E.phone(store: store))
        store.isLocked = true

        do {
            _ = try await phone.changes(in: .relay, since: nil)
            XCTFail("expected keysUnavailable")
        } catch let error as SecureTransportError {
            XCTAssertEqual(error, .keysUnavailable)
        }

        store.isLocked = false
        let batch = try await phone.changes(in: .relay, since: nil)
        XCTAssertEqual(batch.changed.map(\.recordName), ["action-a1"], "replayed after unlock")
    }

    func testThePreviousEpochIsAcceptedOnlyWhileTheProviderSaysSo() async throws {
        let inner = InMemoryCloudTransport()
        let phone = try phoneTransport(inner: inner)
        let hubKeys = TestE2E.hub(epoch: 2)
        let hub = hubTransport(inner: inner, keys: hubKeys)

        try await phone.save([action("e1")])
        let accepted = try await hub.changes(in: .relay, since: nil)
        XCTAssertEqual(accepted.changed.map(\.recordName), ["action-e1"])
        XCTAssertEqual(accepted.changed.first?.sealed?.epoch, 1)

        hubKeys.acceptsPreviousEpoch = false
        try await phone.save([action("e2")])
        let refused = try await hub.changes(in: .relay, since: accepted.newToken)
        XCTAssertTrue(refused.changed.isEmpty, "D10: the previous epoch only within the provider's window")
    }

    // MARK: - F1 compaction and sweep

    private actor SpyInner: CompactingTransport, SweepingTransport {
        let inner = InMemoryCloudTransport()
        private(set) var compacted: [(CloudZoneID, Int)] = []
        private(set) var swept: [(CloudZoneID, Int)] = []

        func save(_ records: [CloudRecord]) async throws { try await inner.save(records) }
        func delete(recordNames: [String], in zone: CloudZoneID) async throws {
            try await inner.delete(recordNames: recordNames, in: zone)
        }
        func changes(in zone: CloudZoneID, since token: CloudChangeToken?) async throws -> CloudChangeBatch {
            try await inner.changes(in: zone, since: token)
        }
        func compact(in zone: CloudZoneID, keepSince token: CloudChangeToken) async throws {
            compacted.append((zone, token.value))
        }
        func sweepEvents(in zone: CloudZoneID, olderThan cutoff: Date, upTo token: CloudChangeToken) async throws -> Int {
            swept.append((zone, token.value))
            return 3
        }
    }

    func testCompactionAndSweepReachTheInnerTransport() async throws {
        let spy = SpyInner()
        let hub = hubTransport(inner: spy)
        try await hub.save([slice(.target, id: "1")])
        let secure: any CloudSyncTransport = try phoneTransport(inner: spy)

        let compacting = try XCTUnwrap(secure as? any CompactingTransport)
        let sweeping = try XCTUnwrap(secure as? any SweepingTransport)
        let hydrator = ReplicaHydrator(transport: secure, store: try ReplicaStore.inMemory(opener: TestE2E.opener()))
        _ = try await hydrator.hydrateOnce()
        let compacted = await spy.compacted
        XCTAssertEqual(compacted.map(\.0), [.data])
        XCTAssertEqual(compacted.map(\.1), [1])
        let removed = try await sweeping.sweepEvents(in: .relay, olderThan: stamp, upTo: CloudChangeToken(value: 4))
        XCTAssertEqual(removed, 3)
        let swept = await spy.swept
        XCTAssertEqual(swept.map(\.1), [4])
        try await compacting.compact(in: .relay, keepSince: CloudChangeToken(value: 2))
        let compactedAgain = await spy.compacted
        XCTAssertEqual(compactedAgain.count, 2)

        // An inner transport that buffers nothing: both are documented no-ops.
        let plain = try phoneTransport(inner: InMemoryCloudTransport())
        try await plain.compact(in: .data, keepSince: CloudChangeToken(value: 1))
        let none = try await plain.sweepEvents(in: .relay, olderThan: stamp, upTo: CloudChangeToken(value: 1))
        XCTAssertEqual(none, 0)
    }

    // MARK: - F2, F3, F4, F16

    func testTheHubPassesHellosThroughSealed() async throws {
        let inner = InMemoryCloudTransport()
        let phone = try phoneTransport(inner: inner)
        let hello = CloudRecord(
            recordName: "hello-\(TestE2E.deviceID.uuidString)", zone: .relay, kind: RelayRecordKind.hello.rawValue,
            modifiedAt: stamp, payload: Data("{\"device\":{}}".utf8))
        try await phone.save([hello])
        let wireBatch = try await inner.changes(in: .relay, since: nil)
        let wire = try XCTUnwrap(wireBatch.changed.first)

        let hub = hubTransport(inner: inner)
        let read = try await hub.changes(in: .relay, since: nil).changed

        XCTAssertEqual(read.count, 1)
        XCTAssertEqual(read.first?.recordName, hello.recordName)
        XCTAssertEqual(read.first?.kind, RelayRecordKind.hello.rawValue)
        XCTAssertEqual(read.first?.payload, wire.payload, "F4: the envelope stays sealed for handleHello")
        XCTAssertNil(read.first?.sealed, "nothing about the hello is authenticated yet")
    }

    func testTheHubOpensItsOwnEchoesAndTheRollbackGuardKeysOnTheSender() async throws {
        let inner = InMemoryCloudTransport()
        let phone = try phoneTransport(inner: inner, keys: TestE2E.phone(firstSeq: 900))
        let hub = hubTransport(inner: inner, keys: TestE2E.hub(firstSeq: 5))
        try await phone.save([action()])
        let mine = try await phone.changes(in: .relay, since: nil)
        XCTAssertEqual(mine.changed.first?.sealed?.seq, 900)

        let received = try await hub.changes(in: .relay, since: nil)
        let opened = try XCTUnwrap(received.changed.first)
        try await hub.save([CloudRecord(
            recordName: opened.recordName, zone: .relay, kind: opened.kind, modifiedAt: stamp,
            payload: action(status: "applied").payload, sealed: opened.sealed)])

        let echo = try await phone.changes(in: .relay, since: mine.newToken).changed
        XCTAssertEqual(echo.count, 1, "seq 5 in the hub's space is not older than 900 in the phone's")
        XCTAssertEqual(echo.first?.sealed?.seq, 5)

        let own = try await hub.changes(in: .relay, since: received.newToken).changed
        XCTAssertEqual(own.map(\.recordName), ["action-a1"])
        XCTAssertEqual(own.first?.sealed?.senderID, TestE2E.hubID)
        XCTAssertEqual(own.first?.sealed?.envelopeClass, .relayToPhone)
        XCTAssertEqual(own.first?.payload, action(status: "applied").payload)
    }

    func testUnopenableRelayRecordsAreListedForHygiene() async throws {
        let inner = InMemoryCloudTransport()
        let stranger = try phoneTransport(inner: inner, keys: TestE2E.stranger())
        try await stranger.save([action("s1", deviceID: TestE2E.strangerDeviceID)])
        let phone = try phoneTransport(inner: inner)
        try await phone.save([action("p1")])
        let hub = hubTransport(inner: inner)

        let scan = try await hub.relayHygieneScan()

        XCTAssertEqual(scan.opened.map(\.recordName), ["action-p1"])
        XCTAssertEqual(scan.unopenable.count, 1)
        let strangerWire = try stranger.wireName(plain: "action-s1", zone: .relay)
        XCTAssertEqual(scan.unopenable.first, UnopenableRecord(wireName: strangerWire, modifiedAt: stamp, reason: "noRelayKey"))

        try await hub.deleteWire(wireNames: [strangerWire], in: .relay)
        let deleted = try await inner.changes(in: .relay, since: nil).deletedRecordNames
        XCTAssertEqual(deleted, [strangerWire])
    }

    func testTheEchoIsSealedToTheAuthenticatedSender() async throws {
        let inner = InMemoryCloudTransport()
        let hub = hubTransport(inner: inner)
        let sealedInfo = SealedInfo(
            wireName: "w", senderID: TestE2E.deviceID, epoch: 1, seq: 1, envelopeClass: .relayToHub)
        // The payload names another device; the echo still goes to the authenticated sender.
        let echo = CloudRecord(
            recordName: "action-a1", zone: .relay, kind: "action", modifiedAt: stamp,
            payload: action(deviceID: TestE2E.strangerDeviceID).payload, sealed: sealedInfo)
        try await hub.save([echo])

        let phone = try phoneTransport(inner: inner)
        let read = try await phone.changes(in: .relay, since: nil).changed
        XCTAssertEqual(read.map(\.recordName), ["action-a1"], "only the authenticated sender's key opens it")
    }

    func testAnEchoWithoutSealedInfoGoesToThePayloadsDevice() async throws {
        let inner = InMemoryCloudTransport()
        let hub = hubTransport(inner: inner)
        try await hub.save([action(status: "applied")])

        let read = try await phoneTransport(inner: inner).changes(in: .relay, since: nil).changed
        XCTAssertEqual(read.map(\.recordName), ["action-a1"])
    }

    func testARelayRecordWhosePayloadDeviceIDIsNotItsSenderIsStillReturnedWithTheAuthenticatedSender() async throws {
        let inner = InMemoryCloudTransport()
        let phone = try phoneTransport(inner: inner)
        try await phone.save([action(deviceID: TestE2E.strangerDeviceID)])

        let read = try await hubTransport(inner: inner).changes(in: .relay, since: nil).changed

        XCTAssertEqual(read.count, 1, "the processor decides on the mismatch; the transport does not hide it")
        XCTAssertEqual(read.first?.sealed?.senderID, TestE2E.deviceID)
    }

    func testThePhoneRefusesToWriteDataZone() async throws {
        let phone = try phoneTransport(inner: InMemoryCloudTransport())
        do {
            try await phone.save([slice()])
            XCTFail("expected wrongRole")
        } catch let error as SecureTransportError {
            XCTAssertEqual(error, .wrongRole)
        }
    }

    func testAnUnknownKindIsRefused() async throws {
        let hub = hubTransport(inner: InMemoryCloudTransport())
        let odd = CloudRecord(recordName: "odd-1", zone: .data, kind: "odd", modifiedAt: stamp, payload: Data())
        do {
            try await hub.save([odd])
            XCTFail("expected unknownKind")
        } catch let error as SecureTransportError {
            XCTAssertEqual(error, .unknownKind("odd"))
        }
    }

    // MARK: - Conditional writes and controls

    private let controlID = "11111111-2222-4333-8444-555555555555"

    private func control(kind: String = "skip_to", deviceID: UUID = TestE2E.deviceID) -> CloudRecord {
        CloudRecord(
            recordName: "c-\(controlID)", zone: .relay, kind: RelayRecordKind.control.rawValue, modifiedAt: stamp,
            payload: Data(
                "{\"device_id\":\"\(deviceID.uuidString)\",\"hub_id\":\"\(TestE2E.hubID.uuidString)\",\"id\":\"\(controlID)\",\"kind\":\"\(kind)\"}"
                    .utf8))
    }

    /// A control sealed the way a hub that knows the kind seals it (h2p to the phone): the Swift hub never does.
    private func hubSealedControl(wireName: String) throws -> CloudRecord {
        let keys = TestE2E.hub()
        let plain = control(kind: "resend_from")
        let frame = InnerFrame(kind: plain.kind, id: plain.recordName, payload: plain.payload)
        let envelope = try EnvelopeSealer.sealSymmetric(
            frame, envelopeClass: .relayToPhone,
            key: try keys.relayKey(.hubToPhone, deviceID: TestE2E.deviceID, epoch: 1),
            hubID: TestE2E.hubID, senderID: TestE2E.hubID, epoch: 1, seq: 77,
            context: EnvelopeContext(zone: .relay, wireName: wireName), signer: nil)
        return CloudRecord(recordName: wireName, zone: .relay, kind: WireKind.envelope, modifiedAt: stamp, payload: envelope)
    }

    func testAConditionalSaveForwardsTheSealedBytes() async throws {
        let inner = InMemoryCloudTransport()
        let phone = try phoneTransport(inner: inner)
        let sealed = try await phone.seal(action())

        let first = try await phone.saveSealed([ConditionalSave(record: sealed, expect: .absent)])
        let again = try await phone.saveSealed([ConditionalSave(record: sealed, expect: .absent)])

        XCTAssertEqual(first, [.saved(recordSeq: 1)])
        XCTAssertEqual(again, [.conflict(current: stored(sealed, recordSeq: 1))], "the wire record comes back as it is stored")
        let onWire = try await inner.changes(in: .relay, since: nil).changed
        XCTAssertEqual(onWire.map(\.recordName), [sealed.recordName], "the wire name is forwarded, never re-derived")
        XCTAssertEqual(onWire.map(\.payload), [sealed.payload], "byte for byte: no new envelope")

        let deleted = try await phone.deleteSealed([
            ConditionalDelete(recordName: sealed.recordName, zone: .relay, expect: .seq(1))
        ])
        XCTAssertEqual(deleted, [.deleted])
        let gone = try await inner.changes(in: .relay, since: nil).deletedRecordNames
        XCTAssertEqual(gone, [sealed.recordName])
    }

    func testAConflictsCurrentRecordOpens() async throws {
        let inner = InMemoryCloudTransport()
        let phone = try phoneTransport(inner: inner)
        let hub = hubTransport(inner: inner)
        try await phone.save([action()])
        let received = try await hub.changes(in: .relay, since: nil).changed
        let opened = try XCTUnwrap(received.first)
        try await hub.save([CloudRecord(
            recordName: opened.recordName, zone: .relay, kind: opened.kind, modifiedAt: stamp,
            payload: action(status: "applied").payload, sealed: opened.sealed)])

        let resent = try await phone.seal(action())
        let outcome = try await phone.saveSealed([ConditionalSave(record: resent, expect: .absent)])
        guard case .conflict(let current)? = outcome.first else { return XCTFail("expected a conflict, got \(outcome)") }

        let reopened = try await phone.openConflict(current)
        let echo = try XCTUnwrap(reopened)
        XCTAssertEqual(echo.recordName, "action-a1")
        XCTAssertEqual(echo.kind, RelayRecordKind.action.rawValue)
        XCTAssertEqual(echo.payload, action(status: "applied").payload)
        XCTAssertEqual(echo.sealed?.senderID, TestE2E.hubID)
        XCTAssertEqual(echo.recordSeq, 2)

        let garbage = CloudRecord(
            recordName: current.recordName, zone: .relay, kind: WireKind.envelope, modifiedAt: stamp, payload: Data("x".utf8))
        let unopened = try await phone.openConflict(garbage)
        XCTAssertNil(unopened)
    }

    func testThePhoneOpensHubControlsAndTheHubStillDropsThem() async throws {
        let inner = InMemoryCloudTransport()
        let phone = try phoneTransport(inner: inner)
        let rejections = Rejections()
        let hub = hubTransport(inner: inner, rejections: rejections)

        // p2h: the phone seals its own control and opens it back.
        try await phone.save([control()])
        let mine = try await phone.changes(in: .relay, since: nil).changed
        XCTAssertEqual(mine.map(\.recordName), ["c-\(controlID)"])
        XCTAssertEqual(mine.first?.kind, RelayRecordKind.control.rawValue)
        XCTAssertEqual(mine.first?.payload, control().payload)

        // The Swift hub drops it as before.
        let atHub = try await hub.changes(in: .relay, since: nil).changed
        XCTAssertTrue(atHub.isEmpty)
        XCTAssertEqual(rejections.values.map(\.reason), ["unknownKind"])
        do {
            _ = try await hub.seal(control())
            XCTFail("expected unknownKind")
        } catch let error as SecureTransportError {
            XCTAssertEqual(error, .unknownKind(RelayRecordKind.control.rawValue))
        }

        // h2p: a control from the hub opens on the phone.
        let fresh = InMemoryCloudTransport()
        let reader = try phoneTransport(inner: fresh)
        let hubWire = try reader.wireName(plain: control().recordName, zone: .relay)
        try await fresh.save([try hubSealedControl(wireName: hubWire)])
        let fromHub = try await reader.changes(in: .relay, since: nil).changed
        XCTAssertEqual(fromHub.map(\.recordName), [control().recordName])
        XCTAssertEqual(fromHub.first?.kind, RelayRecordKind.control.rawValue)
        XCTAssertEqual(fromHub.first?.sealed?.senderID, TestE2E.hubID)
        XCTAssertEqual(fromHub.first?.sealed?.envelopeClass, .relayToPhone)
    }

    func testAPlainTransportIsNotConditional() async throws {
        let plain = try phoneTransport(inner: OriginStampingTransport(base: InMemoryCloudTransport(), origin: .unknown))
        XCTAssertFalse(plain.isConditional)
        XCTAssertTrue(try phoneTransport(inner: InMemoryCloudTransport()).isConditional)

        let sealed = try await plain.seal(action())
        do {
            _ = try await plain.saveSealed([ConditionalSave(record: sealed, expect: .absent)])
            XCTFail("expected notConditional")
        } catch let error as SecureTransportError {
            XCTAssertEqual(error, .notConditional)
        }
        do {
            _ = try await plain.deleteSealed([ConditionalDelete(recordName: sealed.recordName, zone: .relay, expect: .none)])
            XCTFail("expected notConditional")
        } catch let error as SecureTransportError {
            XCTAssertEqual(error, .notConditional)
        }
    }

    // MARK: - recordSeq survives opening

    func testAnOpenedRelayRecordKeepsItsRecordSeq() async throws {
        let inner = InMemoryCloudTransport()
        let phone = try phoneTransport(inner: inner)
        try await phone.save([action("a1"), action("a2")])

        let mine = try await phone.changes(in: .relay, since: nil).changed
        XCTAssertEqual(mine.map(\.recordName), ["action-a1", "action-a2"])
        XCTAssertEqual(mine.map(\.recordSeq), [1, 2])
    }

    func testAPassedThroughHelloKeepsItsRecordSeq() async throws {
        let inner = InMemoryCloudTransport()
        let phone = try phoneTransport(inner: inner)
        try await phone.save([action()])
        try await phone.save([CloudRecord(
            recordName: "hello-\(TestE2E.deviceID.uuidString)", zone: .relay, kind: RelayRecordKind.hello.rawValue,
            modifiedAt: stamp, payload: Data("{\"device\":{}}".utf8))])

        let read = try await hubTransport(inner: inner).changes(in: .relay, since: nil).changed
        let hello = try XCTUnwrap(read.first { $0.kind == RelayRecordKind.hello.rawValue })
        XCTAssertEqual(hello.recordSeq, 2)
    }

    // MARK: - Rollback guard

    func testInMemoryRollbackGuardKeysOnWireNameAndSender() throws {
        let guardStore = InMemoryRollbackGuard()
        let phone = UUID(), hub = UUID()
        XCTAssertEqual(try guardStore.check(wireName: "w", senderID: phone, epoch: 1, seq: 900), .newer)
        try guardStore.record(wireName: "w", senderID: phone, epoch: 1, seq: 900)
        XCTAssertEqual(try guardStore.check(wireName: "w", senderID: phone, epoch: 1, seq: 900), .same)
        XCTAssertEqual(try guardStore.check(wireName: "w", senderID: phone, epoch: 1, seq: 899), .older)
        XCTAssertEqual(try guardStore.check(wireName: "w", senderID: phone, epoch: 2, seq: 1), .newer)
        XCTAssertEqual(try guardStore.check(wireName: "w", senderID: hub, epoch: 1, seq: 5), .newer, "F3")
    }

    // MARK: - Fix round 1

    func testARolledBackRecordIsListedForHygiene() async throws {
        let inner = InMemoryCloudTransport()
        let phone = try phoneTransport(inner: inner)
        let hub = hubTransport(inner: inner)
        let version1 = try await phone.seal(action(status: "pending"))
        let version2 = try await phone.seal(action(status: "cancelled"))
        try await inner.save([version2])
        _ = try await hub.changes(in: .relay, since: nil)
        try await inner.save([version1])

        let scan = try await hub.relayHygieneScan()

        XCTAssertTrue(scan.opened.isEmpty)
        XCTAssertEqual(scan.unopenable, [UnopenableRecord(wireName: version1.recordName, modifiedAt: stamp, reason: "rolledBack")],
                       "F2: hygiene can still age out a rolled-back copy by wire name")
    }

    func testASignalShapedRecordInRelayZoneIsNotPassedThrough() async throws {
        let inner = InMemoryCloudTransport()
        let rejections = Rejections()
        let hub = hubTransport(inner: inner, rejections: rejections)
        let forged = CloudRecord(
            recordName: "action-a1", zone: .relay, kind: WireKind.signal, modifiedAt: stamp,
            payload: action().payload)
        let shaped = CloudRecord(
            recordName: "sig-abcdefghijklmnopqrstuvwxyz", zone: .relay, kind: WireKind.signal, modifiedAt: stamp,
            payload: Data())
        try await inner.save([forged, shaped])

        let read = try await hub.changes(in: .relay, since: nil).changed
        let scan = try await hub.relayHygieneScan()

        XCTAssertTrue(read.isEmpty, "signals live in DataZone only (D14); a relay \"sig\" record is unauthenticated")
        XCTAssertEqual(rejections.values.map(\.reason), ["signalInRelayZone", "signalInRelayZone"])
        XCTAssertEqual(scan.unopenable.map(\.wireName), ["action-a1", shaped.recordName])
    }

    func testALockedKeyInsideTheOwnEchoLoopPropagates() async throws {
        let inner = InMemoryCloudTransport()
        let hubKeys = TestE2E.hub()
        let rejections = Rejections()
        let hub = hubTransport(inner: inner, keys: hubKeys, rejections: rejections)
        try await hub.save([action(status: "applied")])
        hubKeys.isLocked = true

        do {
            _ = try await hub.changes(in: .relay, since: nil)
            XCTFail("expected keysUnavailable")
        } catch let error as SecureTransportError {
            XCTAssertEqual(error, .keysUnavailable, "a locked key is never a miss in the h2p key loop")
        }
        XCTAssertTrue(rejections.values.isEmpty, "nothing dropped while locked")

        hubKeys.isLocked = false
        let replay = try await hub.changes(in: .relay, since: nil)
        XCTAssertEqual(replay.changed.map(\.recordName), ["action-a1"], "the kept token replays after unlock")
    }

    func testAForgedHubEchoIsUnopenableAtTheHub() async throws {
        let inner = InMemoryCloudTransport()
        let wire = "abcdefghijklmnopqrstuvwxyz"
        // Claims to be the hub's own h2p echo, sealed under a key no linked device holds.
        let forged = try EnvelopeSealer.sealSymmetric(
            InnerFrame(kind: "action", id: "action-a1", payload: action(status: "applied").payload),
            envelopeClass: .relayToPhone, key: SymmetricKey(size: .bits256), hubID: TestE2E.hubID,
            senderID: TestE2E.hubID, epoch: 1, seq: 99, context: EnvelopeContext(zone: .relay, wireName: wire),
            signer: nil)
        try await inner.save([CloudRecord(recordName: wire, zone: .relay, kind: WireKind.envelope, modifiedAt: stamp, payload: forged)])
        let rejections = Rejections()
        let hub = hubTransport(inner: inner, rejections: rejections)

        let read = try await hub.changes(in: .relay, since: nil).changed
        let scan = try await hub.relayHygieneScan()

        XCTAssertTrue(read.isEmpty)
        XCTAssertEqual(rejections.values.map(\.reason), ["noRelayKey"])
        XCTAssertEqual(scan.unopenable, [UnopenableRecord(wireName: wire, modifiedAt: stamp, reason: "noRelayKey")])
    }

    // MARK: - Fix round 2

    func testADataZoneSignalWithoutTheSigPrefixNeverReachesTheConsumer() async throws {
        let inner = InMemoryCloudTransport()
        let rejections = Rejections()
        let phone = try phoneTransport(inner: inner, rejections: rejections)
        let wellShaped = CloudRecord(
            recordName: "sig-abcdefghijklmnopqrstuvwxyz", zone: .data, kind: WireKind.signal, modifiedAt: stamp, payload: Data())
        let misnamed = CloudRecord(
            recordName: "target-7", zone: .data, kind: WireKind.signal, modifiedAt: stamp, payload: Data())
        try await inner.save([wellShaped, misnamed])

        let read = try await phone.changes(in: .data, since: nil).changed

        XCTAssertEqual(read, [stored(wellShaped, recordSeq: 1)], "only the signal shape passes")
        XCTAssertEqual(rejections.values.map(\.wireName), ["target-7"])
        XCTAssertEqual(rejections.values.map(\.reason), ["malformedSignal"])
    }

    func testADataZoneSignalWithAPayloadNeverReachesTheConsumer() async throws {
        let inner = InMemoryCloudTransport()
        let rejections = Rejections()
        let phone = try phoneTransport(inner: inner, rejections: rejections)
        let wellShaped = CloudRecord(
            recordName: "sig-abcdefghijklmnopqrstuvwxyz", zone: .data, kind: WireKind.signal, modifiedAt: stamp, payload: Data())
        let carrying = CloudRecord(
            recordName: "sig-bcdefghijklmnopqrstuvwxyz2", zone: .data, kind: WireKind.signal, modifiedAt: stamp,
            payload: Data("{\"title\":\"plaintext\"}".utf8))
        try await inner.save([wellShaped, carrying])

        let read = try await phone.changes(in: .data, since: nil).changed

        XCTAssertEqual(read, [stored(wellShaped, recordSeq: 1)])
        XCTAssertEqual(rejections.values.map(\.wireName), [carrying.recordName])
        XCTAssertEqual(rejections.values.map(\.reason), ["malformedSignal"])
    }

    // MARK: - Keybox candidates and stored pairs (relay client Phase 5, Task 8)

    func testNoCandidateOpensIsNotALockError() async throws {
        let store = try TestE2E.phoneStore()
        try EphemeralLink.make(store, epochs: [1])
        let phone = try phoneTransport(inner: InMemoryCloudTransport(), keys: try TestE2E.phone(store: store))
        let sealed = try EphemeralLink.sealedKeybox(to: Curve25519.KeyAgreement.PrivateKey().publicKey)

        do {
            _ = try await phone.openKeybox(sealed: sealed, deviceID: TestE2E.deviceID)
            XCTFail("sealed to a key this phone does not hold")
        } catch EnvelopeError.authenticationFailed {}
        XCTAssertThrowsError(try TestE2E.opener(store: store).openKeybox(
            wireName: Keybox.recordName(deviceID: TestE2E.deviceID.uuidString), envelope: sealed)
        ) { XCTAssertEqual($0 as? EnvelopeError, .authenticationFailed) }

        store.isLocked = true
        do {
            _ = try await phone.openKeybox(sealed: sealed, deviceID: TestE2E.deviceID)
            XCTFail("locked")
        } catch SecureTransportError.keysUnavailable {}
    }

    func testASignatureFailureIsNotRetriedOnOtherKeys() async throws {
        let store = try TestE2E.phoneStore()
        try EphemeralLink.make(store, epochs: [1])
        let forged = try EphemeralLink.sealedKeybox(
            to: TestE2E.deviceIdentity.agreement.publicKey, signer: Curve25519.Signing.PrivateKey())
        let phone = try phoneTransport(inner: InMemoryCloudTransport(), keys: try TestE2E.phone(store: store))

        do {
            _ = try await phone.openKeybox(sealed: forged, deviceID: TestE2E.deviceID)
            XCTFail("a forged keybox")
        } catch EnvelopeError.signatureInvalid {}
        // Checked once, before any key is tried: even the key it was sealed to never opens it.
        XCTAssertThrowsError(try SealedBox.open(
            forged, envelopeClass: .keybox, recipients: [TestE2E.deviceIdentity.agreement],
            info: SealedBox.keyboxInfo(hubID: TestE2E.hubID, deviceID: TestE2E.deviceID),
            context: EnvelopeContext(zone: .data, wireName: Keybox.recordName(deviceID: TestE2E.deviceID.uuidString)),
            verifier: TestE2E.hubSigningKey.publicKey)
        ) { XCTAssertEqual($0 as? EnvelopeError, .signatureInvalid) }
    }

    /// Sim rule 14 under stored pairs: the old envelope opens with its epoch's stored p2h key and goes out sealed with
    /// the current epoch's.
    func testResealUsesStoredKeysForTheOldEpochAndTheCurrentForTheNew() async throws {
        let store = try TestE2E.phoneStore()
        let device = Curve25519.KeyAgreement.PrivateKey()
        let two = try EphemeralLink.pair(epoch: 2, device: device, hub: Curve25519.KeyAgreement.PrivateKey())
        let three = try EphemeralLink.pair(epoch: 3, device: device, hub: Curve25519.KeyAgreement.PrivateKey())
        try EphemeralLink.make(store, epochs: [])
        try EphemeralLink.add(store, epoch: 2, pair: two)
        let phone = try phoneTransport(inner: InMemoryCloudTransport(), keys: try TestE2E.phone(store: store))
        let sealed = try await phone.seal(action("a7"))
        let context = EnvelopeContext(zone: .relay, wireName: sealed.recordName)
        XCTAssertEqual(try EnvelopeSealer.openSymmetric(
            sealed.payload, accepting: [.relayToHub], context: context, verifier: nil) { _ in SymmetricKey(data: two.p2h) }
            .header.epoch, 2)

        try EphemeralLink.add(store, epoch: 3, pair: three)
        let maybeResealed = try await phone.reseal(ownEnvelope: sealed.payload, wireName: sealed.recordName, modifiedAt: stamp)
        let resealed = try XCTUnwrap(maybeResealed)

        let opened = try EnvelopeSealer.openSymmetric(
            resealed.payload, accepting: [.relayToHub], context: context, verifier: nil) { _ in SymmetricKey(data: three.p2h) }
        XCTAssertEqual(opened.header.epoch, 3)
        XCTAssertEqual(opened.frame.id, "action-a7")
        XCTAssertThrowsError(try EnvelopeSealer.openSymmetric(
            resealed.payload, accepting: [.relayToHub], context: context, verifier: nil
        ) { header in
            try KeyDerivation.relayKey(
                agreementPrivate: TestE2E.hubAgreementKey, peerPublic: TestE2E.deviceIdentity.agreement.publicKey,
                linkNonce: TestE2E.linkNonce, hubID: TestE2E.hubID, deviceID: TestE2E.deviceID, epoch: header.epoch,
                direction: .phoneToHub)
        }, "never the static key")
        // The replica's overlay opens both with the same rule.
        let opener = try TestE2E.opener(store: store)
        XCTAssertEqual(try opener.openOwnRelay(wireName: sealed.recordName, envelope: resealed.payload).id, "action-a7")
        XCTAssertEqual(try opener.openOwnRelay(wireName: sealed.recordName, envelope: sealed.payload).id, "action-a7")
    }

    // MARK: - The hub's heartbeat copy (#2771)

    private func heartbeatPayload() -> Data { Data("{\"updated_at\":1796805000}".utf8) }

    /// The copy as the Go hub seals it: h2p to the paired phone, kind and plain name `heartbeat`, in `epoch`.
    private func hubSealedHeartbeat(wireName: String, epoch: UInt32 = 1, seq: UInt64 = 90) throws -> CloudRecord {
        let frame = InnerFrame(kind: RelayRecordKind.heartbeat.rawValue, id: "heartbeat", payload: heartbeatPayload())
        let envelope = try EnvelopeSealer.sealSymmetric(
            frame, envelopeClass: .relayToPhone,
            key: try TestE2E.hub(epoch: epoch).relayKey(.hubToPhone, deviceID: TestE2E.deviceID, epoch: epoch),
            hubID: TestE2E.hubID, senderID: TestE2E.hubID, epoch: epoch, seq: seq,
            context: EnvelopeContext(zone: .relay, wireName: wireName), signer: nil)
        return CloudRecord(recordName: wireName, zone: .relay, kind: WireKind.envelope, modifiedAt: stamp, payload: envelope)
    }

    /// A phone on an ephemeral link holding epochs 2 and 3: epoch 4 is pending, epoch 1 gone.
    private func rotatedPhone(inner: InMemoryCloudTransport, rejections: Rejections) throws -> SecureTransport {
        let store = try TestE2E.phoneStore()
        try EphemeralLink.make(store, epochs: [2, 3])
        return try phoneTransport(inner: inner, keys: TestE2E.phone(store: store), rejections: rejections)
    }

    func testHeartbeatCopyWireNameMatchesTheHub() async throws {
        struct Case: Decodable {
            var wireName: String
            var envelope: String
        }
        struct File: Decodable {
            var epoch: UInt32
            var cases: [String: Case]
        }
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // WatchtowerSyncTests
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerKit
            .deletingLastPathComponent() // repo
            .appendingPathComponent("internal/hub/secure/testdata/go-sealed.json")
        let file = try JSONDecoder().decode(File.self, from: Data(contentsOf: url))
        let item = try XCTUnwrap(file.cases["heartbeatCopy"])
        let k = try E2EFixtureKeys()
        let store = try InMemoryPhoneKeyStore(identity: DeviceIdentityKeys(signing: k.devSig, agreement: k.devKX))
        try store.saveHubLink(HubLinkKeys(
            hubID: k.hubID.uuidString, hubSigningKey: k.hubSig.publicKey.rawRepresentation,
            hubAgreementKey: k.hubKX.publicKey.rawRepresentation, linkNonce: k.linkNonce,
            metaKey: E2EFixtureKeys.metaKeyBytes,
            epochs: [EpochKeys(epoch: file.epoch, dataKey: Data(repeating: 1, count: 32), alertKey: Data(repeating: 2, count: 32))]))
        let inner = InMemoryCloudTransport()
        let phone = SecureTransport(
            inner: inner,
            keys: try PhoneKeyProvider(store: store, hubID: k.hubID.uuidString, seq: SeqAllocator(load: { 1 }, store: { _ in })),
            rollback: InMemoryRollbackGuard())

        let name = try await phone.heartbeatCopyWireName()
        XCTAssertEqual(name, item.wireName)
        let again = try await phone.heartbeatCopyWireName()
        XCTAssertEqual(again, name, "one name per link")

        try await inner.save([CloudRecord(
            recordName: item.wireName, zone: .relay, kind: WireKind.envelope, modifiedAt: stamp,
            payload: Data(hex: item.envelope))])
        let (batch, gone) = try await phone.relayChanges(since: nil)
        XCTAssertEqual(gone, 0)
        let copy = try XCTUnwrap(batch.changed.first)
        XCTAssertEqual(batch.changed.count, 1)
        XCTAssertEqual(copy.kind, RelayRecordKind.heartbeat.rawValue)
        XCTAssertEqual(copy.sealed?.envelopeClass, .relayToPhone)
        XCTAssertEqual(copy.sealed?.senderID, k.hubID)
        let object = try XCTUnwrap(try JSONSerialization.jsonObject(with: copy.payload) as? [String: Any])
        XCTAssertEqual(Set(object.keys), ["updated_at"])
    }

    func testHeartbeatCopyWireNameIsNilWhileTheKeysAreLocked() async throws {
        let store = try TestE2E.phoneStore()
        let phone = try phoneTransport(inner: InMemoryCloudTransport(), keys: TestE2E.phone(store: store))
        store.isLocked = true
        let locked = try await phone.heartbeatCopyWireName()
        XCTAssertNil(locked)
        store.isLocked = false
        let unlocked = try await phone.heartbeatCopyWireName()
        XCTAssertEqual(unlocked, KeyDerivation.recordName(metaKey: TestE2E.metaKey, zone: .relay, kind: "heartbeat", id: ""))
    }

    func testHeartbeatOpensOnlyHubToPhone() async throws {
        let rejections = Rejections()
        let inner = InMemoryCloudTransport()
        let keys = try TestE2E.phone()
        let phone = try phoneTransport(inner: inner, keys: keys, rejections: rejections)
        let named = try await phone.heartbeatCopyWireName()
        let copyName = try XCTUnwrap(named)

        // The phone never seals the kind itself.
        let plain = CloudRecord(
            recordName: "heartbeat", zone: .relay, kind: RelayRecordKind.heartbeat.rawValue, modifiedAt: stamp,
            payload: heartbeatPayload())
        do {
            _ = try await phone.seal(plain)
            XCTFail("expected unknownKind")
        } catch let error as SecureTransportError {
            XCTAssertEqual(error, .unknownKind(RelayRecordKind.heartbeat.rawValue))
        }

        // Sealed phone → hub under this phone's own key: dropped as an unknown kind.
        let frame = InnerFrame(kind: RelayRecordKind.heartbeat.rawValue, id: "heartbeat", payload: heartbeatPayload())
        let p2h = try EnvelopeSealer.sealSymmetric(
            frame, envelopeClass: .relayToHub, key: try keys.relayKey(.phoneToHub, deviceID: TestE2E.deviceID, epoch: 1),
            hubID: TestE2E.hubID, senderID: TestE2E.deviceID, epoch: 1, seq: 5,
            context: EnvelopeContext(zone: .relay, wireName: copyName), signer: nil)
        try await inner.save([CloudRecord(recordName: copyName, zone: .relay, kind: WireKind.envelope, modifiedAt: stamp, payload: p2h)])
        let wrongWay = try await phone.relayChanges(since: nil)
        XCTAssertTrue(wrongWay.batch.changed.isEmpty)
        XCTAssertEqual(rejections.values.map(\.reason), ["unknownKind"])

        // A plaintext relay-zone heartbeat under the copy's name never opens.
        let plainInner = InMemoryCloudTransport()
        let plainRejections = Rejections()
        let plainReader = try phoneTransport(inner: plainInner, rejections: plainRejections)
        try await plainInner.save([CloudRecord(
            recordName: copyName, zone: .relay, kind: RelayRecordKind.heartbeat.rawValue, modifiedAt: stamp,
            payload: heartbeatPayload())])
        let plaintext = try await plainReader.relayChanges(since: nil)
        XCTAssertTrue(plaintext.batch.changed.isEmpty)
        XCTAssertEqual(plaintext.epochGone, 0)
        XCTAssertEqual(plainRejections.values.map(\.wireName), [copyName])

        // The hub's h2p copy opens.
        let hubInner = InMemoryCloudTransport()
        let reader = try phoneTransport(inner: hubInner)
        try await hubInner.save([try hubSealedHeartbeat(wireName: copyName)])
        let opened = try await reader.relayChanges(since: nil).batch.changed
        XCTAssertEqual(opened.map(\.kind), [RelayRecordKind.heartbeat.rawValue])
        XCTAssertEqual(opened.first?.recordName, "heartbeat")
        XCTAssertEqual(opened.first?.payload, heartbeatPayload())
    }

    func testAMalformedHeartbeatCopyIsDroppedAndNeverHoldsTheMailbox() async throws {
        let rejections = Rejections()
        let inner = InMemoryCloudTransport()
        let phone = try phoneTransport(inner: inner, rejections: rejections)
        let named = try await phone.heartbeatCopyWireName()
        let copyName = try XCTUnwrap(named)
        var garbage = try hubSealedHeartbeat(wireName: copyName).payload
        garbage[garbage.count - 1] ^= 0xFF
        try await inner.save([
            CloudRecord(recordName: copyName, zone: .relay, kind: WireKind.envelope, modifiedAt: stamp, payload: garbage)
        ])
        try await TestE2E.hubTransport(inner: inner).save([action(status: "applied")])

        let (batch, gone) = try await phone.relayChanges(since: nil)
        XCTAssertEqual(batch.changed.map(\.recordName), ["action-a1"])
        XCTAssertEqual(gone, 0)
        XCTAssertEqual(rejections.values.map(\.wireName), [copyName])
        let scan = try await phone.relayHygieneScan()
        XCTAssertEqual(scan.opened.map(\.recordName), ["action-a1"])
        XCTAssertTrue(scan.unopenable.isEmpty, "the hub's copy is never aged out by the phone")
        XCTAssertEqual(scan.pending, 0)
    }

    func testHeartbeatInPendingEpochIsDroppedNotWaited() async throws {
        let rejections = Rejections()
        let inner = InMemoryCloudTransport()
        let phone = try rotatedPhone(inner: inner, rejections: rejections)
        let named = try await phone.heartbeatCopyWireName()
        let copyName = try XCTUnwrap(named)
        try await inner.save([try hubSealedHeartbeat(wireName: copyName, epoch: 4)])
        try await TestE2E.hubTransport(TestE2E.hub(epoch: 3), inner: inner).save([action(status: "applied")])

        let (batch, gone) = try await phone.relayChanges(since: nil)
        XCTAssertEqual(batch.changed.map(\.recordName), ["action-a1"], "the action behind the copy is read")
        XCTAssertEqual(gone, 0)
        XCTAssertEqual(rejections.values.map(\.wireName), [copyName])
        XCTAssertEqual(rejections.values.map(\.reason), [SecureTransport.heartbeatCopyPendingReason])
        _ = try await phone.relayChanges(since: nil)
        XCTAssertEqual(rejections.values.count, 1, "reported once per wire name")

        // Any other record in that epoch still waits for its keybox.
        try await TestE2E.hubTransport(TestE2E.hub(epoch: 4), inner: inner).save([action("a2", status: "applied")])
        do {
            _ = try await phone.relayChanges(since: batch.newToken)
            XCTFail("expected epochKeysPending")
        } catch SecureTransportError.epochKeysPending {}
    }

    func testGoneEpochHeartbeatIsNotCountedAsGone() async throws {
        let rejections = Rejections()
        let inner = InMemoryCloudTransport()
        let phone = try rotatedPhone(inner: inner, rejections: rejections)
        let named = try await phone.heartbeatCopyWireName()
        let copyName = try XCTUnwrap(named)
        try await inner.save([try hubSealedHeartbeat(wireName: copyName, epoch: 1)])

        let copyOnly = try await phone.relayChanges(since: nil)
        XCTAssertTrue(copyOnly.batch.changed.isEmpty)
        XCTAssertEqual(copyOnly.epochGone, 0)
        XCTAssertEqual(rejections.values.map(\.reason), [SecureTransport.epochGoneReason], "dropped and reported")

        // A hub record of the same gone epoch still counts.
        try await TestE2E.hubTransport(TestE2E.hub(epoch: 1), inner: inner).save([action(status: "applied")])
        let withAction = try await phone.relayChanges(since: copyOnly.batch.newToken)
        XCTAssertEqual(withAction.epochGone, 1)
    }

    func testHygieneScanSkipsAPendingEpochCopy() async throws {
        let inner = InMemoryCloudTransport()
        let phone = try rotatedPhone(inner: inner, rejections: Rejections())
        let named = try await phone.heartbeatCopyWireName()
        let copyName = try XCTUnwrap(named)
        try await inner.save([try hubSealedHeartbeat(wireName: copyName, epoch: 4)])

        let scan = try await phone.relayHygieneScan()
        XCTAssertEqual(scan.pending, 0)
        XCTAssertTrue(scan.unopenable.isEmpty)
        XCTAssertTrue(scan.opened.isEmpty)

        // A gone-epoch copy is not listed either; another pending record still is counted.
        try await inner.save([try hubSealedHeartbeat(wireName: copyName, epoch: 1, seq: 91)])
        try await TestE2E.hubTransport(TestE2E.hub(epoch: 4), inner: inner).save([action(status: "applied")])
        let later = try await phone.relayHygieneScan()
        XCTAssertEqual(later.pending, 1)
        XCTAssertTrue(later.unopenable.isEmpty)
    }
}
