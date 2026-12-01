import ChatUI
import SwiftUI
import WatchtowerCore

/// Whether the Tune chat's tools are on for the panel: off is shown only once
/// the catalog has been read (or its read failed) — before the first read the
/// controller cannot know yet and switches when the catalog loads, so the
/// panel does not present the draft-only state as final.
enum InboxTuningToolsState: Equatable {
    case on, off, undecided

    @MainActor static func of(toolsAvailable: Bool, catalog: AIModelCatalog) -> Self {
        if toolsAvailable { return .on }
        return catalog.isLoaded || catalog.unreadReason != nil ? .off : .undecided
    }
}

// MARK: - Title row

/// The Tune panel's title row: the list toggle, the title, the conversation
/// picker over the recent conversations, New and Close.
struct InboxTuningTitleRow<Leading: View>: View {
    let title: String
    /// An untitled conversation's name.
    let newChatTitle: String
    let recent: [ChatConversation]
    let conversationID: Int64
    let onSwitch: (Int64) -> Void
    let onNew: () -> Void
    let onClose: () -> Void
    /// Before the title: the list panel's toggle.
    let leading: Leading

    var body: some View {
        HStack(spacing: Spacing.regular) {
            leading
            Text(title).font(.headline)
            Menu {
                ForEach(recent) { conversation in
                    Button(name(of: conversation)) { onSwitch(conversation.id) }
                }
            } label: {
                MenuLabel(text: currentTitle, systemImage: "bubble.left.and.bubble.right", color: .secondary)
                    .lineLimit(1)
                    .truncationMode(.tail)
            }
            // A button-style menu draws the chip as built (capsule and
            // chevron); a borderless one keeps only its text and icon.
            .menuStyle(.button)
            .buttonStyle(.plain)
            .menuIndicator(.hidden)
            // A long title truncates; New and Close keep their room.
            .fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: Spacing.regular)
            Button(InboxTuningTexts.newButton, action: onNew)
                .buttonStyle(.kitQuiet)
                .fixedSize()
            Button(action: onClose) { Image(systemName: "xmark") }
                .buttonStyle(.kitIcon(isOn: false))
                .fixedSize()
                .help(InboxTuningTexts.closeHelp)
                .accessibilityLabel(InboxTuningTexts.closeHelp)
        }
        .controlSize(.small)
        .padding(.horizontal, Spacing.medium)
        .padding(.vertical, Spacing.regular)
    }

    private var currentTitle: String {
        recent.first { $0.id == conversationID }.map(name(of:)) ?? newChatTitle
    }

    private func name(of conversation: ChatConversation) -> String {
        let title = conversation.title.trimmingCharacters(in: .whitespacesAndNewlines)
        return title.isEmpty ? newChatTitle : title
    }
}

// MARK: - Empty state

/// A new conversation: the figures line and the starters.
struct InboxTuningEmptyState: View {
    /// The figures line's text; nil draws none.
    let figures: String?
    let starters: [ChatStarterPrompt]
    let onStarter: (ChatStarterPrompt) -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            if let figures {
                Text(figures)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .monospacedDigit()
            }
            if !starters.isEmpty {
                VStack(alignment: .leading, spacing: Spacing.compact) {
                    ForEach(starters) { starter in
                        Button { onStarter(starter) } label: { starterLabel(starter) }
                            .buttonStyle(.plain)
                    }
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func starterLabel(_ starter: ChatStarterPrompt) -> some View {
        HStack(spacing: Spacing.regular) {
            Image(systemName: "text.bubble").foregroundStyle(.secondary)
            Text(starter.title).multilineTextAlignment(.leading)
            Spacer(minLength: 0)
        }
        .font(.callout)
        .padding(.horizontal, Spacing.cozy)
        .padding(.vertical, Spacing.regular)
        .background(Fill.rest, in: RoundedRectangle(cornerRadius: Radius.row))
        .contentShape(RoundedRectangle(cornerRadius: Radius.row))
    }
}

// MARK: - No tools

/// The provider runs no tools (ollama): the chat can talk but not read the
/// Inbox or propose; Open Settings goes to Settings → System → AI.
struct InboxTuningNoToolsCard: View {
    let headline: String
    let onOpenSettings: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Label(headline, systemImage: "wrench.and.screwdriver")
                .font(.callout)
                .fixedSize(horizontal: false, vertical: true)
            Text(InboxTuningTexts.noToolsDetail)
                .font(.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            Button(InboxTuningTexts.openSettings, action: onOpenSettings)
                .buttonStyle(.kitSecondary)
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }
}
