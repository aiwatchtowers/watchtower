import ChatWire
import SwiftUI
import WatchtowerChatText
import WatchtowerDesign

/// The composer's own send before the feed has its message (spec 2026-12-13-phone-live-feedback §5): the owner's
/// bubble, dimmed as pending, with the send's stage under it. It shows once the style's delay has passed since Send
/// (the Mac's 300 ms, so a quick echo never flickers; the phone's at once).
struct ChatProvisionalBubble: View {
    static let rowID = "provisional"
    /// How faint the pending bubble is.
    static let pendingOpacity = 0.6

    let provisional: ChatFeedProvisional
    let context: ChatPartContext
    @Environment(\.chatUIStyle) private var style
    /// The delay passed for this send (its client key).
    @State private var dueKey: String?

    var body: some View {
        let turn = provisional.turn
        let delay = style.provisionalDrawDelay
        ZStack {
            if dueKey == turn.clientKey || ChatProvisionalTurn.isDrawn(turn, now: Date(), delay: delay) {
                bubble
            }
        }
        .task(id: turn.clientKey) {
            let wait = ChatProvisionalTurn.dueDate(turn, delay: delay).timeIntervalSinceNow
            if wait > 0 {
                do { try await Task.sleep(for: .seconds(wait)) } catch { return }
            }
            dueKey = turn.clientKey
        }
    }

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
