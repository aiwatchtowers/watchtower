import Foundation
import WatchtowerCore

/// App-wide owner of recordings' meeting notes between the editor and the
/// row, living on AppState: a pane comes and goes with the selection, while
/// a save, a failed text and a run must not. Per recording it keeps the
/// notes as last read or written, the text not written yet, and the lock.
/// Nothing here is persisted.
@MainActor
@Observable
final class TranscriptNotesCenter {
    /// The recordings whose editor is locked: from Generate, through the
    /// save it waits for and the run, until the new notes are in `notes`.
    private(set) var generating: Set<Int64> = []
    private(set) var lastError: [Int64: String] = [:]
    /// Why the newest save failed; its text is in `unsaved`.
    private(set) var saveError: [Int64: String] = [:]
    /// The row's notes, as last read or written.
    private(set) var notes: [Int64: String] = [:]
    /// Text handed to a save that has not landed: it is on its way, or failed.
    private(set) var unsaved: [Int64: UnsavedNotes] = [:]
    /// Counts the runs that wrote new notes: the tab starts over from them.
    private(set) var revision: [Int64: Int] = [:]

    @ObservationIgnored private let saves = NotesSaveChain()
    /// Grows with every save handed over and every run that ends: a row read
    /// before that is older than `notes`.
    @ObservationIgnored private var versions: [Int64: Int] = [:]

    // MARK: - Reading the row

    /// Call before reading the row, and hand the result to `loaded`. Waits
    /// for the text on its way there, or the read would bring the old one.
    func beginLoad(_ id: Int64) async -> Int {
        let version = versions[id, default: 0]
        _ = await saves.save(for: id)?.value
        return version
    }

    func loaded(_ rowNotes: String?, for id: Int64, since version: Int) {
        guard versions[id, default: 0] == version else { return }
        notes[id] = rowNotes
        _ = dropUnsavedInRow(id)
    }

    /// Text the row holds is not unsaved, though its own save failed. Only
    /// for when no save is on its way: an earlier one could still land over
    /// the row. True when there was such text.
    private func dropUnsavedInRow(_ id: Int64) -> Bool {
        guard let text = unsaved[id]?.text, text == notes[id] ?? "" else { return false }
        unsaved[id] = nil
        saveError[id] = nil
        return true
    }

    // MARK: - Saving

    /// Saves in its own task, so a save handed over lands with the pane gone.
    /// Each save awaits the one before it (`NotesSaveChain`): an older draft
    /// never lands after a newer one, and one that a newer draft of the same
    /// recording overtook is skipped. A failed text stays in `unsaved`.
    func save(_ text: String, for id: Int64, write: @escaping @MainActor (String) async throws -> Void) {
        // Generate took the text along; a save now would land over the run's.
        guard !generating.contains(id) else { return }
        versions[id, default: 0] += 1
        unsaved[id] = UnsavedNotes(text: text, typedOver: notes[id] ?? "")
        saveError[id] = nil
        let (previous, ticket) = saves.enqueue(id)
        saves.last = Task {
            _ = await previous?.value
            guard saves.isNewest(ticket, for: id) else { return true }
            do {
                try await write(text)
                notes[id] = text
                if saves.isNewest(ticket, for: id) {
                    unsaved[id] = nil
                } else {
                    // The newer text was typed over this one: the row holding
                    // it is no change made elsewhere.
                    unsaved[id]?.typedOver = text
                }
                return true
            } catch {
                NSLog("TranscriptNotesCenter: could not save notes: %@", error.localizedDescription)
                if saves.isNewest(ticket, for: id) {
                    if dropUnsavedInRow(id) { return true }
                    saveError[id] = error.localizedDescription
                }
                saves.dropFailed(ticket, for: id)
                return false
            }
        }
    }

    // MARK: - Generating

    /// Starts notes generation for a transcript, once its last save landed;
    /// a failed save starts nothing. No-op while the same transcript is
    /// locked. `isAllowed` is asked right before the run. `readNotes` reads
    /// the row after a failed run. `onFinished` fires on every end.
    func generate(
        transcriptID: Int64,
        service: TranscriptSaveService,
        isAllowed: @escaping @MainActor () -> Bool,
        readNotes: @escaping @MainActor () async throws -> String?,
        onFinished: @escaping @MainActor () -> Void
    ) {
        guard !generating.contains(transcriptID) else { return }
        generating.insert(transcriptID)
        lastError[transcriptID] = nil
        let lastSave = saves.save(for: transcriptID)
        Task {
            defer {
                generating.remove(transcriptID)
                onFinished()
            }
            if let lastSave, await !lastSave.value { return }
            guard isAllowed() else { return }
            await run(transcriptID, service: service, readNotes: readNotes)
        }
    }

    private func run(
        _ id: Int64, service: TranscriptSaveService, readNotes: @MainActor () async throws -> String?
    ) async {
        do {
            // The CLI's answer is what it wrote: no read that could fail.
            take(try await service.generateNotes(transcriptID: id).notesMD, for: id)
        } catch {
            lastError[id] = error.localizedDescription
            // It may have failed after its write (an unreadable answer, a
            // killed process). When the row cannot be read either, the
            // owner's notes stay, under the run's error.
            do {
                if let row = try await readNotes(), row != notes[id] { take(row, for: id) }
            } catch {
                NSLog("TranscriptNotesCenter: could not read notes after a failed run: %@", error.localizedDescription)
            }
        }
    }

    private func take(_ text: String, for id: Int64) {
        versions[id, default: 0] += 1
        notes[id] = text
        unsaved[id] = nil
        saveError[id] = nil
        revision[id, default: 0] += 1
    }

    func clearError(transcriptID: Int64) {
        lastError[transcriptID] = nil
    }
}
