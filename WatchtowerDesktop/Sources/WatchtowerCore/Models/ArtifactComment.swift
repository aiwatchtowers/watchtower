import Foundation
import GRDB

/// One `chat_artifact_comments` row (goose migration 00082): the owner's
/// comment on a passage of an AI Chat artifact. It belongs to the
/// (conversation, key): `artifactVersion` is the version it was made on, and
/// where it stands on the versions shown now is worked out on every read,
/// never stored (`ArtifactCommentReanchor`).
package struct ArtifactComment: FetchableRecord, Decodable, Identifiable, Equatable, Sendable {
    package enum Status: String, Decodable, Sendable {
        /// Written, not sent yet — the owner's private draft.
        case open
        /// Went out in an owner chat message.
        case sent
        case resolved
        /// Written by older builds when its quote was gone from the latest
        /// version; now that is a place, not a status.
        case outdated
    }

    package let id: Int64
    package let conversationID: Int64
    package let artifactKey: String
    package let artifactVersion: Int
    package let body: String
    package let anchorQuote: String
    package let anchorPrefix: String
    package let anchorSuffix: String
    package let anchorHeading: String
    package let status: Status
    package let createdAt: Double
    package let sentAt: Double?

    package enum CodingKeys: String, CodingKey {
        case id, body, status
        case conversationID = "conversation_id"
        case artifactKey = "artifact_key"
        case artifactVersion = "artifact_version"
        case anchorQuote = "anchor_quote"
        case anchorPrefix = "anchor_prefix"
        case anchorSuffix = "anchor_suffix"
        case anchorHeading = "anchor_heading"
        case createdAt = "created_at"
        case sentAt = "sent_at"
    }

    package var anchor: CommentAnchor {
        CommentAnchor(quote: anchorQuote, prefix: anchorPrefix, suffix: anchorSuffix, heading: anchorHeading)
    }

    /// What `CommentThreadView` shows: the quote and the owner's one comment.
    /// `outdated`: its quote is gone from the versions shown.
    package func content(outdated: Bool) -> CommentThreadContent {
        CommentThreadContent(
            id: id,
            quote: anchorQuote,
            statusNote: outdated ? Self.note(.outdated) : Self.note(status),
            entries: [CommentThreadContent.Entry(id: id, author: "You", body: body)]
        )
    }

    private static func note(_ status: Status) -> String {
        switch status {
        case .open: "Not sent yet"
        case .sent: "Sent to the assistant"
        case .resolved: "Resolved"
        case .outdated: "Outdated — the quoted text changed"
        }
    }
}
