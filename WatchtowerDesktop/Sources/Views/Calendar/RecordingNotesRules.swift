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

/// Notes text that is not in the row: its save is on the way, or failed.
struct UnsavedNotes: Equatable {
    var text: String
    /// The owner's last known notes in the row: read when the text was handed
    /// to the save, or written since by an earlier save.
    var typedOver: String
}

/// The Notes tab's text between the row's value and the autosave.
///
/// A draft with nothing of its own shows the row and saves nothing. Text of
/// its own is an edit not handed over yet, or text it handed over that the
/// center still keeps as unsaved. The center keeps one such text per
/// recording, the newest of all open tabs: a draft whose text gave way to a
/// newer one follows the row again.
@MainActor
@Observable
final class RecordingNotesDraft {
    var text: String
    var isEditing: Bool
    /// "Replace your notes?" is on screen.
    var asksReplace = false

    /// The row's notes as the pane last read or wrote them.
    @ObservationIgnored private var stored: String
    /// The text this draft gave to a save, or started from: its write is on
    /// the way, or failed. Never the text of another tab.
    @ObservationIgnored private var handedOver: UnsavedNotes?
    /// The debounced autosave.
    @ObservationIgnored private var pending: Task<Void, Never>?

    /// `unsaved` is text of an earlier tab. It counts as handed over, so an
    /// edit back to the row's text is an edit, and is saved.
    init(notes: String?, unsaved: UnsavedNotes? = nil) {
        text = unsaved?.text ?? notes ?? ""
        stored = notes ?? ""
        handedOver = unsaved
        isEditing = RecordingNotesRules.opensAsEditor(notes: unsaved?.text ?? notes)
    }

    private var isUnsaved: Bool {
        text != stored || (handedOver.map { $0.text != text } ?? false)
    }

    /// The failed text stands unedited over notes that something else wrote
    /// since. Only the owner's own edit may write over those.
    private var isOvertaken: Bool {
        handedOver.map { $0.text == text && $0.typedOver != stored } ?? false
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
        handedOver = UnsavedNotes(text: text, typedOver: stored)
        save(text)
    }

    /// The tab goes away. While the editor is locked the text already went
    /// out ahead of the run; a second save could land over the run's notes.
    func leave(isLocked: Bool, save: (String) -> Void) {
        if pending == nil && (isLocked || isOvertaken) { return }
        flush(save: save)
    }

    /// The center's notes or unsaved text changed: a save of any tab was
    /// handed over or ended, or the row was read again. The row's notes are
    /// taken over only while the draft holds nothing of its own.
    func notesChanged(to notes: String?, unsaved: UnsavedNotes?) {
        let previous = stored
        stored = notes ?? ""
        if let own = handedOver, own.text == unsaved?.text {
            // Also an earlier save of the owner's, which moves `typedOver`.
            handedOver = unsaved
            return
        }
        guard pending == nil, text == handedOver?.text ?? previous else { return }
        handedOver = nil
        guard text != stored else { return }
        text = stored
        isEditing = RecordingNotesRules.opensAsEditor(notes: notes)
    }
}
