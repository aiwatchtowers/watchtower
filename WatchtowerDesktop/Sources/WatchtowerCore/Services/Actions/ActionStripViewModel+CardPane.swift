import Foundation
import WatchtowerInterface

/// The card pane (Inbox redesign Task 10, mockup §1, §2, §7): the selected
/// row's card, its segments and status bar words, the brief's History and
/// the day before, and the gone state.
///
/// Entry points other screens may use (Home, Task 15):
/// - `selectListEntry(_:byOwner: true)` makes the selection the owner's; a
///   row the current filter does not list but another does switches the
///   list to that filter (All first) and shows its card;
/// - a row no filter lists (it left the feed, or its ref row closed) shows
///   "This card is gone" (`selectedCardGone`), and the selection stays until
///   the owner picks again; a row this Mac's own press or move took away
///   opens the next waiting row instead;
/// - `listPanelHidden` hides the list (the gone pane then offers Show List).
extension ActionStripViewModel {
    /// The selected row's card as the feed lists it now; nil while nothing
    /// is selected or the card is gone.
    package var selectedCard: Card? {
        selectedListEntry.flatMap { feedCard($0.cardID) }
    }

    /// A row is selected that no filter lists any more: its card (or its
    /// ref row) left the feed, handled on another device or closed by its
    /// automation. A row only filtered away is shown under another filter
    /// instead (`keepsOwnersSelection`).
    package var selectedCardGone: Bool {
        guard let id = selectedEntryID, towerFeed != nil, !isListed(entryID: id) else { return false }
        return filterListing(id) == nil
    }

    /// The owner's selected row is not listed: under the filter that lists
    /// it (the filter switches, the selection stays), or gone. Never when a
    /// press or move made here took it away (the next waiting row opens).
    func keepsOwnersSelection() -> Bool {
        guard let id = selectedEntryID, selectionIsOwners, towerFeed != nil, !pressedEntryIDs.contains(id) else {
            return false
        }
        if let filter = filterListing(id) {
            showFilter(filter)
            lastSelectedEntry = selectedListEntry
            _ = showListEntry(id)
            return true
        }
        if legacyList != nil { legacyList = nil }
        if selection != nil { selection = nil }
        return true
    }

    /// The first filter whose list has row `id`: All, Needs approval,
    /// Waiting for me, then each owner folder; nil when none does.
    func filterListing(_ id: String) -> InboxListFilter? {
        guard let towerFeed else { return nil }
        let folders = towerFeed.folders.filter { $0.kind == .owner }.map { InboxListFilter.folder($0.id) }
        let now = clock()
        return ([.all, .needsApproval, .waitingForMe] + folders).first { filter in
            filter != listFilter && InboxListModel(
                feed: towerFeed, filter: filter, platform: .mac, hidden: InboxHiddenRows(), now: now,
                expanding: expandedThreadFolds
            ).groups.contains { $0.entries.contains { $0.id == id } }
        }
    }

    /// The list shows `filter` for the card on screen (not the owner's saved pick).
    func showFilter(_ filter: InboxListFilter) {
        listFilter = filter
        folderMenu.select(folderID(for: filter))
    }

    /// The rows `item`'s press acts on: its card's own row (an output, a
    /// proposal, a reminder) or the thread rows of its ref. Recorded as
    /// this Mac's own (`pressedEntryIDs`) and returned so a failure can
    /// take them back.
    func markPressed(_ item: InboxSelection) -> Set<String> {
        let ref = InboxRef(item)
        let rows = listEntries.filter { entry in
            guard let card = feedCard(entry.cardID) else { return false }
            if entry.refKey != nil {
                guard let ref else { return false }
                return entry.refKey == "\(ref.kind.rawValue):\(ref.id)"
            }
            switch item {
            case let .output(id): return card.id == "o\(id)"
            case let .proposal(id): return Self.decides(card, actionID: id)
            case let .reminder(id): return Self.reminderID(card) == id && Self.isReminder(card)
            default: return false
            }
        }
        let ids = Set(rows.map(\.id))
        pressedEntryIDs.formUnion(ids)
        return ids
    }

    /// Another row is selected: its card opens on its first segment, its
    /// History on the newest days.
    func resetCardPane() {
        cardSegment = .card
        selectionIsOwners = false
        pressedEntryIDs = []
        historyDayOpen = false
        dayReadFailure = nil
        if historyBefore != nil {
            historyBefore = nil
            feedLoader?.reload()
        }
    }

    /// The History day open beside the brief's row, kept out of the list.
    var historyHiddenCard: String? {
        guard historyDayOpen, let openDay else { return nil }
        return BriefID.of(openDay)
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
    /// "Nothing for this day.", with a way back to the feed. Only after a
    /// read for that day answered: a failed read is `dayReadFailure`.
    package var historyDayMissing: Bool {
        guard !openingDay, dayReadFailure == nil, let openDay, dayAnswered == openDay,
              let card = selectedCard, InboxCardSegment.isBrief(card),
              openDay != InboxCardCrumbs.briefDate(card.id) else { return false }
        return feedCard(BriefID.of(openDay)) == nil
    }

    /// The status bar's words for the card on screen.
    package var cardCrumbs: [String] {
        if selectedCardGone { return [InboxCardCrumbs.gone] }
        guard let card = selectedCard else { return [] }
        return InboxCardCrumbs.crumbs(card: card, entry: selectedListEntry, segment: shownSegment,
                                      shownDay: shownBriefDay, now: clock(), historyPaged: historyBefore != nil)
    }

    /// The brief day on screen ("2026-11-27").
    private var shownBriefDate: String? {
        guard let card = selectedCard, InboxCardSegment.isBrief(card) else { return nil }
        return openDay ?? InboxCardCrumbs.briefDate(card.id)
    }

    /// The way to the day before the one on screen, off Today only: the
    /// loaded History's latest earlier day ("‹ Fri 27"), or, when the page
    /// has none but Go has older days, "‹ Previous Day" (`openPreviousDay`
    /// reads the page before it). Nil at History's end.
    package var previousBriefDay: InboxPreviousDay? {
        guard shownSegment == .today, let shown = shownBriefDate, let legacy = selectedCard?.legacy else { return nil }
        if let day = InboxCardCrumbs.previousDay(before: shown, history: legacy.history) { return .known(day) }
        return legacy.historyMore ? .older : nil
    }

    /// "‹ previous day": the loaded History's latest day before the one on
    /// screen, else the page before it (`history_before` = the day on
    /// screen) and its newest day.
    package func openPreviousDay() async {
        guard let shown = shownBriefDate, let previous = previousBriefDay else { return }
        if case let .known(day) = previous {
            await openHistoryDay(day.date)
            return
        }
        historyBefore = shown
        await rereadFeed()
        if let day = InboxCardCrumbs.previousDay(before: shown, history: selectedCard?.legacy?.history ?? []) {
            await openHistoryDay(day.date)
        }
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
        historyDayOpen = true
        dayReadFailure = nil
        openingDay = true
        await rereadFeed()
        openingDay = false
        // "Nothing for this day." needs an answer for that day; a failed read says why, with Retry.
        if let failure = feedLoader?.failure {
            dayReadFailure = failure.sentence
            return
        }
        dayAnswered = date
        if feedCard(BriefID.of(date)) != nil { await select(.day(date)) }
    }

    /// Back from a past day to the feed's own brief.
    package func closeHistoryDay() async {
        guard openDay != nil else { return }
        openDay = nil
        historyDayOpen = false
        dayReadFailure = nil
        if case .day? = selection { selection = nil }
        await rereadFeed()
    }

    /// History's **Older…**: the 30 days before the oldest one listed
    /// (`FeedRequest.historyBefore`; History is newest first, Go's contract).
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

/// The status bar's way to the day before the brief day on screen.
package enum InboxPreviousDay: Equatable {
    /// A day of the loaded History page ("‹ Fri 27").
    case known(BriefDay)
    /// Older than the page: read the page before it first ("‹ Previous Day").
    case older

    package var label: String {
        switch self {
        case let .known(day): InboxCardCrumbs.previousDayLabel(day.date)
        case .older: "‹ Previous Day"
        }
    }
}
