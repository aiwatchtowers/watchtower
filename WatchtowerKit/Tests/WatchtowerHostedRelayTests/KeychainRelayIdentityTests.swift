import CryptoKit
import Foundation
import WatchtowerSync
import XCTest
@testable import WatchtowerHostedRelay

/// `KeychainRelayIdentity` over a recording in-memory backend: the `relay.auth`
/// key and the App Attest key id, their access class and group, the
/// add-only creation, the locked and corrupt paths, the deletion marker and the wipe.
final class KeychainRelayIdentityTests: XCTestCase {
    private let group = "TEAM.com.example.app"
    private let origin = try! RelayOrigin("https://relay.example.com") // swiftlint:disable:this force_try

    func testSignerIsCreatedOnceAndReused() throws {
        let backend = RecordingRelayKeychain()
        let identity = KeychainRelayIdentity(backend: backend, group: group)

        let first = try identity.signer()
        let second = try identity.signer()

        XCTAssertEqual(first.publicKey, second.publicKey)
        XCTAssertEqual(first.publicKey.count, 32)
        XCTAssertEqual(backend.calls.filter { $0.op == "add" }.count, 1, "created once")
        XCTAssertFalse(backend.calls.contains { $0.op == "write" }, "creation never overwrites")
        let stored = try XCTUnwrap(backend.item("relay.auth", group: group))
        XCTAssertEqual(stored.count, 32)
        XCTAssertEqual(try Curve25519.Signing.PrivateKey(rawRepresentation: stored).publicKey.rawRepresentation, first.publicKey)

        let message = Data("login".utf8)
        let signature = try first.sign(message)
        let publicKey = try Curve25519.Signing.PublicKey(rawRepresentation: first.publicKey)
        XCTAssertTrue(publicKey.isValidSignature(signature, for: message))
    }

    func testExistingSignerNeverCreates() throws {
        let backend = RecordingRelayKeychain()
        let identity = KeychainRelayIdentity(backend: backend, group: group)

        XCTAssertNil(try identity.existingSigner())
        XCTAssertFalse(backend.calls.contains { $0.op == "add" || $0.op == "write" })

        let created = try identity.signer()
        XCTAssertEqual(try identity.existingSigner()?.publicKey, created.publicKey)
    }

    func testALostCreateRaceReadsTheWinner() throws {
        let backend = RecordingRelayKeychain()
        let winner = Curve25519.Signing.PrivateKey()
        backend.raceOnAdd("relay.auth", planting: winner.rawRepresentation, group: group)
        let identity = KeychainRelayIdentity(backend: backend, group: group)

        let signer = try identity.signer()

        XCTAssertEqual(signer.publicKey, winner.publicKey.rawRepresentation, "the winner's key, not ours")
        XCTAssertEqual(backend.item("relay.auth", group: group), winner.rawRepresentation, "the winner is never clobbered")
    }

    func testItemsAreAfterFirstUnlockThisDeviceOnlyAndNeverSynced() throws {
        let backend = RecordingRelayKeychain()
        let identity = KeychainRelayIdentity(backend: backend, group: group)

        _ = try identity.signer()
        _ = try identity.existingSigner()
        identity.setKeyID("key-1")
        _ = identity.keyID()
        identity.setKeyID(nil)

        XCTAssertFalse(backend.calls.isEmpty)
        for call in backend.calls {
            XCTAssertEqual(call.group, group, "\(call.op) \(call.account) goes to the private group")
            if call.op == "add" || call.op == "write" {
                XCTAssertEqual(call.access, .afterFirstUnlock, "\(call.op) \(call.account)")
                XCTAssertTrue(call.dataProtection, "\(call.op) \(call.account)")
            }
        }
        XCTAssertEqual(Set(backend.calls.map(\.account)), ["relay.auth", "relay.attestkey"])
    }

    func testACorruptKeyThrowsAndIsKept() throws {
        let backend = RecordingRelayKeychain()
        let junk = Data(repeating: 7, count: 31)
        backend.plant("relay.auth", junk, group: group)
        let identity = KeychainRelayIdentity(backend: backend, group: group)

        XCTAssertThrowsError(try identity.signer()) { error in
            guard case KeyStoreError.corrupt = error else { return XCTFail("expected corrupt, got \(error)") }
        }
        XCTAssertThrowsError(try identity.existingSigner()) { error in
            guard case KeyStoreError.corrupt = error else { return XCTFail("expected corrupt, got \(error)") }
        }
        XCTAssertEqual(backend.item("relay.auth", group: group), junk, "never replaced silently")
        XCTAssertFalse(backend.calls.contains { $0.op != "read" })
    }

    func testLockedCreatesNothing() throws {
        let backend = RecordingRelayKeychain()
        backend.isLocked = true
        let identity = KeychainRelayIdentity(backend: backend, group: group)

        XCTAssertThrowsError(try identity.signer()) { error in
            XCTAssertEqual(error as? KeyStoreError, .locked)
        }
        XCTAssertThrowsError(try identity.existingSigner()) { error in
            XCTAssertEqual(error as? KeyStoreError, .locked)
        }
        backend.isLocked = false
        XCTAssertNil(backend.item("relay.auth", group: group), "nothing was created")
        XCTAssertFalse(backend.calls.contains { $0.op == "add" || $0.op == "write" })
    }

    func testAccountIDIsKeptAddOnlyAfterFirstUnlockAndNeverSynced() throws {
        let backend = RecordingRelayKeychain()
        let identity = KeychainRelayIdentity(backend: backend, group: group)
        let id = UUID()

        XCTAssertNil(try identity.accountID(origin: origin))
        XCTAssertEqual(try identity.keepAccountID(id, origin: origin), id)
        XCTAssertEqual(try identity.accountID(origin: origin), id)

        let adds = backend.calls.filter { $0.op == "add" }
        XCTAssertEqual(adds.map(\.account), ["relay.account"])
        XCTAssertEqual(adds.first?.access, .afterFirstUnlock)
        XCTAssertEqual(adds.first?.group, group, "the private group, never the alerts group")
        XCTAssertEqual(adds.first?.dataProtection, true)
        XCTAssertFalse(backend.calls.contains { $0.op == "write" })
        XCTAssertEqual(backend.item("relay.account", group: group), Data("\(id.uuidString.lowercased()) https://relay.example.com".utf8))
    }

    func testALostAccountIDRaceReadsTheWinner() throws {
        let backend = RecordingRelayKeychain()
        let winner = UUID()
        let record = Data("\(winner.uuidString.lowercased()) https://relay.example.com".utf8)
        backend.raceOnAdd("relay.account", planting: record, group: group)
        let identity = KeychainRelayIdentity(backend: backend, group: group)

        XCTAssertEqual(try identity.keepAccountID(UUID(), origin: origin), winner)
        XCTAssertEqual(backend.item("relay.account", group: group), record, "never clobbered")
    }

    /// #3357: an id of another relay, or an older build's without its relay, is never handed out and is replaced.
    func testAnotherRelaysAccountIDIsNoneAndIsReplaced() throws {
        let old = UUID().uuidString.lowercased()
        for stored in ["\(old) https://staging.example.com", old, "\(old) http://relay.example.com", "\(old) "] {
            let backend = RecordingRelayKeychain()
            backend.plant("relay.account", Data(stored.utf8), group: group)
            let identity = KeychainRelayIdentity(backend: backend, group: group)

            XCTAssertNil(try identity.accountID(origin: origin), stored)
            XCTAssertEqual(backend.item("relay.account", group: group), Data(stored.utf8), "a read changes nothing")
            let id = UUID()
            XCTAssertEqual(try identity.keepAccountID(id, origin: origin), id, stored)
            XCTAssertEqual(try identity.accountID(origin: origin), id, stored)
            let write = try XCTUnwrap(backend.calls.last { $0.op == "write" })
            XCTAssertEqual(write.access, .afterFirstUnlock)
            XCTAssertEqual(write.group, group)
        }
    }

    func testAnAccountIDThatIsNoUUIDIsCorruptAndKept() throws {
        let backend = RecordingRelayKeychain()
        backend.plant("relay.account", Data("not-a-uuid".utf8), group: group)
        let identity = KeychainRelayIdentity(backend: backend, group: group)

        XCTAssertThrowsError(try identity.accountID(origin: origin)) { error in
            guard case KeyStoreError.corrupt = error else { return XCTFail("expected corrupt, got \(error)") }
        }
        XCTAssertEqual(backend.item("relay.account", group: group), Data("not-a-uuid".utf8))
        XCTAssertFalse(backend.calls.contains { $0.op != "read" })
    }

    func testLockedAccountIDCreatesNothing() throws {
        let backend = RecordingRelayKeychain()
        backend.isLocked = true
        let identity = KeychainRelayIdentity(backend: backend, group: group)

        XCTAssertThrowsError(try identity.accountID(origin: origin)) { XCTAssertEqual($0 as? KeyStoreError, .locked) }
        XCTAssertThrowsError(try identity.keepAccountID(UUID(), origin: origin)) { XCTAssertEqual($0 as? KeyStoreError, .locked) }
        backend.isLocked = false
        XCTAssertNil(backend.item("relay.account", group: group))
    }

    func testKeyIDRoundTripsAndNilDeletes() throws {
        let backend = RecordingRelayKeychain()
        let identity = KeychainRelayIdentity(backend: backend, group: group)

        XCTAssertNil(identity.keyID())
        identity.setKeyID("attest-key-id")
        XCTAssertEqual(identity.keyID(), "attest-key-id")
        XCTAssertEqual(backend.item("relay.attestkey", group: group), Data("attest-key-id".utf8), "UTF-8")

        identity.setKeyID("attest-key-id-2")
        XCTAssertEqual(identity.keyID(), "attest-key-id-2")

        identity.setKeyID(nil)
        XCTAssertNil(identity.keyID())
        XCTAssertNil(backend.item("relay.attestkey", group: group))
        XCTAssertTrue(backend.calls.contains { $0.op == "delete" && $0.account == "relay.attestkey" })

        // A failed write keeps whatever was stored: plant an id, fail the write while locked.
        identity.setKeyID("attest-key-old")
        backend.isLocked = true
        identity.setKeyID("while-locked")
        XCTAssertNil(identity.keyID(), "a read error returns nil")
        backend.isLocked = false
        XCTAssertEqual(identity.keyID(), "attest-key-old", "the failed write kept the old id")
        XCTAssertEqual(backend.item("relay.attestkey", group: group), Data("attest-key-old".utf8))
    }

    func testRelayDeviceIDOfTheStoredKeyIsStable() throws {
        let backend = RecordingRelayKeychain()
        let seed = Data(repeating: 0x11, count: 32)
        backend.plant("relay.auth", seed, group: group)
        let identity = KeychainRelayIdentity(backend: backend, group: group)

        let expectedPublic = try Curve25519.Signing.PrivateKey(rawRepresentation: seed).publicKey.rawRepresentation
        let first = RelayAuthMessages.deviceID(publicKey: try identity.signer().publicKey)
        let again = RelayAuthMessages.deviceID(
            publicKey: try XCTUnwrap(KeychainRelayIdentity(backend: backend, group: group).existingSigner()).publicKey)

        XCTAssertEqual(first, RelayAuthMessages.deviceID(publicKey: expectedPublic))
        XCTAssertEqual(first, again)
        XCTAssertEqual(first.count, 52)
        XCTAssertTrue(first.allSatisfy { ("a"..."z").contains($0) || ("2"..."7").contains($0) })
    }

    // MARK: - Account deletion (#3349)

    private let marker = RelayDeletionMarker(
        pressedAt: Date(timeIntervalSince1970: 1_800_000_000.25), origin: "https://relay.example.com",
        toldMacs: ["studio-mac", "work-mac"])

    /// An identity with every item stored; `account` is the raw `relay.account` value.
    private func fullIdentity(_ backend: RecordingRelayKeychain, account: String) throws -> KeychainRelayIdentity {
        let identity = KeychainRelayIdentity(backend: backend, group: group)
        _ = try identity.signer()
        identity.setKeyID("key-1")
        backend.plant("relay.account", Data(account.utf8), group: group)
        try identity.setDeletionMarker(marker)
        return identity
    }

    /// In the order of the wipe.
    private let items = ["relay.attestkey", "relay.account", "relay.auth", "relay.deletePending"]

    private func stored(_ backend: RecordingRelayKeychain) -> [String] {
        items.filter { backend.item($0, group: group) != nil }
    }

    func testMarkerSurvivesLikeKeys() throws {
        let backend = RecordingRelayKeychain()
        let identity = KeychainRelayIdentity(backend: backend, group: group)
        XCTAssertNil(try identity.deletionMarker())
        _ = try identity.signer()

        try identity.setDeletionMarker(marker)

        let key = try XCTUnwrap(backend.calls.first { $0.op == "add" && $0.account == "relay.auth" })
        let written = try XCTUnwrap(backend.calls.first { $0.op == "write" && $0.account == "relay.deletePending" })
        XCTAssertEqual(written.group, key.group)
        XCTAssertEqual(written.access, key.access)
        XCTAssertEqual(written.dataProtection, key.dataProtection)
        // The app was killed: a new process reads the same marker.
        let read = try KeychainRelayIdentity(backend: backend, group: group).deletionMarker()
        XCTAssertEqual(read, marker)
        XCTAssertEqual(read?.origin, origin.string)

        var told = marker
        told.toldMacs.append("third-mac")
        try identity.setDeletionMarker(told)
        XCTAssertEqual(try identity.deletionMarker(), told, "replaced")
        try identity.setDeletionMarker(nil)
        XCTAssertNil(try identity.deletionMarker())
        XCTAssertEqual(stored(backend), ["relay.auth"], "nil deletes the marker alone")
    }

    /// The confirmed set is kept with the marker; a marker written without it (an earlier build) still reads, with
    /// none (#3349, G1).
    func testMarkerKeepsTheConfirmedSetAndReadsOneWithout() throws {
        let backend = RecordingRelayKeychain()
        let identity = KeychainRelayIdentity(backend: backend, group: group)
        var confirmed = marker
        confirmed.confirmedUnlinked = ["work-mac"]
        try identity.setDeletionMarker(confirmed)
        XCTAssertEqual(try KeychainRelayIdentity(backend: backend, group: group).deletionMarker(), confirmed)

        let old = #"{"pressedAt":10,"origin":"https://relay.example.com","toldMacs":["work-mac"]}"#
        backend.plant("relay.deletePending", Data(old.utf8), group: group)
        let read = try XCTUnwrap(try identity.deletionMarker())
        XCTAssertEqual(read.toldMacs, ["work-mac"])
        XCTAssertNil(read.confirmedUnlinked)
    }

    /// "Cannot be read" is never "no marker": the caller must not go on as if nothing were pending.
    func testUnreadableMarkerThrows() throws {
        let backend = RecordingRelayKeychain()
        let identity = KeychainRelayIdentity(backend: backend, group: group)
        try identity.setDeletionMarker(marker)
        backend.isLocked = true
        XCTAssertThrowsError(try identity.deletionMarker()) { XCTAssertEqual($0 as? KeyStoreError, .locked) }
        XCTAssertThrowsError(try identity.setDeletionMarker(nil)) { XCTAssertEqual($0 as? KeyStoreError, .locked) }
        backend.isLocked = false
        XCTAssertEqual(try identity.deletionMarker(), marker)

        let junk = Data("junk".utf8)
        backend.plant("relay.deletePending", junk, group: group)
        XCTAssertThrowsError(try identity.deletionMarker()) { error in
            guard case KeyStoreError.corrupt = error else { return XCTFail("expected corrupt, got \(error)") }
        }
        XCTAssertEqual(backend.item("relay.deletePending", group: group), junk, "kept")
    }

    func testWipeRemovesAllItems() throws {
        let id = UUID().uuidString.lowercased()
        // The record with its relay (#3357), the bare id of an older build, and one that does not parse.
        for account in ["\(id) https://relay.example.com", id, "junk"] {
            let backend = RecordingRelayKeychain()
            let identity = try fullIdentity(backend, account: account)
            let old = try identity.signer().publicKey
            XCTAssertEqual(stored(backend), items)

            try identity.wipe()

            XCTAssertEqual(stored(backend), [], account)
            XCTAssertEqual(backend.calls.filter { $0.op == "delete" }.map(\.account), items, "the ids, the key, the marker")
            XCTAssertNil(try identity.existingSigner())
            XCTAssertNotEqual(try identity.signer().publicKey, old, "the next key is a new one")
        }
    }

    /// A wipe that stops half way (a failed delete, a killed app) leaves the marker, so the next start repeats it. The
    /// key outlives the account id: without it the next launch makes a new key, which the relay does not know, and the
    /// dead account id would stay.
    func testWipeKeepsMarkerWhenAnItemFails() throws {
        for (index, failing) in items.enumerated() {
            let backend = RecordingRelayKeychain()
            let identity = try fullIdentity(backend, account: UUID().uuidString)
            let key = backend.item("relay.auth", group: group)
            backend.failNextDelete(failing, group: group)

            XCTAssertThrowsError(try identity.wipe()) { XCTAssertEqual($0 as? KeyStoreError, .unexpected(-1)) }

            XCTAssertEqual(stored(backend), Array(items[index...]), failing)
            if backend.item("relay.account", group: group) != nil {
                XCTAssertEqual(backend.item("relay.auth", group: group), key, "\(failing): the account id without its key")
            }
            XCTAssertEqual(try identity.deletionMarker(), marker, failing)
            if failing == "relay.deletePending" {
                // Only the marker is left: the next launch finishes the wipe before anything makes a key.
                let next = KeychainRelayIdentity(backend: backend, group: group)
                XCTAssertNil(try next.existingSigner())
                XCTAssertEqual(stored(backend), [failing], "no key made")
                try next.wipe()
                XCTAssertEqual(stored(backend), [])
            }

            try identity.wipe()
            XCTAssertEqual(stored(backend), [], failing)
            try identity.wipe()
            XCTAssertEqual(stored(backend), [], "a repeat over nothing is fine")
        }
    }

    func testWipeOnALockedDeviceRemovesNothing() throws {
        let backend = RecordingRelayKeychain()
        let identity = try fullIdentity(backend, account: UUID().uuidString)
        backend.isLocked = true
        XCTAssertThrowsError(try identity.wipe()) { XCTAssertEqual($0 as? KeyStoreError, .locked) }
        backend.isLocked = false
        XCTAssertEqual(stored(backend), items)
    }

    /// A retired identity (the app ended its session before the wipe) stores nothing more: a call still in flight
    /// on it, whose answer lands after the wipe, cannot bring the deleted account's items back. Reads and the wipe
    /// still work, and a new instance is not retired.
    func testARetiredIdentityStoresNothing() throws {
        let backend = RecordingRelayKeychain()
        let identity = try fullIdentity(backend, account: UUID().uuidString)
        identity.retire()
        try identity.wipe()

        XCTAssertThrowsError(try identity.signer()) { XCTAssertTrue($0 is RelayIdentityRetired) }
        identity.setKeyID("key-2")
        XCTAssertThrowsError(try identity.keepAccountID(UUID(), origin: origin)) { XCTAssertTrue($0 is RelayIdentityRetired) }
        XCTAssertThrowsError(try identity.setDeletionMarker(marker)) { XCTAssertTrue($0 is RelayIdentityRetired) }
        XCTAssertEqual(stored(backend), [])
        XCTAssertNil(try identity.existingSigner())
        XCTAssertNil(try identity.deletionMarker())

        let next = KeychainRelayIdentity(backend: backend, group: group)
        _ = try next.signer()
        XCTAssertEqual(stored(backend), ["relay.auth"])
    }
}

/// An in-memory `KeychainBackend` that records every call with its access
/// class, group and data-protection flag, and can lose an add race, fail a delete or be locked.
private final class RecordingRelayKeychain: KeychainBackend, @unchecked Sendable {
    struct Call: Equatable {
        let op: String
        let account: String
        let group: String?
        let access: KeyAccess?
        /// false for reads and deletes, which take no flag.
        let dataProtection: Bool
    }

    private let lock = NSLock()
    private var items: [String: Data] = [:]
    private var log: [Call] = []
    private var racing: [String: Data] = [:]
    private var failingDeletes: Set<String> = []
    private var locked = false

    var calls: [Call] { lock.withLock { log } }

    var isLocked: Bool {
        get { lock.withLock { locked } }
        set { lock.withLock { locked = newValue } }
    }

    func item(_ account: String, group: String?) -> Data? {
        lock.withLock { items[key(account, group)] }
    }

    func plant(_ account: String, _ data: Data, group: String?) {
        lock.withLock { items[key(account, group)] = data }
    }

    /// The next add of `account` finds `data` already stored by another creator.
    func raceOnAdd(_ account: String, planting data: Data, group: String?) {
        lock.withLock { racing[key(account, group)] = data }
    }

    /// The next delete of `account` throws and keeps the item.
    func failNextDelete(_ account: String, group: String?) {
        lock.withLock { _ = failingDeletes.insert(key(account, group)) }
    }

    private func key(_ account: String, _ group: String?) -> String { "\(group ?? "")|\(account)" }

    func read(account: String, group: String?) throws -> Data? {
        try lock.withLock {
            log.append(Call(op: "read", account: account, group: group, access: nil, dataProtection: false))
            if locked { throw KeyStoreError.locked }
            return items[key(account, group)]
        }
    }

    func write(_ data: Data, account: String, access: KeyAccess, group: String?, dataProtection: Bool) throws {
        try lock.withLock {
            log.append(Call(op: "write", account: account, group: group, access: access, dataProtection: dataProtection))
            if locked { throw KeyStoreError.locked }
            items[key(account, group)] = data
        }
    }

    func add(_ data: Data, account: String, access: KeyAccess, group: String?, dataProtection: Bool) throws -> Bool {
        try lock.withLock {
            log.append(Call(op: "add", account: account, group: group, access: access, dataProtection: dataProtection))
            if locked { throw KeyStoreError.locked }
            let name = key(account, group)
            if let winner = racing.removeValue(forKey: name) {
                items[name] = winner
                return false
            }
            guard items[name] == nil else { return false }
            items[name] = data
            return true
        }
    }

    func delete(account: String, group: String?) throws {
        try lock.withLock {
            log.append(Call(op: "delete", account: account, group: group, access: nil, dataProtection: false))
            if locked { throw KeyStoreError.locked }
            if failingDeletes.remove(key(account, group)) != nil { throw KeyStoreError.unexpected(-1) }
            items[key(account, group)] = nil
        }
    }
}
