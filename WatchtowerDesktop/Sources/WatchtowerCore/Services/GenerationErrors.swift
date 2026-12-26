import Foundation

/// Why recordings have no recap, or no chapters: the errors of pressed runs
/// and of saves, by recording, each for as long as it is true.
package struct GenerationErrors {
    private struct Pressed {
        let text: String
        /// The recording had no result of its own when the run began.
        let wasMissing: Bool
        /// The recording waited for the local model when the run ended.
        let waited: Bool
    }

    private var pressed: [Int64: Pressed] = [:]
    /// What went wrong at a save besides the wait for the local model.
    private var atSave: [Int64: String] = [:]

    package init() {}

    /// The errors of the last pressed runs.
    package var ofRuns: [Int64: String] { pressed.mapValues(\.text) }

    /// The error to show. A save's goes with the wait.
    package func text(_ id: Int64, waits: Bool) -> String? {
        pressed[id]?.text ?? (waits ? atSave[id] : nil)
    }

    package mutating func runFailed(_ id: Int64, _ text: String, wasMissing: Bool, waited: Bool) {
        pressed[id] = Pressed(text: text, wasMissing: wasMissing, waited: waited)
    }

    package mutating func saved(_ id: Int64, error: String?) { atSave[id] = error }

    package mutating func forget(_ id: Int64) {
        pressed[id] = nil
        atSave[id] = nil
    }

    /// Whether the recording as it is now leaves a run's error behind: the
    /// missing result is there, the wait it was about is over, or the
    /// recording is private, which ends every run. A failed Re-generate is not
    /// answered by the old result.
    package func isOver(_ id: Int64, hasOwn: Bool, waits: Bool, isPrivate: Bool) -> Bool {
        guard let error = pressed[id] else { return false }
        return isPrivate || (error.wasMissing && hasOwn) || (error.waited && !waits)
    }
}
