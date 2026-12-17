import ChatWire
import SwiftUI
import WatchtowerChatText
import WatchtowerDesign

/// An artifact block of the answer (the client-derived `artifact` part, D14): a card that opens the viewer. CHAT-05:
/// the card and the viewer only show, open and copy — nothing here sends. While the block is being written the card
/// says how far it has got; it opens then only in a host whose viewer follows the draft (`followsLiveArtifacts`, the
/// Mac main chat's panel), since every other viewer is a snapshot.
struct ArtifactPartView: View {
    let draft: ArtifactDraft
    /// The reply's live text stopped at the feed's cap while this block was being written.
    var liveTextCut = false
    let context: ChatPartContext

    private var stored: ChatFeed.Artifact? { context.artifacts.first { $0.key == draft.key } }
    private var isWriting: Bool { !draft.isComplete }

    var body: some View {
        Button { context.actions.openArtifact(ChatArtifactContent(draft: draft, stored: stored)) } label: {
            HStack(spacing: Spacing.cozy) {
                Image(systemName: Self.icon(for: draft.kind))
                    .font(.title3)
                    .frame(width: IconSize.tile)
                VStack(alignment: .leading, spacing: Spacing.tight) {
                    Text(isWriting ? "Writing \(draft.title)…" : draft.title)
                        .font(.callout.weight(.medium))
                        .lineLimit(1)
                    Text(subtitle).font(.caption).foregroundStyle(.secondary)
                    if isWriting && liveTextCut {
                        Text(ArtifactWritingProgress.feedCutNotice).font(.caption).foregroundStyle(.secondary)
                    }
                }
                Spacer(minLength: Spacing.regular)
                if isWriting {
                    ProgressView().controlSize(.small)
                } else {
                    Image(systemName: "chevron.right").foregroundStyle(.secondary)
                }
            }
            .padding(Spacing.cozy)
            .frame(maxWidth: PaneWidth.narrowPage, alignment: .leading)
            .background(Fill.card, in: RoundedRectangle(cornerRadius: Radius.container))
            .contentShape(RoundedRectangle(cornerRadius: Radius.container))
        }
        .buttonStyle(.plain)
        .disabled(!Self.opensWhile(writing: isWriting, followsLive: context.actions.followsLiveArtifacts))
        .help("Open \(draft.title)")
        .accessibilityIdentifier("chat.artifact.\(draft.key)")
    }

    private var subtitle: String {
        Self.subtitle(draft: draft, storedVersion: stored?.version, liveTextCut: liveTextCut)
    }

    /// "HTML page · v3" once written; while writing, its size so far: "HTML page · 34 KB so far", or over a stored
    /// version "HTML page · writing v4 · 34 KB" ("34 KB+", a floor, once the live text stopped at the cap).
    static func subtitle(draft: ArtifactDraft, storedVersion: Int?, liveTextCut: Bool) -> String {
        let label = kindLabel(draft.kind)
        guard !draft.isComplete else {
            return storedVersion.map { "\(label) · v\($0)" } ?? label
        }
        let size = ArtifactWritingProgress(content: draft.content, isCut: liveTextCut).sizeLabel
        guard let storedVersion else { return "\(label) · \(size) so far" }
        return "\(label) · writing v\(storedVersion + 1) · \(size)"
    }

    /// A card opens once its block is whole; while it is written only into a viewer that follows it.
    static func opensWhile(writing: Bool, followsLive: Bool) -> Bool { !writing || followsLive }

    static func icon(for kind: String) -> String {
        switch kind {
        case "table": "tablecells"
        case "email": "envelope"
        case "slack": "number"
        case "event": "calendar"
        case "code": "chevron.left.forwardslash.chevron.right"
        case "html": "play.rectangle"
        default: "doc.richtext"
        }
    }

    static func kindLabel(_ kind: String) -> String {
        switch kind {
        case "table": "Table"
        case "email": "Email draft"
        case "slack": "Slack message draft"
        case "event": "Event draft"
        case "code": "Code"
        case "html": "HTML page"
        default: "Document"
        }
    }
}
