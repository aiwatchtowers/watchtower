import SwiftUI
import WatchtowerCore

/// The top of a session's pane while an agent's message may still sit typed
/// in its prompt (spec 2026-11-18 §6.6, D40): the notice, Show in Terminal,
/// and — only with a session host that cannot tell the prompt was cleared
/// (no `prompt_state`) — a quiet Dismiss, which goes through the CLI.
struct SessionPromptNotice: View {
    let vm: WorkbenchesViewModel
    let projectID: Int64
    let sessionID: Int64

    var body: some View {
        if let status = vm.sessionStatuses[sessionID], status.messageInPrompt {
            SessionPromptNoticeBar(
                eventsLost: status.eventsLost,
                toolOpen: status.toolCallOpen,
                offersDismiss: vm.promptNoticeOffersDismiss,
                showInTerminal: { Task { await vm.showTerminal(sessionID: sessionID, projectID: projectID) } },
                dismiss: { Task { await vm.dismissPromptMessages(sessionID: sessionID, projectID: projectID) } }
            )
        }
    }
}

/// The notice bar itself (`SessionPromptNotice`), on the warning tone.
struct SessionPromptNoticeBar: View {
    var eventsLost = false
    var toolOpen = false
    let offersDismiss: Bool
    let showInTerminal: () -> Void
    let dismiss: () -> Void

    var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: Spacing.compact) {
                Image(systemName: "exclamationmark.triangle.fill")
                    .foregroundStyle(Tone.warning)
                    .accessibilityHidden(true)
                Text(SessionNestingPresentation.promptNotice(eventsLost: eventsLost, toolOpen: toolOpen))
                    .fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: Spacing.small)
                Button(SessionNestingPresentation.showInTerminal, action: showInTerminal)
                    .buttonStyle(.kitSecondary)
                    .fixedSize()
                if offersDismiss {
                    Button(SessionNestingPresentation.dismiss, action: dismiss)
                        .buttonStyle(.kitQuiet)
                        .fixedSize()
                }
            }
            .font(.callout)
            .padding(.horizontal, Spacing.medium)
            .padding(.vertical, Spacing.regular)
            .background(Tone.warning.opacity(ChipTint.fillOpacity))
            .accessibilityElement(children: .contain)
            Divider()
        }
    }
}

/// A sub-session's way back on its strip (§6.5): `↖ from “<parent title>”`,
/// a click opens the parent. Nothing for a top-level session or one whose
/// parent is gone.
struct SessionFromParentLink: View {
    let vm: WorkbenchesViewModel
    let projectID: Int64
    let sessionID: Int64

    var body: some View {
        if let parent = vm.parentSession(of: sessionID, projectID: projectID) {
            SessionFromParentButton(parentTitle: parent.title) { Task { await vm.showSession(id: parent.id) } }
        }
    }
}

/// `↖ from “<parent title>”` as a quiet link-coloured button.
struct SessionFromParentButton: View {
    let parentTitle: String
    let action: () -> Void

    private var words: String { SessionNestingPresentation.fromParent(title: parentTitle) }

    var body: some View {
        Button(action: action) {
            // Cut as far as its arrow, never to an empty button.
            Text(words)
                .lineLimit(1).truncationMode(.middle).frame(minWidth: Spacing.regular, alignment: .leading)
        }
        .buttonStyle(KitQuietButtonStyle(truncates: true))
        .help("\(words)\nOpen the session that started this one")
    }
}
