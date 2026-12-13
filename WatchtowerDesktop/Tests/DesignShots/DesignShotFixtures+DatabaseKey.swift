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
        ]
    }

    private static func screen(_ failure: DatabaseKeyFailure, startFreshError: String? = nil) -> AnyView {
        AnyView(
            DatabaseKeyView(
                model: DatabaseKeyScreenModel(failure: failure), isWorking: false, startFreshError: startFreshError
            ) { _ in }
            .detailBackground()
        )
    }
}
