import Foundation
import WatchtowerInterface

/// The sidebar's Inbox badge from the tower: Go's New count, never a Swift count.
extension ActionStripViewModel {
    /// The sidebar's Inbox badge from the tower (`sidebarBadge`); nil without a feed.
    package var towerBadge: Int? {
        towerFeed.map(Self.sidebarBadge)
    }

    /// The open Inbox's badge (`towerBadge`), its feed read again first
    /// when the last answer is `maxAge` old or more: a quiet database sends
    /// no `changed` event, yet a row that ages past 7 days must leave the
    /// badge and the list (Home switches C6). A failed re-read keeps the
    /// last feed's badge. Nil while the Inbox is closed or before an answer.
    package func openFeedBadge(maxAge: TimeInterval) async -> Int? {
        guard let feedLoader, feedLoader.isOpen else { return nil }
        if let answeredAt = feedLoader.answeredAt, feedLoader.clock().timeIntervalSince(answeredAt) >= maxAge {
            feedLoader.reload()
            while let read = feedLoader.pendingRead { await read.value }
        }
        return towerBadge
    }

    /// The sidebar's Inbox badge in `feed`: only what waits on the owner
    /// and is New, the visible folders' `waiting − waitingOlder` summed
    /// (`InboxRootModel.newBadge`, Home switches spec D7: Go decides what
    /// is Older), never the unread plain cards a folder's `count` also holds.
    nonisolated package static func sidebarBadge(_ feed: Feed) -> Int {
        InboxRootModel(feed: feed, platform: .mac).newBadge
    }
}
