import Foundation
import Observation

/// The open edits of artifact panels that left the screen, one per chat and artifact (memory only): the owner's typed
/// text goes with Cancel, a save or the deleted chat, never with the panel. The panel's own model is kept, so the text
/// returns with the version it began from, and a save still running ends in it.
@MainActor
@Observable
package final class KeptArtifactEdits {
    private struct Place: Hashable {
        let conversationID: Int64
        let key: String
    }

    private var panels: [Place: ArtifactPanelModel] = [:]

    package init() {}

    /// Keeps the edit open in a panel that leaves the screen; a panel without one is let go.
    package func keep(_ panel: ArtifactPanelModel) {
        panels = panels.filter { $0.value.isEditing }
        guard panel.isEditing else { return }
        panel.leaveScreen()
        panels[Place(conversationID: panel.conversationID, key: panel.key)] = panel
    }

    package func hasEdit(conversationID: Int64, key: String) -> Bool {
        panels[Place(conversationID: conversationID, key: key)]?.isEditing == true
    }

    /// A kept edit of the chat whose last save failed, the same one at every look; nil when there is none.
    package func failedSave(conversationID: Int64) -> ArtifactPanelModel? {
        failedSaves(conversationID: conversationID).min { $0.key < $1.key }
    }

    /// Reads those edits' artifacts again: a save whose reply was lost may be stored.
    package func recheckFailedSaves(conversationID: Int64) {
        failedSaves(conversationID: conversationID).forEach { $0.reload() }
    }

    private func failedSaves(conversationID: Int64) -> [ArtifactPanelModel] {
        panels.values.filter { $0.conversationID == conversationID && $0.hasFailedSave }
    }

    /// The panel kept for an artifact, its edit open over what is stored now; nil when nothing was left open.
    package func take(conversationID: Int64, key: String) -> ArtifactPanelModel? {
        guard let panel = panels.removeValue(forKey: Place(conversationID: conversationID, key: key)) else { return nil }
        panel.reload()
        return panel.isEditing ? panel : nil
    }

    /// The chat was deleted: its edits have nothing left to change.
    package func forget(conversationID: Int64) {
        panels = panels.filter { $0.key.conversationID != conversationID }
    }
}
