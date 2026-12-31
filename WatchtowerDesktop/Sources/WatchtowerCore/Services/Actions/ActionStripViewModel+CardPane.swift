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
///   "This card is no longer in the Inbox" (`selectedCardGone`), and the
///   selection stays until the owner picks again; a row this Mac's own press or move took away
///   opens the next waiting row instead;
/// - `listPanelHidden` hides the list (the gone pane then offers Show List).
extension ActionStripViewModel {
    /// The selected row's card as the feed lists it now; nil while nothing
    /// is selected or the card is gone.
    package var selectedCard: Card? {
        paneEntry.flatMap { feedCard($0.cardID) }
    }

    /// The row whose card the pane shows: the selected row as listed, or,
    /// when a feed took it out of this filter while another still lists it,
    /// that row as the other filter lists it (no row is highlighted then,
    /// and the filter stays: only the owner changes it).
    package var paneEntry: InboxListEntry? {
        if let entry = selectedListEntry { return entry }
        guard let id = selectedEntryID else { return nil }
        return filterListing(id)?.entry
    }

    /// A row is selected that no filter lists any more: its card (or its
    /// ref row) left the feed, handled on another device, closed by its
    /// automation or removed when the Inbox was cleared. A row only filtered away is shown under another filter
    /// instead (`keepsOwnersSelection`).
    package var selectedCardGone: Bool {
        guard let id = selectedEntryID, towerFeed != nil, !isListed(entryID: id) else { return false }
        return filterListing(id) == nil
    }

    /// The owner's selected row is not listed in this filter. A feed never
    /// changes the owner's filter: while another filter lists the row its
    /// card stays in the pane (`paneEntry`, no row highlighted); once none
    /// does, the gone line. Never when a press or move made here took
    /// it away (the next waiting row opens).
    func keepsOwnersSelection() -> Bool {
        // This Mac's own move, or own press that landed: the next row opens,
        // whether or not another filter still lists the card.
        guard let id = selectedEntryID, selectionIsOwners, towerFeed != nil, !movedEntryIDs.contains(id),
              !pressedEntryIDs.contains(id) else {
            return false
        }
        if filterListing(id) != nil {
            // Still in the feed: its card (a legacy card's list included)
            // stays shown, a press under way here included (its failure
            // lands on its row).
            if selection == nil, legacyList == nil { _ = showListEntry(id) }
            return true
        }
        if legacyList != nil { legacyList = nil }
        if selection != nil { selection = nil }
        return true
    }

    /// The owner's selected message changed places with the folded group: a
    /// rule or a new message folded it, or let it go. Its row there is
    /// selected, with no read mark, so the pane never calls an open message
    /// gone (INBOX-10). A folded row newer ones pushed past the feed's limit
    /// is asked for again; the read that brings it shows it.
    func followsFoldedMessage() -> Bool {
        guard let id = selectedEntryID, selectionIsOwners, !pressedEntryIDs.contains(id), let towerFeed,
              let last = lastSelectedEntry, last.id == id, let key = last.refKey, filterListing(id) == nil else { return false }
        let wasFolded = last.cardID == Self.foldedCardID
        // Only the cards that hold the open message: each is looked up in every filter.
        let places = towerFeed.cards.filter { card in
            (card.group == .folded) != wasFolded
                && card.refFacts.contains { $0.open && InboxRefRowModel.key($0) == key }
        }
        if places.contains(where: { follow(key, to: $0) }) {
            if !wasFolded { foldedOpen = true }
            selectionIsOwners = true
            return true
        }
        if wasFolded, let oldest = listModel?.folded?.entries.last?.stamp, let stamp = last.stamp, stamp <= oldest {
            showMoreFolded()
        }
        return false
    }

    /// Selects message `key` on `card`: its own row, past "▸ N more threads"
    /// too, or the message in the Messages list, whose card is one row.
    private func follow(_ key: String, to card: Card) -> Bool {
        let row = "\(card.id)#\(key)"
        if !isShownSomewhere(row), card.legacy?.kind != .messages || card.group == .folded {
            expandedThreadFolds.insert(card.id)
        }
        if isShownSomewhere(row) {
            _ = showListEntry(row)
            return true
        }
        guard card.legacy?.kind == .messages, isShownSomewhere(card.id),
              let message = feed.messages.first(where: { "\(InboxRef.Kind.inboxItem.rawValue):\($0.item.id)" == key }) else { return false }
        _ = showListEntry(card.id)
        selection = .message(message.item.id)
        return true
    }

    private func isShownSomewhere(_ id: String) -> Bool {
        isListed(entryID: id) || filterListing(id) != nil
    }

    /// Go's id of "Folded by your rules" (`inboxfeed.FoldedCardID`).
    nonisolated static let foldedCardID = "legacy:folded"

    /// The first other filter whose list has row `id` (All, Needs approval,
    /// Waiting for me, then each owner folder) and the row as it lists it;
    /// nil when none does. Cached per feed, filter, folds and row.
    package func filterListing(_ id: String) -> ListingAnswer? {
        guard let towerFeed else { return nil }
        let key = "\(feedRevision)|\(listFilter)|\(expandedThreadFolds.sorted())|\(id)"
        if let listingCache, listingCache.key == key { return listingCache.value }
        let folders = towerFeed.folders.filter { $0.kind == .owner }.map { InboxListFilter.folder($0.id) }
        let now = clock()
        var answer: ListingAnswer?
        for filter in [InboxListFilter.all, .needsApproval, .waitingForMe] + folders where filter != listFilter {
            let model = InboxListModel(feed: towerFeed, filter: filter, platform: .mac, hidden: InboxHiddenRows(),
                                       now: now, expanding: expandedThreadFolds)
            if let entry = model.listedEntries.first(where: { $0.id == id }) {
                answer = ListingAnswer(filter: filter, entry: entry)
                break
            }
        }
        listingCache = (key, answer)
        return answer
    }

    /// The list shows `filter` for the card on screen (not the owner's saved pick).
    func showFilter(_ filter: InboxListFilter) {
        openOlderFoldOnSelection { listFilter = filter }
        folderMenu.select(folderID(for: filter))
    }

    /// Row `id`: as listed, or the selected row the pane shows from another
    /// filter (`paneEntry`), so its presses, busy state and failure work.
    package func entry(_ id: String) -> InboxListEntry? {
        listEntries.first { $0.id == id } ?? (id == selectedEntryID ? paneEntry : nil)
    }

    /// The rows `item`'s press acts on: its card's own row (an output, a
    /// proposal, a reminder) or the thread rows of its ref, taken when the
    /// press starts; `settlePress` records them as this Mac's own once it lands.
    func markPressed(_ item: InboxSelection) -> Set<String> {
        let ref = InboxRef(item)
        let shown = selectedEntryID.flatMap { id in listEntries.contains { $0.id == id } ? nil : paneEntry }
        let rows = (listEntries + (shown.map { [$0] } ?? [])).filter { entry in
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
        return Set(rows.map(\.id))
    }

    /// A press made here answered: landed rows become this Mac's own
    /// (`pressedEntryIDs`); a failed one's rows are nobody's.
    func settlePress(_ rows: Set<String>, landed: Bool) {
        if landed { pressedEntryIDs.formUnion(rows) }
    }

    /// Another row is selected: its card opens on its first segment, its
    /// History on the newest days.
    func resetCardPane() {
        cardSegment = .card
        selectionIsOwners = false
        pressedEntryIDs = []
        movedEntryIDs = []
        historyDayOpen = false
        dayReadFailure = nil
        retryPreviousPage = false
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
        return InboxCardCrumbs.crumbs(card: card, entry: paneEntry, segment: shownSegment,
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
        retryPreviousPage = true
        dayReadFailure = nil
        await rereadFeed()
        // A failed page read says so, with Retry (`retryDayRead`), never nothing at all.
        if let failure = feedLoader?.failure {
            dayReadFailure = failure.sentence
            return
        }
        retryPreviousPage = false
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
        retryPreviousPage = false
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

    /// The failure view's Retry: the read that failed, again.
    package func retryDayRead() async {
        if retryPreviousPage {
            await openPreviousDay()
        } else if let openDay {
            await openHistoryDay(openDay)
        }
    }

    /// Back from a past day to the feed's own brief.
    package func closeHistoryDay() async {
        guard openDay != nil else { return }
        openDay = nil
        historyDayOpen = false
        dayReadFailure = nil
        retryPreviousPage = false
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

/// `ActionStripViewModel.filterListing`'s answer: a filter that lists a row, and the row there.
package struct ListingAnswer {
    package let filter: InboxListFilter
    package let entry: InboxListEntry
}
