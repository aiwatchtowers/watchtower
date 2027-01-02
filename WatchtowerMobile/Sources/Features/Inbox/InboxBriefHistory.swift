import SwiftUI
import WatchtowerDesign
import WatchtowerInterface

/// The brief's History on the phone (Inbox redesign spec §1 "Brief history", C7, mockup final.html §5): the days of
/// `legacy.history`, a page at most, newest first. The hub carries only the root feed, so a past day opens only
/// from its `inbox_brief_day-<date>` record, which it keeps for the 7 newest; a later day, or one whose record is
/// missing, shows its title and "Open on the Mac" ("Open on your tower" on a server hub) and is no link. There is no
/// Older… on the phone.
struct InboxBriefHistory: Equatable {
    /// The days the hub keeps for the phone (Go's `PhoneBriefDays`).
    static let phoneDays = 7
    /// One page of History.
    static let listed = 30

    struct Day: Equatable, Identifiable {
        let date: String
        /// "Fri, Nov 27".
        let label: String
        /// Go's one line of the day ("2 meetings · 1 urgent").
        let title: String
        let unread: Bool
        /// It opens from its record (`InboxRoute.briefDay`).
        let opens: Bool
        /// "Open on the Mac" ("Open on your tower") on a day the phone cannot open.
        let note: String?

        var id: String { date }
    }

    let days: [Day]

    /// `recorded`: the dates the hub keeps a record for; `host`: the hub's kind, named in a closed day's note.
    init(card: InboxCard, recorded: Set<String>, host: TowerHost = .mac) {
        days = (card.legacy?.history ?? []).prefix(Self.listed).enumerated().map { index, day in
            let opens = index < Self.phoneDays && recorded.contains(day.date)
            return Day(
                date: day.date, label: Self.label(day.date), title: day.title, unread: day.unread, opens: opens,
                note: opens ? nil : InboxTowerText.openOnTower(host)
            )
        }
    }

    /// A day's card id, as Go names it.
    static func cardID(_ date: String) -> String {
        "\(prefix)\(date)"
    }

    /// The date of a day's card id (`brief-2026-11-27`); nil for any other id.
    static func date(of cardID: String) -> String? {
        guard cardID.hasPrefix(prefix) else { return nil }
        let date = String(cardID.dropFirst(prefix.count))
        return day(date) == nil ? nil : date
    }

    private static let prefix = "brief-"

    /// "Fri, Nov 27" of "2026-11-27"; the date as given when it does not read.
    static func label(_ date: String) -> String {
        text(date, "EEE, MMM d") ?? date
    }

    /// The day of a brief card in full, "Tuesday, December 8": its id's date, else its stamp's day here.
    static func longLabel(_ card: InboxCard, timeZone: TimeZone = .current) -> String {
        let format = "EEEE, MMMM d"
        if let date = date(of: card.id), let label = text(date, format) { return label }
        return InboxCardRowModel.date(card.stamp).map { text($0, format, timeZone: timeZone) } ?? ""
    }

    /// A civil date ("2026-11-27") in `format`; nil when it does not read.
    static func text(_ date: String, _ format: String) -> String? {
        day(date).map { text($0, format, timeZone: .gmt) }
    }

    private static func text(_ date: Date, _ format: String, timeZone: TimeZone) -> String {
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.timeZone = timeZone
        formatter.dateFormat = format
        return formatter.string(from: date)
    }

    /// A civil date, read at UTC midnight so no zone moves it.
    private static func day(_ date: String) -> Date? {
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.timeZone = TimeZone(identifier: "UTC")
        formatter.dateFormat = "yyyy-MM-dd"
        return formatter.date(from: date)
    }
}

/// The brief screen's HISTORY plate (mockup final.html §5): each day's dot (filled while unread), its date and
/// title; a day that opens pushes its screen, any other reads "Open on the Mac" with no link.
struct InboxBriefHistorySection: View {
    let history: InboxBriefHistory

    var body: some View {
        if !history.days.isEmpty {
            VStack(alignment: .leading, spacing: 0) {
                SectionHeader(InboxPhoneText.historyHeader)
                VStack(spacing: 0) {
                    ForEach(Array(history.days.enumerated()), id: \.element.id) { index, day in
                        if index > 0 {
                            CardRowDivider()
                        }
                        if day.opens {
                            RouteLink(InboxRoute.briefDay(day.date)) { row(day) }
                                .buttonStyle(.plain)
                                .openedRow(InboxRoute.briefDay(day.date), in: .inbox)
                        } else {
                            row(day)
                        }
                    }
                }
                .card(.plain, padding: PhoneStateRow.plateInsets)
            }
            .padding(.horizontal, Spacing.small)
        }
    }

    private func row(_ day: InboxBriefHistory.Day) -> some View {
        FlatRow(
            icon: .session(tone: day.unread ? .blue : .secondary, isRing: !day.unread), title: day.label, titleLineLimit: 1,
            insets: PhoneStateRow.insets
        ) {
            Text(day.title)
        } trailing: {
            if let note = day.note {
                Text(note).font(TypeScale.meta).foregroundStyle(.secondary)
            } else {
                Image(systemName: "chevron.right")
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(.tertiary)
                    .accessibilityHidden(true)
            }
        }
        .accessibilityElement(children: .combine)
    }
}
