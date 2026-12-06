import Foundation
import WatchtowerInterface

/// The phone's Inbox list (Inbox redesign plan Task 13, mockup `final.html` §5): `InboxListModel`'s groups as the
/// workbench's sessions list draws them — a caps header with its count over one plate of rows, Earlier folded
/// until opened, a card's "▸ N more threads" after its fifth thread row, and under All the rows older than 7 days
/// folded under "▸ Older than 7 days · M" at the end of Waiting for you (Home switches §8). Groups, order, counts
/// and words are the shared model's; this only lays them out for the phone.
struct InboxPhoneList: Equatable {
    /// Where the Earlier fold is remembered (`@AppStorage`).
    static let earlierFoldedKey = "inbox.earlierFolded"

    struct Section: Equatable, Identifiable {
        let group: CardGroup
        /// "Waiting for you", "Today", "Earlier".
        let title: String
        /// The header's number, folded rows included (`InboxListGroup.count`).
        let count: Int
        let tone: PhoneTone
        /// Earlier under another group: its header opens and closes it.
        let isFoldable: Bool
        let isFolded: Bool
        /// Empty while folded.
        let items: [Item]

        var id: String { title }
    }

    enum Item: Equatable, Identifiable {
        case row(InboxPhoneRow)
        case fold(Fold)
        /// The Older fold's line, after Waiting for you's own rows; its rows follow it while open.
        case olderFold(OlderFold)

        var id: String {
            switch self {
            case let .row(row): row.id
            case let .fold(fold): "fold-\(fold.cardID)"
            case .olderFold: "older-fold"
            }
        }
    }

    /// A card's thread fold (P3a): drawn after its last shown thread row; open, it stays to close the rows again.
    struct Fold: Equatable {
        let cardID: String
        /// The rows past the fifth.
        let count: Int
        let isFolded: Bool

        /// "▸ 3 more threads"; ▾ while open (the Mac's `PanelFoldButton`).
        var label: String {
            InboxPhoneText.threadFold(count, isFolded: isFolded)
        }
    }

    /// Waiting for you's rows older than 7 days under All (`InboxOlderFold`): closed by default, open only for this
    /// screen's life (never remembered, spec C18).
    struct OlderFold: Equatable {
        /// M: the older rows listed, plus the older part of the cards the hub's limit cut.
        let count: Int
        let isOpen: Bool

        /// "▸ Older than 7 days · 234"; ▾ while open.
        var label: String {
            InboxPhoneText.olderFold(count, isOpen: isOpen)
        }
    }

    let filter: InboxListFilter
    /// The filter's name: "All", "Needs approval", a folder's title.
    let title: String
    let sections: [Section]
    /// "4 more waiting — open on the Mac": waiting cards the hub's limit cut (`FolderMore.waiting`).
    let waitingMoreLine: String?

    /// `expanding`: the cards whose thread fold is open; `earlierFolded`: the remembered Earlier fold; `olderOpen`:
    /// the Older fold opened on this screen (All only; any other filter has none).
    init(
        feed: Feed,
        filter: InboxListFilter,
        hidden: InboxHiddenRows,
        now: Date,
        timeZone: TimeZone = .current,
        expanding: Set<String>,
        earlierFolded: Bool,
        olderOpen: Bool
    ) {
        let model = InboxListModel(
            feed: feed, filter: filter, platform: .phone, hidden: hidden, now: now, timeZone: timeZone, expanding: expanding,
            olderOpen: olderOpen
        )
        self.filter = filter
        title = model.title
        waitingMoreLine = model.waitingMoreLine
        sections = model.groups.map { group in
            // Earlier alone (a folder of old cards) stays open: a fold over everything would show an empty screen.
            let foldable = group.group == .earlier && model.groups.count > 1
            let folded = foldable && earlierFolded
            return Section(
                group: group.group, title: group.title, count: group.count,
                tone: group.group == .waiting ? .waitingForYou : .secondary,
                isFoldable: foldable, isFolded: folded,
                items: folded ? [] : Self.items(group, expanding: expanding)
            )
        }
    }

    /// The rows in order, each card's fold after its last thread row: folded with the count it hides, or open
    /// (the card in `expanding` with more than five thread rows) with the count it would hide. The Older fold's line
    /// comes last, its rows (no thread cap) after it while open.
    private static func items(_ group: InboxListGroup, expanding: Set<String>) -> [Item] {
        var items: [Item] = []
        for (index, entry) in group.entries.enumerated() {
            items.append(.row(InboxPhoneRow(entry)))
            let next = group.entries.indices.contains(index + 1) ? group.entries[index + 1] : nil
            guard entry.refKey != nil, next?.cardID != entry.cardID else { continue }
            if let fold = group.folds.first(where: { $0.cardID == entry.cardID }) {
                items.append(.fold(Fold(cardID: fold.cardID, count: fold.hidden, isFolded: true)))
            } else if expanding.contains(entry.cardID) {
                let threads = group.entries.filter { $0.cardID == entry.cardID && $0.refKey != nil }.count
                if threads > InboxListModel.threadRowsShown {
                    items.append(.fold(Fold(cardID: entry.cardID, count: threads - InboxListModel.threadRowsShown, isFolded: false)))
                }
            }
        }
        if let older = group.olderFold {
            items.append(.olderFold(OlderFold(count: older.count, isOpen: older.isOpen)))
            if older.isOpen { items += older.entries.map { .row(InboxPhoneRow($0)) } }
        }
        return items
    }

    /// The list holds an Older fold (under All, while anything older waits).
    var hasOlderFold: Bool {
        sections.contains { $0.items.contains { if case .olderFold = $0 { true } else { false } } }
    }

    var toneUses: [ToneUse] {
        sections.flatMap { section in
            [ToneUse(element: "inbox \(section.title) header", tone: section.tone, role: section.group == .waiting ? .waiting : .info)]
                + section.items.flatMap { item -> [ToneUse] in
                    guard case let .row(row) = item else { return [] }
                    return row.toneUses
                }
        }
    }
}

/// One row of the phone's list, in the sessions list's look (mockup §5): the dot (amber while it waits, filled
/// blue unread, hollow read), the title, one meta line — the coloured next step or status first — the
/// description, and a session row's time trailing.
struct InboxPhoneRow: Equatable, Identifiable {
    let id: String
    let icon: FlatRowIcon
    let title: String
    let metaItems: [MetaItem]
    /// A Today or Earlier row's "08:00" / "Nov 14"; nil on a waiting row, whose age is in its meta.
    let time: String?
    let detail: String
    /// A thread row opens its row (P3), any other row its card.
    let route: InboxRoute
    /// The shared row it draws (its swipes are read off it, `InboxSwipeActions`).
    let entry: InboxListEntry
    private let isWaiting: Bool

    init(_ entry: InboxListEntry) {
        self.entry = entry
        id = entry.id
        title = entry.title
        detail = entry.detail
        isWaiting = entry.style == .ask
        route = entry.refKey.map { .row(cardID: entry.cardID, row: $0) } ?? .card(entry.cardID)
        switch entry.dot {
        case .waiting: icon = .session(tone: .waitingForYou, isRing: false)
        case .unread: icon = .session(tone: .blue, isRing: false)
        case .read: icon = .session(tone: .secondary, isRing: true)
        }
        switch entry.style {
        case .ask:
            // A waiting row's step is the waiting tone, whatever the row's hue (spec §2 "Rows", mockup §5).
            metaItems = [entry.nextStep.map { MetaItem(text: $0, tone: .waitingForYou, role: .waiting) }, Self.secondary(entry.meta)]
                .compactMap { $0 }
            time = nil
        case .session:
            let tone = PhoneTone(entry.statusTone)
            metaItems = [entry.status.flatMap { $0.isEmpty ? nil : MetaItem(text: $0, tone: tone, role: .status) }, Self.secondary(entry.historyLink)]
                .compactMap { $0 }
            time = entry.meta.isEmpty ? nil : entry.meta
        }
    }

    /// The meta line under the row's last press (mockup §5): what goes while it goes ("Snoozing…"), the refusal in
    /// red, Didn't confirm; else its own. A press with no words (a read mark) keeps the row's line, dimmed.
    func metaItems(pressed state: InboxRowState?) -> [MetaItem] {
        switch state {
        case let .busy(request)?:
            return InboxText.busyLabel(for: request).map { [MetaItem(text: $0, tone: .secondary, role: .info)] } ?? metaItems
        case let .refused(sentence, _)?:
            return [MetaItem(text: sentence, tone: .red, role: .status)]
        case .unknown?:
            return [MetaItem(text: InboxText.didntConfirmPhone, tone: .secondary, role: .info)]
        case nil:
            return metaItems
        }
    }

    private static func secondary(_ text: String?) -> MetaItem? {
        guard let text, !text.isEmpty else { return nil }
        return MetaItem(text: text, tone: .secondary, role: .info)
    }

    var toneUses: [ToneUse] {
        var uses: [ToneUse] = []
        if case let .session(tone, _) = icon {
            uses.append(ToneUse(element: "inbox row \(id) dot", tone: tone, role: isWaiting ? .waiting : .status))
        }
        uses += metaItems.map { ToneUse(element: "inbox row \(id) \($0.text)", tone: $0.tone, role: $0.role) }
        return uses
    }
}

extension PhoneTone {
    /// A shared Inbox hue (`InboxTone`, D10) on the phone: amber is the waiting orange; pink, which the phone has
    /// not, reads purple.
    init(_ tone: InboxTone) {
        switch tone {
        case .amber: self = .waitingForYou
        case .blue: self = .blue
        case .purple, .pink: self = .purple
        case .green: self = .green
        case .teal: self = .teal
        case .tertiary: self = .secondary
        }
    }
}

/// The "All ▾" menu (mockup §5): All, Needs approval, Waiting for me, then the owner's shown folders three levels
/// deep, each with its number — the waiting one (amber) while something waits, else the folder's cards.
struct InboxFilterMenu: Equatable {
    struct Item: Equatable, Identifiable {
        let filter: InboxListFilter
        let title: String
        let symbol: String
        /// The waiting rows while something waits, else the folder's cards.
        let number: Int
        let waits: Bool
        /// 0 for the filters and the top folders; a subfolder is indented.
        let depth: Int

        var id: InboxListFilter { filter }
    }

    let items: [Item]

    /// All's number is the tab badge, New only (the shown folders' Go `waiting − waitingOlder`, the cards the hub's
    /// limit cut included; Home switches D12);
    /// Waiting for me's, the waiting rows it lists. Needs approval stays while its folder holds anything, settled
    /// rows included (APPROVAL-01) and cards the hub's limit cut, with 0 once nothing waits.
    init(feed: Feed, hidden: InboxHiddenRows, now: Date) {
        // The Mac's rows: the phone's root drops Needs approval at count 0, which counts no settled row.
        let root = InboxRootModel(feed: feed, platform: .mac)
        let all = InboxRootModel(feed: feed, platform: .phone).newBadge
        let mine = InboxListModel(feed: feed, filter: .waitingForMe, platform: .phone, hidden: hidden, now: now)
            .groups.first { $0.group == .waiting }?.count ?? 0
        var items = [
            Item(filter: .all, title: InboxText.filterAll, symbol: "tray", number: all, waits: all > 0, depth: 0)
        ]
        if let approvals = root.rows.first(where: { $0.folder.kind == .approvals }),
           approvals.count >= 1 || feed.cards.contains(where: { $0.folderID == approvals.folder.id })
            || (feed.more ?? []).contains(where: { $0.folderID == approvals.folder.id && $0.count >= 1 }) {
            items.append(Self.item(approvals, filter: .needsApproval, symbol: "checkmark.circle"))
        }
        items.append(Item(filter: .waitingForMe, title: InboxText.waitingForMe, symbol: "quote.bubble", number: mine, waits: mine > 0, depth: 0))
        func add(_ rows: [InboxFolderRow]) {
            for row in rows where row.folder.kind != .approvals {
                items.append(Self.item(row, filter: .folder(row.folder.id), symbol: row.folder.icon.isEmpty ? "folder" : row.folder.icon))
                add(row.children)
            }
        }
        add(root.rows)
        self.items = items
    }

    /// `filter` while the menu still offers it; All once its folder is gone or hidden.
    func shown(_ filter: InboxListFilter) -> InboxListFilter {
        items.contains { $0.filter == filter } ? filter : .all
    }

    private static func item(_ row: InboxFolderRow, filter: InboxListFilter, symbol: String) -> Item {
        let title = filter == .needsApproval ? InboxText.needsApproval : row.folder.title
        return Item(
            filter: filter, title: title, symbol: symbol, number: row.waiting > 0 ? row.waiting : row.count, waits: row.waiting > 0,
            depth: row.depth
        )
    }
}

/// The cards whose thread fold is open (P3a), remembered on the phone as one string (`@AppStorage`): card ids, one
/// per line. A card that left the feed drops out on the next change.
enum InboxThreadFolds {
    static let key = "inbox.expandedThreadFolds"

    static func decode(_ raw: String) -> Set<String> {
        Set(raw.split(separator: "\n").map(String.init))
    }

    static func encode(_ ids: Set<String>) -> String {
        ids.sorted().joined(separator: "\n")
    }

    /// The open folds of cards still in the feed.
    static func expanding(_ raw: String, feedIDs: Set<String>) -> Set<String> {
        decode(raw).intersection(feedIDs)
    }

    /// `raw` with `cardID`'s fold opened or closed, and the cards no longer in the feed dropped.
    static func toggled(_ cardID: String, in raw: String, feedIDs: Set<String>) -> String {
        var ids = expanding(raw, feedIDs: feedIDs)
        if ids.remove(cardID) == nil { ids.insert(cardID) }
        return encode(ids)
    }
}
