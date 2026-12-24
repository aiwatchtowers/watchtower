import Foundation
import WatchtowerCore

/// App-wide owner of in-flight meeting-chapters generation, living on
/// AppState so the "generating…" state survives navigation (the
/// TranscriptNotesCenter pattern: view-local state would lose the flag when
/// the user leaves the recording and comes back — the CLI keeps running and
/// persists chapters_json regardless; this center keeps the UI truthful).
@MainActor
@Observable
final class TranscriptChaptersCenter {
    private(set) var generating: Set<Int64> = []
    private(set) var lastError: [Int64: String] = [:]
    /// The errors that chapters answer: there were none then.
    @ObservationIgnored private var failedWithoutChapters: Set<Int64> = []

    /// Starts chapters generation for a transcript. No-op when a run for the
    /// same transcript is already in flight. `onFinished` fires on success
    /// AND failure — callers reload chapters_json from the DB (the CLI is
    /// the writer). `hasChapters`: chapters are on screen now.
    func generate(
        transcriptID: Int64,
        service: TranscriptSaveService,
        hasChapters: Bool = false,
        onFinished: @escaping @MainActor () -> Void
    ) {
        guard !generating.contains(transcriptID) else { return }
        generating.insert(transcriptID)
        lastError[transcriptID] = nil
        failedWithoutChapters.remove(transcriptID)
        Task {
            do {
                _ = try await service.generateChapters(transcriptID: transcriptID)
            } catch {
                lastError[transcriptID] = error.localizedDescription
                if !hasChapters { failedWithoutChapters.insert(transcriptID) }
            }
            generating.remove(transcriptID)
            onFinished()
        }
    }

    /// A screen shows chapters (the daemon may have made them since): the
    /// reason why there were none is out of date.
    func chaptersShown(transcriptID: Int64) {
        guard failedWithoutChapters.remove(transcriptID) != nil else { return }
        lastError[transcriptID] = nil
    }

    func clearError(transcriptID: Int64) {
        lastError[transcriptID] = nil
    }
}
