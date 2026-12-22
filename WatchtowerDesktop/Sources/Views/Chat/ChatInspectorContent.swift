import DesignKit
import SwiftUI
import WatchtowerCore

/// The chat's right panel: the Artifacts (the list, or one of them), Sources and Browser tabs (`ChatInspectorPolicy`).
struct ChatInspectorContent: View {
    @Bindable var chatVM: ChatViewModel

    var body: some View {
        VStack(spacing: 0) {
            KitSegmentedPicker(title: "Panel", selection: modeBinding, segments: chatVM.inspectorModes.map {
                KitSegment(value: $0, title: Self.title($0))
            })
            .padding(.horizontal, Spacing.cozy)
            .padding(.top, Spacing.regular)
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
                    back: ArtifactListPresentation.backTitle(chatVM.artifactList.count),
                    onBack: { chatVM.showArtifactsList() },
                    onSendComments: { Task { await chatVM.sendArtifactComments() } },
                    onClose: { chatVM.closeInspector() }
                )
            } else {
                VStack(spacing: 0) {
                    collapseBar
                    ArtifactListView(list: chatVM.artifactList, keptEdit: chatVM.keptEditLine, open: { chatVM.openArtifact(key: $0) },
                                     retry: { chatVM.readArtifactList() })
                }
            }
        case .sources:
            if let selection = chatVM.sourcesPanel {
                ChatSourcesPanelView(selection: selection, expand: expandButton) { chatVM.closeInspector() }
                    .id(selection.messageID)
            } else {
                VStack(spacing: 0) {
                    collapseBar
                    InspectorEmptyState(icon: "quote.bubble", title: "No sources chosen",
                                        detail: "Click the sources under an answer. They will be listed here.")
                }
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
        case .artifacts: "Artifacts"
        case .sources: "Sources"
        case .browser: "Browser"
        }
    }

    /// The way back to the conversation where a tab without a header of its own covers it.
    @ViewBuilder private var collapseBar: some View {
        if chatVM.isInspectorExpanded {
            HStack {
                Spacer()
                expandButton
            }
            .padding(.horizontal, Spacing.cozy)
            .padding(.top, Spacing.regular)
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

/// The panel in place of the conversation (#786). The thread view that shows the chat's errors is gone, so they come along:
/// a failed save of an artifact's edit among them.
struct ChatExpandedInspector: View {
    let chatVM: ChatViewModel

    var body: some View {
        VStack(spacing: 0) {
            ChatErrorStrip(chatVM: chatVM)
                .padding(Spacing.cozy)
            ChatInspectorContent(chatVM: chatVM)
        }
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
