import Foundation
import WatchtowerInterface

/// Home's "Dismiss all older than 30 days" (Home switches spec §1, D6): the
/// proposals one feed read would reject. Every pending approval row of the
/// waiting group under All (New rows and the Older fold, native cards and
/// rows the Needs approval recipe draws) whose stamp is more than 30 × 24 h
/// before the read's `BuiltAt`, oldest first. Reminders, thread rows,
/// waiting artifacts and failed approvals are never in it. The 30-day rule is
/// this plan's own over Go's stamps; the 7-day split stays Go's alone.
package enum HomeDismissPlan {
    /// How old a proposal must be to be dismissed: 30 × 24 h.
    package static let age: TimeInterval = 30 * 24 * 3600

    /// The proposal ids `feed` plans, oldest first and unique; empty when
    /// its `BuiltAt` does not parse. Pure: the plan is the feed's alone.
    package static func ids(_ feed: Feed) -> [Int64] {
        guard let builtAt = parse(feed.builtAt) else { return [] }
        let cutoff = builtAt.addingTimeInterval(-age)
        let group = InboxListModel(feed: feed, filter: .all, platform: .mac, hidden: InboxHiddenRows(), now: builtAt)
            .groups.first { $0.group == .waiting }
        let entries = (group?.entries ?? []) + (group?.olderFold?.entries ?? [])
        let cards = Dictionary(feed.cards.map { ($0.id, $0) }) { first, _ in first }
        let planned: [(id: Int64, stamp: Date)] = entries.compactMap { entry in
            guard entry.cardClass == .approval, let stamp = entry.stamp, stamp < cutoff,
                  let card = cards[entry.cardID], card.approval?.status == "pending",
                  let id = actionID(card) else { return nil }
            return (id, stamp)
        }
        var seen: Set<Int64> = []
        return planned.enumerated()
            .sorted { lhs, rhs in
                lhs.element.stamp != rhs.element.stamp ? lhs.element.stamp < rhs.element.stamp : lhs.offset < rhs.offset
            }
            .map(\.element.id)
            .filter { seen.insert($0).inserted }
    }

    /// The proposal an approval card decides, as Go names it
    /// (`InboxApprovalModel.target(of:)`): a native card's own `a<id>`, a
    /// recipe card's `Approval.actionID`; an older tower's recipe card
    /// without that id falls back to its one action ref.
    private static func actionID(_ card: Card) -> Int64? {
        if let target = InboxApprovalModel.target(of: card), target.first == "a" { return Int64(target.dropFirst()) }
        return card.refFacts.first { $0.kind == .action }?.id
    }

    /// RFC 3339, with or without fractional seconds.
    private static func parse(_ stamp: String) -> Date? {
        if let date = try? Date.ISO8601FormatStyle().parse(stamp) { return date }
        return try? Date.ISO8601FormatStyle(includingFractionalSeconds: true).parse(stamp)
    }
}
