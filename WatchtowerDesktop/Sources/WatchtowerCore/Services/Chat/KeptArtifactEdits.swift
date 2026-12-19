import Foundation

/// The open edits of artifact panels that left the screen, one per chat and artifact (memory only): the owner's typed
/// text goes with Cancel, a save or the deleted chat, never with the panel. The panel's own model is kept, so the text
/// returns with the version it began from, and a save still running ends in it.
@MainActor
package final class KeptArtifactEdits {
    private struct Place: Hashable {
        let conversationID: Int64
        let key: String
    }

    private var panels: [Place: ArtifactPanelModel] = [:]

    /// A kept edit's save ended in an error: its chat and the artifact's title.
    package var onSaveFailed: ((_ conversationID: Int64, _ title: String) -> Void)?

    package init() {}

    /// Keeps the edit open in a panel that leaves the screen; a panel without one is let go.
    package func keep(_ panel: ArtifactPanelModel) {
        panels = panels.filter { $0.value.isEditing }
        guard panel.isEditing else { return }
        panel.leaveScreen()
        let place = Place(conversationID: panel.conversationID, key: panel.key)
        panels[place] = panel
        panel.onSaveFailed = { [weak self, weak panel] in
            // Not for one opened again (it says so itself) or whose chat was deleted.
            guard let self, let panel, self.panels[place] === panel else { return }
            self.onSaveFailed?(place.conversationID, panel.title)
        }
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
