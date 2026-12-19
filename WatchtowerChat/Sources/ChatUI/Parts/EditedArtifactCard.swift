import ChatWire
import SwiftUI
import WatchtowerDesign

/// An artifact this answer changed in passages (`artifact_edit`), under the answer's text: what changed and **Open**,
/// which does what the artifact's own card does in this host. CHAT-05: it only shows and opens.
struct EditedArtifactCard: View {
    static let openLabel = "Open"

    let artifact: ChatFeed.EditedArtifact
    /// The answer ended before its end (`ChatMessageRow.isStopped`).
    let stopped: Bool
    let context: ChatPartContext
    @Environment(\.chatUIStyle) private var style

    var body: some View {
        ArtifactCardLayout(icon: ArtifactPartView.icon(for: artifact.kind), title: artifact.title,
                           subtitle: Self.subtitle(artifact, stopped: stopped)) {
            style.secondaryButton(Self.openLabel, action: open)
                .help("Open \(artifact.title)")
                .accessibilityLabel("Open \(artifact.title)")
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("chat.editedArtifact.\(artifact.key)")
    }

    /// "Updated · v4 · 2 passages changed"; of a stopped answer "Updated · v4 · answer stopped".
    static func subtitle(_ a: ChatFeed.EditedArtifact, stopped: Bool) -> String {
        let updated = "Updated · v\(a.version)"
        if stopped { return "\(updated) · answer stopped" }
        guard a.passages > 0 else { return updated }
        return "\(updated) · \(a.passages) \(a.passages == 1 ? "passage" : "passages") changed"
    }

    func open() {
        context.actions.openArtifact(Self.content(artifact, stored: context.artifacts.first { $0.key == artifact.key }))
    }

    /// The version this answer made. The feed carries only the latest version's text, so any other version goes without
    /// one and marked cut: a newer text is never shown under this version's number.
    static func content(_ artifact: ChatFeed.EditedArtifact, stored: ChatFeed.Artifact?) -> ChatArtifactContent {
        let same = stored.flatMap { $0.version == artifact.version ? $0 : nil }
        return ChatArtifactContent(
            key: artifact.key, kind: artifact.kind, title: artifact.title, version: artifact.version,
            content: same?.content ?? "", contentCut: same.map { $0.contentCut || $0.content == nil } ?? true
        )
    }
}

/// The frame of an artifact's card in the feed, shared by the written one and the changed one: the kind's icon, the
/// title over its line, and what stands at the end.
struct ArtifactCardLayout<Trailing: View>: View {
    let icon: String
    let title: String
    let subtitle: String
    var note: String?
    @ViewBuilder let trailing: Trailing

    var body: some View {
        HStack(spacing: Spacing.cozy) {
            Image(systemName: icon)
                .font(.title3)
                .frame(width: IconSize.tile)
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(title)
                    .font(.callout.weight(.medium))
                    .lineLimit(1)
                Text(subtitle).font(.caption).foregroundStyle(.secondary)
                if let note {
                    Text(note).font(.caption).foregroundStyle(.secondary)
                }
            }
            Spacer(minLength: Spacing.regular)
            trailing
        }
        .padding(Spacing.cozy)
        .frame(maxWidth: PaneWidth.narrowPage, alignment: .leading)
        .background(Fill.card, in: RoundedRectangle(cornerRadius: Radius.container))
        .contentShape(RoundedRectangle(cornerRadius: Radius.container))
    }
}
