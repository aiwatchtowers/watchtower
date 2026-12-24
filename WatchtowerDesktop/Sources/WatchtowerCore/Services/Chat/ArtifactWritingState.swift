import Foundation
import WatchtowerChatText

/// What the artifact panel says while a turn writes the key it shows (`ArtifactPanelModel.writing`): with a stored
/// version the panel keeps showing it under a banner, without one it shows a placeholder. Pure.
package struct ArtifactWritingState: Equatable {
    package let title: String
    /// The current version on the visible branch, `nil` when the turn writes the first one there.
    package let previousVersion: Int?
    /// The number being written: the next over the key's versions on every branch.
    package let nextVersion: Int
    package let progress: ArtifactWritingProgress

    /// The banner over the stored version: "Writing v4… · 34 KB".
    package var bannerText: String { "Writing v\(nextVersion)… · \(progress.sizeLabel)" }

    /// The placeholder of a first version: "Writing Q3 plan…".
    package var placeholderTitle: String { "Writing \(title)…" }

    /// "34 KB so far" ("34 KB+ so far", a floor, once the live text stopped).
    package var placeholderSize: String { "\(progress.sizeLabel) so far" }

    /// Why the size stopped growing, when the reply's live text reached the feed's cap.
    package var cutNotice: String? { progress.isCut ? ArtifactWritingProgress.panelCutNotice : nil }
}

/// How the reply that wrote the panel's key ended (its message status: complete, partial, error).
package enum ArtifactTurnOutcome: Equatable {
    case complete
    /// Ended before the end (`partial`: the owner's Stop, the Stop watchdog, a process death, a daemon stop): the
    /// engine stores the unclosed block as a whole version.
    case stopped
    /// The turn failed: nothing it wrote is stored.
    case failed
}

/// What the panel says once a turn that wrote its key ended (`ArtifactPanelModel.turnNote`). Pure.
package enum ArtifactTurnNote: Equatable {
    /// The new version replaced the one shown while it was written.
    case updated(version: Int)
    /// The answer stopped before its end; the stored version holds the text so far.
    case stopped(version: Int)
    /// The answer failed while writing version `next` over a stored one, which is unchanged.
    case failedOver(kept: Int, next: Int)
    /// The answer failed before the key's first version was stored.
    case failedFirst(title: String)

    package var text: String {
        switch self {
        case .updated(let version): "Updated to v\(version)"
        case .stopped(let version): "Stopped — v\(version) holds what was written so far"
        case let .failedOver(kept, next): "The answer failed before v\(next) was saved — v\(kept) is unchanged"
        case .failedFirst(let title): "The answer failed before \(title) was saved"
        }
    }

    package var systemImage: String {
        switch self {
        case .updated: "checkmark.circle"
        case .stopped: "stop.circle"
        case .failedOver, .failedFirst: "exclamationmark.triangle"
        }
    }

    /// The current version the note speaks of (0 before a first version): another one makes it stale.
    package var latestVersion: Int {
        switch self {
        case .updated(let version), .stopped(let version): version
        case .failedOver(let kept, _): kept
        case .failedFirst: 0
        }
    }

    /// Only the "Updated" note goes by itself after a moment; the others stay until the next turn writes the key or another version is the current one.
    package var clearsItself: Bool {
        if case .updated = self { return true }
        return false
    }
}
