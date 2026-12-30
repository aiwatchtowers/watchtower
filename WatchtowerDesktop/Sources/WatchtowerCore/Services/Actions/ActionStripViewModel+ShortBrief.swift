import Foundation
import WatchtowerInterface

/// The short brief on the day card (quiet start Task 18, spec
/// 2026-12-30-short-brief-design.md): Go decides its lines, its sentence and
/// whether the full brief starts open; this hands them to the pane, keeps
/// the owner's own open or close, and opens a line's message. Its stored
/// state (`briefRest`) lives in the class.
extension ActionStripViewModel {
    /// The short brief of day `date` ("2026-12-08"); nil when the feed sends
    /// none (an older tower, a day without a readable brief): the present card.
    package func shortBrief(of date: String) -> ShortBrief? {
        feedCard(BriefID.of(date))?.legacy?.short
    }

    /// "What else happened" is open for day `date`: as the owner left it,
    /// else as Go starts it.
    package func isBriefRestOpen(_ date: String) -> Bool {
        briefRest[date] ?? shortBrief(of: date)?.restOpen ?? false
    }

    package func setBriefRestOpen(_ isOpen: Bool, of date: String) {
        briefRest[date] = isOpen
    }

    /// The shown meeting has started: one more read of the feed.
    package func rereadBrief() async {
        await rereadFeed()
    }

    /// Opens message `id` in the list, its reply field open when `reply`:
    /// its own row on the card that holds it, through the way in Home uses,
    /// or its place in the Messages list while that stands in for Waiting for
    /// me. False when no list shows it (Waiting for me is off, its folder is
    /// hidden): nothing is opened then.
    package func openBriefMessage(_ id: Int, reply: Bool) async -> Bool {
        guard let card = listedCard(ofMessage: id) else { return false }
        guard card.legacy?.kind == .messages else {
            await openFromHome(cardID: card.id, replyTo: reply ? id : nil, message: id)
            return true
        }
        cancelHomeOpen()
        await open(folder: nil, select: .card(.message(id)))
        if reply, selection == .message(id) { startReply(id) }
        return true
    }

    /// The card All lists open message `id` on: one whose rows are its
    /// messages before the Messages list.
    private func listedCard(ofMessage id: Int) -> Card? {
        guard let towerFeed else { return nil }
        let holds = towerFeed.cards.filter { card in
            card.group != .folded && card.refFacts.contains { $0.open && $0.kind == .inboxItem && $0.id == Int64(id) }
        }
        let model = InboxListModel(feed: towerFeed, filter: .all, platform: .mac, hidden: InboxHiddenRows(),
                                   now: clock(), expanding: Set(holds.map(\.id)))
        let listed = Set(model.listedEntries.map(\.id))
        let key = "\(InboxRef.Kind.inboxItem.rawValue):\(id)"
        return holds.first { listed.contains("\($0.id)#\(key)") }
            ?? holds.first { $0.legacy?.kind == .messages && listed.contains($0.id) }
    }
}
