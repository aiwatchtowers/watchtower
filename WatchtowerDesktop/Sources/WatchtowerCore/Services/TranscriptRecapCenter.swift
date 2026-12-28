import Foundation
import Observation

/// App-wide owner of the Retry recap runs, living on AppState: the button's
/// state and the reason of a failure outlive the screen that started the run,
/// and the recording's page and its row under the event show the same.
@MainActor
@Observable
package final class TranscriptRecapCenter {
    package private(set) var retrying: Set<Int64> = []
    /// Runs ended so far, by recording. Every screen that shows the recording
    /// reads it again on a change: the one that started the run may be gone.
    package private(set) var ended: [Int64: Int] = [:]
    private var errors = GenerationErrors()

    /// Why the last retry brought no recap.
    package var lastError: [Int64: String] { errors.ofRuns }

    package init() {}

    /// Starts `transcript recap <id>`; does nothing while one runs. The
    /// command exits 0 also when no recap was made, with the reason in its
    /// answer. `hasOwnRecap`: the recording has a recap of its own now, not
    /// another source's. `waits` reads whether it waits for the local model,
    /// once the run failed.
    package func retry(
        transcriptID: Int64,
        service: TranscriptSaveService,
        hasOwnRecap: Bool,
        waits: @escaping @Sendable () async -> Bool
    ) {
        guard retrying.insert(transcriptID).inserted else { return }
        errors.forget(transcriptID)
        Task {
            var error: String?
            do {
                let result = try await service.retryRecap(transcriptID: transcriptID)
                if !result.recapOK {
                    error = result.recapError.isEmpty ? "The recap could not be made" : result.recapError
                }
            } catch let failure {
                error = failure.localizedDescription
            }
            if let error {
                let waited = await waits()
                errors.runFailed(transcriptID, error, wasMissing: !hasOwnRecap, waited: waited)
            }
            retrying.remove(transcriptID)
            ended[transcriptID, default: 0] += 1
        }
    }

    /// The app saved a recording. A recap that waits may have failed for
    /// another reason too (the database refused it), which its row does not say.
    package func saved(_ result: TranscriptSaveResult) {
        errors.saved(result.transcriptID, error: result.recapErrorBesideWait)
    }

    /// A screen read the recording: drops an error that is out of date.
    package func seen(transcriptID: Int64, hasOwnRecap: Bool, state: RecordingLocalState?, isPrivate: Bool) {
        if errors.isOver(transcriptID, hasOwn: hasOwnRecap, waits: state?.recap == .waiting, isPrivate: isPrivate) {
            errors.forget(transcriptID)
        }
    }

    /// The error line of the recap area.
    package func error(_ transcriptID: Int64, state: RecordingLocalState?) -> String? {
        errors.text(transcriptID, waits: state?.recap == .waiting)
    }
}
