import CryptoKit
import Foundation
import WatchtowerKit
import XCTest

/// Shared pieces of the workspace model tests: the hub ids of the Go vectors, the Go-produced vector files, and a
/// test-only sealer (the phone never seals a peer record) pinned to the Go vectors byte for byte.
enum AOHTest {
    static let primary = "primary-hub"
    static let aoh = "aoh-hub"

    static func workspace(_ zone: AOHPeerZoneView) -> AOHWorkspace {
        AOHWorkspace(primaryHubID: primary, aohHubID: aoh, zone: zone)
    }

    static func held(by hub: String, removed: Set<String> = []) -> AOHWorkspace {
        workspace(.readable(lease: AOHLeaseRecord(holder: hub, epoch: 2, lastWriter: hub), removed: removed))
    }

    static func free(lastWriter: String?, releasedForHandback: Bool = false, removed: Set<String> = []) -> AOHWorkspace {
        let lease = AOHLeaseRecord(holder: nil, epoch: 2, lastWriter: lastWriter, releasedForHandback: releasedForHandback)
        return workspace(.readable(lease: lease, removed: removed))
    }

    static func unreadable(_ error: AOHPeerRecordError, lastKnown: AOHLeaseRecord? = nil, removed: Set<String> = []) -> AOHWorkspace {
        workspace(.leaseUnreadable(error, lastKnown: lastKnown, removed: removed))
    }

    static var repoRoot: URL {
        URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Workspace
            .deletingLastPathComponent() // WatchtowerKitTests
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerKit
            .deletingLastPathComponent() // repo root
    }

    static func json(_ relative: String) throws -> [String: Any] {
        let data = try Data(contentsOf: repoRoot.appendingPathComponent(relative))
        return try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
    }

    static func hex(_ string: String) throws -> Data {
        var out = Data()
        var index = string.startIndex
        while index < string.endIndex {
            let next = string.index(index, offsetBy: 2)
            out.append(try XCTUnwrap(UInt8(string[index ..< next], radix: 16)))
            index = next
        }
        return out
    }

    /// The vectors' workspace key (Go `TestPeerVectors`, `TestAOHLeaseVectors`): secret 00…1f, epoch 3.
    static func vectorKey(epoch: UInt32 = 3, id: String = "00112233-4455-6677-8899-AABBCCDDEEFF") -> AOHWorkspaceKey {
        // swiftlint:disable:next force_unwrapping
        AOHWorkspaceKey(id: UUID(uuidString: id)!, epoch: epoch, secret: Data((0 ..< 32).map { UInt8($0) }))!
    }

    /// Go `link.SealRemoval`'s plaintext: the removal of `aoh` from `link`, signed by `signer` (the primary's
    /// RelayAuth key).
    static func removal(link: String, aoh: String, at: String = "2027-01-02T02:04:05Z", signer: Curve25519.Signing.PrivateKey)
        -> Data {
        // swiftlint:disable:next force_unwrapping
        let signed = AOHRemovalVerifier.signedBytes(workspaceLinkID: link, aoh: aoh, at: at)!
        // swiftlint:disable:next force_try
        let sig = try! signer.signature(for: signed).base64EncodedString()
        return Data(#"{"workspace_link_id":"\#(link)","aoh":"\#(aoh)","at":"\#(at)","sig":"\#(sig)"}"#.utf8)
    }

    /// Go `secure.SealPeer` (test only).
    static func seal(_ plain: Data, name: String, key: AOHWorkspaceKey, nonce: Data = Data(repeating: 0x5a, count: 24))
        -> Data {
        var header = Data("WTP".utf8) + [1]
        header += withUnsafeBytes(of: key.epoch.bigEndian) { Data($0) }
        header += withUnsafeBytes(of: key.id.uuid) { Data($0) }
        header += nonce
        let recordKey = HKDF<SHA256>.deriveKey(
            inputKeyMaterial: key.secret, salt: nonce, info: Data("wt/peer/record/v1".utf8), outputByteCount: 32
        )
        let name = Data(name.utf8)
        let aad = header + Data("wt/peer/name/v1".utf8) + [UInt8(name.count >> 8), UInt8(name.count & 0xff)] + name
        // swiftlint:disable:next force_try
        let box = try! ChaChaPoly.seal(plain, using: recordKey, nonce: ChaChaPoly.Nonce(data: Data(count: 12)), authenticating: aad)
        return header + box.ciphertext + box.tag
    }
}
