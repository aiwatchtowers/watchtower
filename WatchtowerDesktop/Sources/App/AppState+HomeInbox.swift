import Foundation
import OSLog
import WatchtowerCore
import WatchtowerInterface

private let homeInboxLog = Logger(subsystem: Constants.bundleID, category: "home")

/// Home's Waiting for you in the app (Inbox redesign Task 15, spec §5, C13):
/// its feed, the approve gate's records, its presses and its ways into the
/// Inbox.
extension AppState {
    /// `homeInbox`: its feed read, the approve gate's records, the rows'
    /// presses and Retry, each through the app.
    func makeHomeInbox() -> HomeInboxCenter {
        HomeInboxCenter(
            readFeed: { [weak self] in await self?.readHomeInboxFeed() },
            readRecords: { [weak self] in await self?.readHomeInboxRecords($0) ?? [:] },
            send: { [weak self] in await self?.sendFromHome($0) ?? TowerText.couldNotSend },
            retryTower: { [weak self] in
                guard let self, screenTower != nil else { return }
                await towerClient.retry()
            },
            readFresh: { [weak self] in await self?.readHomeDismissFeed() },
            reject: { [weak self] in await self?.rejectFromHome($0) ?? .failed },
            refreshAfterDismiss: { [weak self] in await self?.refreshAfterHomeDismiss() },
            hasTower: { [weak self] in self?.screenTower != nil }
        )
    }

    /// Dismiss's own whole read (`readAside`: no folder, no limit), never
    /// the open Inbox's feed; nil with no tower or no answer.
    func readHomeDismissFeed() async -> Feed? {
        guard screenTower != nil else { return nil }
        return await HomeInboxCenter.readAside(towerClient)
    }

    /// One Dismiss reject on the app's tower (`HomeInboxCenter.reject`);
    /// with no tower it fails at once, never through the CLI.
    func rejectFromHome(_ id: Int64) async -> HomeDismissStep {
        await HomeInboxCenter.reject(id, tower: screenTower)
    }

    /// After a Dismiss run: the Inbox's view model when attached (its
    /// refresh also refreshes the badge), else the badge.
    func refreshAfterHomeDismiss() async {
        if let strip = actionStripViewModel {
            await strip.refresh()
        } else {
            await sidebarCountsViewModel?.refresh()
        }
    }

    /// Brief of the day's Retry: the Inbox read for today's brief, Home's
    /// own read for the calendar and the targets.
    func retryHomeBrief(_ parts: Set<HomeBriefPart>) {
        if parts.contains(.brief) { Task { await homeInbox.retry() } }
        if !parts.isDisjoint(with: [.calendar, .targets]) { Task { await homeCenter.rereadNow() } }
    }

    /// The feed Home reads (`HomeInboxCenter.feed`). Nil in a test run (no
    /// daemon) or when the tower did not answer.
    func readHomeInboxFeed() async -> Feed? {
        await HomeInboxCenter.feed(strip: actionStripViewModel) { [weak self] in
            guard let self, screenTower != nil else { return nil }
            return await HomeInboxCenter.readAside(towerClient)
        }
    }

    /// The shown approval rows' proposals, in one read, for the Inbox's
    /// approve gate. A failed read leaves them out, so those rows offer
    /// Review, never Approve.
    func readHomeInboxRecords(_ ids: [Int64]) async -> [Int64: AgentAction] {
        guard !ids.isEmpty, let pool = databaseManager?.dbPool else { return [:] }
        do {
            let rows = try await pool.read { db in try AgentActionQueries.fetch(db, ids: ids) }
            return Dictionary(rows.map { ($0.id, $0) }) { first, _ in first }
        } catch {
            homeInboxLog.error("reading Home's approval records: \(error.localizedDescription, privacy: .public)")
            return [:]
        }
    }

    /// One Home press (`HomeInboxSender`): through the Inbox's view model
    /// where it sends that press, else `inbox.act` on the app's tower;
    /// never the CLI.
    func sendFromHome(_ row: HomeWaitingRow) async -> String? {
        let sender = HomeInboxSender(
            strip: actionStripViewModel,
            writes: screenTower == nil ? nil : InboxTowerWrites(client: towerClient)
        ) { [weak self] in await self?.sidebarCountsViewModel?.refresh() }
        return await sender.send(row)
    }

    /// Home's "Inbox ›" (the Inbox as the owner left it), "N more ›" (All),
    /// Older's "N more in Inbox ›" (All, the Older fold open), Review (the
    /// card's row), Whole brief › (the day with "What else happened" open)
    /// and a thread's Reply (its row and composer):
    /// `ActionStripViewModel.openFromHome`, which never overwrites the
    /// owner's saved filter.
    func openInboxFromHome(_ destination: HomeInboxDestination) {
        selectedDestination = .inbox
        guard let strip = actionStripViewModel else { return }
        switch destination {
        case .inbox: return
        case .all: Task { await strip.openFromHome(cardID: nil, replyTo: nil) }
        case .allOlder: Task { await strip.openFromHome(cardID: nil, replyTo: nil, openOlder: true) }
        case let .card(cardID): Task { await strip.openFromHome(cardID: cardID, replyTo: nil) }
        case let .brief(cardID):
            if let date = InboxCardCrumbs.briefDate(cardID) { strip.openBriefRest(of: date) }
            Task { await strip.openFromHome(cardID: cardID, replyTo: nil) }
        case let .reply(cardID, itemID): Task { await strip.openFromHome(cardID: cardID, replyTo: itemID) }
        }
    }
}
