import SwiftUI
import WatchtowerCore
import WatchtowerSync

/// The session's pending permission prompt at the end of the Workchat feed
/// (#711, spec §4 state 2): what the agent wants to do, then **Allow**,
/// **Deny** and **Show in Terminal**. A prompt only a deny may answer here
/// (`PermissionAllowBlock`) has no Allow.
struct WorkchatPermissionCard: View {
    let model: WorkchatModel
    let prompt: SessionControl.PermissionPrompt
    let onShowTerminal: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            Text(Self.title(toolName: prompt.toolName))
                .fontWeight(.semibold)
                .foregroundStyle(.orange)
            if Self.showsSummary(prompt) {
                Text(prompt.summary)
                    .font(.system(.callout, design: .monospaced))
                    .textSelection(.enabled)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.horizontal, Spacing.regular)
                    .padding(.vertical, Spacing.compact)
                    .background(Surface.text, in: RoundedRectangle(cornerRadius: Radius.control))
            }
            if prompt.answeredInTerminal {
                Text(Self.terminalNote)
                    .font(.caption)
                    .foregroundStyle(.secondary)
            } else if let block = prompt.allowBlock {
                Text(Self.note(block))
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
            HStack(spacing: Spacing.compact) {
                if !prompt.answeredInTerminal {
                    if prompt.allowBlock == nil {
                        Button("Allow") { answer(true) }
                            .buttonStyle(.kitPrimary)
                    }
                    Button("Deny") { answer(false) }
                        .buttonStyle(.kitSecondary)
                }
                Button("Show in Terminal", action: onShowTerminal)
                    .buttonStyle(.kitSecondary)
            }
            .disabled(model.answering)
            if let error = model.permissionError {
                Text(error)
                    .font(.caption)
                    .foregroundStyle(.red)
            }
        }
        .padding(Spacing.cozy)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color.orange.opacity(ChipTint.fillOpacity), in: RoundedRectangle(cornerRadius: Radius.container))
        .overlay(RoundedRectangle(cornerRadius: Radius.container)
            .strokeBorder(Color.orange.opacity(ChipTint.strokeOpacity)))
    }

    private func answer(_ allow: Bool) {
        Task { await model.answer(allow: allow) }
    }

    static func title(toolName: String) -> String {
        switch toolName {
        case "Bash": "Claude wants to run a command"
        case "Edit", "Write", "NotebookEdit": "Claude wants to edit a file"
        case "mcp__computer-use__request_access": "Claude asks for access to apps"
        case "mcp__computer-use__request_full_control": "Claude asks to take over the screen"
        default: toolName.isEmpty ? "Claude asks for permission" : "Claude wants to use \(toolName)"
        }
    }

    /// A terminal dialog's note (#3700): Claude Code takes the answer to it
    /// only from its own terminal.
    static let terminalNote = "Answer this in the terminal: Watchtower cannot answer it from here."

    /// A call without arguments (`request_full_control`) has nothing to show.
    static func showsSummary(_ prompt: SessionControl.PermissionPrompt) -> Bool {
        !prompt.answeredInTerminal || !["", "{}"].contains(prompt.summary)
    }

    /// Why Allow is missing, in the Mac's words (the phone's `note` sends
    /// the owner to the Mac).
    static func note(_ block: PermissionAllowBlock) -> String {
        switch block {
        case .clipped: "Shortened here: allow it in the terminal, where the whole request shows."
        case .settingsPath: "Changes Watchtower or shell settings: allow it in the terminal."
        }
    }
}

/// One open ask of the session at the end of the feed (spec §4 state 4):
/// kind and `Ask #N`, the title, and **Open Ask**, which opens the drawer.
struct WorkchatAskCard: View {
    let ask: OwnerAsk
    let onOpen: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            Text("Ask #\(ask.id) · \(OwnerAskPresentation.askKindLabel(ask.kind))")
                .font(.caption.weight(.semibold))
                .textCase(.uppercase)
                .foregroundStyle(.purple)
            Text(ask.title)
                .fontWeight(.semibold)
                .textSelection(.enabled)
            Button("Open Ask", action: onOpen)
                .buttonStyle(.kitPrimary)
        }
        .padding(Spacing.cozy)
        .frame(maxWidth: .infinity, alignment: .leading)
        .overlay(RoundedRectangle(cornerRadius: Radius.container)
            .strokeBorder(Color.purple.opacity(ChipTint.strokeOpacity)))
    }
}
