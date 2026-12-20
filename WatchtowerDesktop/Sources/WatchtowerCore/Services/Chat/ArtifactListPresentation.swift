import Foundation

/// The words of the list of a chat's artifacts.
package enum ArtifactListPresentation {
    /// The one fact a row tells beside its kind: the first that applies.
    package static func fact(_ row: ChatArtifactRow) -> String? {
        if row.edited { return "edited by you" }
        if row.inLastAnswer { return "changed in the last answer" }
        return row.rowCount.map { "\($0) \($0 == 1 ? "row" : "rows")" }
    }

    package static func kindLabel(_ kind: String) -> String {
        switch kind {
        case "table": "Table"
        case "email": "Email draft"
        case "slack": "Slack message draft"
        case "event": "Event"
        case "code": "Code"
        case "html": "Page"
        default: "Document"
        }
    }

    package static func subtitle(_ row: ChatArtifactRow) -> String {
        [kindLabel(row.kind), fact(row)].compactMap { $0 }.joined(separator: " · ")
    }

    /// The version stands out in a row the assistant just changed.
    package static func isNews(_ row: ChatArtifactRow) -> Bool { row.inLastAnswer && !row.edited }

    package static func age(_ row: ChatArtifactRow, now: Date) -> String {
        TimeFormatting.shortAge(from: row.createdAt, now: now)
    }

    /// The chat's header button; no number while there is none to tell.
    package static func buttonTitle(_ count: Int?) -> String {
        guard let count, count > 0 else { return "Artifacts" }
        return count == 1 ? "1 artifact" : "\(count) artifacts"
    }

    /// Back from an artifact to the list.
    package static func backTitle(_ count: Int?) -> String {
        guard let count, count > 0 else { return "All" }
        return "All \(count)"
    }
}
