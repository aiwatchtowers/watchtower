import ChatWire
import SwiftUI
import WatchtowerChatText
import WatchtowerDesign

/// The composer's own send before the feed has its message (spec 2026-12-13-phone-live-feedback §5): the owner's
/// bubble, dimmed as pending, with the send's stage under it. The context carries it only once due
/// (`ChatClient.provisionalDrawDelay`), so a bubble not yet due takes no row.
struct ChatProvisionalBubble: View {
    static let rowID = "provisional"
    /// How faint the pending bubble is.
    static let pendingOpacity = 0.6

    let provisional: ChatFeedProvisional
    let context: ChatPartContext
    @Environment(\.chatUIStyle) private var style

    var body: some View { bubble }

    private var bubble: some View {
        let body = ChatOwnerText.displayParts(provisional.turn.text).body
        return VStack(alignment: .trailing, spacing: style.rowSpacing) {
            style.ownerBubble(AnyView(
                ChatPartRegistry.view(for: ChatMessageParts.textPart(body, cut: false), context: context)
            ))
            .opacity(Self.pendingOpacity)
            Text(provisional.caption)
                .font(.caption)
                .foregroundStyle(.secondary)
        }
        .frame(maxWidth: .infinity, alignment: .trailing)
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("chat.provisional")
    }
}
