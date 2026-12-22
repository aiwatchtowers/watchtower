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

    /// Edits kept with answers that are not on screen, the newest by its title; `others` is how many more there are.
    /// Not `isPlaced`: which answer has them is not known yet, so no way there is told.
    package static func keptEditLine(title: String, others: Int, isPlaced: Bool = true) -> String {
        let more = others == 1 ? "1 more artifact" : "\(others) more artifacts"
        guard isPlaced else {
            return others > 0 ? "Your edits of “\(title)” and \(more) are kept." : "Your edit of “\(title)” is kept."
        }
        guard others > 0 else { return "Your edit of “\(title)” is kept with the other answer. Use ‹ › to go back to it." }
        return "Your edits of “\(title)” and \(more) are kept with other answers. Use ‹ › to go back to them."
    }

    /// Where an edit's artifact is: with the answer on screen, with another one, or not known yet.
    package enum EditPlace: Equatable {
        case thisAnswer, otherAnswer, unknown
    }

    /// An edit whose save failed, out of sight.
    package static func unsavedEditLine(title: String, place: EditPlace) -> String {
        let place = switch place {
        case .thisAnswer: "Open the artifact to try again."
        case .otherAnswer: "It is kept with the other answer. Use ‹ › to go back to it."
        case .unknown: "It is kept."
        }
        return "Couldn't save your edit of “\(title)”. \(place)"
    }

    /// Back from an artifact to the list.
    package static func backTitle(_ count: Int?) -> String {
        guard let count, count > 0 else { return "All" }
        return "All \(count)"
    }
}
