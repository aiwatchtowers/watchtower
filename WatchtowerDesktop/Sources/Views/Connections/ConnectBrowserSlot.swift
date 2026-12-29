import SwiftUI
import WatchtowerCore

/// Where the browser of the open assistant's run shows (#3904): in place of
/// what is beside the assistant, the Connections list or the onboarding
/// step, for as long as its panel is open.
struct ConnectBrowserSlot<Content: View>: View {
    @Environment(AppState.self) private var appState
    /// Onboarding has the assistant beside its Connect step only.
    var isOffered = true
    @ViewBuilder let content: () -> Content

    var body: some View {
        if isOffered, let panel = appState.connectBrowserPanel, panel.isOpen,
           let session = appState.connectAssistantPanelSession {
            BrowserPanelView(
                model: panel, title: session.presentation.title, agentName: session.harness.name, showsStop: false,
                closeHelp: panel.isRetired ? "Close the browser" : "Back to Connections",
                onClose: panel.dismiss
            ) { EmptyView() }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
        } else {
            content()
        }
    }
}
