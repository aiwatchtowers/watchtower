import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// The brief's History segment (Inbox redesign mockup §7, spec C5): its
/// past days newest first, an unread day with its dot, then **Older…** for
/// the 30 before the oldest. A day opens in the Today segment.
struct InboxBriefHistoryList: View {
    let history: [BriefDay]
    /// Go has an older page (`LegacySection.historyMore`).
    let hasOlder: Bool
    /// An older page is shown: **Newest Days** goes back to the first.
    let isPaged: Bool
    let onOpen: (String) -> Void
    let onOlder: () -> Void
    let onNewest: () -> Void

    var body: some View {
        InboxCardColumn {
            VStack(alignment: .leading, spacing: Spacing.small) {
                HStack {
                    Text("PAST DAYS")
                        .font(.caption.weight(.semibold))
                        .foregroundStyle(.secondary)
                    Spacer(minLength: 0)
                    if isPaged {
                        Button("Newest Days", action: onNewest)
                            .buttonStyle(.kitQuiet)
                            .controlSize(.small)
                    }
                }
                if history.isEmpty {
                    Text("No past days yet.")
                        .font(.callout)
                        .foregroundStyle(.secondary)
                }
                ForEach(history, id: \.date) { day in
                    InboxBriefHistoryRow(day: day) { onOpen(day.date) }
                }
                if hasOlder {
                    Button("Older…", action: onOlder)
                        .buttonStyle(.kitQuiet)
                        .controlSize(.small)
                        .padding(.top, Spacing.small)
                }
            }
        }
    }
}

/// One History day: its unread dot, the day ("Fri, Nov 27") and its line.
struct InboxBriefHistoryRow: View {
    let day: BriefDay
    let open: () -> Void

    var body: some View {
        Button(action: open) {
            HStack(spacing: Spacing.regular) {
                PanelDotView(dot: day.unread ? .filled(InboxTone.blue.color) : .hollow,
                             label: day.unread ? "Unread" : nil)
                Text(InboxCardCrumbs.dayLabel(day.date))
                    .font(.callout.weight(.medium))
                Text(day.title)
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                Spacer(minLength: 0)
            }
            .padding(.vertical, Spacing.tight)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .help("Open this day")
    }
}
