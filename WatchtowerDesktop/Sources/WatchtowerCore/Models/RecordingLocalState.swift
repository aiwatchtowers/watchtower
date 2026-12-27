import Foundation

/// Why a recording has no recap or no chapters while meetings stay on this
/// Mac: its rows of `ai_local_state`
/// (docs/superpowers/specs/2026-12-24-local-only-raw-data-design.md).
package struct RecordingLocalState: Equatable, Sendable {
    package enum Reason: Equatable, Sendable {
        /// The daemon makes the result once the local model is back.
        case waiting
        case tooLong
        /// The local model answered with nothing usable.
        case unusableAnswer
        /// The source was unticked, and Claude or Codex gave no answer in time.
        case noAnswer
    }

    package var recap: Reason?
    package var chapters: Reason?

    package init(recap: Reason? = nil, chapters: Reason? = nil) {
        self.recap = recap
        self.chapters = chapters
    }

    package var isWaiting: Bool { recap == .waiting || chapters == .waiting }

    /// The recap area's line; nil when there is nothing to say. The row of a
    /// recap given up on outlives a later successful retry, so it counts only
    /// while there is no recap.
    package func recapLine(hasRecap: Bool) -> String? {
        guard let recap, recap == .waiting || !hasRecap else { return nil }
        return Self.text(recap, waiting: "Recap is waiting for the local model")
    }

    /// The same for the chapters, which are always the recording's own: nil
    /// once they are there, and while the recap's line already says it.
    package func chaptersLine(hasRecap: Bool, hasChapters: Bool) -> String? {
        guard let chapters, !hasChapters else { return nil }
        if chapters == recap, recapLine(hasRecap: hasRecap) != nil { return nil }
        return Self.text(chapters, waiting: "Chapters are waiting for the local model")
    }

    private static func text(_ reason: Reason, waiting: String) -> String {
        switch reason {
        case .waiting: waiting
        case .tooLong: "This meeting is too long for the local model"
        case .unusableAnswer: LocalItemText.unusableAnswer
        case .noAnswer: "The AI model took too long to answer"
        }
    }
}

/// Go's texts of a failure of the local model at one recording
/// (`localonly.ItemError`), held to it by internal/localonly/testdata/item_texts.json.
package enum LocalItemText {
    package static let tooLong = "The text is too long for the local model"
    package static let unusableAnswer = "The local model's answer can't be used"
}
