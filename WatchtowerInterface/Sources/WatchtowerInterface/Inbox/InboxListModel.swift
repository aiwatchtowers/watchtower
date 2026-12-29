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
    /// hub's limit cut (`FolderMore.waiting`). Under Waiting for me, whose
    /// cut cards are not named, a line with no count while any shown folder
    /// had waiting cards cut. nil on the Mac, which reads with no limit.
    public let waitingMoreLine: String?
    /// "Folded by your rules", after the groups: under All only, and never
    /// before the Inbox is set up. No group of the list holds its card.
    public let folded: InboxFoldedGroup?

    /// `expanding` holds the cards whose "▸ N more threads" fold is open (P3a);
    /// `olderOpen` opens the Older fold (All only; view state, never saved).
    public init(
        feed: Feed,
        filter: InboxListFilter,
        platform: Platform,
        hidden: InboxHiddenRows,
        now: Date,
        timeZone: TimeZone = .current,
        expanding: Set<String> = [],
        olderOpen: Bool = false
    ) {
        self.filter = filter
        let scope = InboxListScope(feed.folders, filter: filter)
        title = scope.title
        var byGroup: [CardGroup: [Card]] = [:]
        for card in feed.cards where card.group != .folded && !hidden.isHidden(card: card) {
            let card = InboxGrouping.normalized(card, now: now, timeZone: timeZone)
            if scope.lists(card) { byGroup[card.group, default: []].append(card) }
        }
        // The Older fold lives only under All (Home switches §8): Needs
        // approval draws every open approval on screen (APPROVAL-01), and
        // Waiting for me and a folder stay as they are.
        let older = filter == .all
            ? OlderSplit(isOpen: olderOpen, cut: platform == .phone ? scope.cutOlder(feed.more ?? []) : 0)
            : nil
        groups = [
            Self.waitingGroup(
                byGroup[.waiting] ?? [], older: older, hidden: hidden, now: now, timeZone: timeZone, expanding: expanding
            ),
            Self.sessionGroup(.today, byGroup[.today] ?? [], now: now, timeZone: timeZone),
            Self.sessionGroup(.earlier, byGroup[.earlier] ?? [], now: now, timeZone: timeZone)
        ].compactMap { $0 }
        waitingMoreLine = platform == .phone ? scope.cutLine(feed.more ?? []) : nil
        folded = filter == .all && feed.setup?.isNew != true ? InboxFoldedGroup(feed: feed, hidden: hidden, now: now, timeZone: timeZone) : nil
    }

    /// How All splits off the rows older than 7 days: whether the fold is
    /// open, and the older part of the waiting rows the hub's limit cut (0 on
    /// the Mac).
    private struct OlderSplit {
        let isOpen: Bool
        let cut: Int
    }

    /// Where a waiting card stands under All (Go's `waitingKindRank`).
    private static func waitingRank(_ card: Card) -> Int {
        switch InboxCardClass(card) {
        case .approval: 0
        case .reminder: 1
        case .other: card.refFacts.contains { $0.top == true && $0.waits } ? 2 : 3
        }
    }

    /// The waiting cards. Under All (`older` set) they are approvals, then
    /// reminders, then a card with a waiting message the owner's rules raise,
    /// then the rest (P4): a stable partition
    /// (Go's `waitingKindRank`), each rank in the feed's order. Go ranks
    /// waiting cards only within one folder (`sortRoot`) and lays the folders
    /// out one after another, root first (`compose`), so All, which merges
    /// folders, is the only place the ranks can meet. Every other filter keeps
    /// the feed's order: Go leaves Needs approval unranked on purpose, natives
    /// above the recipe's cards (`approvalCards`, APPROVAL-01), and an owner
    /// folder or Waiting for me is already in Go's order. A card with waiting
    /// ref rows becomes one row per row in its own slot (P3), five at most
    /// before its fold unless it is in `expanding` (P3a). The count is the rows that wait, folded or not:
    /// `Card.waiting` (Go's `waitingRows`, which counts each document row, so
    /// two rows of one record count two). Once one of a card's waiting refs
    /// is hidden on `ok` the client cannot know how many document rows it
    /// stood for, so the card counts its shown rows: a lower bound the next
    /// feed corrects (a brief under-count after the owner's own press beats
    /// claiming something still waits).
    ///
    /// Under All the rows Go flagged older (`InboxListEntry.older`) leave
    /// their place for the Older fold, in the same ranking and with no
    /// thread cap; a card with new and older thread rows splits by row, and
    /// its thread fold counts only the rows left in place. The header count
    /// is unchanged. The fold's count M has the header's shape over the older
    /// rows (a card's `waitingOlder`, or its shown older rows once one of its
    /// refs is hidden) plus the cut's older part. With no New row the group
    /// stays for the fold, its header then M.
    private static func waitingGroup(
        _ cards: [Card],
        older split: OlderSplit?,
        hidden: InboxHiddenRows,
        now: Date,
        timeZone: TimeZone,
        expanding: Set<String>
    ) -> InboxListGroup? {
        var entries: [InboxListEntry] = []
        var olderEntries: [InboxListEntry] = []
        var folds: [InboxThreadFold] = []
        var count = 0
        var olderCount = 0
        let ordered = split != nil
            ? (0...3).flatMap { rank in cards.filter { waitingRank($0) == rank } }
            : cards
        /// A whole-card row: to the fold when the card is older under All.
        func place(_ entry: InboxListEntry, _ card: Card) {
            count += card.waiting
            if split != nil, entry.older {
                olderEntries.append(entry)
                olderCount += card.waitingOlder
            } else {
                entries.append(entry)
            }
        }
        for card in ordered {
            switch InboxCardClass(card) {
            case .approval:
                place(.approval(card, now: now), card)
                continue
            case .reminder:
                // Done and Snooze hide the reminder's ref row on `ok`.
                if card.refFacts.contains(where: { $0.kind == .reminder && hidden.isHidden(InboxRefRowModel.key($0)) }) { continue }
                place(.reminder(card, now: now, timeZone: timeZone), card)
                continue
            case .other:
                break
            }
            let waitingRefs = card.refFacts.filter { $0.open && $0.waits }
            guard !waitingRefs.isEmpty else {
                if card.waiting > 0 { place(.waitingCard(card, now: now), card) }
                continue
            }
            let rows = waitingRefs.filter { !hidden.isHidden(InboxRefRowModel.key($0)) }
            let partlyHidden = rows.count < waitingRefs.count
            count += partlyHidden ? rows.count : card.waiting
            let olderRows = split != nil ? rows.filter(\.older) : []
            let inPlace = split != nil ? rows.filter { !$0.older } : rows
            let shown = expanding.contains(card.id) ? inPlace : Array(inPlace.prefix(threadRowsShown))
            entries += shown.map { InboxListEntry.thread(card, ref: $0) }
            if shown.count < inPlace.count { folds.append(InboxThreadFold(cardID: card.id, hidden: inPlace.count - shown.count)) }
            if !olderRows.isEmpty {
                olderEntries += olderRows.map { InboxListEntry.thread(card, ref: $0) }
                olderCount += partlyHidden ? olderRows.count : max(card.waitingOlder, olderRows.count)
            }
        }
        let fold = split.flatMap { split -> InboxOlderFold? in
            let total = olderCount + split.cut
            guard !olderEntries.isEmpty || split.cut > 0, total > 0 else { return nil }
            return InboxOlderFold(count: total, isOpen: split.isOpen, entries: olderEntries)
        }
        guard !entries.isEmpty || fold != nil else { return nil }
        // Only the fold left: its header is M, never a 0 beside a fold.
        let header = entries.isEmpty ? fold?.count ?? count : count
        return InboxListGroup(
            group: .waiting, title: TowerText.waitingForYou, count: header, entries: entries, folds: folds, olderFold: fold
        )
    }

    private static func sessionGroup(_ group: CardGroup, _ cards: [Card], now: Date, timeZone: TimeZone) -> InboxListGroup? {
        guard !cards.isEmpty else { return nil }
        let entries = cards.map { InboxListEntry.session($0, now: now, timeZone: timeZone) }
        let title = group == .today ? TowerText.today : TowerText.earlier
        return InboxListGroup(group: group, title: title, count: entries.count, entries: entries, folds: [], olderFold: nil)
    }

}

extension FeedSetup {
    /// The owner has neither set the Inbox up nor skipped it.
    public var isNew: Bool { state == "new" }
}

/// One group of the list.
public struct InboxListGroup: Equatable, Sendable {
    public let group: CardGroup
    /// "Waiting for you", "Today", "Earlier".
    public let title: String
    /// The header's number: for Waiting for you the rows that wait (thread
    /// folds and the Older fold included), but M (the Older fold's count)
    /// when only the fold is left; the cards for Today and Earlier.
    public let count: Int
    public let entries: [InboxListEntry]
    /// The "▸ N more threads" folds, each drawn after its card's last shown row.
    public let folds: [InboxThreadFold]
    /// "Older than 7 days · M", at the end of the group: only on Waiting for
    /// you under All, and only while it holds an older row or the cut held
    /// some (Home switches §8).
    public let olderFold: InboxOlderFold?
}

/// The Waiting for you rows older than 7 days under All (Home switches §8,
/// D13), folded under one line at the end of the group, collapsed by default.
public struct InboxOlderFold: Equatable, Sendable {
    /// M: the older rows listed (rows hidden on this device left out), plus
    /// on the phone the older part of the cards the hub's limit cut.
    public let count: Int
    public let isOpen: Bool
    /// Every listed older row in All's order, open or not; a client draws
    /// them only while `isOpen`. No thread cap.
    public let entries: [InboxListEntry]
}

/// A card's folded thread rows (P3a): drawn after the card's 5th thread row.
/// Every card that becomes one row per waiting ref folds so, not only
/// Waiting for me's.
public struct InboxThreadFold: Equatable, Sendable {
    public let cardID: String
    public let hidden: Int

    public init(cardID: String, hidden: Int) {
        self.cardID = cardID
        self.hidden = hidden
    }
}

/// A waiting card's rank (P4) and row, exactly Go's `waitingKindRank`: an
/// approval (native, or the recipe's card carrying its proposal), a reminder
/// (native, or a Needs approval recipe card with no proposal: Go's
/// `approvalCard` gives the recipe's card an `Approval` when it draws an
/// action, so one without is a reminder by construction, ref fact or not),
/// or the rest (Go puts a card with a message the owner's rules raise first
/// among them). Each row carries its card's (`InboxListEntry.cardClass`), so
/// a client never re-derives it.
public enum InboxCardClass: Equatable, Sendable {
    case approval, reminder, other

    public init(_ card: Card) {
        if card.approval != nil || card.cardKind == .approvalNative {
            self = .approval
        } else if card.cardKind == .reminder || card.automation?.builtinID == "needs-approval" {
            self = .reminder
        } else {
            self = .other
        }
    }
}

/// A card's group as the list draws it.
enum InboxGrouping {
    /// `card` with its group and waiting as the list reads them: Go's when it
    /// set a group (`Card.group`, never re-derived). A card from an older
    /// tower carries neither field (or a newer tower's group this build does
    /// not know): its waiting is recovered from its facts (`waiting(of:)`),
    /// and it is Waiting while that is above 0, else Today when its stamp
    /// falls on `now`'s day in `timeZone`, else Earlier (an unparseable or
    /// empty stamp included).
    static func normalized(_ card: Card, now: Date, timeZone: TimeZone) -> Card {
        guard case .unknown = card.group else { return card }
        var card = card
        card.waiting = waiting(of: card)
        if card.waiting > 0 {
            card.group = .waiting
        } else {
            let isToday = InboxTime.parse(card.stamp).map { InboxTime.isSameDay($0, now, timeZone: timeZone) } ?? false
            card.group = isToday ? .today : .earlier
        }
        return card
    }

    static func group(of card: Card, now: Date, timeZone: TimeZone) -> CardGroup {
        normalized(card, now: now, timeZone: timeZone).group
    }

    /// An older tower's card's waiting, from what the card carries: 1 for an
    /// open approval (pending or failed, the states that wait) or a due
    /// reminder; 0 for a legacy card (Go never makes Messages or Idea finder
    /// wait: `legacyCard`, `counts.go`'s "count but do not wait"); else its
    /// waiting ref rows.
    private static func waiting(of card: Card) -> Int {
        if card.waiting > 0 { return card.waiting }
        if card.cardKind == .legacy || card.legacy != nil { return 0 }
        switch InboxCardClass(card) {
        case .approval: return ["pending", "failed"].contains(card.approval?.status ?? "") ? 1 : 0
        case .reminder: return 1
        case .other: return card.refFacts.filter { $0.open && $0.waits }.count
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

    /// All: the root's cards and every waiting card of a shown folder (P1);
    /// a settled approval or a failed built-in notice stays in Needs approval.
    func lists(_ card: Card) -> Bool {
        guard let drawn = tree.drawnID(of: card.folderID) else { return false }
        switch filter {
        case .all: return drawn == tree.root?.id || card.group == .waiting
        case .needsApproval: return drawn == approvalsID
        case .waitingForMe: return card.automation?.builtinID == "waiting-for-me" || card.legacy?.kind == .messages
        case .folder(let id): return drawn == id
        }
    }

    /// The older part of the waiting rows the limit cut from the shown
    /// folders (`FolderMore.waitingOlder` of Limit's cut, group ""), for the
    /// Older fold's count under All. Go's `Folder.waitingOlder` is never used
    /// here: it already counts the listed rows.
    func cutOlder(_ more: [FolderMore]) -> Int {
        more.filter { $0.group.isEmpty && tree.drawnID(of: $0.folderID) != nil }.reduce(0) { $0 + $1.waitingOlder }
    }

    /// The line for waiting cards the limit cut (`FolderMore` of Limit's
    /// cut, group ""; the Earlier fold never waits) from the listed folders;
    /// under Waiting for me, whose cut cards are not named, a line with no
    /// count while any shown folder had some cut. The phone's `HubTransport`
    /// reads it off the folder record's `more_waiting` (ruling C6).
    func cutLine(_ more: [FolderMore]) -> String? {
        let cut = more.filter { $0.group != "earlier" && $0.waiting > 0 }
            .compactMap { entry in tree.drawnID(of: entry.folderID).map { (drawn: $0, waiting: entry.waiting) } }
        let held: [(drawn: Int64, waiting: Int)]
        switch filter {
        case .waitingForMe: return cut.isEmpty ? nil : TowerText.moreWaitingNotShown
        case .all: held = cut
        case .needsApproval: held = cut.filter { $0.drawn == approvalsID }
        case .folder(let id): held = cut.filter { $0.drawn == id }
        }
        let n = held.reduce(0) { $0 + $1.waiting }
        return n > 0 ? TowerText.waitingMore(n) : nil
    }
}
