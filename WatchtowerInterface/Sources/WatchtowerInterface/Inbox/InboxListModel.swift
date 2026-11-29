import Foundation

/// The Inbox list as the Mac's list panel, the phone's Inbox and Home's
/// "Waiting for you" draw it (Inbox redesign spec §2, §3, §5; plan P1–P4):
/// Waiting for you, Today and Earlier, each in the feed's order. Groups are
/// Go's (`Card.group`), never re-derived here; only a card from an older
/// tower, which sends none, is grouped from its stamp (`InboxGrouping`).
///
/// The list moves from Today to Earlier at midnight because the feed is
/// rebuilt, not because this model watches the clock: the Mac re-reads it on
/// the Inbox's 30 s poll while the Inbox is on screen and on entering the
/// Inbox; the phone gets the hub's 60 s full diff, which rebuilds `group`
/// past midnight.
public struct InboxListModel: Equatable, Sendable {
    /// At most this many thread rows of one card are drawn before its fold (P3a).
    public static let threadRowsShown = 5

    public let filter: InboxListFilter
    /// "All", "Needs approval", "Waiting for me", a folder's title.
    public let title: String
    /// Waiting for you, Today, Earlier; an empty one left out.
    public let groups: [InboxListGroup]
    /// The phone's "N more waiting — open on the Mac": the waiting rows the
    /// hub's limit cut (`FolderMore.waiting`). nil on the Mac, which reads
    /// with no limit, and for Waiting for me, whose cut cards are not named.
    public let waitingMoreLine: String?

    /// `expanding` holds the cards whose "▸ N more threads" fold is open (P3a).
    public init(
        feed: Feed,
        filter: InboxListFilter,
        platform: Platform,
        hidden: InboxHiddenRows,
        now: Date,
        timeZone: TimeZone = .current,
        expanding: Set<String> = []
    ) {
        self.filter = filter
        let scope = InboxListScope(feed.folders, filter: filter)
        title = scope.title
        var byGroup: [CardGroup: [Card]] = [:]
        for card in feed.cards where !hidden.isHidden(card.id) {
            let group = InboxGrouping.group(of: card, now: now, timeZone: timeZone)
            if scope.lists(card, group: group) { byGroup[group, default: []].append(card) }
        }
        groups = [
            Self.waitingGroup(byGroup[.waiting] ?? [], hidden: hidden, now: now, timeZone: timeZone, expanding: expanding),
            Self.sessionGroup(.today, byGroup[.today] ?? [], now: now, timeZone: timeZone),
            Self.sessionGroup(.earlier, byGroup[.earlier] ?? [], now: now, timeZone: timeZone)
        ].compactMap { $0 }
        let cutWaiting = platform == .phone ? scope.cutWaiting(feed.more ?? []) : nil
        waitingMoreLine = cutWaiting.flatMap { $0 > 0 ? TowerText.waitingMore($0) : nil }
    }

    /// Approvals, then reminders, then the rest (P4), each rank in the feed's
    /// order. A card with waiting ref rows becomes one row per row (P3),
    /// five at most before its fold unless it is in `expanding` (P3a). The
    /// count is the rows that wait, folded or not: `Σ Card.waiting`, less
    /// the rows hidden on `ok`.
    private static func waitingGroup(
        _ cards: [Card],
        hidden: InboxHiddenRows,
        now: Date,
        timeZone: TimeZone,
        expanding: Set<String>
    ) -> InboxListGroup? {
        let ranked = cards.filter(isApproval) + cards.filter { !isApproval($0) && $0.cardKind == .reminder }
            + cards.filter { !isApproval($0) && $0.cardKind != .reminder }
        var entries: [InboxListEntry] = []
        var folds: [InboxThreadFold] = []
        var count = 0
        for card in ranked {
            if isApproval(card) {
                entries.append(.approval(card, now: now))
                count += card.waiting
                continue
            }
            if card.cardKind == .reminder {
                entries.append(.reminder(card, now: now, timeZone: timeZone))
                count += card.waiting
                continue
            }
            let waitingRefs = card.refFacts.filter { $0.open && $0.waits }
            guard !waitingRefs.isEmpty else {
                entries.append(.waitingCard(card, now: now))
                count += card.waiting
                continue
            }
            let rows = waitingRefs.filter { !hidden.isHidden(InboxRefRowModel.key($0)) }
            let shown = expanding.contains(card.id) ? rows : Array(rows.prefix(threadRowsShown))
            entries += shown.map { InboxListEntry.thread(card, ref: $0, now: now) }
            if shown.count < rows.count { folds.append(InboxThreadFold(cardID: card.id, hidden: rows.count - shown.count)) }
            count += rows.count
        }
        guard !entries.isEmpty else { return nil }
        return InboxListGroup(group: .waiting, title: TowerText.waitingForYou, count: count, entries: entries, folds: folds)
    }

    private static func sessionGroup(_ group: CardGroup, _ cards: [Card], now: Date, timeZone: TimeZone) -> InboxListGroup? {
        guard !cards.isEmpty else { return nil }
        let entries = cards.map { InboxListEntry.session($0, now: now, timeZone: timeZone) }
        let title = group == .today ? TowerText.today : TowerText.earlier
        return InboxListGroup(group: group, title: title, count: entries.count, entries: entries, folds: [])
    }

    private static func isApproval(_ card: Card) -> Bool {
        card.approval != nil || card.cardKind == .approvalNative
    }
}

/// One group of the list.
public struct InboxListGroup: Equatable, Sendable {
    public let group: CardGroup
    /// "Waiting for you", "Today", "Earlier".
    public let title: String
    /// The header's number: the rows that wait (folded ones included) for
    /// Waiting for you, the cards for Today and Earlier.
    public let count: Int
    public let entries: [InboxListEntry]
    /// The "▸ N more threads" folds, each drawn after its card's last shown row.
    public let folds: [InboxThreadFold]
}

/// A card's folded thread rows (P3a): drawn after the card's 5th thread row.
public struct InboxThreadFold: Equatable, Sendable {
    public let cardID: String
    public let hidden: Int

    public init(cardID: String, hidden: Int) {
        self.cardID = cardID
        self.hidden = hidden
    }
}

/// A card's group as the list draws it.
enum InboxGrouping {
    /// `Card.group` as Go set it. A card from an older tower carries none (or
    /// a newer tower's value this build does not know): it waits while
    /// `waiting > 0`, else it is Today when its stamp falls on `now`'s day in
    /// `timeZone`, else Earlier (an unparseable or empty stamp included).
    static func group(of card: Card, now: Date, timeZone: TimeZone) -> CardGroup {
        switch card.group {
        case .waiting, .today, .earlier:
            return card.group
        case .unknown:
            if card.waiting > 0 { return .waiting }
            let isToday = InboxTime.parse(card.stamp).map { InboxTime.isSameDay($0, now, timeZone: timeZone) } ?? false
            return isToday ? .today : .earlier
        }
    }
}

/// Which cards a filter lists (P1, P2), over the shown folders only.
private struct InboxListScope {
    let filter: InboxListFilter
    let title: String
    private let tree: InboxFolderTree
    private let approvalsID: Int64?

    init(_ folders: [Folder], filter: InboxListFilter) {
        self.filter = filter
        tree = InboxFolderTree(folders)
        let shown = InboxFolderTree.shown(folders)
        approvalsID = shown.first { $0.kind == .approvals }?.id
        switch filter {
        case .all: title = TowerText.filterAll
        case .needsApproval: title = TowerText.needsApproval
        case .waitingForMe: title = TowerText.waitingForMe
        case .folder(let id): title = shown.first { $0.id == id }?.title ?? ""
        }
    }

    func lists(_ card: Card, group: CardGroup) -> Bool {
        guard let drawn = tree.drawnID(of: card.folderID) else { return false }
        switch filter {
        case .all: return drawn == tree.root?.id || drawn == approvalsID || group == .waiting
        case .needsApproval: return drawn == approvalsID
        case .waitingForMe: return card.automation?.builtinID == "waiting-for-me" || card.legacy?.kind == .messages
        case .folder(let id): return drawn == id
        }
    }

    /// The waiting rows the limit cut from the listed folders (`FolderMore`
    /// of Limit's cut, group ""; the Earlier fold never waits). nil for
    /// Waiting for me, whose cut cards are not named.
    func cutWaiting(_ more: [FolderMore]) -> Int? {
        if filter == .waitingForMe { return nil }
        return more.filter { $0.group != "earlier" }.reduce(0) { sum, entry in
            guard let drawn = tree.drawnID(of: entry.folderID) else { return sum }
            switch filter {
            case .all, .waitingForMe: return sum + entry.waiting
            case .needsApproval: return drawn == approvalsID ? sum + entry.waiting : sum
            case .folder(let id): return drawn == id ? sum + entry.waiting : sum
            }
        }
    }
}
