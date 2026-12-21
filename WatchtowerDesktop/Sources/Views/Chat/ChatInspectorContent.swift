import DesignKit
import SwiftUI
import WatchtowerCore

/// The chat inspector: the artifact panel, the sources panel or the agent
/// browser's, with an Artifact | Sources | Browser switch between the open
/// ones (`ChatInspectorPolicy`).
struct ChatInspectorContent: View {
    @Bindable var chatVM: ChatViewModel

    var body: some View {
        VStack(spacing: 0) {
            let open = chatVM.openInspectorModes
            if open.count > 1 {
                KitSegmentedPicker(title: "Panel", selection: modeBinding, segments: open.map {
                    KitSegment(value: $0, title: Self.title($0))
                })
                .padding(.horizontal, Spacing.cozy)
                .padding(.top, Spacing.regular)
            }
            panel
        }
    }

    @ViewBuilder private var panel: some View {
        switch chatVM.inspectorMode {
        case .artifacts:
            if let panel = chatVM.artifactPanel {
                ArtifactPanelView(
                    model: panel, gmailConnected: chatVM.gmailConnected, slackLinks: chatVM.slackLinks,
                    canSendComments: !chatVM.isBusy,
                    expand: expandButton,
                    onSendComments: { Task { await chatVM.sendArtifactComments() } },
                    onClose: { chatVM.closeArtifactPanel() }
                )
            }
        case .sources:
            if let selection = chatVM.sourcesPanel {
                ChatSourcesPanelView(selection: selection, expand: expandButton) { chatVM.closeSourcesPanel() }
                    .id(selection.messageID)
            }
        case .browser:
            if let panel = chatVM.browserPanel {
                BrowserPanelView(model: panel, title: chatVM.browserTitle, onClose: chatVM.closeBrowserPanel) { expandButton }
                    .id(ObjectIdentifier(panel))
            }
        case nil:
            EmptyView()
        }
    }

    private static func title(_ mode: ChatInspectorMode) -> String {
        switch mode {
        case .artifacts: "Artifact"
        case .sources: "Sources"
        case .browser: "Browser"
        }
    }

    private var expandButton: ChatInspectorExpandButton {
        ChatInspectorExpandButton(isExpanded: chatVM.isInspectorExpanded) { chatVM.toggleInspectorExpanded() }
    }

    private var modeBinding: Binding<ChatInspectorMode> {
        Binding(get: { chatVM.inspectorMode ?? chatVM.preferredInspectorMode },
                set: { chatVM.showInspector($0) })
    }
}

/// The panel header's expand button (#786): the open panel takes the chat's
/// whole width in place of the conversation, or goes back to the column.
struct ChatInspectorExpandButton: View {
    let isExpanded: Bool
    let action: () -> Void

    var body: some View {
        Button(action: action) {
            Image(systemName: isExpanded ? "arrow.down.right.and.arrow.up.left" : "arrow.up.left.and.arrow.down.right")
        }
        .buttonStyle(.borderless)
        .help(isExpanded ? "Show the conversation" : "Expand to the full width")
        .accessibilityLabel(isExpanded ? "Collapse panel" : "Expand panel")
    }
}
