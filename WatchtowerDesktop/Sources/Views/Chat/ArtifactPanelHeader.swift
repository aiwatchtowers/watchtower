import ChatUI
import DesignKit
import SwiftUI
import WatchtowerChatText
import WatchtowerCore

/// The top of an artifact: the way back, its name and version, and the panel's own buttons.
struct ArtifactPanelHeader: View {
    @Bindable var model: ArtifactPanelModel
    var expand: ChatInspectorExpandButton?
    var back = ArtifactListPresentation.backTitle(nil)
    var onBack: (() -> Void)?
    @Binding var showComments: Bool
    let onClose: () -> Void

    /// From here on it is one row; a narrower panel has two, so that the title can be read.
    static let wideFrom: CGFloat = 440

    /// With no room for the title and the button's words, the button is its icon.
    var body: some View {
        ViewThatFits(in: .horizontal) {
            ViewThatFits(in: .horizontal) {
                row(namesComments: true)
                row(namesComments: false)
            }
            // The width of the panel decides, not the length of the title.
            .frame(minWidth: Self.wideFrom, idealWidth: Self.wideFrom, maxWidth: .infinity)
            narrow
        }
    }

    func row(namesComments: Bool) -> some View {
        HStack(spacing: Spacing.regular) {
            backButton
            title
            version
            if isEdited {
                Text("edited").font(.caption).foregroundStyle(.secondary).lineLimit(1)
            }
            Spacer()
            commentsToggle(named: namesComments)
            versionPicker
            if let expand { expand }
            closeButton
        }
        .padding(Spacing.cozy)
    }

    /// The title has the first row; under it the version, "edited" as a mark, and what acts on them.
    var narrow: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            HStack(spacing: Spacing.regular) {
                backButton.labelStyle(.iconOnly)
                title
                Spacer(minLength: 0)
                if let expand { expand }
                closeButton
            }
            HStack(spacing: Spacing.compact) {
                version
                if isEdited {
                    Image(systemName: "pencil")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .help("Edited by you")
                        .accessibilityLabel("Edited by you")
                }
                Spacer(minLength: 0)
                commentsToggle(named: false)
                versionPicker
            }
        }
        .padding(Spacing.cozy)
    }

    // MARK: - Its parts

    @ViewBuilder private var backButton: some View {
        if let onBack {
            Button(action: onBack) { Label(back, systemImage: "chevron.left") }
                .buttonStyle(.kitQuiet)
                .controlSize(.small)
                .fixedSize()
                .help("All artifacts of this chat")
                .accessibilityIdentifier("chat.artifactPanel.back")
        }
    }

    @ViewBuilder private var title: some View {
        Image(systemName: ArtifactViewer.icon(for: model.displayed?.kind ?? "document"))
        Text(model.displayed?.title ?? model.key)
            .font(.headline)
            .lineLimit(1)
    }

    @ViewBuilder private var version: some View {
        if let label = model.versionLabel {
            Text(label)
                .font(.caption)
                .foregroundStyle(.secondary)
                .monospacedDigit()
                .lineLimit(1)
                .accessibilityIdentifier("chat.artifactPanel.version")
        }
    }

    private var isEdited: Bool { model.selectedArtifact?.edited == true && model.liveDraft == nil }

    @ViewBuilder
    private func commentsToggle(named: Bool) -> some View {
        if model.canComment && !isHTML {
            Toggle(isOn: $showComments) {
                if named {
                    Label(commentsLabel, systemImage: "sidebar.right")
                } else {
                    Image(systemName: "sidebar.right")
                }
            }
            .fixedSize()
            .toggleStyle(.button)
            .buttonStyle(.borderless)
            .disabled(model.comments.comments.isEmpty)
            .help(commentsHelp(named: named))
            .accessibilityLabel(commentsLabel)
        }
    }

    @ViewBuilder private var versionPicker: some View {
        if model.versions.count > 1 {
            Picker("Version", selection: Binding(get: { model.selectedVersion }, set: { model.choose($0) })) {
                Text("Latest").tag(Int?.none)
                ForEach(model.versions) { version in
                    Text("v\(version.version)").tag(Optional(version.version))
                }
            }
            .labelsHidden()
            .frame(width: 100)
        }
    }

    private var closeButton: some View {
        Button(action: onClose) { Image(systemName: "xmark") }
            .buttonStyle(.borderless)
            .help("Close (Esc)")
            .accessibilityLabel("Close")
    }

    /// An html artifact renders as a page: no passage comments on it.
    private var isHTML: Bool { model.displayed?.kind == "html" }

    /// The threads the list shows outside its Outdated/Resolved groups.
    private var commentCount: Int {
        model.comments.unsent.count + model.comments.sent.count
    }

    private var commentsLabel: String {
        commentCount == 0 ? "Comments" : "Comments (\(commentCount))"
    }

    /// The icon alone says in its tooltip what the button's words would.
    private func commentsHelp(named: Bool) -> String {
        let action = showComments ? "Hide the comments" : "Show the comments"
        let help = model.comments.comments.isEmpty ? "Select a passage to comment on it" : action
        return named ? help : "\(commentsLabel). \(help)"
    }
}
