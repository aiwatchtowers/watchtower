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
    /// Where the session is taken back: it has no Take back of its own.
    let takeBackHelp: String?
    /// In a split the line is its icon.
    let isCompact: Bool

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
        .help([line.words, takeBackHelp].compactMap(\.self).joined(separator: "\n"))
        .accessibilityLabel(line.words)
    }
}
