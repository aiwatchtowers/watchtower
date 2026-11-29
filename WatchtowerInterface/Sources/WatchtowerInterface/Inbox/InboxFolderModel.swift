import Foundation

/// One folder's list (mobile Inbox spec §4.2, §7; mockup §1 and §6) in the
/// feed's own order, which Go computes as the Mac lists it (pinned, then
/// timed newest first, then the rest): never re-sorted here. The Mac draws
/// it flat, as today; the phone groups it into Waiting for you, Today and
/// Earlier by `Card.group` as Go set it (the stamp in the client's zone only
/// for an older tower's card, `InboxGrouping`), each group keeping the feed
/// order. A folder deeper than three
/// levels is listed in its level-3 ancestor. Cards hidden on `ok` are left
/// out.
public struct InboxFolderModel: Equatable, Sendable {
    public let folder: Folder?
    /// The phone's groups (an empty one left out); none on the Mac.
    public let sections: [InboxSection]
    /// Every card listed, in the feed's order.
    public let cards: [InboxCardModel]
    /// "N older cards are on your Mac." when the feed's limit left cards out.
    public let olderLine: String?
    /// An owner folder with nothing in it.
    public let empty: (title: String, body: String)?

    public init(
        feed: Feed,
        folderID: Int64,
        platform: Platform,
        hidden: InboxHiddenRows,
        now: Date,
        timeZone: TimeZone = .current,
        grants: Grants = .all,
        blocksReadable: (Card) -> Bool = { _ in true }
    ) {
        let tree = InboxFolderTree(feed.folders)
        folder = feed.folders.first { $0.id == folderID }
        cards = feed.cards
            .filter { tree.drawnID(of: $0.folderID) == folderID && !hidden.isHidden(card: $0) }
            .map {
                InboxCardModel(
                    card: $0, platform: platform, grants: grants, blocksReadable: blocksReadable($0),
                    now: now, timeZone: timeZone, hidden: hidden
                )
            }
        sections = platform == .mac ? [] : Self.groups(cards, now: now, timeZone: timeZone)
        let older = (feed.more ?? []).filter { tree.drawnID(of: $0.folderID) == folderID }.reduce(0) { $0 + $1.count }
        olderLine = older > 0 ? TowerText.olderCards(older) : nil
        if cards.isEmpty, older == 0, let folder, folder.kind == .owner {
            empty = (TowerText.emptyFolderTitle(folder.title), TowerText.emptyFolderBody)
        } else {
            empty = nil
        }
    }

    /// The phone's groups of `cards` by `Card.group` (`InboxGrouping`), each
    /// in the feed's order.
    static func groups(_ cards: [InboxCardModel], now: Date, timeZone: TimeZone) -> [InboxSection] {
        let group = { (card: InboxCardModel) in InboxGrouping.group(of: card.card, now: now, timeZone: timeZone) }
        return [
            InboxSection(title: TowerText.waitingForYou, cards: cards.filter { group($0) == .waiting }),
            InboxSection(title: TowerText.today, cards: cards.filter { group($0) == .today }),
            InboxSection(title: TowerText.earlier, cards: cards.filter { group($0) == .earlier })
        ].filter { !$0.cards.isEmpty }
    }

    public static func == (lhs: Self, rhs: Self) -> Bool {
        lhs.folder == rhs.folder && lhs.cards == rhs.cards && lhs.sections == rhs.sections && lhs.olderLine == rhs.olderLine
            && lhs.empty?.title == rhs.empty?.title && lhs.empty?.body == rhs.empty?.body
    }
}

/// A titled group of a folder's cards.
public struct InboxSection: Equatable, Sendable {
    public let title: String
    public let cards: [InboxCardModel]
}
