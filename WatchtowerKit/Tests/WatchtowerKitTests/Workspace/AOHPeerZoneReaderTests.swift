import CryptoKit
import Foundation
import WatchtowerKit
import XCTest

/// Task 31: what one read of `peer/<workspace link>` makes of the workspace — a gone zone, a failed read, the lease
/// (with its holder's TTL, deferred by Task 28) and the `removed/<aoh>` records.
final class AOHPeerZoneReaderTests: XCTestCase {
    private let now = Date(timeIntervalSince1970: 1_800_000_000)
    private let key = AOHTest.vectorKey()
    private var ring: AOHWorkspaceKeyRing { AOHWorkspaceKeyRing([key]) }
    private let primaryKey = Curve25519.Signing.PrivateKey()
    private var verifier: AOHRemovalVerifier {
        AOHRemovalVerifier(workspaceLinkID: "ws-link", primaryRelayAuth: primaryKey.publicKey)
    }

    private func lease(holder: String?, lastWriter: String?, savedAgo: TimeInterval) -> AOHPeerZoneRecord {
        var json = #"{"epoch":4,"format":1"#
        if let holder { json += #","holder":"\#(holder)""# }
        if let lastWriter { json += #","last_writer":"\#(lastWriter)""# }
        json += "}"
        let sealed = AOHTest.seal(Data(json.utf8), name: AOHLeaseRecord.recordName, key: key)
        return AOHPeerZoneRecord(name: AOHLeaseRecord.recordName, sealed: sealed, savedAt: now.addingTimeInterval(-savedAgo))
    }

    /// The primary's signed removal of `host` (Go `link.SealRemoval`), signed by `signer`.
    private func removed(_ host: String, signer: Curve25519.Signing.PrivateKey? = nil) -> AOHPeerZoneRecord {
        let name = "removed/\(host)"
        let plain = AOHTest.removal(link: "ws-link", aoh: host, signer: signer ?? primaryKey)
        return AOHPeerZoneRecord(name: name, sealed: AOHTest.seal(plain, name: name, key: key), savedAt: now)
    }

    private func view(_ read: AOHPeerZoneRead, previous: AOHPeerZoneView? = nil) -> AOHPeerZoneView {
        AOHPeerZoneReader.view(read, ring: ring, removals: verifier, previous: previous, aohHubID: AOHTest.aoh, now: now)
    }

    /// The lease and `removed/` names carry the link's host ids; the view carries the phone's hub ids.
    func testHostIDsBecomeHubIDs() {
        let read = AOHPeerZoneRead.records([lease(holder: "host-aoh", lastWriter: "host-mac", savedAgo: 1)])
        let hubIDs = ["host-aoh": AOHTest.aoh, "host-mac": AOHTest.primary]
        let got = AOHPeerZoneReader.view(
            read, ring: ring, removals: verifier, previous: nil, hubIDs: hubIDs, aohHubID: AOHTest.aoh, now: now
        )
        XCTAssertEqual(AOHTest.workspace(got).mode, .held(by: AOHTest.aoh))
        let gone = AOHPeerZoneReader.view(
            .records([removed("host-aoh")]), ring: ring, removals: verifier, previous: nil,
            hubIDs: hubIDs, aohHubID: AOHTest.aoh, now: now
        )
        XCTAssertTrue(AOHTest.workspace(gone).isRemovedFromWorkspace(AOHTest.aoh))
    }

    func testFreshHolderHolds() {
        let got = view(.records([lease(holder: AOHTest.aoh, lastWriter: AOHTest.aoh, savedAgo: 60)]))
        XCTAssertEqual(AOHTest.workspace(got).mode, .held(by: AOHTest.aoh))
    }

    /// A holder that has not renewed for the lease's TTL (Go `lease.TTL`, by the record's relay save time) holds
    /// nothing: the lease reads free with that holder as its last writer, so the slices stay on its side and New
    /// chat is no longer hidden for a dead AOH.
    func testHolderPastTTLReadsFree() {
        let got = view(.records([lease(holder: AOHTest.aoh, lastWriter: AOHTest.aoh, savedAgo: AOHPeerZoneReader.leaseTTL)]))
        let workspace = AOHTest.workspace(got)
        XCTAssertEqual(workspace.mode, .free(lastWriter: AOHTest.aoh, releasedForHandback: false))
        XCTAssertNil(workspace.holderHubID)
        XCTAssertEqual(workspace.holderSideHubID, AOHTest.aoh)
    }

    func testNoLeaseIsSingleHub() {
        XCTAssertEqual(AOHTest.workspace(view(.records([]))).mode, .singleHub(AOHTest.primary))
    }

    func testGoneZoneRemovesTheAOH() {
        let workspace = AOHTest.workspace(view(.gone))
        XCTAssertEqual(workspace.mode, .singleHub(AOHTest.primary))
        XCTAssertTrue(workspace.isRemovedFromWorkspace(AOHTest.aoh))
    }

    /// A failed read is no evidence: it carries the removals seen before (a gone zone counts), never brings a
    /// removed AOH back, and keeps both replicas while nothing ended the workspace.
    func testFailedReadCarriesRemovals() {
        let afterGone = view(.failed, previous: .gone)
        XCTAssertTrue(AOHTest.workspace(afterGone).isRemovedFromWorkspace(AOHTest.aoh))
        let plain = view(.failed, previous: .readable(lease: nil, removed: []))
        XCTAssertEqual(plain, .unavailable(removed: []))
        XCTAssertEqual(AOHTest.workspace(plain).replicaHubIDs, [AOHTest.primary, AOHTest.aoh])
    }

    /// A `removed/<aoh>` record that opens under the ring ends the workspace even with the lease still there; one
    /// that does not open (sealed elsewhere, renamed) is ignored.
    func testRemovedRecordEndsTheWorkspace() {
        let lease = lease(holder: AOHTest.aoh, lastWriter: AOHTest.aoh, savedAgo: 1)
        let got = view(.records([lease, removed(AOHTest.aoh)]))
        XCTAssertTrue(AOHTest.workspace(got).isRemovedFromWorkspace(AOHTest.aoh))
        XCTAssertEqual(AOHTest.workspace(got).mode, .singleHub(AOHTest.primary))
        let forged = AOHPeerZoneRecord(name: "removed/\(AOHTest.aoh)", sealed: Data("junk".utf8), savedAt: now)
        XCTAssertEqual(AOHTest.workspace(view(.records([lease, forged]))).mode, .held(by: AOHTest.aoh))
    }

    /// A `removed/` record that opens under the workspace key but is not the primary's signed removal of this host
    /// from this link (any zone member can seal one; codex #9) does not end the workspace; with no primary key
    /// known no record does.
    func testRemovedRecordNeedsThePrimarysSignature() {
        let lease = lease(holder: AOHTest.aoh, lastWriter: AOHTest.aoh, savedAgo: 1)
        let stranger = removed(AOHTest.aoh, signer: Curve25519.Signing.PrivateKey())
        XCTAssertEqual(AOHTest.workspace(view(.records([lease, stranger]))).mode, .held(by: AOHTest.aoh))
        let name = "removed/\(AOHTest.aoh)"
        let unsigned = AOHPeerZoneRecord(name: name, sealed: AOHTest.seal(Data("{}".utf8), name: name, key: key), savedAt: now)
        XCTAssertEqual(AOHTest.workspace(view(.records([lease, unsigned]))).mode, .held(by: AOHTest.aoh))
        let noKey = AOHPeerZoneReader.view(
            .records([lease, removed(AOHTest.aoh)]), ring: ring, removals: nil, previous: nil, aohHubID: AOHTest.aoh,
            now: now
        )
        XCTAssertEqual(AOHTest.workspace(noKey).mode, .held(by: AOHTest.aoh))
    }

    /// A lease sealed under an epoch the ring lacks waits for its keybox with the last lease opened; one that does
    /// not open at all is unreadable.
    func testUnreadableLeaseKeepsTheLastKnown() {
        let other = AOHTest.vectorKey(epoch: 9)
        let sealed = AOHTest.seal(Data(#"{"epoch":5,"holder":"primary-hub"}"#.utf8), name: "lease", key: other)
        let previous = view(.records([lease(holder: AOHTest.aoh, lastWriter: AOHTest.aoh, savedAgo: 1)]))
        let got = view(.records([AOHPeerZoneRecord(name: "lease", sealed: sealed, savedAt: now)]), previous: previous)
        let workspace = AOHTest.workspace(got)
        XCTAssertTrue(workspace.isWaitingForKey)
        XCTAssertEqual(workspace.mode, .held(by: AOHTest.aoh))
        let junk = view(.records([AOHPeerZoneRecord(name: "lease", sealed: Data("x".utf8), savedAt: now)]))
        XCTAssertEqual(AOHTest.workspace(junk).mode, .unreadable(.malformed))
    }
}
