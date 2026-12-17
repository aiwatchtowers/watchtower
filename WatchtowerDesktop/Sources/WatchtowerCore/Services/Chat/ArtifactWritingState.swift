import Foundation
import WatchtowerChatText

/// What the artifact panel says while a turn writes the key it shows (`ArtifactPanelModel.writing`): with a stored
/// version the panel keeps showing it under a banner, without one it shows a placeholder. Pure.
package struct ArtifactWritingState: Equatable {
    package let title: String
    /// The latest stored version of the key, `nil` when the turn writes its first.
    package let previousVersion: Int?
    package let progress: ArtifactWritingProgress

    package var nextVersion: Int { (previousVersion ?? 0) + 1 }

    /// The banner over the stored version: "Writing v4… · 34 KB".
    package var bannerText: String { "Writing v\(nextVersion)… · \(progress.sizeLabel)" }

    /// The placeholder of a first version: "Writing Q3 plan…".
    package var placeholderTitle: String { "Writing \(title)…" }

    /// "34 KB so far" ("40 KB+ so far" once the live text stopped).
    package var placeholderSize: String { "\(progress.sizeLabel) so far" }

    /// Why the size stopped growing, when the reply's live text reached the feed's cap.
    package var cutNotice: String? { progress.isCut ? ArtifactWritingProgress.panelCutNotice : nil }
}
