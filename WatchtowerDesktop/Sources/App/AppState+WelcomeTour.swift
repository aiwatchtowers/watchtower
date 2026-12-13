import Foundation
import WatchtowerCore

/// The welcome tour (spec 2026-12-10 "When it shows"): an overlay over the
/// main screen that opens on its own after onboarding until Don't show again,
/// or from Help → Welcome to Watchtower. It and the other launch prompts take
/// turns: auto-show waits for What's New and the background AI consent, and
/// those wait while the tour is up. Auto-show only looks when neither is
/// pending, and a prompt already on screen is never covered, so the two
/// waits cannot hold each other.
extension AppState {
    /// Up on screen; set only through `showWelcomeTour` and `closeWelcomeTour`.
    var isWelcomeTourShown: Bool { welcomeTour.isShown }

    /// The suite the Don't show again flag lives in; tests pass their own.
    var welcomeTourDefaults: UserDefaults {
        get { welcomeTour.defaults }
        set { welcomeTour.defaults = newValue }
    }

    /// What re-runs `evaluateWelcomeTourAutoShow()` when it changes (the main
    /// screen watches it).
    struct WelcomeTourAutoShowInputs: Equatable {
        let needsOnboarding: Bool
        let whatsNewSettled: Bool
        let consentPending: Bool
        /// The calendar reconnect popup is up or due.
        let calendarReconnectDue: Bool
    }

    var welcomeTourAutoShowInputs: WelcomeTourAutoShowInputs {
        WelcomeTourAutoShowInputs(
            needsOnboarding: needsOnboarding,
            whatsNewSettled: updateService.isWhatsNewSettled && updateService.installedRelease == nil,
            consentPending: isBackgroundAIConsentPresented || upgradeSheetDue()
                || backgroundAIConsentSheet.showsConfigError || backgroundAIConsentSheet.showsCatalogRetry,
            calendarReconnectDue: calendarViewModel?.reconnectDue == true
        )
    }

    /// The calendar reconnect popup: due, and never over the welcome tour
    /// (it comes up once the tour closes).
    var showsCalendarReconnect: Bool { calendarViewModel?.reconnectDue == true && !isWelcomeTourShown }

    /// Menu commands that act on the main window are off while the tour
    /// covers it (Welcome to Watchtower, Quit, Settings and Quick Capture stay on).
    var mainCommandsEnabled: Bool { !isWelcomeTourShown }

    /// Help → Welcome to Watchtower is off while another prompt is up (the
    /// consent sheet or its alerts, What's New, the calendar reconnect
    /// popup): the tour never covers a prompt on screen.
    var canOpenWelcomeTour: Bool {
        !isBackgroundAIConsentPresented && !backgroundAIConsentSheet.showsConfigError
            && !backgroundAIConsentSheet.showsCatalogRetry && updateService.installedRelease == nil
            && calendarViewModel?.reconnectDue != true
    }

    /// Opens the tour when the rule says so; called on reaching the main
    /// screen and whenever an input changes.
    func evaluateWelcomeTourAutoShow() {
        guard !isWelcomeTourShown else { return }
        let inputs = welcomeTourAutoShowInputs
        guard WelcomeTourPresenter.shouldAutoShow(
            dismissed: welcomeTourDefaults.bool(forKey: WelcomeTourPresenter.dismissedKey),
            needsOnboarding: inputs.needsOnboarding,
            whatsNewSettled: inputs.whatsNewSettled,
            consentPending: inputs.consentPending,
            closedThisLaunch: welcomeTour.closedThisLaunch,
            otherPromptShown: inputs.calendarReconnectDue
        ) else { return }
        setWelcomeTourShown(true)
    }

    /// Help → Welcome to Watchtower: whatever the Don't show again flag.
    func openWelcomeTour() {
        guard canOpenWelcomeTour else { return }
        isHelpChatShown = false
        bringMainWindowForward()
        setWelcomeTourShown(true)
    }

    /// Close, Esc, Start using Watchtower: closed for this launch;
    /// `dontShowAgain` also stops auto-show on later launches. The prompts
    /// that waited for the tour come up now.
    func closeWelcomeTour(dontShowAgain: Bool) {
        if dontShowAgain { welcomeTourDefaults.set(true, forKey: WelcomeTourPresenter.dismissedKey) }
        welcomeTour.closedThisLaunch = true
        guard isWelcomeTourShown else { return }
        setWelcomeTourShown(false)
        syncBackgroundAIConsentSheet()
        if let version = updateService.heldWhatsNewVersion {
            Task { [updateService] in await updateService.showWhatsNewIfUpdated(currentVersion: version) }
        }
    }

    /// A module card's Open: closes the tour for this launch first (screen
    /// links wait while it is up), then opens the module's screen. `id` is
    /// the tour's module id; `opens` the `watchtower-nav://` host.
    func openModuleFromTour(_ id: String, opens: String) {
        closeWelcomeTour(dontShowAgain: false)
        guard let url = URL(string: "watchtower-nav://\(opens)") else { return }
        openNavLink(url)
    }

    /// What's New holds while the tour is up (it comes up once it closes).
    private func setWelcomeTourShown(_ shown: Bool) {
        welcomeTour.isShown = shown
        updateService.holdsWhatsNew = shown
    }
}

/// The welcome tour's state on `AppState`.
struct WelcomeTourState {
    var isShown = false
    /// Closed this launch: auto-show waits for the next launch. In memory
    /// only, never in defaults.
    var closedThisLaunch = false
    var defaults: UserDefaults = .standard
}
