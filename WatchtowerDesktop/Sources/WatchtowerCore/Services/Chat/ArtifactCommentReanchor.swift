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
package struct ArtifactVersionText: Equatable, Sendable {
    package let id: Int64
    package let version: Int
    package let text: String

    package init(id: Int64, version: Int, text: String) {
        self.id = id
        self.version = version
        self.text = text
    }
}

/// Finds an artifact's comments on the visible versions (pure). The outcome is worked out on every read and never
/// stored: two answers of one question may share the version a comment was made on, and each has its own outcome.
package enum ArtifactCommentReanchor {
    /// The place of every comment over the visible `versions` (ascending). A comment is followed from the version it
    /// was made on to the last one; once one of them lacks its passage it is outdated, also when the passage comes
    /// back later, so an old comment never silently re-attaches. A row stored as `outdated` (older builds) stays so.
    /// `csv`: the artifact is a `table` (see `CommentAnchor.locate`).
    package static func places(
        _ comments: [ArtifactComment], versions: [ArtifactVersionText], csv: Bool
    ) -> [Int64: ArtifactCommentPlace] {
        Dictionary(comments.map { ($0.id, place($0, versions: versions, csv: csv)) }) { first, _ in first }
    }

    private static func place(_ comment: ArtifactComment, versions: [ArtifactVersionText], csv: Bool) -> ArtifactCommentPlace {
        guard let own = versions.firstIndex(where: { $0.version == comment.artifactVersion }) else { return .hidden }
        if comment.status == .outdated { return .outdated }
        var place = ArtifactCommentPlace.outdated
        for version in versions[own...] {
            guard let found = comment.anchor.locate(in: version.text, csv: csv) else { return .outdated }
            place = .live(NSRange(found, in: version.text))
        }
        return place
    }
}
