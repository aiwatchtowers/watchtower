import XCTest
@testable import WatchtowerCore

/// When the welcome tour opens on its own (spec "When it shows").
final class WelcomeTourPresenterTests: XCTestCase {
    private func autoShow(
        dismissed: Bool = false,
        needsOnboarding: Bool = false,
        whatsNewSettled: Bool = true,
        consentPending: Bool = false,
        closedThisLaunch: Bool = false
    ) -> Bool {
        WelcomeTourPresenter.shouldAutoShow(
            dismissed: dismissed, needsOnboarding: needsOnboarding, whatsNewSettled: whatsNewSettled,
            consentPending: consentPending, closedThisLaunch: closedThisLaunch
        )
    }

    func testShowsAfterOnboardingUntilDismissed() {
        XCTAssertTrue(autoShow())
        XCTAssertFalse(autoShow(dismissed: true))
        XCTAssertFalse(autoShow(needsOnboarding: true), "onboarding comes first")
    }

    func testWaitsForWhatsNewAndConsent() {
        XCTAssertFalse(autoShow(whatsNewSettled: false))
        XCTAssertFalse(autoShow(consentPending: true))
    }

    func testWaitsForAnotherPromptOnScreen() {
        XCTAssertFalse(WelcomeTourPresenter.shouldAutoShow(
            dismissed: false, needsOnboarding: false, whatsNewSettled: true, consentPending: false,
            closedThisLaunch: false, otherPromptShown: true
        ))
    }

    func testClosedThisLaunchHidesUntilNextLaunch() {
        XCTAssertFalse(autoShow(closedThisLaunch: true))
    }

    func testDismissedKeyIsTheSpecsKey() {
        XCTAssertEqual(WelcomeTourPresenter.dismissedKey, "welcomeTour.dismissed")
    }
}
