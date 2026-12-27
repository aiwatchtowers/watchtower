import DesignKit
import SwiftUI
import WatchtowerCore
@testable import WatchtowerDesktop

/// A recording's Recap tab while its recap or chapters are missing because
/// meetings stay on this Mac (docs/design/mockups/local-only-raw-data, the
/// two "Meeting …" frames). Sample data only.
@MainActor
enum RecapWaitShotFixtures {
    private static let recap = MeetingRecap.Content(
        summary: "The team agreed to ship the new export on Thursday and to keep the old one for a month.",
        keyDecisions: ["Ship the export on Thursday"], actionItems: ["Write the release note"], openQuestions: [])

    static var shots: [DesignShot] {
        [
            shot("waiting", RecordingLocalState(recap: .waiting, chapters: .waiting)),
            shot("too-long", RecordingLocalState(recap: .tooLong, chapters: .tooLong)),
            shot("retry-failed", RecordingLocalState(recap: .waiting, chapters: .waiting), error: "Local server isn't running"),
            shot("chapters-waiting", RecordingLocalState(chapters: .waiting), recap: recap),
            shot("nothing-ticked", nil)
        ]
    }

    private static func shot(
        _ name: String, _ state: RecordingLocalState?, recap: MeetingRecap.Content? = nil, error: String? = nil
    ) -> DesignShot {
        DesignShot(name: "recap-wait-\(name)", size: NSSize(width: 520, height: recap == nil ? 150 : 290)) {
            AnyView(RecordingRecapTab(
                transcript: MeetingTranscript(
                    id: 1, eventID: nil, title: "Weekly sync", audioPath: nil, durationSec: 1800, langStats: "{}",
                    transcriptText: "text", summaryJSON: nil, notesMD: nil, segmentsJSON: nil, speakersJSON: nil,
                    chaptersJSON: nil, createdAt: "2026-12-24T10:00:00Z", updatedAt: "2026-12-24T10:00:00Z"),
                recapContent: recap, recapFromOtherSource: false, chapters: nil, hasSegments: true, isPrivate: false,
                localState: state, onRetryRecap: {}, isRetrying: false, recapError: error,
                onGenerateChapters: {}, isGeneratingChapters: false, chaptersError: nil,
                onOpenChapter: { _ in }, onConvertActionItem: { _, _ in }, onFollowup: { _ in }
            ).detailBackground())
        }
    }
}
