import Foundation
import WatchtowerInterface

/// The card pane (Inbox redesign Task 10, mockup §1, §2, §7): the selected
/// row's card, its segments and status bar words, the brief's History and
/// the day before, and the gone state.
///
/// Entry points other screens may use (Home, Task 15):
/// - `selectListEntry(_:byOwner: true)` makes the selection the owner's; if
///   that row is not (or no longer) listed, the pane shows "This card is gone"
///   (`selectedCardGone`) and the selection stays until the owner picks again;
/// - `listPanelHidden` hides the list (the gone pane then offers Show List).
extension ActionStripViewModel {
    /// The selected row's card as the feed lists it now; nil while nothing
    /// is selected or the card is gone.
    package var selectedCard: Card? {
        selectedListEntry.flatMap { feedCard($0.cardID) }
    }

    /// A row is selected that the feed no longer lists: its card was handled
    /// on another device or closed by its automation. Only the owner's own
    /// pick stays on such a row (`keepsGoneSelection`).
    package var selectedCardGone: Bool {
        guard let id = selectedEntryID, towerFeed != nil else { return false }
        return !isListed(entryID: id)
    }

    /// The automatic selection leaves the owner's row alone although it
    /// left the feed, unless a press made here closed it (the next waiting
    /// row opens then, as before).
    var keepsGoneSelection: Bool {
        guard let id = selectedEntryID, selectionIsOwners, towerFeed != nil else { return false }
        return pressedEntryID != id
    }

    /// Another row is selected: its card opens on its first segment, its
    /// History on the newest days.
    func resetCardPane() {
        cardSegment = .card
        selectionIsOwners = false
        pressedEntryID = nil
        if historyBefore != nil {
            historyBefore = nil
            feedLoader?.reload()
        }
    }

    /// The selected card's header segments (`InboxCardSegment.segments(for:)`).
    package var cardSegments: [InboxCardSegment] {
        selectedCard.map(InboxCardSegment.segments(for:)) ?? []
    }

    /// The segment on screen: the one picked, or the card's first.
    package var shownSegment: InboxCardSegment {
        let segments = cardSegments
        return segments.contains(cardSegment) ? cardSegment : segments.first ?? .card
    }

    /// The brief day on screen: the History day opened (`openDay`) while the
    /// feed lists it, else the selected brief itself; nil for any other card.
    package var shownBriefDay: Card? {
        guard let card = selectedCard, InboxCardSegment.isBrief(card) else { return nil }
        guard let openDay, openDay != InboxCardCrumbs.briefDate(card.id) else { return card }
        return feedCard(BriefID.of(openDay))
    }

    /// A past day History opened, as the pane draws it; nil while the
    /// selected brief's own day is on screen.
    package var shownPastDayEntry: InboxFolderEntry? {
        guard let day = shownBriefDay, day.id != selectedCard?.id, let towerFeed, hasRead else { return nil }
        return InboxTowerEntries.entry(cardID: day.id, feed: towerFeed, records: feed, now: clock())
    }

    /// History opened a day the feed no longer lists (deleted meanwhile):
    /// "Nothing for this day.", with a way back to the feed.
    package var historyDayMissing: Bool {
        guard !openingDay, let openDay, let card = selectedCard, InboxCardSegment.isBrief(card),
              openDay != InboxCardCrumbs.briefDate(card.id) else { return false }
        return feedCard(BriefID.of(openDay)) == nil
    }

    /// The status bar's words for the card on screen.
    package var cardCrumbs: [String] {
        if selectedCardGone { return [InboxCardCrumbs.gone] }
        guard let card = selectedCard else { return [] }
        return InboxCardCrumbs.crumbs(card: card, entry: selectedListEntry, segment: shownSegment,
                                      shownDay: shownBriefDay, now: clock())
    }

    /// The day before the brief day on screen ("‹ Fri 27"); nil off Today or at History's end.
    package var previousBriefDay: BriefDay? {
        guard let card = selectedCard, InboxCardSegment.isBrief(card), shownSegment == .today,
              let history = card.legacy?.history else { return nil }
        let shown = openDay ?? InboxCardCrumbs.briefDate(card.id) ?? ""
        return InboxCardCrumbs.previousDay(before: shown, history: history)
    }

    /// Opens a past brief day in the pane (History's row, "‹ Fri 27"): the
    /// feed is read for that day (`FeedRequest.day`), and the owner's opening
    /// writes its read mark. Today's own date goes back to the feed.
    package func openHistoryDay(_ date: String) async {
        guard let card = selectedCard, InboxCardSegment.isBrief(card) else { return }
        cardSegment = .today
        guard date != InboxCardCrumbs.briefDate(card.id) else {
            await closeHistoryDay()
            return
        }
        openDay = date
        openingDay = true
        await rereadFeed()
        openingDay = false
        if feedCard(BriefID.of(date)) != nil { await select(.day(date)) }
    }

    /// Back from a past day to the feed's own brief.
    package func closeHistoryDay() async {
        guard openDay != nil else { return }
        openDay = nil
        if case .day? = selection { selection = nil }
        await rereadFeed()
    }

    /// History's **Older…**: the 30 days before the oldest one listed (`FeedRequest.historyBefore`).
    package func loadOlderHistory() async {
        guard let oldest = selectedCard?.legacy?.history.last?.date else { return }
        historyBefore = oldest
        await rereadFeed()
    }

    /// History back to its newest days.
    package func loadNewestHistory() async {
        guard historyBefore != nil else { return }
        historyBefore = nil
        await rereadFeed()
    }

    /// The pane's Retry on a failed approval: exactly what its list row's
    /// step says (`InboxListEntry.nextStep`, Task 6's `failedStep`); a card
    /// with no row keeps the native card's own rule.
    package func paneOffersRetry(_ actionID: Int64) -> Bool {
        let row = listEntries.first { row in
            row.refKey == nil && feedCard(row.cardID).map { Self.decides($0, actionID: actionID) } == true
        }
        guard let row else { return true }
        return row.nextStep == TowerText.retry
    }

    /// `card` decides proposal `actionID`: its own card, or a recipe's card carrying it.
    nonisolated static func decides(_ card: Card, actionID: Int64) -> Bool {
        card.id == "a\(actionID)"
            || (card.approval != nil && card.refFacts.contains { $0.kind == .action && $0.id == actionID })
    }
}

/// A brief day's card id in the feed ("brief-2026-11-27").
package enum BriefID {
    package static func of(_ date: String) -> String { "brief-\(date)" }
}
