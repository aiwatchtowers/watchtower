import Foundation

/// Orders a recording pane's notes saves and coalesces them (board #590).
///
/// Each save waits for the one before it (`enqueue` returns that task), so an
/// older draft never lands after a newer one. When a save's turn comes it
/// writes only if it is still the newest save queued for its recording
/// (`isNewest`): a draft overtaken while it waited is skipped. A save for
/// another recording never makes this one skip — one pane can show several
/// recordings in turn, and each recording's newest draft must land.
///
/// A reference type on purpose: the final flush's task outlives the view,
/// so it holds the chain itself rather than reading the view's `@State`.
@MainActor
package final class NotesSaveChain {
    /// The save handed over last; the next one awaits it. Its value is true
    /// when the draft was written, or overtaken by a newer one. Set right
    /// after `enqueue`, for the recording enqueued.
    package var last: Task<Bool, Never>? {
        didSet {
            if let enqueued { saves[enqueued] = last }
        }
    }
    private var issued = 0
    private var enqueued: Int64?
    private var newest: [Int64: Int] = [:]
    private var saves: [Int64: Task<Bool, Never>] = [:]

    package init() {}

    /// The task to await before writing, and this save's ticket.
    package func enqueue(_ recordingID: Int64) -> (previous: Task<Bool, Never>?, ticket: Int) {
        issued += 1
        newest[recordingID] = issued
        enqueued = recordingID
        return (last, issued)
    }

    package func isNewest(_ ticket: Int, for recordingID: Int64) -> Bool {
        newest[recordingID] == ticket
    }

    /// The recording's own last save: another recording's failure says
    /// nothing about this one's notes.
    package func save(for recordingID: Int64) -> Task<Bool, Never>? {
        saves[recordingID]
    }

    /// The newest save handed over for the recording.
    package func ticket(for recordingID: Int64) -> Int? {
        newest[recordingID]
    }

    /// Forgets a save that failed, unless a newer one took its place: the
    /// tab hands its text over again, and a run started later must not wait
    /// for the old failure.
    package func dropFailed(_ ticket: Int, for recordingID: Int64) {
        guard isNewest(ticket, for: recordingID) else { return }
        saves[recordingID] = nil
    }
}
