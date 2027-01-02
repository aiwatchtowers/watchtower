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

    /// "What else happened" is open for day `date` (`ShortBriefRest`, the
    /// rule the phone follows too).
    package func isBriefRestOpen(_ date: String) -> Bool {
        guard let short = shortBrief(of: date) else { return false }
        return (briefRest[date] ?? ShortBriefRest()).isOpen(short, emptied: Self.isEmptied(short))
    }

    /// The owner's press on it.
    package func setBriefRestOpen(_ isOpen: Bool, of date: String) {
        guard let short = shortBrief(of: date), isOpen != isBriefRestOpen(date) else { return }
        briefRest[date, default: ShortBriefRest()].toggle(short, emptied: Self.isEmptied(short))
    }

    /// Home's Whole brief › or Day plan, `nav:dayPlan`: the day opens with
    /// its full brief and plan shown, also when no feed lists it yet.
    package func openBriefRest(of date: String) {
        briefRest[date, default: ShortBriefRest()].open()
    }

    /// Day `date` is on screen with the `rest_open` it has now.
    package func briefRestShown(of date: String) {
        guard let short = shortBrief(of: date) else { return }
        var rest = briefRest[date] ?? ShortBriefRest()
        rest.follow(short)
        if rest != briefRest[date] { briefRest[date] = rest }
    }

    /// Each day's fold takes in a new feed's `rest_open`, on screen or not.
    func takeInBriefRests(_ feed: Feed) {
        for card in feed.cards {
            guard let date = InboxCardCrumbs.briefDate(card.id), let short = card.legacy?.short else { continue }
            var rest = briefRest[date] ?? ShortBriefRest()
            rest.takeIn(short)
            if !Self.isEmptied(short) { rest.emptiedChanged() }
            if rest != briefRest[date] { briefRest[date] = rest }
        }
    }

    /// The Mac draws every line Go sends.
    private static func isEmptied(_ short: ShortBrief) -> Bool {
        ShortBriefRest.isEmptied(short, drawnLines: short.lines.count)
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
