import SwiftUI
import WatchtowerCore

/// Home's Watchman block (Home switches spec, "5 · Watchman"), as tall as
/// its content: the title and last night in one line, which opens the
/// journal — the Inbox's Watchman entry (`AppState.openWatchmanJournal`;
/// the project console is gone, #3058) — with "Journal ›" on the right; a quiet night says
/// so. A failed read says so with Retry (C11), never the quiet line and
/// never Turn On. With Watchman off (on for no workbench) it says what
/// Watchman does, with **Turn On** — Home's only `.kitPrimary` (C7) — which
/// opens Project setup at Watchman of the most recently used workbench; Journal › hides.
struct WatchmanHomeRow: View {
    /// nil: nothing decided or parked last night (or tonight).
    let counts: WatchmanNightCounts?
    var off = false
    /// The read threw; wins over `off` and the quiet line.
    var failed = false
    let onOpen: () -> Void
    var onTurnOn: () -> Void = {}
    var onRetry: () -> Void = {}

    static let offLine = "Watchman decides for the sessions you hand to it."
    static let quietLine = "Quiet night, nothing to decide."
    static let failedLine = "Couldn't read last night."

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            if off && !failed {
                HomeZoneTitle(title: "Watchman")
                    .homeZoneInset()
                offRow
            } else {
                HStack(alignment: .center, spacing: Spacing.regular) {
                    HomeZoneTitle(title: "Watchman")
                    line
                    Spacer(minLength: Spacing.regular)
                    Button("Journal ›", action: onOpen)
                        .buttonStyle(.kitQuiet)
                        .controlSize(.small)
                }
                .homeZoneInset()
            }
        }
        .padding(.vertical, Spacing.medium)
        .padding(.horizontal, Spacing.small)
        .frame(maxWidth: .infinity, alignment: .topLeading)
        // Only D14 (Learn hidden) gives it Numbers' height; its line stays on top.
        .homeZoneFill()
        .card()
    }

    /// The night, the quiet line or the failure, after the title.
    @ViewBuilder
    private var line: some View {
        if failed {
            HStack(spacing: Spacing.regular) {
                Image(systemName: "exclamationmark.triangle")
                    .foregroundStyle(Tone.warning)
                    .accessibilityHidden(true)
                Text(Self.failedLine)
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                Button("Retry", action: onRetry)
                    .buttonStyle(.kitSecondary)
                    .controlSize(.small)
            }
        } else if let counts {
            Button(action: onOpen) {
                HStack(alignment: .firstTextBaseline, spacing: Spacing.small) {
                    Image(systemName: WatchmanStyle.icon)
                        .foregroundStyle(WatchmanJournalStyle.tone)
                        .accessibilityHidden(true)
                    // Wraps in Home's narrow column (~352 pt) rather than
                    // cutting off the merges part.
                    Text(Self.nightLine(counts))
                        .font(.callout)
                        .multilineTextAlignment(.leading)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            .buttonStyle(.plain)
            .accessibilityHint("Opens the journal")
        } else {
            Text(Self.quietLine)
                .font(.callout)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
    }

    /// "Night: 4 decisions · 1 unsure · 2 merges wait for you" with the
    /// unsure and merges parts amber (`Tone.warning`); either left out at 0.
    static func nightLine(_ counts: WatchmanNightCounts) -> AttributedString {
        let parts = WatchmanJournalCopy.homeRowParts(counts)
        var line = AttributedString(parts.decisions)
        for part in [parts.unsure, parts.merges].compactMap({ $0 }) {
            line += AttributedString(" · ")
            var amber = AttributedString(part)
            amber.foregroundColor = Tone.warning
            line += amber
        }
        return line
    }

    /// What Watchman does, with Turn On on the right.
    private var offRow: some View {
        HStack(alignment: .center, spacing: Spacing.regular) {
            Text(Self.offLine)
                .font(.callout)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: Spacing.regular)
            Button("Turn On", action: onTurnOn)
                .buttonStyle(.kitPrimary)
                .controlSize(.small)
        }
        .homeZoneInset()
    }
}
