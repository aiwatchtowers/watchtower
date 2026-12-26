import AppKit
import DesignKit
import SwiftUI
import WatchtowerCore
@testable import WatchtowerDesktop

/// The database key screen (db encryption Stage 2, spec §8.1; mockups
/// `docs/superpowers/specs/2026-12-12-db-encryption-mockups.html` §1), in the
/// main window's place of `launch-ambiguous-workspace`: one shot per
/// variant, and Start fresh's refusal under the buttons. Sample values only.
@MainActor
enum DatabaseKeyShotFixtures {
    private static let size = NSSize(width: 900, height: 560)

    static var shots: [DesignShot] {
        let variants: [(String, DatabaseKeyFailure)] = [
            ("key-missing", .keyMissing),
            ("not-this-build", .notThisBuild),
            ("locked", .locked),
            ("keychain", .keychain(status: -25293))
        ]
        return variants.map { name, failure in
            DesignShot(name: "launch-database-key-\(name)", size: size) {
                screen(failure)
            }
        } + [
            DesignShot(name: "launch-database-key-start-fresh-refused", size: size) {
                screen(.keyMissing, startFreshError: "Watchtower's background sync is running. "
                    + "Stop it (watchtower sync stop) and try again.")
            }
        ] + recoveryShots + [
            // Task 15b: Home with the one-time recovery phrase card (mockup 6),
            // above the first zone on a new install.
            DesignShot(name: "home-recovery-phrase-card", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(gettingReady: true, recoveryCard: RecoveryPhraseHomeCard())
            }
        ]
    }

    /// Task 14: the key-loss variants a recovery file picks, and the Enter
    /// recovery phrase sheet's states (mockups §1a, §1c, §1d, §3).
    private static var recoveryShots: [DesignShot] {
        let variants: [(String, RecoveryFileState)] = [
            ("recovery-ready", .ready(createdAt: "2026-12-12T10:00:00Z")),
            ("recovery-damaged", .corrupt),
            ("recovery-other-database", .otherKey)
        ]
        let sheets: [(String, RecoveryUnlockModel.Phase, String, String?)] = [
            ("entry", .entry, "K7QM-3XRT-P2WD-N5FH-ZB4L-6CJE", nil),
            ("working", .working, "K7QM-3XRT-P2WD-N5FH-ZB4L-6CJE", nil),
            ("wrong-phrase", .entry, "K7QM-3XRT-P2WD-N5FH-ZB4L-6CJA",
             "That phrase doesn't open this recovery file. Check it and try again."),
            ("done", .done, "", nil)
        ]
        return variants.map { name, recovery in
            DesignShot(name: "launch-database-key-\(name)", size: size) {
                screen(.keyMissing, recovery: recovery)
            }
        } + sheets.map { name, phase, text, errorLine in
            DesignShot(name: "launch-database-key-recovery-sheet-\(name)", size: sheetSize) {
                AnyView(
                    RecoveryUnlockSheetContent(
                        phase: phase, text: .constant(text), errorLine: errorLine,
                        canUnlock: RecoveryPhrase.normalize(text) != nil,
                        onCancel: {}, onUnlock: {}, onContinue: {}
                    )
                    .background(Surface.window)
                )
            }
        }
    }

    private static let sheetSize = NSSize(width: 420, height: 220)

    private static func screen(
        _ failure: DatabaseKeyFailure, recovery: RecoveryFileState = .absent, startFreshError: String? = nil
    ) -> AnyView {
        AnyView(
            DatabaseKeyView(
                model: DatabaseKeyScreenModel(failure: failure, recovery: recovery),
                isWorking: false, startFreshError: startFreshError
            ) { _ in }
            .detailBackground()
        )
    }
}
