import Foundation
import Security
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// Settings → System → Database's lines and buttons (spec §8.1, mockups §4).
final class DatabaseSettingsModelTests: XCTestCase {
    private static let locale = Locale(identifier: "en_US")
    private static let utc = TimeZone.gmt

    private func model(_ status: DatabaseKeyStatus, _ recovery: RecoveryFileState) -> DatabaseSettingsModel {
        DatabaseSettingsModel(status: status, recovery: recovery, locale: Self.locale, timeZone: Self.utc)
    }

    private let mac = DatabaseKeyStatus(kind: .mac, createdAt: "2026-12-01T09:00:00Z")

    func testMacWithoutARecoveryFile() {
        let m = model(mac, .absent)
        XCTAssertEqual(m.statusLine, "Encrypted · the key stays on this Mac")
        XCTAssertEqual(m.recoveryLine, "Recovery phrase: not set up")
        XCTAssertNil(m.restoredLine)
        XCTAssertTrue(m.showsPrepare)
        XCTAssertFalse(m.showsForget, "no file, nothing to forget")
        XCTAssertFalse(m.showsSaveFile)
        XCTAssertFalse(m.hasRecoveryFile)
    }

    func testMacWithAReadyFileShowsItsMediumDate() {
        let m = model(mac, .ready(createdAt: "2026-12-14T10:00:00Z"))
        XCTAssertEqual(m.recoveryLine, "Recovery phrase: set up on Dec 14, 2026")
        XCTAssertTrue(m.showsPrepare)
        XCTAssertTrue(m.showsForget)
        XCTAssertTrue(m.hasRecoveryFile)
    }

    func testMacWithADamagedFile() {
        let m = model(mac, .corrupt)
        XCTAssertEqual(m.recoveryLine, "Recovery phrase: damaged — make a new one")
        XCTAssertTrue(m.showsPrepare)
        XCTAssertTrue(m.showsForget)
    }

    func testMacWithAnotherDatabasesFile() {
        let m = model(mac, .otherKey)
        XCTAssertEqual(m.recoveryLine, "Recovery phrase: belongs to another database — make a new one")
        XCTAssertTrue(m.showsPrepare)
        XCTAssertTrue(m.showsForget)
    }

    /// Every file state, with and without `restored_at`.
    func testRestoredLineFollowsTheSidecar() {
        let restored = DatabaseKeyStatus(kind: .mac, createdAt: "2026-12-01T09:00:00Z", restoredAt: "2026-12-15T08:30:00Z")
        let states: [RecoveryFileState] = [.absent, .ready(createdAt: "2026-12-14T10:00:00Z"), .corrupt, .otherKey]
        for state in states {
            XCTAssertEqual(model(restored, state).restoredLine, "Restored on this Mac on Dec 15, 2026", "\(state)")
            XCTAssertNil(model(mac, state).restoredLine, "\(state)")
            XCTAssertEqual(model(restored, state).recoveryLine, model(mac, state).recoveryLine, "\(state)")
        }
    }

    /// The day follows the time zone, as the system's date style does.
    func testDateUsesTheTimeZone() {
        let late = model(mac, .ready(createdAt: "2026-12-14T23:30:00Z"))
        XCTAssertEqual(late.recoveryLine, "Recovery phrase: set up on Dec 14, 2026")
        let ahead = DatabaseSettingsModel(status: mac, recovery: .ready(createdAt: "2026-12-14T23:30:00Z"),
                                          locale: Self.locale, timeZone: TimeZone(secondsFromGMT: 3600) ?? .gmt)
        XCTAssertEqual(ahead.recoveryLine, "Recovery phrase: set up on Dec 15, 2026")
    }

    func testFractionalSecondsParse() {
        let m = model(mac, .ready(createdAt: "2026-12-14T10:00:00.123Z"))
        XCTAssertEqual(m.recoveryLine, "Recovery phrase: set up on Dec 14, 2026")
    }

    func testDevKeyHasNoRecoveryLineAndNoButtons() {
        for recovery in [RecoveryFileState.absent, .ready(createdAt: "2026-12-14T10:00:00Z"), .corrupt] {
            let m = model(DatabaseKeyStatus(kind: .dev, restoredAt: "2026-12-15T08:30:00Z"), recovery)
            XCTAssertEqual(m.statusLine,
                           "Encrypted with a development key (not bound to this Mac). Migration Assistant carries it as it is.")
            XCTAssertNil(m.recoveryLine)
            XCTAssertNil(m.restoredLine)
            XCTAssertFalse(m.showsPrepare)
            XCTAssertFalse(m.showsForget)
        }
    }

    func testPlaintextHasNoRecoveryLineAndNoButtons() {
        let m = model(DatabaseKeyStatus(kind: .plaintext), .ready(createdAt: "2026-12-14T10:00:00Z"))
        XCTAssertEqual(m.statusLine, "Not encrypted yet. Migration Assistant carries it as it is.")
        XCTAssertNil(m.recoveryLine)
        XCTAssertNil(m.restoredLine)
        XCTAssertFalse(m.showsPrepare)
        XCTAssertFalse(m.showsForget)
    }

    /// A `mac` key that does not load offers no Prepare (create needs the
    /// key); the lines and Forget still follow the file.
    func testKeyErrorHidesPrepare() {
        let failures: [DatabaseKeyFailure] = [.keyMissing, .wrongKey, .notThisBuild, .locked, .sidecarCorrupt, .keyFileExposed,
                                              .keychain(status: -25293)]
        for failure in failures {
            let status = DatabaseKeyStatus(kind: .mac, failure: failure)
            let absent = model(status, .absent)
            XCTAssertFalse(absent.showsPrepare, "\(failure)")
            XCTAssertFalse(absent.showsForget, "\(failure)")
            XCTAssertEqual(absent.recoveryLine, "Recovery phrase: not set up", "\(failure)")
            let ready = model(status, .ready(createdAt: "2026-12-14T10:00:00Z"))
            XCTAssertFalse(ready.showsPrepare, "\(failure)")
            XCTAssertTrue(ready.showsForget, "\(failure)")
        }
    }

    /// A recovery file that exists but cannot be read (O16, m10) is not
    /// "damaged"; Forget still shows.
    func testMacWithAnUnreadableFile() {
        let m = model(mac, .unreadable)
        XCTAssertEqual(m.recoveryLine, "Recovery phrase: couldn't read the recovery file")
        XCTAssertTrue(m.showsPrepare)
        XCTAssertTrue(m.showsForget)
    }

    /// A `mac` key that does not load gets a third line, the key screen's
    /// title for its failure (O16, m8); a key that loads, dev and plaintext
    /// get none.
    func testKeyProblemLineForEachFailure() {
        let titles: [(DatabaseKeyFailure, String)] = [
            (.keyMissing, "Watchtower can't unlock its database on this Mac."),
            (.wrongKey, "Watchtower can't unlock its database on this Mac."),
            (.notThisBuild, "This database is locked to the signed Watchtower app on this Mac. "
                + "Use the installed app, or point this build at its own workspace."),
            (.locked, "Watchtower's database key is not available yet."),
            (.sidecarCorrupt, "Watchtower couldn't read its database key."),
            (.keyFileExposed, DatabaseKeyCopy.keyFileExposedTitle),
            (.keychain(status: -25293), "Watchtower couldn't read its database key.")
        ]
        for (failure, title) in titles {
            let m = model(DatabaseKeyStatus(kind: .mac, failure: failure), .absent)
            XCTAssertEqual(m.keyProblemLine, title, "\(failure)")
            XCTAssertEqual(m.keyProblemLine, DatabaseKeyScreenModel(failure: failure).title, "\(failure)")
            XCTAssertFalse(m.showsPrepare, "\(failure)")
        }
        XCTAssertNil(model(mac, .absent).keyProblemLine)
        XCTAssertNil(model(DatabaseKeyStatus(kind: .dev, failure: .locked), .absent).keyProblemLine)
        XCTAssertNil(model(DatabaseKeyStatus(kind: .plaintext, failure: .locked), .absent).keyProblemLine)
    }

    /// F20: a `dbkey.json` beside a plaintext database does not make Settings
    /// call it encrypted.
    func testAKeyBesideAPlaintextDatabaseReadsNotEncrypted() throws {
        let directory = URL(fileURLWithPath: try TestTempDirectories.make(prefix: "DatabaseSettingsModelTests-"))
        defer { try? FileManager.default.removeItem(at: directory) }
        let database = directory.appendingPathComponent("watchtower.db")
        try (Data("SQLite format 3\0".utf8) + Data(count: 4080)).write(to: database)
        let sidecar: [String: Any] = [
            "format": 1, "key_id": "0123456789abcdef0123456789abcdef", "kind": "mac", "created_at": "2026-12-01T09:00:00Z"
        ]
        try JSONSerialization.data(withJSONObject: sidecar)
            .write(to: directory.appendingPathComponent(DatabaseKeySidecar.fileName))
        XCTAssertEqual(try DatabaseKeySidecar.read(directory: directory)?.kind, .mac, "the sidecar must be a valid one")

        let status = DatabaseKeyStore(keychain: UntouchedKeychain()).status(forDatabaseAt: database.path)

        XCTAssertEqual(model(status, .absent).statusLine, "Not encrypted yet. Migration Assistant carries it as it is.")
    }

    /// Save Recovery File… only for a file that matches this key.
    func testSaveFileNeedsAReadyFile() {
        for (recovery, shows) in [
            (RecoveryFileState.ready(createdAt: "2026-12-12T10:00:00Z"), true),
            (.absent, false), (.corrupt, false), (.unreadable, false), (.otherKey, false)
        ] {
            XCTAssertEqual(DatabaseSettingsModel(status: mac, recovery: recovery).showsSaveFile, shows, "\(recovery)")
        }
    }
}

/// A plaintext database is read from its header alone; any Keychain call fails the test.
private struct UntouchedKeychain: DatabaseKeychain {
    func accessGroup() throws -> String {
        XCTFail("the Keychain was asked for its access group")
        throw DatabaseKeyFailure.locked
    }

    func wrapped(account: String, group: String) throws -> Data? {
        XCTFail("the Keychain was read")
        throw DatabaseKeyFailure.locked
    }

    func seKey(tag: String, group: String) throws -> SecKey? {
        XCTFail("the Keychain was read")
        throw DatabaseKeyFailure.locked
    }
}
