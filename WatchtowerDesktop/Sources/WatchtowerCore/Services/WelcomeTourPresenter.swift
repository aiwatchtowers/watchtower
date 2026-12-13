import Foundation

/// When the welcome tour opens on its own (spec 2026-12-10 "When it shows"):
/// after onboarding, at every launch until the owner picks Don't show again,
/// never over another launch prompt. Help → Welcome to Watchtower opens it
/// whatever this says.
package struct WelcomeTourPresenter {
    /// The one app-wide flag Don't show again sets; no Go side.
    package static let dismissedKey = "welcomeTour.dismissed"

    /// `whatsNewSettled`: the What's New pass returned and its window is not
    /// open. `consentPending`: the background AI consent sheet is open or
    /// still due. `closedThisLaunch`: the tour was closed earlier this
    /// launch (kept in memory only, so the next launch shows it again).
    /// `otherPromptShown`: another prompt over the main window is up or due
    /// (the calendar reconnect popup).
    package static func shouldAutoShow(
        dismissed: Bool,
        needsOnboarding: Bool,
        whatsNewSettled: Bool,
        consentPending: Bool,
        closedThisLaunch: Bool,
        otherPromptShown: Bool = false
    ) -> Bool {
        !dismissed && !needsOnboarding && whatsNewSettled && !consentPending && !closedThisLaunch && !otherPromptShown
    }
}
