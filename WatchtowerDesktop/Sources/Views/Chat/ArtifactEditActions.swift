import ChatUI
import DesignKit
import SwiftUI
import WatchtowerCore

/// The panel's line while an edit is open: Save and Cancel; once the artifact changed under the edit, what changed with
/// Save mine and See v5 in the place of Save; while the owner looks at that version, the way back to their text.
struct ArtifactEditActions: View {
    static let saveMineTitle = "Save mine"
    static let backTitle = "Back to my edit"
    static func seeTitle(_ conflict: ArtifactEditConflict) -> String { "See v\(conflict.version)" }

    let model: ArtifactPanelModel

    var body: some View {
        Group {
            if let conflict = model.editConflict {
                Label(conflict.message, systemImage: "exclamationmark.triangle")
                    .font(.caption)
                    .foregroundStyle(Tone.warning)
                    .lineLimit(2)
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("chat.artifactPanel.editConflict")
            }
            if model.isViewingOverDraft {
                Button(Self.backTitle) { model.backToEdit() }
                    .buttonStyle(.kitSecondary)
            } else if let conflict = model.editConflict {
                // No default key: a Return meant for the plain Save must not decide this.
                Button(Self.saveMineTitle) { ComposedText.commit { Task { await model.saveEdit() } } }
                    .buttonStyle(.kitSecondary)
                Button(Self.seeTitle(conflict)) { ComposedText.commit { model.viewNewVersion() } }
                    .buttonStyle(.kitSecondary)
            } else {
                Button("Save") { ComposedText.commit { Task { await model.saveEdit() } } }
                    .keyboardShortcut(.defaultAction)
                    .buttonStyle(.kitPrimary)
            }
            Button("Cancel") { model.cancelEdit() }
                .buttonStyle(.kitQuiet)
        }
        .controlSize(.small)
        // Every press waits while the edit is being written (board #670).
        .disabled(model.isSavingEdit)
    }
}
