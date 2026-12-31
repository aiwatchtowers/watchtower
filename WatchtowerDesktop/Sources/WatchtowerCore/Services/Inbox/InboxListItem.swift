import Foundation
import WatchtowerInterface

/// One row of the Inbox list.
package enum InboxListItem: Identifiable, Equatable, Sendable {
    case proposal(AgentAction)
    case reminder(Reminder)
    case output(AutomationOutputCard)
    case day(InboxDayCard)
    case track(InboxTrackCard)
    case idea(Idea)
    case message(HomeFeedInboxRow)
    case builtinNotice(BuiltinUpgradeNotice)

    package var id: InboxSelection {
        switch self {
        case let .proposal(action): .proposal(action.id)
        case let .reminder(reminder): .reminder(reminder.id)
        case let .output(card): .output(card.id)
        case let .day(card): .day(card.date)
        case let .track(card): .track(card.track.id)
        case let .idea(idea): .idea(idea.id)
        case let .message(row): .message(row.item.id)
        case let .builtinNotice(notice): .builtinNotice(notice.builtinID)
        }
    }
}

/// One titled block of a legacy entry's list.
package struct InboxSection: Equatable, Sendable {
    package let title: String
    package let items: [InboxListItem]
    /// The fold this block is, opened by the owner on demand: its title
    /// shows even while `items` is empty (folded). Nil for a plain block.
    package let fold: Fold?
    /// When each listed track last had news (Go's `stamp`, which also groups
    /// and sorts them): after a clearing, the local record's time also moves
    /// with a custom watch's scan that found nothing.
    package let newsAt: [InboxSelection: Date]

    /// The blocks closed at first, last in their list, in this order.
    package enum Fold: Equatable, Sendable {
        /// Track my threads' stopped (dismissed) tracks.
        case stopped
        /// Tracks and ideas with nothing new since the Inbox was cleared
        /// (`LegacyItem.older`); their rows carry no unread mark.
        case older
    }

    package init(title: String, items: [InboxListItem], fold: Fold? = nil, newsAt: [InboxSelection: Date] = [:]) {
        self.title = title
        self.items = items
        self.fold = fold
        self.newsAt = newsAt
    }

    /// A fold's block: its title counts `items`, which it lists while open.
    package init(_ fold: Fold, of items: [InboxListItem], newsAt: [InboxSelection: Date] = [:], isOpen: Bool) {
        let title = switch fold {
        case .stopped: TowerText.stopped(items.count)
        case .older: TowerText.older(items.count)
        }
        self.init(title: title, items: isOpen ? items : [], fold: fold, newsAt: newsAt)
    }
}

package extension InboxSection {
    /// The row to open once `id` left the list (Done, Dismiss, Snooze): the
    /// one below it, or the one above when it was the last; nil when it was
    /// alone or is not listed.
    static func selection(after id: InboxSelection, in sections: [InboxSection]) -> InboxSelection? {
        let ids = sections.flatMap(\.items).map(\.id)
        guard let index = ids.firstIndex(of: id) else { return nil }
        if index + 1 < ids.count { return ids[index + 1] }
        return index > 0 ? ids[index - 1] : nil
    }
}
