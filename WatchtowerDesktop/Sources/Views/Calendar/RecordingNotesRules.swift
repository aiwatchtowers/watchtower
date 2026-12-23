import Foundation
import WatchtowerCore

/// What a recording's Notes tab does with the text it has.
enum RecordingNotesRules {
    /// Notes without text have nothing to render: the tab is a text field.
    static func opensAsEditor(notes: String?) -> Bool {
        !hasText(notes ?? "")
    }

    /// Generate writes over the notes, so it asks once there is text to lose.
    static func asksBeforeGenerate(draft: String) -> Bool {
        hasText(draft)
    }

    private static func hasText(_ text: String) -> Bool {
        !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }
}

/// The Notes tab's text between the row's value and the autosave.
@MainActor
@Observable
final class RecordingNotesDraft {
    var text: String
    var isEditing: Bool
    /// "Replace your notes?" is on screen.
    var asksReplace = false

    /// The row's notes as the pane last read or wrote them.
    @ObservationIgnored private var stored: String
    /// Text given to the save that `stored` does not show yet: its write is
    /// on the way, or failed.
    @ObservationIgnored private var handedOver: String?
    /// The debounced autosave.
    @ObservationIgnored private var pending: Task<Void, Never>?

    /// `unsaved` is text of an earlier tab that is not in the row: its save
    /// is on the way, or failed. It is handed over again like a new edit.
    init(notes: String?, unsaved: String? = nil) {
        text = unsaved ?? notes ?? ""
        stored = notes ?? ""
        isEditing = RecordingNotesRules.opensAsEditor(notes: unsaved ?? notes)
    }

    private var isUnsaved: Bool {
        text != stored || (handedOver.map { $0 != text } ?? false)
    }

    /// The text changed: saves it once typing pauses.
    func edited(save: @escaping @MainActor (String) -> Void) {
        pending?.cancel()
        pending = nil
        guard isUnsaved else { return }
        pending = Task {
            try? await Task.sleep(for: .milliseconds(800))
            guard !Task.isCancelled else { return }
            flush(save: save)
        }
    }

    /// Hands unsaved text over now.
    func flush(save: (String) -> Void) {
        pending?.cancel()
        pending = nil
        guard isUnsaved else { return }
        handedOver = text
        save(text)
    }

    /// The tab goes away. While the editor is locked the text already went
    /// out ahead of the run; a second save could land over the run's notes.
    func leave(isLocked: Bool, save: (String) -> Void) {
        if isLocked && pending == nil { return }
        flush(save: save)
    }

    /// The row's notes changed: the autosave landed, or a run (or another
    /// window) wrote them. They are taken over only while the draft holds
    /// nothing of its own.
    func notesChanged(to notes: String?) {
        let previous = stored
        stored = notes ?? ""
        if handedOver == stored { handedOver = nil }
        guard pending == nil, text == previous, text != stored else { return }
        text = stored
        isEditing = RecordingNotesRules.opensAsEditor(notes: notes)
    }
}
