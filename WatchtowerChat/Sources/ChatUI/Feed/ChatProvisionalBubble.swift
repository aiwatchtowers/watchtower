import ChatWire
import SwiftUI
import WatchtowerChatText
import WatchtowerDesign

/// An owner message with no row in the feed yet: the composer's own send (spec 2026-12-13-phone-live-feedback §5), or
/// one the host has taken and not started (`ChatFeedWaiting`). The owner's bubble, dimmed as pending, with its stage
/// under it. The context carries an own send only once due (`ChatClient.provisionalDrawDelay`), so a bubble not yet
/// due takes no row.
struct ChatProvisionalBubble: View {
    static let rowID = "provisional"
    /// How faint the pending bubble is.
    static let pendingOpacity = 0.6

    let text: String
    let caption: String
    var line: String?
    var action: ChatFeedWaiting.Action?
    let context: ChatPartContext
    @Environment(\.chatUIStyle) private var style

    var body: some View {
        if let action {
            VStack(alignment: .trailing, spacing: style.rowSpacing) {
                bubble
                HStack(spacing: Spacing.compact) {
                    Text(caption + " ·").accessibilityLabel(caption).foregroundStyle(.secondary)
                    Button(action.title, action: action.run).buttonStyle(.borderless)
                }
                .font(.caption)
                lineView
            }
            .frame(maxWidth: .infinity, alignment: .trailing)
            .accessibilityElement(children: .contain)
        } else {
            VStack(alignment: .trailing, spacing: style.rowSpacing) {
                bubble
                Text(caption)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                lineView
            }
            .frame(maxWidth: .infinity, alignment: .trailing)
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("chat.provisional")
        }
    }

    private var bubble: some View {
        let body = ChatOwnerText.displayParts(text).body
        return style.ownerBubble(AnyView(
            ChatPartRegistry.view(for: ChatMessageParts.textPart(body, cut: false), context: context)
        ))
        .opacity(Self.pendingOpacity)
    }

    @ViewBuilder private var lineView: some View {
        if let line {
            Text(line)
                .font(.caption)
                .foregroundStyle(.secondary)
                .frame(maxWidth: .infinity, alignment: .leading)
        }
    }
}
