import XCTest
@testable import WatchtowerCore

/// The key screen per failure (spec §8, §8.1): its buttons in order, the
/// default one, and the secondary line. Only a lost key offers Start fresh.
final class DatabaseKeyScreenModelTests: XCTestCase {
    private typealias Action = DatabaseKeyScreenModel.Action

    private static let allFailures: [DatabaseKeyFailure] = [
        .keyMissing, .wrongKey, .damaged, .notThisBuild, .locked, .keychain(status: -25293), .sidecarCorrupt, .keyFileExposed,
        .encryptionUnfinished(swapped: false), .encryptionUnfinished(swapped: true),
        .encryptionUnfinished(swapped: true, restoreOffered: true)
    ]

    func testButtonsPerVariant() {
        let expected: [(DatabaseKeyFailure, [Action])] = [
            (.keyMissing, [.chooseRecoveryFile, .startFresh, .checkAgain, .quit]),
            (.wrongKey, [.startFresh, .reportProblem, .quit]),
            (.damaged, [.startFresh, .reportProblem, .quit]),
            (.notThisBuild, [.quit]),
            (.locked, [.tryAgain, .quit]),
            (.keychain(status: -25293), [.tryAgain, .reportProblem, .quit]),
            (.sidecarCorrupt, [.tryAgain, .reportProblem, .quit]),
            (.keyFileExposed, [.tryAgain, .reportProblem, .quit]),
            (.encryptionUnfinished(swapped: false), [.tryAgain, .reportProblem, .quit]),
            (.encryptionUnfinished(swapped: true), [.tryAgain, .reportProblem, .quit]),
            (.encryptionUnfinished(swapped: true, restoreOffered: true),
             [.tryAgain, .restoreUnencryptedCopy, .reportProblem, .quit])
        ]
        for (failure, actions) in expected {
            XCTAssertEqual(DatabaseKeyScreenModel(failure: failure).actions, actions, "\(failure)")
        }
    }

    func testStartFreshOnlyWhenTheKeyIsLost() {
        for failure in Self.allFailures {
            let offers = DatabaseKeyScreenModel(failure: failure).actions.contains(.startFresh)
            XCTAssertEqual(
                offers, failure == .keyMissing || failure == .wrongKey || failure == .damaged, "\(failure)"
            )
        }
    }

    /// §8.1, #1342: no file → Choose recovery file…; wrong key → Report a Problem… (Check
    /// Again would loop); locked to the signed app → Quit; not available yet
    /// and couldn't read → Try Again.
    func testDefaultButtonPerVariant() {
        let expected: [(DatabaseKeyFailure, Action)] = [
            (.keyMissing, .chooseRecoveryFile), (.wrongKey, .reportProblem), (.damaged, .reportProblem), (.notThisBuild, .quit),
            (.locked, .tryAgain), (.keychain(status: -25293), .tryAgain), (.sidecarCorrupt, .tryAgain),
            (.keyFileExposed, .tryAgain)
        ]
        for (failure, action) in expected {
            let model = DatabaseKeyScreenModel(failure: failure)
            XCTAssertEqual(model.defaultAction, action, "\(failure)")
            XCTAssertTrue(model.actions.contains(model.defaultAction), "\(failure): the default is one of its buttons")
        }
    }

    /// One Enter never sets the database aside.
    func testStartFreshConfirmDefaultsToCancel() {
        let confirm = DatabaseKeyScreenModel.startFreshConfirm
        XCTAssertEqual(confirm.title, "Start fresh?")
        XCTAssertEqual(
            confirm.message,
            "Your current database is kept as an unreadable file and Watchtower starts empty. "
                + "Accounts need to be connected again."
        )
        XCTAssertEqual(confirm.confirmTitle, "Start Fresh")
        XCTAssertEqual(confirm.cancelTitle, "Cancel")
        XCTAssertEqual(confirm.defaultButton, .cancel)
    }

    func testOSStatusLineForKeychainOnly() {
        XCTAssertEqual(DatabaseKeyScreenModel(failure: .keychain(status: -25293)).secondary, "OSStatus -25293")
        for failure in Self.allFailures where failure != .keychain(status: -25293) {
            XCTAssertNil(DatabaseKeyScreenModel(failure: failure).secondary, "\(failure)")
        }
    }

    func testTitlesAndBodies() {
        let lost = DatabaseKeyScreenModel(failure: .keyMissing)
        XCTAssertEqual(lost.title, "Watchtower can't unlock its database on this Mac.")
        XCTAssertEqual(lost.body, DatabaseKeyCopy.noRecoveryFileBody)
        let wrong = DatabaseKeyScreenModel(failure: .wrongKey)
        XCTAssertEqual(wrong.title, lost.title)
        XCTAssertEqual(wrong.body, DatabaseKeyCopy.wrongKeyBody, "never the no-file body")
        for recovery: RecoveryFileState in [.absent, .corrupt, .otherKey] {
            XCTAssertEqual(DatabaseKeyScreenModel(failure: .wrongKey, recovery: recovery), wrong, "\(recovery)")
        }

        XCTAssertEqual(DatabaseKeyScreenModel(failure: .notThisBuild).title, DatabaseKeyCopy.notThisBuildTitle)
        XCTAssertEqual(DatabaseKeyScreenModel(failure: .locked).title, "Watchtower's database key is not available yet.")
        XCTAssertEqual(DatabaseKeyScreenModel(failure: .sidecarCorrupt).title, "Watchtower couldn't read its database key.")
        XCTAssertEqual(DatabaseKeyScreenModel(failure: .keyFileExposed).title, DatabaseKeyCopy.keyFileExposedTitle)
        XCTAssertEqual(DatabaseKeyScreenModel(failure: .keychain(status: -1)).title, DatabaseKeyCopy.unreadableTitle)
        for failure in Self.allFailures where !failure.offersStartFresh {
            XCTAssertNil(DatabaseKeyScreenModel(failure: failure).body, "\(failure)")
        }
    }

    func testActionTitles() {
        let titles: [(Action, String)] = [
            (.startFresh, "Start fresh"), (.checkAgain, "Check Again"), (.tryAgain, "Try Again"),
            (.reportProblem, "Report a Problem…"), (.quit, "Quit")
        ]
        for (action, title) in titles {
            XCTAssertEqual(action.title, title)
        }
    }

    // MARK: - A damaged database (Stage 3, O15)

    /// Spec §8.1 Stage 3 additions: the key-loss title, the damaged body,
    /// Start fresh, Report a Problem… (default) and Quit, whatever the
    /// recovery file; never Check Again or Try Again.
    func testDamagedVariantButtons() {
        let damaged = DatabaseKeyScreenModel(failure: .damaged)
        XCTAssertEqual(damaged.title, "Watchtower can't unlock its database on this Mac.")
        XCTAssertEqual(
            damaged.body,
            "This database file is damaged and can't be opened. Start fresh, or send a report with "
                + "Report a Problem… so we can look into it."
        )
        XCTAssertNil(damaged.secondary)
        XCTAssertEqual(damaged.actions, [.startFresh, .reportProblem, .quit])
        XCTAssertEqual(damaged.defaultAction, .reportProblem)
        XCTAssertTrue(DatabaseKeyFailure.damaged.offersStartFresh)
        XCTAssertFalse(DatabaseKeyFailure.damaged.offersRetry)
        for recovery: RecoveryFileState in [.absent, .corrupt, .unreadable, .otherKey] {
            XCTAssertEqual(DatabaseKeyScreenModel(failure: .damaged, recovery: recovery), damaged, "\(recovery)")
        }
        let ready = DatabaseKeyScreenModel(failure: .damaged, recovery: .ready(createdAt: "2026-01-01T00:00:00Z"))
        XCTAssertEqual(ready, damaged, "a ready recovery file cannot open a damaged file")
    }

    /// The Swift twin of Go's size rule: a keyed file the loaded key does not
    /// open is damaged when its size is under one page or not a whole number
    /// of pages; otherwise (or with no size) a wrong key.
    func testNotADatabaseBySize() {
        let cases: [(Int64?, DatabaseKeyFailure)] = [
            (0, .damaged), (2000, .damaged), (4095, .damaged), (3 * 4096 + 100, .damaged),
            (4096, .wrongKey), (5 * 4096, .wrongKey), (nil, .wrongKey)
        ]
        for (size, want) in cases {
            XCTAssertEqual(DatabaseKeyFailure.keyDoesNotOpen(fileSize: size), want, "\(String(describing: size))")
        }
    }

    // MARK: - An unfinished encryption (Stage 3, R9, R13)

    /// The "couldn't read its database key" variant with no OSStatus line,
    /// never Start fresh, Try Again the default.
    func testUnfinishedNeverOffersStartFresh() {
        for failure: DatabaseKeyFailure in [
            .encryptionUnfinished(swapped: false), .encryptionUnfinished(swapped: true),
            .encryptionUnfinished(swapped: true, restoreOffered: true)
        ] {
            let model = DatabaseKeyScreenModel(failure: failure)
            XCTAssertFalse(failure.offersStartFresh, "\(failure)")
            XCTAssertTrue(failure.offersRetry, "\(failure)")
            XCTAssertFalse(model.actions.contains(.startFresh), "\(failure)")
            XCTAssertEqual(model.title, "Watchtower couldn't read its database key.")
            XCTAssertNil(model.body)
            XCTAssertNil(model.secondary, "\(failure): no OSStatus line")
            XCTAssertEqual(model.defaultAction, .tryAgain)
        }
    }

    /// Spec §6.5: on every variant one prominent button (the default); on
    /// R9, Try Again, with Restore Unencrypted Copy… plain.
    func testOneProminentButton() {
        for failure in Self.allFailures {
            let model = DatabaseKeyScreenModel(failure: failure)
            XCTAssertTrue(model.actions.contains(model.defaultAction), "\(failure)")
            XCTAssertNotEqual(model.defaultAction, .restoreUnencryptedCopy, "\(failure)")
        }
        let restore = DatabaseKeyScreenModel(failure: .encryptionUnfinished(swapped: true, restoreOffered: true))
        XCTAssertEqual(restore.defaultAction, .tryAgain)
        XCTAssertEqual(restore.actions.firstIndex(of: .restoreUnencryptedCopy), 1, "next to Try Again")
        XCTAssertEqual(Action.restoreUnencryptedCopy.title, "Restore Unencrypted Copy…")
    }

    /// In the swapped state every key error is R9 (with Restore when the
    /// check offered it), never key loss, never Start fresh.
    func testSwappedStateAlwaysUnfinished() {
        let errors: [DatabaseKeyFailure] = [
            .keyMissing, .locked, .keychain(status: -25293), .notThisBuild, .wrongKey, .damaged, .sidecarCorrupt, .keyFileExposed
        ]
        for error in errors {
            let failure = error.duringEncryption(swapped: true)
            guard case .encryptionUnfinished(swapped: true, _) = failure else {
                return XCTFail("\(error) in the swapped state is \(failure)")
            }
            let model = DatabaseKeyScreenModel(failure: .encryptionUnfinished(swapped: true, restoreOffered: true))
            XCTAssertEqual(model.actions, [.tryAgain, .restoreUnencryptedCopy, .reportProblem, .quit], "\(error)")
            XCTAssertNotEqual(model.title, DatabaseKeyCopy.keyLostTitle)
            XCTAssertFalse(failure.offersStartFresh)
            XCTAssertEqual(error.duringEncryption(swapped: false), error, "outside the swap it is itself")
        }
    }

    /// One Enter never restores.
    func testRestoreConfirmDefaultsToCancel() {
        let confirm = DatabaseKeyScreenModel.restoreConfirm
        XCTAssertEqual(confirm.title, "Restore the unencrypted copy?")
        XCTAssertEqual(
            confirm.message,
            "Watchtower goes back to your database as it was before encryption. The encrypted copy is kept as an "
                + "unreadable file, and encryption is not tried again until the next update."
        )
        XCTAssertEqual(confirm.confirmTitle, "Restore")
        XCTAssertEqual(confirm.cancelTitle, "Cancel")
        XCTAssertEqual(confirm.defaultButton, .cancel)
    }

    // MARK: - The recovery file (Task 14)

    private static let recoveryStates: [RecoveryFileState] = [
        .absent, .ready(createdAt: "2026-12-12T10:00:00Z"), .corrupt, .otherKey
    ]

    /// A missing key: the buttons, default and body follow the recovery file.
    func testKeyMissingVariantsPerRecoveryFile() {
        let expected: [(RecoveryFileState, [Action], Action, String)] = [
            (.ready(createdAt: "2026-12-12T10:00:00Z"), [.enterRecoveryPhrase, .chooseRecoveryFile, .startFresh, .quit], .enterRecoveryPhrase,
             "The key that opens it stays on the Mac that created it. Enter the recovery phrase you made on your old Mac."),
            (.absent, [.chooseRecoveryFile, .startFresh, .checkAgain, .quit], .chooseRecoveryFile, DatabaseKeyCopy.noRecoveryFileBody),
            (.corrupt, [.chooseRecoveryFile, .startFresh, .checkAgain, .quit], .chooseRecoveryFile,
             "This folder's recovery file is damaged and can't be used. If your old Mac still works, save its "
                + "recovery file there and choose it here. Otherwise, start fresh."),
            (.otherKey, [.chooseRecoveryFile, .startFresh, .checkAgain, .quit], .chooseRecoveryFile,
             "This folder's recovery file belongs to a different Watchtower database. If your old Mac still works, "
                + "save its recovery file there and choose it here. Otherwise, start fresh.")
        ]
        for (recovery, actions, defaultAction, body) in expected {
            let model = DatabaseKeyScreenModel(failure: .keyMissing, recovery: recovery)
            XCTAssertEqual(model.title, "Watchtower can't unlock its database on this Mac.", "\(recovery)")
            XCTAssertEqual(model.actions, actions, "\(recovery)")
            XCTAssertEqual(model.defaultAction, defaultAction, "\(recovery)")
            XCTAssertEqual(model.body, body, "\(recovery)")
        }
        XCTAssertEqual(DatabaseKeyScreenModel(failure: .keyMissing), DatabaseKeyScreenModel(failure: .keyMissing, recovery: .absent))
    }

    /// Enter recovery phrase only for a missing key with a ready file: a
    /// wrong key is not helped by the phrase, and the other failures ignore
    /// the file.
    func testEnterRecoveryPhraseOnlyWithAReadyFileAndAMissingKey() {
        for failure in Self.allFailures {
            for recovery in Self.recoveryStates {
                let model = DatabaseKeyScreenModel(failure: failure, recovery: recovery)
                let offers = model.actions.contains(.enterRecoveryPhrase)
                let isReady = if case .ready = recovery { true } else { false }
                XCTAssertEqual(offers, failure == .keyMissing && isReady, "\(failure) \(recovery)")
                if failure != .keyMissing {
                    XCTAssertEqual(model, DatabaseKeyScreenModel(failure: failure), "\(failure) \(recovery)")
                }
            }
        }
    }

    func testEnterRecoveryPhraseTitle() {
        XCTAssertEqual(Action.enterRecoveryPhrase.title, "Enter recovery phrase…")
    }

    // MARK: - db start-fresh --json

    func testDecodesTheSuccessLine() {
        let stdout = Data((#"{"ok":true,"set_aside":["watchtower.db.unreadable-20261212T100000Z"]}"# + "\n").utf8)
        XCTAssertEqual(
            DatabaseStartFreshResult(stdout: stdout, exitCode: 0),
            .setAside(["watchtower.db.unreadable-20261212T100000Z"])
        )
    }

    /// The last line is the result; anything printed before it is not.
    func testDecodesTheErrorLineAfterOtherOutput() {
        let stdout = Data((
            "note: something else\n"
                + #"{"ok":false,"error":"daemon_running","message":"Watchtower's background sync is running."}"#
                + "\n"
        ).utf8)
        XCTAssertEqual(
            DatabaseStartFreshResult(stdout: stdout, exitCode: 1),
            .failed(code: "daemon_running", message: "Watchtower's background sync is running.")
        )
    }

    /// Every code the CLI prints keeps its message (cmd/db_start_fresh.go,
    /// cmd/dbkey_errors.go).
    func testEveryErrorCodeKeepsItsMessage() {
        let codes = [
            "refused_under_agent", "daemon_running", "not_needed", "locked", "no_entitlement",
            "sidecar_corrupt", "key_file_exposed", "keychain", "create_busy", "failed"
        ]
        for code in codes {
            let line = #"{"ok":false,"error":"\#(code)","message":"m-\#(code)"}"#
            XCTAssertEqual(
                DatabaseStartFreshResult(stdout: Data(line.utf8), exitCode: 1),
                .failed(code: code, message: "m-\(code)")
            )
        }
    }

    /// No line (the CLI crashed, a flag it does not know): the exit code and
    /// stderr, never a silent success.
    func testNoResultLineIsAFailure() {
        XCTAssertEqual(
            DatabaseStartFreshResult(stdout: Data(), exitCode: 2, stderr: "unknown flag: --json\n"),
            .failed(code: "failed", message: "Watchtower couldn't start fresh: unknown flag: --json")
        )
        XCTAssertEqual(
            DatabaseStartFreshResult(stdout: Data("garbage".utf8), exitCode: 0),
            .failed(code: "failed", message: "Watchtower couldn't start fresh (exit code 0).")
        )
    }

    /// A recovery file that exists but cannot be read (O16, m10) shows the
    /// damaged variant, whose advice still holds.
    func testUnreadableRecoveryFileIsTheDamagedVariant() {
        XCTAssertEqual(DatabaseKeyScreenModel(failure: .keyMissing, recovery: .unreadable),
                       DatabaseKeyScreenModel(failure: .keyMissing, recovery: .corrupt))
    }
}
