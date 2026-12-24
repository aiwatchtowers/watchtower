import Foundation
import WatchtowerCore

/// App-wide owner of in-flight meeting-chapters generation, living on
/// AppState so the "generating…" state survives navigation (the
/// TranscriptNotesCenter pattern: view-local state would lose the flag when
/// the user leaves the recording and comes back — the CLI keeps running and
/// persists chapters_json regardless; this center keeps the UI truthful).
/// The twin of `TranscriptRecapCenter`.
@MainActor
@Observable
final class TranscriptChaptersCenter {
    private(set) var generating: Set<Int64> = []
    /// Runs ended so far, by recording. Every screen that shows the recording
    /// reads it again on a change: the one that started the run may be gone.
    private(set) var ended: [Int64: Int] = [:]
    private var errors = GenerationErrors()

    var lastError: [Int64: String] { errors.ofRuns }

    /// Starts chapters generation for a transcript. No-op when a run for the
    /// same transcript is already in flight. `onFinished` fires on success
    /// AND failure. `hasChapters`: the recording has chapters now. `waits`
    /// reads whether they wait for the local model, once the run failed.
    func generate(
        transcriptID: Int64,
        service: TranscriptSaveService,
        hasChapters: Bool = false,
        waits: @escaping @Sendable () async -> Bool = { false },
        onFinished: @escaping @MainActor () -> Void = {}
    ) {
        guard !generating.contains(transcriptID) else { return }
        generating.insert(transcriptID)
        errors.forget(transcriptID)
        Task {
            do {
                _ = try await service.generateChapters(transcriptID: transcriptID)
            } catch {
                let waited = await waits()
                errors.runFailed(transcriptID, error.localizedDescription, wasMissing: !hasChapters, waited: waited)
            }
            generating.remove(transcriptID)
            ended[transcriptID, default: 0] += 1
            onFinished()
        }
    }

    /// The app saved a recording; see `TranscriptRecapCenter.saved`.
    func saved(_ result: TranscriptSaveResult) {
        errors.saved(result.transcriptID, error: result.chaptersErrorBesideWait)
    }

    /// A screen read the recording: drops an error that is out of date.
    func seen(transcriptID: Int64, hasChapters: Bool, state: RecordingLocalState?, isPrivate: Bool) {
        if errors.isOver(transcriptID, hasOwn: hasChapters, waits: state?.chapters == .waiting, isPrivate: isPrivate) {
            errors.forget(transcriptID)
        }
    }

    /// The error line of the chapters.
    func error(_ transcriptID: Int64, state: RecordingLocalState?) -> String? {
        errors.text(transcriptID, waits: state?.chapters == .waiting)
    }

    func clearError(transcriptID: Int64) {
        errors.forget(transcriptID)
    }
}
