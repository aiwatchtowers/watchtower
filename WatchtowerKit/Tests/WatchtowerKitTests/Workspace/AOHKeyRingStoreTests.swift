import CryptoKit
import Foundation
import WatchtowerKit
import WatchtowerSync
import XCTest

/// The phone's kept workspace keys (Task 34 on the phone): the Keychain ring, the retire rule that mirrors the
/// hosts' Drop, and the check of the primary's signature on a `removed/` record (Task 35).
final class AOHKeyRingStoreTests: XCTestCase {
    private func key(_ epoch: UInt32) -> AOHWorkspaceKey { AOHTest.vectorKey(epoch: epoch) }

    func testRingRoundTripsPerLink() throws {
        let backend = InMemoryKeychainBackend()
        let store = AOHWorkspaceKeyRingStore(backend: backend, group: "group")
        XCTAssertNil(try store.load(link: "ws-link"), "nothing stored yet")
        let ring = AOHWorkspaceKeyRing([key(2), key(3)])
        try store.save(ring, link: "ws-link")
        XCTAssertEqual(try store.load(link: "ws-link"), ring)
        XCTAssertNil(try store.load(link: "other-link"), "another link's ring is no ring of this one")
        try store.delete()
        XCTAssertNil(try store.load(link: "ws-link"))
    }

    func testLockedAndCorruptAreErrorsNotEmpty() throws {
        let backend = InMemoryKeychainBackend()
        let store = AOHWorkspaceKeyRingStore(backend: backend, group: nil)
        try store.save(AOHWorkspaceKeyRing([key(3)]), link: "ws-link")
        backend.isLocked = true
        XCTAssertThrowsError(try store.load(link: "ws-link")) { XCTAssertEqual($0 as? KeyStoreError, .locked) }
        backend.isLocked = false
        try backend.write(Data("junk".utf8), account: AOHWorkspaceKeyRingStore.account, access: .whenUnlocked,
                          group: nil, dataProtection: true)
        XCTAssertThrowsError(try store.load(link: "ws-link")) {
            XCTAssertTrue($0 is AOHWorkspaceKeyRingStore.Corrupt)
        }
    }

    /// Epochs below the oldest box of this phone go (the host dropped them); a read with none of its boxes drops
    /// nothing; another member's boxes do not count.
    func testRetireFollowsTheOldestBox() {
        let phone = UUID()
        let box = { (member: UUID, epoch: UInt32) in (name: AOHKeyboxReader.name(member: member, epoch: epoch), sealed: Data()) }
        var ring = AOHWorkspaceKeyRing([key(1), key(2), key(3)])
        XCTAssertEqual(AOHKeyboxReader.retire([box(UUID(), 3), ("lease", Data())], member: phone, ring: &ring), [])
        XCTAssertEqual(ring.keys.map(\.epoch), [1, 2, 3], "no box of this phone: nothing dropped")
        XCTAssertEqual(AOHKeyboxReader.retire([box(phone, 3), box(phone, 2), box(UUID(), 1)], member: phone, ring: &ring), [1])
        XCTAssertEqual(ring.keys.map(\.epoch), [2, 3])
        XCTAssertEqual(AOHKeyboxReader.retire([box(phone, 2), box(phone, 3)], member: phone, ring: &ring), [], "idempotent")
    }

    /// A removal record Go's `link.SealRemoval` wrote (a fixed key and time, produced by Go's `encoding/json` and
    /// `crypto/ed25519`) checks; a change to any field or another link, host or key does not.
    func testGoRemovalChecks() throws {
        let pub = try Curve25519.Signing.PublicKey(
            rawRepresentation: AOHTest.hex("2543b92ff1095511476adc8369db6ddc933665a11978dda1404ee1066ca9559d")
        )
        let plain = #"{"workspace_link_id":"ws-link-1","aoh":"host-pi","at":"2027-01-02T02:04:05.1234567Z","sig":"#
            + #""vUn9nwibvRkmWB7154tM/v5UAktDKH6tVgQNhidlYJJBiWGj65ILXdoLECp5yKCJqhdjvp41dQFrRBWkemKODA=="}"#
        let verifier = AOHRemovalVerifier(workspaceLinkID: "ws-link-1", primaryRelayAuth: pub)
        XCTAssertTrue(verifier.accepts(name: "removed/host-pi", plain: Data(plain.utf8)))
        XCTAssertFalse(verifier.accepts(name: "removed/host-other", plain: Data(plain.utf8)), "another host")
        XCTAssertFalse(
            AOHRemovalVerifier(workspaceLinkID: "ws-link-2", primaryRelayAuth: pub)
                .accepts(name: "removed/host-pi", plain: Data(plain.utf8)),
            "another link"
        )
        XCTAssertFalse(
            AOHRemovalVerifier(workspaceLinkID: "ws-link-1", primaryRelayAuth: Curve25519.Signing.PrivateKey().publicKey)
                .accepts(name: "removed/host-pi", plain: Data(plain.utf8)),
            "another key"
        )
        let later = plain.replacingOccurrences(of: "05.1234567Z", with: "06.1234567Z")
        XCTAssertFalse(verifier.accepts(name: "removed/host-pi", plain: Data(later.utf8)), "a changed time")
        XCTAssertFalse(verifier.accepts(name: "removed/host-pi", plain: Data("{}".utf8)))
    }
}
