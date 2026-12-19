import ChatWire
import SwiftUI
import WatchtowerCore

/// What a waiting chat's card says: the approval's title (else its tool's, never a raw tool id) and how long it
/// waits (nothing from an older engine). An approval answered elsewhere while the pointer was over the panel keeps
/// its card, which then says so.
struct ChatWaitingCardContent: Equatable {
    let title: String
    let line: String
    let age: String?
    let unread: Bool
    let offersOpen: Bool

    init(_ conversation: ChatList.Conversation, answered: Bool, now: Date) {
        title = conversation.title.isEmpty ? ChatSidebarRow.untitled : conversation.title
        unread = conversation.unread
        offersOpen = !answered
        if answered {
            line = conversation.state == .answering ? ChatSidebarRow.answeringLine : conversation.lastLine
            age = nil
        } else {
            let toolTitle = conversation.pendingTool.flatMap { ReactionToolCatalog.info(for: $0)?.title }
            line = [conversation.pendingTitle, toolTitle].compactMap { $0 }.first { !$0.isEmpty }
                ?? ChatSidebarRow.waitingLine
            age = conversation.pendingAt.map { TimeFormatting.shortAge(from: $0, now: now) }
        }
    }
}

/// A chat in "Waiting for you": the title with the wait's age, what waits, and Open. The answer is given in the
/// chat, on the approval's own card; nothing here approves or rejects. The height is the same once it is answered,
/// so the rows under the pointer stay put.
struct ChatWaitingCard: View {
    static let openLabel = "Open"
    static let answeredLabel = "Answered"

    let content: ChatWaitingCardContent
    let isSelected: Bool
    let open: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
                    Text(content.title)
                        .fontWeight(content.unread ? .semibold : .regular)
                        .lineLimit(1)
                        .truncationMode(.tail)
                    Spacer(minLength: 0)
                    if let age = content.age {
                        Text(age).font(.caption2).foregroundStyle(.secondary).lineLimit(1).fixedSize()
                    }
                }
                // A blank keeps the line's height.
                PanelSessionDetails(
                    status: content.line.isEmpty ? " " : content.line, statusSymbol: nil,
                    statusTint: content.offersOpen ? Tone.warning : .secondary, detail: nil
                )
            }
            .accessibilityElement(children: .combine)
            if content.offersOpen {
                Button(Self.openLabel, action: open)
                    .buttonStyle(.kitSecondary)
                    .controlSize(.small)
                    .accessibilityLabel("\(Self.openLabel) \(content.title)")
            } else {
                // The button's height, without a button to press.
                Button(Self.answeredLabel) {}
                    .buttonStyle(.kitSecondary)
                    .controlSize(.small)
                    .hidden()
                    .overlay(alignment: .leading) {
                        Text(Self.answeredLabel).font(.caption).foregroundStyle(.secondary).fixedSize()
                    }
            }
        }
        .padding(Spacing.regular)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card(selected: isSelected)
        .contentShape(Rectangle())
    }
}
