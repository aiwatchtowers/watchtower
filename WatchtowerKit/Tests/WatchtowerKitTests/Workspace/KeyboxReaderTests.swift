import CryptoKit
import Foundation
import WatchtowerKit
import WatchtowerSync
import XCTest

/// The phone opens the keyboxes the Go hosts seal (`internal/aoh/peer/testdata/keybox_vectors_v1.json`, Go
/// `TestKeyboxVectors`), and a record of an epoch whose keybox has not come yet waits, then opens.
final class AOHKeyboxReaderTests: XCTestCase {
    private struct Vectors {
        let phone: UUID
        let recipient: Curve25519.KeyAgreement.PrivateKey
        let writer: AOHKeyboxWriter
        let boxes: [[String: Any]]
    }

    private func vectors() throws -> Vectors {
        let file = try AOHTest.json("internal/aoh/peer/testdata/keybox_vectors_v1.json")
        let hubKey = try Curve25519.Signing.PublicKey(
            rawRepresentation: AOHTest.hex(try XCTUnwrap(file["hub_signing_public"] as? String))
        )
        let hubID = try XCTUnwrap(UUID(uuidString: try XCTUnwrap(file["hub_id"] as? String)))
        XCTAssertEqual(KeyDerivation.deviceID(signingPublicKey: hubKey), hubID, "the hub id is its signing key's")
        return Vectors(
            phone: try XCTUnwrap(UUID(uuidString: try XCTUnwrap(file["phone_id"] as? String))),
            recipient: try Curve25519.KeyAgreement.PrivateKey(
                rawRepresentation: AOHTest.hex(try XCTUnwrap(file["phone_agreement_private"] as? String))
            ),
            writer: AOHKeyboxWriter(hubID: hubID, signingKey: hubKey),
            boxes: try XCTUnwrap(file["boxes"] as? [[String: Any]])
        )
    }

    private func records(_ v: Vectors) throws -> [(name: String, sealed: Data)] {
        try v.boxes.map { box in
            (try XCTUnwrap(box["name"] as? String), try AOHTest.hex(try XCTUnwrap(box["sealed"] as? String)))
        }
    }

    func testGoKeyboxVectorsOpen() throws {
        let v = try vectors()
        XCTAssertEqual(v.boxes.count, 4)
        for box in v.boxes {
            let label = try XCTUnwrap(box["case"] as? String)
            let name = try XCTUnwrap(box["name"] as? String)
            let sealed = try AOHTest.hex(try XCTUnwrap(box["sealed"] as? String))
            let open = {
                try AOHKeyboxReader.open(
                    name: name, sealed: sealed, member: v.phone, recipients: [v.recipient], writers: [v.writer]
                )
            }
            guard try XCTUnwrap(box["opens"] as? Bool) else {
                XCTAssertThrowsError(try open(), label) { XCTAssertEqual($0 as? AOHKeyboxError, .unopenable, label) }
                continue
            }
            let want = try XCTUnwrap(AOHWorkspaceKey(
                id: try XCTUnwrap(UUID(uuidString: try XCTUnwrap(box["key_id"] as? String))),
                epoch: UInt32(try XCTUnwrap(box["epoch"] as? Int)),
                secret: try AOHTest.hex(try XCTUnwrap(box["secret"] as? String))
            ))
            XCTAssertEqual(try open(), want, label)
        }
    }

    func testKeyboxOfAnotherMemberOrKeyIsRefused() throws {
        let v = try vectors()
        let box = v.boxes[0]
        let name = try XCTUnwrap(box["name"] as? String)
        let sealed = try AOHTest.hex(try XCTUnwrap(box["sealed"] as? String))
        XCTAssertThrowsError(try AOHKeyboxReader.open(
            name: name, sealed: sealed, member: UUID(), recipients: [v.recipient], writers: [v.writer]
        )) { XCTAssertEqual($0 as? AOHKeyboxError, .notMine) }
        XCTAssertThrowsError(try AOHKeyboxReader.open(
            name: name, sealed: sealed, member: v.phone, recipients: [Curve25519.KeyAgreement.PrivateKey()],
            writers: [v.writer]
        )) { XCTAssertEqual($0 as? AOHKeyboxError, .unopenable) }
        XCTAssertThrowsError(try AOHKeyboxReader.open(
            name: name, sealed: sealed, member: v.phone, recipients: [v.recipient], writers: []
        )) { XCTAssertEqual($0 as? AOHKeyboxError, .unopenable) }
    }

    func testParseName() {
        let id = UUID()
        XCTAssertEqual(AOHKeyboxReader.parseName(AOHKeyboxReader.name(member: id, epoch: 7))?.epoch, 7)
        XCTAssertEqual(AOHKeyboxReader.parseName(AOHKeyboxReader.name(member: id, epoch: 7))?.member, id)
        for bad in [
            "kb/\(id.uuidString)/0", "kb/\(id.uuidString)/07", "kb/\(id.uuidString)", "kb/\(id.uuidString)/1/2",
            "kb/\(id.uuidString.lowercased())/1", "kb/not-an-id/1", "lease", "kb/\(id.uuidString)/4294967296"
        ] {
            XCTAssertNil(AOHKeyboxReader.parseName(bad), bad)
        }
    }

    /// The lease is sealed under epoch 2 before the phone has epoch 2's keybox: the workspace shows the waiting
    /// line; once the keybox is read the same record opens.
    func testUnknownEpochWaitsThenOpens() throws {
        let v = try vectors()
        let all = try records(v)
        let epoch2 = try XCTUnwrap(v.boxes.first { $0["case"] as? String == "epoch_2" })
        let key2 = try XCTUnwrap(AOHWorkspaceKey(
            id: try XCTUnwrap(UUID(uuidString: try XCTUnwrap(epoch2["key_id"] as? String))), epoch: 2,
            secret: try AOHTest.hex(try XCTUnwrap(epoch2["secret"] as? String))
        ))
        let plain = Data(#"{"holder":"aoh-hub","epoch":4,"last_writer":"aoh-hub"}"#.utf8)
        let lease = try JSONDecoder().decode(AOHLeaseRecord.self, from: plain)
        let sealed = AOHTest.seal(plain, name: AOHLeaseRecord.recordName, key: key2)

        var ring = AOHWorkspaceKeyRing()
        var failures: [String: AOHKeyboxError] = [:]
        let first = AOHKeyboxReader.read(
            all.filter { !$0.name.hasSuffix("/2") }, member: v.phone, recipients: [v.recipient], writers: [v.writer],
            into: &ring
        ) { failures[$0] = $1 }
        XCTAssertEqual(first.added, [1])
        XCTAssertEqual(Set(failures.values), [.unopenable], "the forged and the renamed keybox are left out")
        XCTAssertThrowsError(try AOHLeaseRecord.open(sealed, ring: ring)) {
            XCTAssertEqual($0 as? AOHPeerRecordError, .unknownEpoch(2))
        }
        let waiting = AOHWorkspace(
            primaryHubID: "primary-hub", aohHubID: "aoh-hub",
            zone: .leaseUnreadable(.unknownEpoch(2), lastKnown: nil, removed: [])
        )
        XCTAssertTrue(waiting.isWaitingForKey)

        let second = AOHKeyboxReader.read(
            all, member: v.phone, recipients: [v.recipient], writers: [v.writer], into: &ring
        )
        XCTAssertEqual(second.added, [2])
        XCTAssertEqual(try AOHLeaseRecord.open(sealed, ring: ring), lease)
        XCTAssertEqual(
            AOHKeyboxReader.read(all, member: v.phone, recipients: [v.recipient], writers: [v.writer], into: &ring),
            AOHKeyboxReader.ReadResult(added: [], opened: [1, 2], named: [1, 2, 3, 4]),
            "a second read adds nothing; both boxes still open"
        )
    }

    /// A keybox of an epoch the ring holds under another key is refused, as Go's `peer.ErrEpochConflict`: the held
    /// key stays.
    func testKeyboxOfAHeldEpochWithAnotherKeyIsRefused() throws {
        let v = try vectors()
        let all = try records(v)
        let held = try XCTUnwrap(AOHWorkspaceKey(id: UUID(), epoch: 1, secret: Data(repeating: 0x55, count: 32)))
        var ring = AOHWorkspaceKeyRing()
        ring.add(held)
        var failures: [String: AOHKeyboxError] = [:]
        let added = AOHKeyboxReader.read(
            all, member: v.phone, recipients: [v.recipient], writers: [v.writer], into: &ring
        ) { failures[$0] = $1 }
        XCTAssertEqual(added.added, [2])
        XCTAssertEqual(added.opened, [1, 2], "the conflicting box is still a genuine box of epoch 1")
        XCTAssertEqual(ring.key(epoch: 1), held)
        XCTAssertEqual(failures[AOHKeyboxReader.name(member: v.phone, epoch: 1)], .conflict)
    }

    /// A record merely named like a newer keybox (forged by another hub, renamed) never retires anything: only the
    /// boxes that open count, so the held epochs stay, read after read.
    func testAnUnopenableNewerBoxRetiresNothing() throws {
        let v = try vectors()
        let all = try records(v)
        var ring = AOHWorkspaceKeyRing()
        AOHKeyboxReader.read(all, member: v.phone, recipients: [v.recipient], writers: [v.writer], into: &ring)
        XCTAssertEqual(ring.keys.map(\.epoch), [1, 2])

        let forgedOnly = all.filter { $0.name.hasSuffix("/3") || $0.name.hasSuffix("/4") }
        for _ in 0..<2 {
            let read = AOHKeyboxReader.read(
                forgedOnly, member: v.phone, recipients: [v.recipient], writers: [v.writer], into: &ring
            )
            XCTAssertEqual(read.opened, [])
            XCTAssertEqual(AOHKeyboxReader.retire(opened: read.opened, named: read.named, ring: &ring), [])
            XCTAssertEqual(ring.keys.map(\.epoch), [1, 2], "the forged epochs 3 and 4 drop nothing")
        }

        let withEpoch2 = all.filter { !$0.name.hasSuffix("/1") }
        let read = AOHKeyboxReader.read(withEpoch2, member: v.phone, recipients: [v.recipient], writers: [v.writer], into: &ring)
        XCTAssertEqual(read.opened, [2])
        XCTAssertEqual(
            AOHKeyboxReader.retire(opened: read.opened, named: read.named, ring: &ring), [1], "the oldest opened box moves it"
        )
        XCTAssertEqual(ring.keys.map(\.epoch), [2])
    }

    /// A held epoch whose box is still in the zone but did not open this read (a writer's key unreadable for now,
    /// a damaged copy) stays, though a newer box opened: the host deletes the boxes of an epoch it dropped, so a
    /// box still there means the epoch is still live. Once the box is gone, the epoch retires.
    func testAHeldEpochWhoseBoxIsPresentButUnopenedStays() throws {
        let v = try vectors()
        let genuine = try records(v).filter { $0.name.hasSuffix("/1") || $0.name.hasSuffix("/2") }
        var ring = AOHWorkspaceKeyRing()
        AOHKeyboxReader.read(genuine, member: v.phone, recipients: [v.recipient], writers: [v.writer], into: &ring)
        XCTAssertEqual(ring.keys.map(\.epoch), [1, 2])

        let epoch1 = AOHKeyboxReader.name(member: v.phone, epoch: 1)
        let damaged = genuine.map { $0.name == epoch1 ? (name: $0.name, sealed: Data($0.sealed.reversed())) : $0 }
        let read = AOHKeyboxReader.read(damaged, member: v.phone, recipients: [v.recipient], writers: [v.writer], into: &ring)
        XCTAssertEqual(read.opened, [2])
        XCTAssertEqual(read.named, [1, 2])
        XCTAssertEqual(AOHKeyboxReader.retire(opened: read.opened, named: read.named, ring: &ring), [])
        XCTAssertEqual(ring.keys.map(\.epoch), [1, 2], "epoch 1's box is still in the zone: it stays")

        let gone = damaged.filter { $0.name != epoch1 }
        let after = AOHKeyboxReader.read(gone, member: v.phone, recipients: [v.recipient], writers: [v.writer], into: &ring)
        XCTAssertEqual(AOHKeyboxReader.retire(opened: after.opened, named: after.named, ring: &ring), [1])
        XCTAssertEqual(ring.keys.map(\.epoch), [2])
    }
}
