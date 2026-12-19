import Foundation

/// Where a comment stands on the versions the owner sees.
package enum ArtifactCommentPlace: Equatable, Sendable {
    /// Its passage, as a range (UTF-16) in the last version's rendered text.
    case live(NSRange)
    /// A version since the comment's own lost its passage.
    case outdated
    /// It was made on a version of another answer, which is not shown.
    case hidden
}

/// A version of the artifact as the panel shows it.
package struct ArtifactVersionText {
    package let version: Int
    /// The version is a `table` (see `CommentAnchor.locate`); a key can change its kind between versions.
    package let csv: Bool
    /// Its rendered text, made only when a comment has to be found in it.
    package let text: () -> String

    package init(version: Int, csv: Bool = false, text: @autoclosure @escaping () -> String) {
        self.version = version
        self.csv = csv
        self.text = text
    }
}

/// Finds an artifact's comments on the visible versions (pure). The outcome is worked out on every read and never
/// stored: two answers of one question may share the version a comment was made on, and each has its own outcome.
package enum ArtifactCommentReanchor {
    /// The place of every comment over the visible `versions` (ascending). A comment is followed from the version it
    /// was made on to the last one; once one of them lacks its passage it is outdated, also when the passage comes
    /// back later, so an old comment never silently re-attaches. A row stored as `outdated` (older builds) stays so.
    package static func places(
        _ comments: [ArtifactComment], versions: [ArtifactVersionText]
    ) -> [Int64: ArtifactCommentPlace] {
        var read: [Int: String] = [:]
        func text(_ version: ArtifactVersionText) -> String {
            if let text = read[version.version] { return text }
            let text = version.text()
            read[version.version] = text
            return text
        }
        return Dictionary(comments.map { ($0.id, place($0, versions: versions, text: text)) }) { first, _ in first }
    }

    private static func place(
        _ comment: ArtifactComment, versions: [ArtifactVersionText], text: (ArtifactVersionText) -> String
    ) -> ArtifactCommentPlace {
        guard let own = versions.firstIndex(where: { $0.version == comment.artifactVersion }) else { return .hidden }
        if comment.status == .outdated { return .outdated }
        var place = ArtifactCommentPlace.outdated
        for version in versions[own...] {
            let text = text(version)
            // Only a comment made on a table can be anchored on raw CSV.
            guard let found = comment.anchor.locate(in: text, csv: versions[own].csv && version.csv) else { return .outdated }
            place = .live(NSRange(found, in: text))
        }
        return place
    }
}
