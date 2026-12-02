import SwiftUI
import WatchtowerCore

/// Home's Watchman tile (spec §5, §10), one height with the other tiles:
/// last night in one line, which opens the journal in the Inbox; a quiet
/// night says so. With Watchman off (on for no workbench) the tile is the
/// Connections-style empty state: what it does and **Turn On**, which opens
/// Settings → Profile → Watchman, where learning starts.
struct WatchmanHomeRow: View {
    /// nil: nothing decided or parked last night (or tonight).
    let counts: WatchmanNightCounts?
    var off = false
    let onOpen: () -> Void
    var onTurnOn: () -> Void = {}

    static let offLine = "Watchman decides for the sessions you hand to it, and writes a journal each night."
    static let quietLine = "Nothing to decide last night."

    var body: some View {
        HomeZone(title: "Watchman", minHeight: HomeTile.minHeight) {
            if !off {
                Button("Journal ›", action: onOpen)
            }
        } content: {
            if off {
                VStack(alignment: .leading, spacing: Spacing.regular) {
                    Text(Self.offLine)
                        .font(.callout)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                    Button("Turn On", action: onTurnOn)
                        .buttonStyle(.kitPrimary)
                        .controlSize(.small)
                }
                .homeZoneInset()
            } else if let counts {
                Button(action: onOpen) {
                    HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                        Image(systemName: WatchmanStyle.icon)
                            .foregroundStyle(WatchmanJournalStyle.tone)
                            .accessibilityHidden(true)
                        Text(WatchmanJournalCopy.homeRow(counts))
                            .font(.callout)
                            .fixedSize(horizontal: false, vertical: true)
                        Spacer(minLength: 0)
                    }
                    .kitRow(isSelected: false)
                }
                .buttonStyle(.plain)
            } else {
                Text(Self.quietLine)
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .homeZoneInset()
            }
        }
    }
}
