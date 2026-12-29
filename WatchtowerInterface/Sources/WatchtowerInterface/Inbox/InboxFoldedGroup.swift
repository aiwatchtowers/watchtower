import Foundation

/// "Folded by your rules · N" (quiet start spec §1.4, INBOX-10): the open
/// items the owner's Inbox rules fold, newest first, at the end of All. They
/// wait for nothing and are in no count but this one. Closed by default; the
/// client keeps the open state, never saved.
public struct InboxFoldedGroup: Equatable, Sendable {
    /// Every folded item (`Feed.folded`), the ones not sent included; a row
    /// hidden on this device left out.
    public let count: Int
    /// The rows the feed carries, open or not; a client draws them while open.
    public let entries: [InboxListEntry]
    /// The rows the feed carries, a hidden one included: the Mac asks for
    /// 200 past them (`FeedRequest.foldedLimit`).
    public let received: Int
    /// The items past the rows sent: the Mac's **Show 200 More**, the
    /// phone's "N more on your Mac". 0 when all are here.
    public let more: Int

    /// "Folded by your rules · 11".
    public var label: String { TowerText.foldedByRules(count) }

    /// The group of the feed's folded card; nil without one, or once every
    /// folded row was answered here.
    init?(feed: Feed, hidden: InboxHiddenRows, now: Date, timeZone: TimeZone) {
        guard let card = feed.cards.first(where: { $0.group == .folded }), !hidden.isHidden(card: card) else { return nil }
        let items = card.legacy?.items ?? []
        let refs = Dictionary(card.refFacts.filter(\.open).map { (InboxRefRowModel.key($0), $0) }) { first, _ in first }
        let rows = items.compactMap { item in refs["\(item.refKind.rawValue):\(item.id)"].map { (item: item, ref: $0) } }
        let shown = rows.filter { !hidden.isHidden(InboxRefRowModel.key($0.ref)) }
        let total = max(feed.folded ?? 0, items.count)
        let left = total - (rows.count - shown.count)
        guard left > 0 else { return nil }
        count = left
        entries = shown.map { InboxListEntry.folded(card, item: $0.item, ref: $0.ref, now: now, timeZone: timeZone) }
        received = items.count
        more = total - items.count
    }
}
