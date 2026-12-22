import ChatUI
import DesignKit
import SwiftUI
import WatchtowerCore

/// The artifacts of the chat on screen, the newest first; a click opens one in the panel.
struct ArtifactListView: View {
    let list: ChatArtifactListModel
    /// Where the owner's edits of artifacts this answer does not have are.
    var keptEdit: String?
    let open: (String) -> Void
    let retry: () -> Void

    var body: some View {
        VStack(spacing: 0) {
            if let keptEdit {
                Label(keptEdit, systemImage: "info.circle")
                    .modifier(PanelBannerStyle())
                    .accessibilityIdentifier("chat.artifactList.keptEdit")
            }
            if let failure = list.failure {
                VStack(alignment: .leading, spacing: Spacing.small) {
                    Text(failure).font(.caption).foregroundStyle(Tone.error)
                    Button("Try Again", action: retry).buttonStyle(.kitSecondary).controlSize(.small)
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(Spacing.cozy)
                .accessibilityIdentifier("chat.artifactList.failure")
            }
            if let rows = list.rows, !rows.isEmpty {
                // The ages move on while the list is open.
                TimelineView(.everyMinute) { context in
                    ScrollView {
                        LazyVStack(spacing: Spacing.tight) {
                            ForEach(rows) { row in
                                Button { open(row.key) } label: { ArtifactListRow(row: row, now: context.date) }
                                    .buttonStyle(.plain)
                            }
                        }
                        .padding(Spacing.cozy)
                    }
                }
            } else if list.rows != nil, list.failure == nil {
                InspectorEmptyState(icon: "doc.on.doc", title: "No artifacts in this chat",
                                    detail: "Ask for a document, a table or a page. It will be listed here.")
            } else if list.failure == nil {
                ProgressView().controlSize(.small).frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                Spacer(minLength: 0)
            }
        }
        .accessibilityIdentifier("chat.artifactList")
    }
}

private struct ArtifactListRow: View {
    let row: ChatArtifactRow
    let now: Date

    var body: some View {
        HStack(spacing: Spacing.cozy) {
            Image(systemName: ArtifactViewer.icon(for: row.kind))
                .font(.system(size: IconSize.header))
                .foregroundStyle(Color.accentColor)
                .frame(width: IconSize.tile, height: IconSize.tile)
                .background(Fill.selected, in: RoundedRectangle(cornerRadius: Radius.control))
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(row.title).fontWeight(.semibold).lineLimit(1)
                Text(ArtifactListPresentation.subtitle(row)).font(.caption).foregroundStyle(.secondary).lineLimit(1)
            }
            Spacer(minLength: Spacing.regular)
            HStack(spacing: Spacing.small) {
                Text("v\(row.version)")
                    .foregroundStyle(ArtifactListPresentation.isNews(row) ? AnyShapeStyle(Color.accentColor) : AnyShapeStyle(.secondary))
                Text("· \(ArtifactListPresentation.age(row, now: now))").foregroundStyle(.secondary)
            }
            .font(.caption)
            .monospacedDigit()
            .fixedSize()
        }
        .kitRow(isSelected: false)
        .accessibilityElement(children: .combine)
    }
}

/// A tab of the right panel with nothing in it.
struct InspectorEmptyState: View {
    let icon: String
    let title: String
    let detail: String

    var body: some View {
        FeatureEmptyState(
            copy: EmptyStateCopy(icon: icon, title: title, landsHere: detail, feature: nil, primaryAction: nil),
            readiness: nil, syncLine: nil, turnOnError: nil, isTurningOn: false, onAction: { _ in }, extra: { EmptyView() }
        )
    }
}

/// The chat header's way to the list: how many artifacts the chat has.
struct ChatArtifactsButton: View {
    let count: Int?
    let isOpen: Bool
    let action: () -> Void

    var body: some View {
        let hasAny = (count ?? 0) > 0
        Button(action: action) {
            Label(ArtifactListPresentation.buttonTitle(count), systemImage: "doc.on.doc")
                .labelStyle(.titleAndIcon)
                .monospacedDigit()
                .foregroundStyle(hasAny ? AnyShapeStyle(Color.accentColor) : AnyShapeStyle(.secondary))
                .padding(.horizontal, Spacing.regular)
                .padding(.vertical, Spacing.small)
                .background(hasAny ? Fill.selected : Fill.card, in: Capsule())
                .contentShape(Capsule())
        }
        .buttonStyle(.plain)
        .fixedSize()
        .help(isOpen ? "Close the panel" : "Show the artifacts of this chat")
        .accessibilityValue(isOpen ? "Open" : "Closed")
        .accessibilityIdentifier("chat.artifactsButton")
    }
}
