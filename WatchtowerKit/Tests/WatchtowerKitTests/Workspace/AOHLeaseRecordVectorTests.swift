import Foundation
import WatchtowerKit
import XCTest

/// The phone opens the lease record the Go hosts seal: `internal/aoh/lease/testdata/lease_vectors_v1.json`
/// (Go `TestAOHLeaseVectors`) and the peer record vector `internal/aoh/peer/testdata/peer_vectors_v1.json`
/// (Go `TestPeerVectors`). A record that does not open is one of three errors, never a crash.
final class AOHLeaseRecordVectorTests: XCTestCase {
    private func leaseVectors() throws -> (ring: AOHWorkspaceKeyRing, records: [[String: Any]]) {
        let file = try AOHTest.json("internal/aoh/lease/testdata/lease_vectors_v1.json")
        XCTAssertEqual(file["secret"] as? String, "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f")
        XCTAssertEqual(file["key_id"] as? String, AOHTest.vectorKey().id.uuidString)
        XCTAssertEqual(file["epoch"] as? Int, 3)
        XCTAssertEqual(file["name"] as? String, AOHLeaseRecord.recordName)
        return (AOHWorkspaceKeyRing([AOHTest.vectorKey()]), try XCTUnwrap(file["records"] as? [[String: Any]]))
    }

    func testGoLeaseVectorsOpenAndDecode() throws {
        let (ring, records) = try leaseVectors()
        XCTAssertEqual(records.count, 5)
        var cases: [String: AOHLeaseRecord] = [:]
        for vector in records {
            let name = try XCTUnwrap(vector["case"] as? String)
            let sealed = try AOHTest.hex(try XCTUnwrap(vector["sealed"] as? String))
            let plain = try AOHTest.hex(try XCTUnwrap(vector["plain"] as? String))
            XCTAssertEqual(try AOHPeerRecord.open(name: "lease", sealed: sealed, ring: ring), plain, name)
            XCTAssertEqual(try AOHPeerRecord.epoch(of: sealed), 3, name)
            let expected = try JSONDecoder().decode(
                AOHLeaseRecord.self,
                from: JSONSerialization.data(withJSONObject: try XCTUnwrap(vector["record"]))
            )
            XCTAssertEqual(try AOHLeaseRecord.open(sealed, ring: ring), expected, name)
            cases[name] = expected
            // The test sealer is Go's SealPeer: same nonce, same bytes.
            let nonce = try AOHTest.hex(try XCTUnwrap(vector["seal_nonce"] as? String))
            XCTAssertEqual(AOHTest.seal(plain, name: "lease", key: AOHTest.vectorKey(), nonce: nonce), sealed, name)
        }
        XCTAssertEqual(
            cases["held_by_aoh"],
            AOHLeaseRecord(holder: "aoh-hub", epoch: 4, finalSeq: ["primary-hub": 7], lastWriter: "aoh-hub", format: 1, version: "v1.2.3")
        )
        XCTAssertEqual(
            cases["free_last_writer_aoh"],
            AOHLeaseRecord(holder: nil, epoch: 5, finalSeq: ["aoh-hub": 12, "primary-hub": 7], lastWriter: "aoh-hub", format: 1, version: "v1.2.3")
        )
        XCTAssertEqual(
            cases["free_last_writer_primary"],
            AOHLeaseRecord(holder: nil, epoch: 6, finalSeq: ["primary-hub": 9], lastWriter: "primary-hub", releasedForHandback: true)
        )
        XCTAssertEqual(
            cases["held_by_primary_handback_requested"],
            AOHLeaseRecord(holder: "primary-hub", epoch: 7, lastWriter: "primary-hub", handbackRequested: true)
        )
        XCTAssertEqual(
            cases["free_released_for_handback_by_aoh"],
            AOHLeaseRecord(
                holder: nil, epoch: 8, finalSeq: ["aoh-hub": 14], lastWriter: "aoh-hub",
                releasedForHandback: true, format: 1, version: "v1.2.3"
            )
        )
    }

    func testGoPeerJournalVectorOpens() throws {
        let file = try AOHTest.json("internal/aoh/peer/testdata/peer_vectors_v1.json")
        let sealed = try AOHTest.hex(try XCTUnwrap(file["sealed"] as? String))
        let plain = try AOHTest.hex(try XCTUnwrap(file["plain"] as? String))
        let name = try XCTUnwrap(file["name"] as? String)
        let ring = AOHWorkspaceKeyRing([AOHTest.vectorKey()])
        XCTAssertEqual(try AOHPeerRecord.open(name: name, sealed: sealed, ring: ring), plain)
        // Moved to another name on the relay: it does not open.
        XCTAssertThrowsError(try AOHPeerRecord.open(name: "lease", sealed: sealed, ring: ring)) {
            XCTAssertEqual($0 as? AOHPeerRecordError, .tampered)
        }
    }

    func testEveryFlippedBitIsTampered() throws {
        let (ring, records) = try leaseVectors()
        let sealed = try AOHTest.hex(try XCTUnwrap(records[0]["sealed"] as? String))
        // Past the clear epoch and key id (those change the key the ring picks): the nonce, ciphertext and tag.
        for index in 24 ..< sealed.count {
            var bad = sealed
            bad[index] ^= 0x01
            XCTAssertThrowsError(try AOHLeaseRecord.open(bad, ring: ring), "byte \(index)") {
                XCTAssertEqual($0 as? AOHPeerRecordError, .tampered)
            }
        }
    }

    func testUnknownEpochOrAnotherKeyIDWaits() throws {
        let (_, records) = try leaseVectors()
        let sealed = try AOHTest.hex(try XCTUnwrap(records[0]["sealed"] as? String))
        for ring in [
            AOHWorkspaceKeyRing(),
            AOHWorkspaceKeyRing([AOHTest.vectorKey(epoch: 2)]),
            AOHWorkspaceKeyRing([AOHTest.vectorKey(id: "00112233-4455-6677-8899-AABBCCDDEEF0")])
        ] {
            XCTAssertThrowsError(try AOHLeaseRecord.open(sealed, ring: ring)) {
                XCTAssertEqual($0 as? AOHPeerRecordError, .unknownEpoch(3))
            }
        }
        // The keybox arrives: the same record opens.
        var ring = AOHWorkspaceKeyRing()
        ring.add(AOHTest.vectorKey())
        XCTAssertNoThrow(try AOHLeaseRecord.open(sealed, ring: ring))
    }

    func testMalformedRecords() throws {
        let key = AOHTest.vectorKey()
        let ring = AOHWorkspaceKeyRing([key])
        let good = AOHTest.seal(Data(#"{"holder":"aoh-hub","epoch":1}"#.utf8), name: "lease", key: key)
        XCTAssertNoThrow(try AOHLeaseRecord.open(good, ring: ring))
        var badMagic = good
        badMagic[0] = UInt8(ascii: "X")
        var badVersion = good
        badVersion[3] = 2
        for (label, bytes) in [
            ("empty", Data()), ("short", good.prefix(63)), ("magic", badMagic), ("version", badVersion),
            ("epoch 0", AOHTest.seal(Data(#"{"holder":"aoh-hub","epoch":0}"#.utf8), name: "lease", key: key)),
            ("null", AOHTest.seal(Data("null".utf8), name: "lease", key: key)),
            ("not json", AOHTest.seal(Data("lease".utf8), name: "lease", key: key)),
            ("oversized", good + Data(count: 900_000))
        ] {
            XCTAssertThrowsError(try AOHLeaseRecord.open(bytes, ring: ring), label) {
                XCTAssertEqual($0 as? AOHPeerRecordError, .malformed, label)
            }
        }
    }

    func testAKeyMustBeSetAndOf32Bytes() {
        let id = UUID()
        XCTAssertNil(AOHWorkspaceKey(id: id, epoch: 1, secret: Data(count: 32)))
        XCTAssertNil(AOHWorkspaceKey(id: id, epoch: 1, secret: Data(repeating: 1, count: 31)))
        XCTAssertNotNil(AOHWorkspaceKey(id: id, epoch: 1, secret: Data(repeating: 1, count: 32)))
    }
}
