import Foundation
import OSLog
import WatchtowerCore
import WatchtowerInterface

private let homeInboxLog = Logger(subsystem: Constants.bundleID, category: "home")

/// Home's Waiting for you in the app (Inbox redesign Task 15, spec §5, C13):
/// its feed, the approve gate's records, its presses and its ways into the
/// Inbox.
extension AppState {
    /// `homeInbox`: its feed read, the approve gate's records and the rows'
    /// presses, each through the app.
    func makeHomeInbox() -> HomeInboxCenter {
        HomeInboxCenter(
            readFeed: { [weak self] in await self?.readHomeInboxFeed() },
            readRecords: { [weak self] in await self?.readHomeInboxRecords($0) ?? [:] },
            act: { [weak self] in await self?.actFromHome($0) ?? TowerText.couldNotSend },
            afterAct: { [weak self] in await self?.refreshAfterHomeAct() }
        )
    }

    /// Brief of the day's Retry: the Inbox read for today's brief, Home's
    /// own read for the calendar and the targets.
    func retryHomeBrief(_ parts: Set<HomeBriefPart>) {
        if parts.contains(.brief) { Task { await homeInbox.refresh() } }
        if !parts.isDisjoint(with: [.calendar, .targets]) { Task { await homeCenter.rereadNow() } }
    }

    /// The feed Home reads: the open Inbox's own (the strip reads the whole
    /// tree while it is open), else one whole read beside the screen — never
    /// the badge's one-card read. Nil in a test run (no daemon) or when the
    /// tower did not answer.
    func readHomeInboxFeed() async -> Feed? {
        if let strip = actionStripViewModel, strip.feedLoader?.isOpen == true, let feed = strip.towerFeed {
            return feed
        }
        guard screenTower != nil else { return nil }
        return await HomeInboxCenter.readAside(towerClient)
    }

    /// The approval cards' proposals, for the Inbox's approve gate. A failed
    /// read leaves them out, so those rows offer Review, never Approve.
    func readHomeInboxRecords(_ ids: [Int64]) async -> [Int64: AgentAction] {
        guard !ids.isEmpty, let pool = databaseManager?.dbPool else { return [:] }
        do {
            return try await pool.read { db in
                var records: [Int64: AgentAction] = [:]
                for id in ids {
                    if let record = try AgentActionQueries.fetch(db, id: id) { records[id] = record }
                }
                return records
            }
        } catch {
            homeInboxLog.error("reading Home's approval records: \(error.localizedDescription, privacy: .public)")
            return [:]
        }
    }

    /// One Home press as `inbox.act` through the app's tower; Go's sentence
    /// when it did not land.
    func actFromHome(_ request: ActRequest) async -> String? {
        guard screenTower != nil else { return TowerText.couldNotSend }
        let outcome = await InboxTowerWrites(client: towerClient)
            .act(target: request.target, verb: request.verb, params: request.params)
        if case let .failed(sentence) = outcome { return sentence }
        return nil
    }

    /// After a Home press: the Inbox's records and the sidebar badge read
    /// again, so both agree with Home.
    func refreshAfterHomeAct() async {
        await actionStripViewModel?.refresh()
        await sidebarCountsViewModel?.refresh()
    }

    /// Home's "Inbox ›", "N more ›", Review and a thread's Reply: the Inbox
    /// on All with the card's row selected and, for Reply, that row's own
    /// composer open (`ActionStripViewModel.openFromHome`).
    func openInboxFromHome(cardID: String?, replyTo: Int?) {
        selectedDestination = .inbox
        guard let cardID, let strip = actionStripViewModel else { return }
        Task { await strip.openFromHome(cardID: cardID, replyTo: replyTo) }
    }
}
