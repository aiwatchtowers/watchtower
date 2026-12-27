import ChatWire
import SwiftUI
import WatchtowerChatText
import WatchtowerDesign

/// The owner's own message in its bubble: the words, the files, and the stored text's skill and REFERENCED lines (the
/// engine composes them) as chips. The row draws it, and the open menu draws its copy.
struct ChatOwnerMessageBubble: View {
    let message: ChatFeed.Message
    let parts: [ChatPart]
    let context: ChatPartContext
    let header: AnyView?
    @Environment(\.chatUIStyle) private var style

    var body: some View {
        let owner = ChatOwnerText.displayParts(message.text)
        let shown = (owner.body.isEmpty ? [] : [ChatMessageParts.textPart(owner.body, cut: false)])
            + parts.filter { $0.kind != ChatPartKind.text }
        let content = VStack(alignment: header == nil ? .trailing : .leading, spacing: Spacing.small) {
            if let header {
                header
            }
            ForEach(Array(shown.enumerated()), id: \.offset) { _, part in
                ChatPartRegistry.view(for: part, context: context)
            }
            if owner.skill != nil || !owner.references.isEmpty {
                HStack(spacing: Spacing.compact) {
                    if let skill = owner.skill { style.chip("/\(skill)").chatVoiceOverActions() }
                    ForEach(owner.references, id: \.token) { style.chip("@\($0.label)").chatVoiceOverActions() }
                }
            }
        }
        return style.ownerBubble(AnyView(content))
    }
}
