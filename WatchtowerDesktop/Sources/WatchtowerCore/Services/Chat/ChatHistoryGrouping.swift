import ChatWire
import Foundation

package enum ChatHistorySectionKind: Int, CaseIterable, Sendable {
    case waiting, pinned, recent, older

    package var title: String {
        switch self {
        case .waiting: "Waiting for you"
        case .pinned: "Pinned"
        case .recent: "Recent"
        case .older: "Older"
        }
    }
}

package struct ChatHistorySection: Identifiable, Equatable, Sendable {
    package let kind: ChatHistorySectionKind
    package let items: [ChatList.Conversation]
    package var id: ChatHistorySectionKind { kind }
}

/// The Chats panel's groups (spec 2026-10-26 §6) over the engine's list: WAITING FOR YOU (an approval waits, the oldest
/// first; such a chat is listed only here), PINNED, RECENT (updated within `recentDays` calendar days of today) and
/// the folded older rest, newest first inside each. Pure: `now` and `calendar` are injected. Empty sections are
/// omitted.
package enum ChatHistoryGrouping {
    /// A chat updated this many calendar days ago (or fewer) is recent.
    package static let recentDays = 7

    /// What a chat's section and its place there are read from. A frozen panel passes the one it kept.
    package struct Placement: Equatable, Sendable {
        package var waits: Bool
        package var pinned: Bool
        package let updatedAt: Date
        package let pendingAt: Date?

        package init(_ conv: ChatList.Conversation) {
            waits = conv.state == .waiting
            pinned = conv.pinned
            updatedAt = conv.updatedAt
            pendingAt = conv.pendingAt
        }
    }

    package static func group(
        _ items: [ChatList.Conversation],
        now: Date,
        calendar: Calendar,
        placement: (ChatList.Conversation) -> Placement = Placement.init
    ) -> [ChatHistorySection] {
        var buckets: [ChatHistorySectionKind: [(conv: ChatList.Conversation, place: Placement)]] = [:]
        for item in items {
            let place = placement(item)
            buckets[kind(of: place, now: now, calendar: calendar), default: []].append((item, place))
        }
        return ChatHistorySectionKind.allCases.compactMap { kind in
            guard let list = buckets[kind], !list.isEmpty else { return nil }
            let sorted = list.sorted { kind == .waiting ? waitsLonger($0.place, $1.place) : $0.place.updatedAt > $1.place.updatedAt }
            return ChatHistorySection(kind: kind, items: sorted.map(\.conv))
        }
    }

    /// The oldest approval first; without a time (an older engine) last, the newest change first.
    private static func waitsLonger(_ lhs: Placement, _ rhs: Placement) -> Bool {
        let left = lhs.pendingAt ?? .distantFuture
        let right = rhs.pendingAt ?? .distantFuture
        return left == right ? lhs.updatedAt > rhs.updatedAt : left < right
    }

    package static func kind(of conv: ChatList.Conversation, now: Date, calendar: Calendar) -> ChatHistorySectionKind {
        kind(of: Placement(conv), now: now, calendar: calendar)
    }

    private static func kind(of place: Placement, now: Date, calendar: Calendar) -> ChatHistorySectionKind {
        if place.waits { return .waiting }
        if place.pinned { return .pinned }
        let from = calendar.startOfDay(for: place.updatedAt)
        let to = calendar.startOfDay(for: now)
        let days = calendar.dateComponents([.day], from: from, to: to).day ?? 0
        return days <= recentDays ? .recent : .older
    }
}
