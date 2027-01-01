import SwiftUI
import WatchtowerCore

/// The session that shows the Watchman view of another session's goal, as that session's strip names it
/// (spec 2026-12-31-watchman-sub-sessions-view, Part 3).
struct WatchmanUmbrellaLine {
    /// `With Watchman · “<its title>”`.
    let words: String
    let open: () -> Void
}

/// The strip's line of a session Watchman keeps through its goal (mockup
/// docs/design/mockups/watchman-sub-sessions, 2a, 2b): a click opens the goal's Watchman view.
struct WithWatchmanLink: View {
    let line: WatchmanUmbrellaLine
    /// The session's own instruction, and where it is taken back: it has no Take back of its own.
    let detail: String
    /// In a split the line is its icon.
    let isCompact: Bool
    /// What the Watchman button's menu has for this session itself: a context menu here, actions for VoiceOver.
    let items: WatchmanOwnItems

    var body: some View {
        Group {
            if isCompact {
                Button(action: line.open) { Image(systemName: WatchmanStyle.icon) }
                    .buttonStyle(.kitStrip(width: StripButton.iconWidth, tint: WatchmanArmControl.tone))
            } else {
                Button(action: line.open) {
                    HStack(spacing: Spacing.small) {
                        Image(systemName: WatchmanStyle.icon)
                        // A long title gives way in the middle, so the line ends in its quote. The zero least width
                        // gives up what is left of the words, never the strip's buttons.
                        Text(line.words).lineLimit(1).truncationMode(.middle).frame(minWidth: 0, alignment: .leading)
                    }
                }
                .buttonStyle(KitQuietButtonStyle(label: WatchmanArmControl.tone, truncates: true))
            }
        }
        .contextMenu { items }
        .help(detail.isEmpty ? line.words : "\(line.words)\n\(detail)")
        .accessibilityLabel(line.words)
        .accessibilityActions { items }
    }
}

/// The menu items that act on the session itself, whichever session shows its goal.
struct WatchmanOwnItems: View {
    let editInstruction: () -> Void
    /// nil: there is no journal to open.
    let openJournal: (() -> Void)?

    var body: some View {
        Button(WatchmanArmingCopy.instructionButton, action: editInstruction)
        Button(WatchmanArmingCopy.menuJournal) { openJournal?() }
            .disabled(openJournal == nil)
    }
}
