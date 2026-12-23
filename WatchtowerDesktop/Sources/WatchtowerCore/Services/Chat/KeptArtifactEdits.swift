import Foundation
import Observation

/// The open edits of artifact panels that left the screen, one per chat and artifact (memory only): the owner's typed
/// text goes with Cancel, a save or the deleted chat, never with the panel. The panel's own model is kept, so the text
/// returns with the version it began from, and a save still running ends in it.
@MainActor
@Observable
package final class KeptArtifactEdits {
    /// The last kept is the last one here.
    private var panels: [ArtifactPanelModel] = []

    package init() {}

    /// Keeps the edit open in a panel that leaves the screen; a panel without one is let go.
    package func keep(_ panel: ArtifactPanelModel) {
        panels.removeAll { !$0.isEditing || ($0.conversationID == panel.conversationID && $0.key == panel.key) }
        guard panel.isEditing else { return }
        panel.leaveScreen()
        panels.append(panel)
    }

    /// The chat's kept edits, the last kept first.
    package func edits(conversationID: Int64) -> [ArtifactPanelModel] {
        panels.reversed().filter { $0.conversationID == conversationID && $0.isEditing }
    }

    package func hasEdit(conversationID: Int64, key: String) -> Bool {
        edits(conversationID: conversationID).contains { $0.key == key }
    }

    /// A kept edit of the chat whose last save failed, the same one at every look; nil when there is none.
    package func failedSave(conversationID: Int64) -> ArtifactPanelModel? {
        edits(conversationID: conversationID).filter(\.hasFailedSave).min { $0.key < $1.key }
    }

    /// Reads those edits' artifacts again: a save whose reply was lost may be stored.
    package func recheckFailedSaves(conversationID: Int64) {
        edits(conversationID: conversationID).filter(\.hasFailedSave).forEach { $0.reload() }
    }

    /// The panel kept for an artifact, its edit open over what is stored now; nil when nothing was left open.
    package func take(conversationID: Int64, key: String) -> ArtifactPanelModel? {
        guard let index = panels.firstIndex(where: { $0.conversationID == conversationID && $0.key == key }) else { return nil }
        let panel = panels.remove(at: index)
        panel.reload()
        return panel.isEditing ? panel : nil
    }

    /// The chat was deleted: its edits have nothing left to change.
    package func forget(conversationID: Int64) {
        panels.removeAll { $0.conversationID == conversationID }
    }
}
