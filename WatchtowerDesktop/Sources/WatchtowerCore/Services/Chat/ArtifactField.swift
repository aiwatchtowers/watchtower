import WatchtowerChatText

/// One header field of a draft message artifact.
package struct ArtifactField: Equatable, Sendable {
    package let name: String
    package let value: String

    /// A draft message's header fields, empty values left out; none for
    /// other kinds.
    package static func fields(of draft: ArtifactDraft) -> [Self] {
        let items: [(String, String?)] = switch draft.kind {
        case "email": [("To", draft.meta["to"]), ("Cc", draft.meta["cc"]), ("Subject", draft.meta["subject"])]
        case "slack": [("Channel", draft.meta["channel"] ?? draft.meta["permalink"])]
        case "event": [("Start", draft.meta["start"]), ("End", draft.meta["end"]),
                       ("Attendees", draft.meta["attendees"]), ("Location", draft.meta["location"])]
        default: []
        }
        return items.compactMap { name, value in
            guard let value, !value.isEmpty else { return nil }
            return Self(name: name, value: value)
        }
    }
}
