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
        if vm.sessionStatuses[sessionID]?.messageInPrompt == true {
            SessionPromptNoticeBar(
                offersDismiss: vm.promptNoticeOffersDismiss,
                showInTerminal: { Task { await vm.showTerminal(sessionID: sessionID, projectID: projectID) } },
                dismiss: { Task { await vm.dismissPromptMessages(sessionID: sessionID, projectID: projectID) } }
            )
        }
    }
}

/// The notice bar itself (`SessionPromptNotice`, and the Workchat's
/// `WorkchatStartNotice` with its own line and button), on the warning tone.
struct SessionPromptNoticeBar: View {
    var message = SessionNestingPresentation.promptNotice
    var showInTerminalTitle = SessionNestingPresentation.showInTerminal
    let offersDismiss: Bool
    let showInTerminal: () -> Void
    let dismiss: () -> Void

    var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: Spacing.compact) {
                Image(systemName: "exclamationmark.triangle.fill")
                    .foregroundStyle(Tone.warning)
                    .accessibilityHidden(true)
                Text(message)
                    .fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: Spacing.small)
                Button(showInTerminalTitle, action: showInTerminal)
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

/// The top of a session's Workchat while its run is live and the agent has
/// not reported yet (#2465, `WorkchatStartPresentation`): the terminal may
/// wait at a trust or login prompt the Workchat cannot show. Show Terminal
/// swaps this pane to it — a detour, the workbench's preferred mode stays.
struct WorkchatStartNotice: View {
    let vm: WorkbenchesViewModel
    let projectID: Int64
    let sessionID: Int64

    var body: some View {
        if vm.workchatStartPhase(sessionID: sessionID, projectID: projectID) == .waitingInTerminal {
            SessionPromptNoticeBar(
                message: WorkchatStartPresentation.waitingNotice,
                showInTerminalTitle: WorkchatStartPresentation.showTerminal,
                offersDismiss: false,
                showInTerminal: { Task { await vm.showTerminalFromWorkchat(sessionID: sessionID, projectID: projectID) } },
                dismiss: {}
            )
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

    var body: some View {
        Button(SessionNestingPresentation.fromParent(title: parentTitle), action: action)
            .buttonStyle(.kitQuiet)
            .foregroundStyle(Color.accentColor)
            .lineLimit(1)
            .truncationMode(.middle)
            .help("Open the session that started this one")
    }
}

/// The strip's folder crumb (`📁 hub`) of a session on a bench of several
/// folders; its tooltip is the whole trail (§6.5).
struct SessionFolderCrumb: View {
    let vm: WorkbenchesViewModel
    let project: Workbench
    let sessionID: Int64

    var body: some View {
        if let name = vm.sessionFolderName(sessionID: sessionID, projectID: project.id) {
            HStack(spacing: Spacing.small) {
                Text("›")
                    .foregroundStyle(.tertiary)
                    .accessibilityHidden(true)
                SessionFolderLabel(name: name, font: .caption)
            }
            .help(vm.stripTrail(sessionID: sessionID, project: project, folder: name))
        }
    }
}
