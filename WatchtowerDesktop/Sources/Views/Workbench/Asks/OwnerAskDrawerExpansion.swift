import SwiftUI
import WatchtowerCore

/// Whether the drawer beside a session covers it, and the Expand button that says so. An
/// ask has one state for the page, as ever; a browser panel has its own (#3215), so that
/// one session's does not cover the other's.
@MainActor
struct OwnerAskDrawerExpansion {
    let asks: OwnerAsksViewModel
    /// The browser panel of the session here, open or not.
    var browser: BrowserPanelModel?
    /// The drawer has an ask or a closed list.
    var hasAsk = true

    var isExpanded: Bool {
        hasAsk && asks.drawerExpanded || browser?.isOpen == true && browser?.isExpanded == true
    }

    /// Both tabs of one drawer go together.
    func toggle() {
        let expanded = !isExpanded
        if hasAsk { asks.drawerExpanded = expanded }
        browser?.setExpanded(expanded)
    }
}

extension EnvironmentValues {
    /// The drawer's, when a browser shares it; nil: an ask alone.
    @Entry var askDrawerExpansion: OwnerAskDrawerExpansion?
}
