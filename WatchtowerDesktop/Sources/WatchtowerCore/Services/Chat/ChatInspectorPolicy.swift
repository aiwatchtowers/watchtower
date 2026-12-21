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

/// The rule for sharing the one `.inspector` slot between the artifact panel,
/// the sources panel and the agent browser's:
/// - they are independent — opening one never closes the other, so an
///   artifact that was open (with its version pick) is still there when the
///   owner switches back from Sources, and vice versa;
/// - the tab the owner (or a streaming artifact) opened last is shown;
/// - closing the shown panel falls back to another one that is open;
/// - dismissing the whole inspector closes them all.
package enum ChatInspectorPolicy {
    /// The panel to show, or nil when the inspector is closed.
    package static func visibleMode(
        preferred: ChatInspectorMode,
        artifactOpen: Bool,
        sourcesOpen: Bool,
        browserOpen: Bool = false
    ) -> ChatInspectorMode? {
        let open = openModes(artifactOpen: artifactOpen, sourcesOpen: sourcesOpen, browserOpen: browserOpen)
        return open.contains(preferred) ? preferred : open.first
    }

    /// The open panels, in the order of their tabs.
    package static func openModes(artifactOpen: Bool, sourcesOpen: Bool, browserOpen: Bool) -> [ChatInspectorMode] {
        let panels: [(mode: ChatInspectorMode, isOpen: Bool)] = [
            (.artifacts, artifactOpen), (.sources, sourcesOpen), (.browser, browserOpen)
        ]
        return panels.filter(\.isOpen).map(\.mode)
    }

    /// Tabs appear only when more than one panel is open.
    package static func showsTabs(artifactOpen: Bool, sourcesOpen: Bool, browserOpen: Bool = false) -> Bool {
        openModes(artifactOpen: artifactOpen, sourcesOpen: sourcesOpen, browserOpen: browserOpen).count > 1
    }
}
