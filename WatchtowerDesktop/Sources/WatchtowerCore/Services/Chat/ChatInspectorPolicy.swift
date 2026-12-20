import Foundation
import WatchtowerChatText

/// The chat's right-side inspector shows one of these panels.
package enum ChatInspectorMode: String, CaseIterable, Equatable, Sendable {
    case artifacts
    case sources
    /// The agent browser of this chat (#3215).
    case browser
}

/// The sources panel's content: one finished answer's deduplicated sources.
package struct ChatSourcesSelection: Equatable, Sendable {
    package let messageID: Int64
    package let sources: [ChatSource]

    package init(messageID: Int64, sources: [ChatSource]) {
        self.messageID = messageID
        self.sources = ChatSource.dedupe(sources)
    }

    /// The selection re-read from the visible thread: nil once its message
    /// left the active branch (a ‹ › variant switch, an edit) or has no
    /// sources any more — the panel never shows a hidden answer's sources.
    package func refreshed(in thread: [ChatThreadItem]) -> Self? {
        guard let item = thread.first(where: { $0.id == messageID }), !item.sources.isEmpty else { return nil }
        return Self(messageID: messageID, sources: item.sources)
    }
}

/// What the Artifacts tab shows in one chat.
package enum ChatArtifactsPlace: Equatable, Sendable {
    case list
    case artifact(key: String)
}

/// The rule for the one `.inspector` slot of the Chats tab. "Open" and "something is selected" are two things:
/// - the panel opens and closes as a whole; what is in its tabs stays, so an artifact (with its version pick) is still
///   there when the owner comes back from Sources, or opens the panel again;
/// - Artifacts and Sources are always there, with nothing selected too; Browser while this chat has one to show;
/// - the tab the owner (or an artifact being written) opened last is shown.
package enum ChatInspectorPolicy {
    /// The tab to show, or nil when the panel is closed.
    package static func visibleMode(isOpen: Bool, preferred: ChatInspectorMode, offersBrowser: Bool) -> ChatInspectorMode? {
        guard isOpen else { return nil }
        return modes(offersBrowser: offersBrowser).contains(preferred) ? preferred : .artifacts
    }

    /// The tabs, in their order.
    package static func modes(offersBrowser: Bool) -> [ChatInspectorMode] {
        offersBrowser ? [.artifacts, .sources, .browser] : [.artifacts, .sources]
    }

    /// The header's button opens the list; where the Artifacts tab shows already it closes the panel.
    package static func headerButtonCloses(showing mode: ChatInspectorMode?) -> Bool {
        mode == .artifacts
    }
}
