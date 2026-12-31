import Foundation
import WatchtowerInterface

/// Home's ways into the Inbox (Inbox redesign Task 15): Review, a thread
/// row's Reply and "N more ›" (`openFromHome`), settled after a read asked
/// for after the press. The short brief's message lines come in the same way
/// (`openBriefMessage`). Its stored state lives in the class
/// (`pendingReply`, `pendingMessage`, `pendingHomeCard`, `homeOpenRequest`, `homeShowsAll`).
extension ActionStripViewModel {
    /// Home's Review (`replyTo` nil), a thread row's Reply or "N more ›"
    /// (`cardID` nil): the list on All, so no folder filter hides the card,
    /// without overwriting the owner's saved filter; then, after the answer
    /// of a read asked for after the press, the card's row selected by the
    /// owner and, for a Reply, that row's own inline composer open and
    /// empty (an older row opens the Older fold on itself, one behind the
    /// card's "▸ N more threads" opens that fold). `openOlder`
    /// (Older's "N more in Inbox ›") opens the Older fold. `message` selects
    /// that message's row on the card, with no composer. The owner's next
    /// filter or row pick, or leaving the Inbox, cancels what is still pending.
    package func openFromHome(cardID: String?, replyTo: Int?, message: Int? = nil, openOlder: Bool = false) async {
        cancelHomeOpen()
        homeOpenRequest = feedLoader?.requested ?? 0
        homeShowsAll = true
        // The fold opens first, so the selection below can land in it: with
        // no New row its first row is the one selected (the flooded install).
        let opensFold = openOlder && !olderOpen
        if openOlder { olderOpen = true }
        // All on screen, not saved: the owner's pick stays for the next launch.
        if listFilter != .all {
            showFilter(.all)
            autoSelect()
        } else if opensFold {
            autoSelect()
        }
        guard let cardID else { return }
        pendingHomeCard = cardID
        pendingReply = replyTo
        pendingMessage = replyTo ?? message
        await rereadFeed()
    }

    /// Runs after every records read: lands what Home opened once the
    /// answer of a read asked for after the press holds it, or says it is gone.
    func settleHomeOpen() {
        guard let cardID = pendingHomeCard, let towerFeed, let feedLoader,
              feedLoader.answeredRequest > homeOpenRequest else { return }
        let rowID: String
        if let itemID = pendingMessage {
            let facts = refFacts(InboxRef(kind: .inboxItem, id: Int64(itemID)))
            guard let facts, facts.open, towerFeed.cards.contains(where: { $0.id == cardID }) else {
                showGoneHomeCard(cardID)
                return
            }
            // The feed lists it; its record arrives with the read this feed started.
            guard isOpenRecord(.message(itemID)) else { return }
            rowID = "\(cardID)#\(InboxRefRowModel.key(facts))"
            // Past the card's five drawn rows: its "▸ N more threads" opens.
            if !isListed(entryID: rowID) { expandedThreadFolds.insert(cardID) }
        } else {
            guard let row = listEntries.first(where: { $0.cardID == cardID })?.id else {
                showGoneHomeCard(cardID)
                return
            }
            rowID = row
        }
        guard isListed(entryID: rowID) else {
            showGoneHomeCard(cardID)
            return
        }
        let reply = pendingReply
        clearHomeOpen()
        // The owner's pick (Task 10): its read mark is written by the task
        // returned, outside this read.
        selectListEntryNow(rowID, byOwner: true)
        if let reply { startReply(reply) }
    }

    /// Home's card is no longer in the feed: its id becomes the owner's
    /// selection, so the pane says the card left the Inbox (`selectedCardGone`)
    /// instead of showing another card.
    private func showGoneHomeCard(_ cardID: String) {
        clearHomeOpen()
        selectListEntryNow(cardID, byOwner: true)
        // The row it was pressed from is not the one that is gone: no title of it over the pane.
        if paneEntry == nil { lastSelectedEntry = nil }
    }

    /// The owner picked a filter or a row, Home opened again, or the Inbox
    /// left the screen: a pending Watchman route goes too.
    func cancelHomeOpen() {
        clearHomeOpen()
        homeShowsAll = false
        dropWatchmanRoute()
    }

    /// Another navigation: a pending Watchman route ends, and one still
    /// awaiting its read (`open(folder:select:)`) will not wait on resuming.
    func dropWatchmanRoute() {
        watchmanPending = false
        watchmanRoutes &+= 1
    }

    /// A pending Watchman route (`open(folder:select:)` before a read listed
    /// the entry, the tower's feed or the local read): the entry is listed
    /// now, so the route finishes as `open` does when it is listed at once.
    func settleWatchmanRoute() {
        guard watchmanPending else { return }
        let id = InboxFolderEntry.watchman.id
        guard folderEntries.contains(where: { $0.id == id }) else { return }
        watchmanPending = false
        entrySelection = id
        showRouteInList()
    }

    private func clearHomeOpen() {
        pendingHomeCard = nil
        pendingReply = nil
        pendingMessage = nil
    }
}
