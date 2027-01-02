import SwiftUI
import WatchtowerDesign

/// The messages sent while the assistant answers, right above the field (`ChatComposerModel.queued`, and the Mac's
/// embedded chats): a caption, then one compact row each — its text cut to a line, Edit (back into the field) and
/// Remove. The one on its way shows "Sending…" instead of its actions. Past three rows the list scrolls, so the field under it stays in reach (the ⌘/
/// panel is a fixed 560 points tall).
public struct QueuedMessagesView: View {
    /// One waiting message, whichever queue holds it.
    public struct Row: Identifiable, Equatable {
        public let id: UUID
        public let preview: String
        public let isSending: Bool

        public init(id: UUID, preview: String, isSending: Bool = false) {
            self.id = id
            self.preview = preview
            self.isSending = isSending
        }
    }

    /// The rows that show before the list scrolls, and the list's height then: three rows and a peek of the next.
    static let visibleRows = 3
    static let scrollingHeight: CGFloat = 100

    let messages: [Row]
    let caption: String
    let onEdit: (UUID) -> Void
    let onRemove: (UUID) -> Void

    public init(
        messages: [Row],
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
            if messages.count > Self.visibleRows {
                ScrollView { rows }
                    .frame(maxHeight: Self.scrollingHeight)
            } else {
                rows
            }
        }
        .padding(.horizontal, ComposerMetrics.quoteInset)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("chat.queued")
    }

    private var rows: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            ForEach(messages) { message in
                row(message)
            }
        }
    }

    private func row(_ message: Row) -> some View {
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
