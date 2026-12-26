import XCTest
import WatchtowerCore
@testable import WatchtowerDesktop

/// The top-level screen launch state selects (`NavigationRoot.screen`).
@MainActor
final class NavigationTests: XCTestCase {
    /// A lost key never falls into onboarding (whose Goals would run
    /// `workspace init` over the old workspace) nor into the ambiguous
    /// screen; only the splash comes before it.
    func testKeyFailureWinsOverOnboardingAndAmbiguous() {
        let failures: [DatabaseKeyFailure] = [
            .keyMissing, .wrongKey, .notThisBuild, .locked, .keychain(status: -25293), .sidecarCorrupt, .keyFileExposed
        ]
        for failure in failures {
            for ambiguous in [[], ["alpha", "zenith"]] {
                for onboarding in [false, true] {
                    XCTAssertEqual(
                        NavigationRoot.screen(
                            isLoading: false, ambiguousWorkspaces: ambiguous,
                            databaseKeyFailure: failure, needsOnboarding: onboarding
                        ),
                        .databaseKey, "\(failure), ambiguous \(ambiguous), onboarding \(onboarding)"
                    )
                }
            }
            XCTAssertEqual(
                NavigationRoot.screen(
                    isLoading: true, ambiguousWorkspaces: [], databaseKeyFailure: failure, needsOnboarding: true
                ),
                .splash
            )
        }
    }
}
