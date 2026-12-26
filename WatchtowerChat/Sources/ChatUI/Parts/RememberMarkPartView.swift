import SwiftUI
import WatchtowerDesign

/// A `remember:` line's mark (the `remember_mark` part). The main chat's mark means the engine kept the line for all
/// chats. An Inbox Tune chat's carries the outcome its turn recorded: `added` reads as the main chat's, and any other
/// outcome shows the part's fallback sentence (Go `chatengine.rememberOutcomeTexts`), so a line the store refused
/// never reads as remembered. No Undo here: the Mac's Tune panel has it.
struct RememberMarkPartView: View {
    static func line(_ rule: String) -> String { "Remembering for all chats: \(rule)" }

    /// The sentence a refused outcome shows when the part carries none.
    static let refusedLine = "Couldn't remember this"

    /// Whether `outcome` is anything but the line kept (absent or empty = the main chat's mark).
    static func isRefusal(_ outcome: String?) -> Bool { outcome.map { !$0.isEmpty && $0 != "added" } ?? false }

    static func line(_ payload: ChatRememberPayload, fallback: String) -> String {
        guard isRefusal(payload.outcome) else { return line(payload.rule) }
        return fallback.isEmpty ? refusedLine : fallback
    }

    let payload: ChatRememberPayload
    /// The part's fallback text: the refusal's sentence.
    let fallback: String

    var body: some View {
        Label(Self.line(payload, fallback: fallback), systemImage: "brain")
            .font(.caption)
            .foregroundStyle(.secondary)
            .accessibilityIdentifier("chat.rememberMark")
            .chatVoiceOverActions()
    }
}
