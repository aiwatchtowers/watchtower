import SwiftUI
import WatchtowerCore

extension AppState {
    /// Goes Home when the open tab is not in the menu: its feature was turned
    /// off, its source is gone, its module was removed, or a link led to it.
    func leaveHiddenTab() {
        if let fallback = SidebarDestination.fallbackDestination(
            current: selectedDestination,
            disabled: featureVisibility.disabledFeatureIDs,
            connected: featureVisibility.connectedSources,
            modules: moduleTabs
        ) {
            selectedDestination = fallback
        }
    }
}

/// Runs `leaveHiddenTab` at appear (a selection made while the window was
/// closed), on every change of what the menu shows and on every selection:
/// deep links, the Inbox and Catch-Up cards write it directly.
struct HiddenTabFallback: ViewModifier {
    let appState: AppState

    func body(content: Content) -> some View {
        content
            .onAppear { appState.leaveHiddenTab() }
            .onChange(of: appState.featureVisibility.disabledFeatureIDs) { _, _ in appState.leaveHiddenTab() }
            .onChange(of: appState.featureVisibility.connectedSources) { _, _ in appState.leaveHiddenTab() }
            .onChange(of: appState.moduleTabs) { _, _ in appState.leaveHiddenTab() }
            .onChange(of: appState.selectedDestination) { _, _ in appState.leaveHiddenTab() }
    }
}
