import SwiftUI
import WatchtowerDesign

/// The messages sent while the assistant answers, right above the field (`ChatComposerModel.queued`): a caption, then
/// one compact row each — its text cut to a line, Edit (back into the field) and Remove. The one on its way shows
/// "Sending…" instead of its actions.
public struct QueuedMessagesView: View {
    let messages: [ChatQueuedMessage]
    let caption: String
    let onEdit: (UUID) -> Void
    let onRemove: (UUID) -> Void

    public init(
        messages: [ChatQueuedMessage],
        caption: String,
        onEdit: @escaping (UUID) -> Void,
        onRemove: @escaping (UUID) -> Void
    ) {
        self.messages = messages
        self.caption = caption
        self.onEdit = onEdit
        self.onRemove = onRemove
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            Text(caption)
                .font(.caption)
                .foregroundStyle(.secondary)
            ForEach(messages) { message in
                row(message)
            }
        }
        .padding(.horizontal, ComposerMetrics.quoteInset)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("chat.queued")
    }

    private func row(_ message: ChatQueuedMessage) -> some View {
        HStack(spacing: Spacing.regular) {
            Text(message.preview)
                .font(.callout)
                .lineLimit(1)
                .truncationMode(.tail)
                .frame(maxWidth: .infinity, alignment: .leading)
            if message.isSending {
                Text(ChatComposerModel.queuedSendingCaption)
                    .font(.caption)
                    .foregroundStyle(.secondary)
            } else {
                Button(ChatComposerModel.editQueuedLabel) { onEdit(message.id) }
                    .buttonStyle(.borderless)
                    .font(.caption)
                Button { onRemove(message.id) } label: {
                    Image(systemName: "xmark.circle.fill").foregroundStyle(.secondary)
                }
                .buttonStyle(.borderless)
                .help(ChatComposerModel.removeQueuedLabel)
                .accessibilityLabel(ChatComposerModel.removeQueuedLabel)
            }
        }
        .padding(.horizontal, Spacing.regular)
        .padding(.vertical, Spacing.small)
        .background(Fill.card, in: RoundedRectangle(cornerRadius: Radius.row))
    }
}
