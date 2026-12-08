import Foundation

/// The calendar event behind a Brief of the day row.
package enum FeedRef: Hashable, Sendable {
    case event(String)
}

/// One meeting of the day: the one in progress, a later one, or the next day's.
package struct FeedEvent: Equatable, Identifiable, Sendable {
    package let id: FeedRef
    package let start: Date
    package let end: Date
    package let title: String
    /// "Meeting", "in N min", "until HH:mm".
    package let chip: String
    package let prepReady: Bool
    package let isNext: Bool
    package let isOngoing: Bool
    package let link: HomeLink

    package init(
        id: FeedRef,
        start: Date,
        end: Date,
        title: String,
        chip: String,
        prepReady: Bool,
        isNext: Bool,
        isOngoing: Bool,
        link: HomeLink
    ) {
        self.id = id
        self.start = start
        self.end = end
        self.title = title
        self.chip = chip
        self.prepReady = prepReady
        self.isNext = isNext
        self.isOngoing = isOngoing
        self.link = link
    }
}

/// A feed source, for naming the ones whose read failed.
package enum FeedSource: CaseIterable, Hashable, Sendable {
    case targets, calendar
}

/// One of the owner's targets due today or overdue: the brief's "Due today".
package struct FeedDue: Equatable, Identifiable, Sendable {
    package let id: Int
    package let title: String
    /// Due before now (a past day, or a time already gone today).
    package let overdue: Bool

    package init(id: Int, title: String, overdue: Bool) {
        self.id = id
        self.title = title
        self.overdue = overdue
    }

    package var link: HomeLink { .target(id: id) }
}

/// The first later day with meetings.
package struct FeedDay: Equatable, Sendable {
    /// "Tomorrow", or the weekday ("Monday").
    package let title: String
    package let events: [FeedEvent]

    package init(title: String, events: [FeedEvent]) {
        self.title = title
        self.events = events
    }
}

/// Brief of the day's local half (Inbox redesign spec §5): today's
/// meetings and targets due, and the next day with meetings, read from the
/// calendar and the targets directly. Today's brief itself comes from Go.
package struct HomeFeed: Equatable, Sendable {
    package let ongoing: FeedEvent?
    package let laterToday: [FeedEvent]
    /// Targets due today or overdue, oldest due first.
    package let due: [FeedDue]
    /// Targets due tomorrow, in due order: Tomorrow's "Due tomorrow:".
    package let dueTomorrow: [FeedDue]
    package let nextDay: FeedDay?
    /// A source whose read failed (logged); never an all-clear.
    package let failed: Set<FeedSource>

    package init(
        ongoing: FeedEvent?,
        laterToday: [FeedEvent],
        due: [FeedDue] = [],
        dueTomorrow: [FeedDue] = [],
        nextDay: FeedDay?,
        failed: Set<FeedSource>
    ) {
        self.ongoing = ongoing
        self.laterToday = laterToday
        self.due = due
        self.dueTomorrow = dueTomorrow
        self.nextDay = nextDay
        self.failed = failed
    }
}
