import AppKit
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
        /// The feature-suggestion offer is waiting (the tour would pull it
        /// away: it shows only while no tour is up).
        let featureSuggestionDue: Bool
    }

    var welcomeTourAutoShowInputs: WelcomeTourAutoShowInputs {
        WelcomeTourAutoShowInputs(
            needsOnboarding: needsOnboarding,
            whatsNewSettled: updateService.isWhatsNewSettled && updateService.installedRelease == nil,
            consentPending: isBackgroundAIConsentPresented || upgradeSheetDue()
                || backgroundAIConsentSheet.showsConfigError || backgroundAIConsentSheet.showsCatalogRetry,
            calendarReconnectDue: calendarViewModel?.reconnectDue == true,
            featureSuggestionDue: !featureSuggestion.isEmpty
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
    /// popup, the feature-suggestion offer, any sheet or alert on the main
    /// window): the tour never covers a prompt on screen or pulls one away.
    /// The attached sheet is read when asked, not observed: the menu item
    /// may stay on under one, and then does nothing.
    var canOpenWelcomeTour: Bool {
        !isBackgroundAIConsentPresented && !backgroundAIConsentSheet.showsConfigError
            && !backgroundAIConsentSheet.showsCatalogRetry && updateService.installedRelease == nil
            && calendarViewModel?.reconnectDue != true && featureSuggestion.isEmpty
            && !mainWindowHasSheet()
    }

    /// Whether a sheet or alert is attached to the main window: one from
    /// inside the main screen would sit over the tour with its presenter
    /// disabled. A seam for tests.
    var mainWindowHasSheet: @MainActor () -> Bool {
        get { welcomeTour.mainWindowHasSheet }
        set { welcomeTour.mainWindowHasSheet = newValue }
    }

    /// Opens the tour when the rule says so; called on reaching the main
    /// screen, whenever an input changes and when a sheet closes (an
    /// attached sheet is not an observed input).
    func evaluateWelcomeTourAutoShow() {
        guard !isWelcomeTourShown else { return }
        let inputs = welcomeTourAutoShowInputs
        guard WelcomeTourPresenter.shouldAutoShow(
            dismissed: welcomeTourDefaults.bool(forKey: WelcomeTourPresenter.dismissedKey),
            needsOnboarding: inputs.needsOnboarding,
            whatsNewSettled: inputs.whatsNewSettled,
            consentPending: inputs.consentPending,
            closedThisLaunch: welcomeTour.closedThisLaunch,
            otherPromptShown: inputs.calendarReconnectDue || inputs.featureSuggestionDue || mainWindowHasSheet()
        ) else { return }
        setWelcomeTourShown(true)
    }

    /// Help → Welcome to Watchtower: whatever the Don't show again flag.
    func openWelcomeTour() {
        guard canOpenWelcomeTour else { return }
        chatPanel = nil
        bringMainWindowForward()
        setWelcomeTourShown(true)
    }

    /// Esc, Start using Watchtower: closed for this launch;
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

    /// The page's **Open** for module `id`: opens its screen through
    /// `openModuleFromTour` when the module has one and it shows now; an
    /// unknown id, a module with no screen or a hidden one leaves the tour up.
    func openTourModule(_ id: String, in modules: [WelcomeTourModule]) {
        guard let opens = modules.first(where: { $0.id == id })?.opens,
              tourScreenIDs.contains(opens) else { return }
        openModuleFromTour(id, opens: opens)
    }

    /// The screens **Open** may lead to: the ones `openNavLink` takes, without
    /// the tabs of removed modules.
    private var tourScreenIDs: Set<String> {
        visibleHelpScreenIDs.subtracting(moduleTabs.modes.filter { $0.value == .hidden }.keys.map(\.rawValue))
    }

    /// The tour's dimmed modules (`WT_DATA.hidden`): every module whose
    /// screen is hidden now, with why. A module with no screen of its own
    /// (`opens` nil) is never listed. `ManagedPolicy` has no feature key, so
    /// no feature is turned off by the organization yet: the policy set is
    /// empty and the reasons are Remove, Settings or a missing connection.
    func welcomeTourHiddenModules(_ modules: [WelcomeTourModule]) -> [WelcomeTourHiddenModule] {
        let visible = tourScreenIDs
        let tabs = moduleTabs
        let disabled = featureVisibility.disabledFeatureIDs
        let connected = featureVisibility.connectedSources
        return modules.compactMap { module in
            guard let opens = module.opens, !visible.contains(opens) else { return nil }
            // An Inbox nav host (Briefings, Tracks…) hides with the Inbox.
            let destination = SidebarDestination(rawValue: opens)
                ?? (InboxRoute.aliasHosts.contains(opens) ? .inbox : nil)
            guard let destination else { return nil }
            let reason = tabs.modes[destination] == .hidden ? .removed : SidebarVisibility.hiddenReason(
                requiredFeatures: destination.requiredFeatures,
                requiredSources: destination.requiredSources,
                disabledFeatures: disabled,
                policyDisabledFeatures: [],
                connected: connected
            )
            return reason.map { WelcomeTourHiddenModule(id: module.id, reason: $0.text) }
        }
    }

    /// What's New holds while the tour is up (it comes up once it closes).
    private func setWelcomeTourShown(_ shown: Bool) {
        if shown { closeScreenHelp() }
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
    var mainWindowHasSheet: @MainActor () -> Bool = {
        NSApp?.windows.contains { TrayAppDelegate.isMainWindow($0) && $0.attachedSheet != nil } ?? false
    }
}
