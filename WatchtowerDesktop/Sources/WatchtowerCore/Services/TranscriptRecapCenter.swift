import Foundation
import Observation

/// App-wide owner of the Retry recap runs, living on AppState: the button's
/// state and the reason of a failure outlive the screen that started the run,
/// and the recording's page and its row under the event show the same.
@MainActor
@Observable
package final class TranscriptRecapCenter {
    package private(set) var retrying: Set<Int64> = []
    /// Why the last retry brought no recap.
    package private(set) var lastError: [Int64: String] = [:]
    /// What went wrong at the save besides the wait for the local model.
    private var saveError: [Int64: String] = [:]
    /// The errors of `lastError` that a recap answers: there was none then.
    @ObservationIgnored private var failedWithoutRecap: Set<Int64> = []

    package init() {}

    /// Starts `transcript recap <id>`; does nothing while one runs. The
    /// command exits 0 also when no recap was made, with the reason in its
    /// answer. `hasRecap`: a recap is on screen now. `onFinished` fires on
    /// every end.
    package func retry(
        transcriptID: Int64,
        service: TranscriptSaveService,
        hasRecap: Bool,
        onFinished: @escaping @MainActor () -> Void
    ) {
        guard retrying.insert(transcriptID).inserted else { return }
        lastError[transcriptID] = nil
        saveError[transcriptID] = nil
        failedWithoutRecap.remove(transcriptID)
        Task {
            do {
                let result = try await service.retryRecap(transcriptID: transcriptID)
                if !result.recapOK {
                    lastError[transcriptID] = result.recapError.isEmpty ? "The recap could not be made" : result.recapError
                }
            } catch {
                lastError[transcriptID] = error.localizedDescription
            }
            if lastError[transcriptID] != nil, !hasRecap { failedWithoutRecap.insert(transcriptID) }
            retrying.remove(transcriptID)
            onFinished()
        }
    }

    /// The app saved a recording. A recap that waits may have failed for
    /// another reason too (the database refused it), which its row does not say.
    package func saved(_ result: TranscriptSaveResult) {
        saveError[result.transcriptID] = result.recapErrorBesideWait
    }

    /// A screen shows a recap of the recording: the reason why there was none
    /// is out of date.
    package func recapShown(transcriptID: Int64) {
        guard failedWithoutRecap.remove(transcriptID) != nil else { return }
        lastError[transcriptID] = nil
    }

    /// The error line of the recap area. The save's error goes with the wait.
    package func error(_ transcriptID: Int64, state: RecordingLocalState?) -> String? {
        lastError[transcriptID] ?? (state?.recap == .waiting ? saveError[transcriptID] : nil)
    }
}
